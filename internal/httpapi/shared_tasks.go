package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/axin2024/messaging-cluster/internal/credential"
	"github.com/axin2024/messaging-cluster/internal/store"
)

func (s *Server) taskConnectionChannels(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.authSharedAdmin(w, r)
	if !ok {
		return
	}
	link, valid := parseID(r.PathValue("link"))
	var after uint64
	if value := r.URL.Query().Get("after"); value != "" {
		var err error
		after, err = strconv.ParseUint(value, 10, 64)
		valid = valid && err == nil
	}
	if !valid {
		problem(w, 422, "invalid_channel_page")
		return
	}
	channels, err := s.store.TaskConnectionChannels(r.Context(), actor, link, after)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	write(w, 200, map[string]any{"items": channels})
}

func (s *Server) sharedTaskConnection(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.authSharedAdmin(w, r)
	if !ok {
		return
	}
	channel, valid := parseID(r.PathValue("channel"))
	if !valid {
		problem(w, 422, "invalid_channel")
		return
	}
	action := r.PathValue("action")
	var input struct {
		store.SharedTaskPolicy
		Version uint64 `json:"version"`
	}
	if action != "" && !read(w, r, &input) {
		return
	}
	if action == "propose" && !credential.ValidKey(input.Queue) {
		problem(w, 422, "invalid_task_queue")
		return
	}
	if action == "probe" {
		connection, err := s.store.SharedTaskConnection(r.Context(), actor, channel, 0, "", store.SharedTaskPolicy{})
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if connection.Version == 0 || connection.Version != input.Version || connection.Revoked {
			s.fail(w, r, store.ErrConflict)
			return
		}
		_, err = s.taskQueue.TaskRequest(r.Context(), "probe", store.SharedTaskCommand{Queue: connection.Queue, Channel: channel, Version: connection.Version})
		if err != nil {
			problem(w, 503, "task_queue_unavailable")
			return
		}
		write(w, 200, map[string]bool{"connected": true})
		return
	}
	if action == "propose" && s.taskQueue == nil {
		problem(w, 503, "task_queue_unavailable")
		return
	}
	out, err := s.store.SharedTaskConnection(r.Context(), actor, channel, input.Version, action, input.SharedTaskPolicy)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	counts, err := s.store.TaskDeliveryCounts(r.Context(), channel, out.Version)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	write(w, 200, struct {
		store.SharedTaskConnection
		Deliveries map[string]uint64 `json:"delivery_counts"`
	}{out, counts})
}

func (s *Server) sharedTaskSource(w http.ResponseWriter, r *http.Request) {
	session, ok := s.authSharedSession(w, r)
	if !ok {
		return
	}
	channel, valid := parseID(r.PathValue("channel"))
	seq, seqValid := parseID(r.PathValue("seq"))
	if !valid || !seqValid {
		problem(w, 422, "invalid_task_source")
		return
	}
	if r.Method == http.MethodGet {
		out, err := s.store.PreviewSharedTask(r.Context(), session, channel, seq)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		write(w, 200, out)
		return
	}
	var input store.SharedTaskInput
	if !read(w, r, &input) {
		return
	}
	input.Title = strings.TrimSpace(input.Title)
	_, dateErr := time.Parse(time.DateOnly, input.DueDate)
	if !credential.ValidKey(input.RequestKey) || input.Version == 0 || input.Title == "" || utf8.RuneCountInString(input.Title) > 160 ||
		input.AssigneeApp == 0 || (input.DueDate != "" && dateErr != nil) || len(input.Attachments) > 10 {
		problem(w, 422, "invalid_task")
		return
	}
	slices.Sort(input.Attachments)
	for i, id := range input.Attachments {
		if id == 0 || (i > 0 && input.Attachments[i-1] == id) {
			problem(w, 422, "invalid_task_attachments")
			return
		}
	}
	out, err := s.store.CreateSharedTask(r.Context(), session, channel, seq, input)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	write(w, http.StatusAccepted, out)
}

func (s *Server) updateSharedTask(w http.ResponseWriter, r *http.Request) {
	session, ok := s.authSharedSession(w, r)
	if !ok {
		return
	}
	channel, valid := parseID(r.PathValue("channel"))
	task, taskValid := parseID(r.PathValue("task"))
	var input struct {
		Status string `json:"status"`
	}
	if !read(w, r, &input) {
		return
	}
	if !valid || !taskValid || (input.Status != "in_progress" && input.Status != "completed" && input.Status != "closed") {
		problem(w, 422, "invalid_task_status")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	out, err := s.store.ChangeSharedTaskStatus(ctx, session, channel, task, input.Status, s.taskQueue)
	if errors.Is(err, errSharedTaskProvider) {
		problem(w, 503, "task_queue_unavailable")
	} else if err != nil {
		s.fail(w, r, err)
	} else {
		write(w, 200, out)
	}
}

func (s *Server) receiveSharedTaskStatus(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	if err != nil || !s.taskQueue.verify(r.Header.Get("X-Task-Timestamp"), r.Header.Get("X-Task-Signature"), raw, time.Now()) {
		problem(w, 401, "task_signature_invalid")
		return
	}
	var event struct {
		Channel   uint64 `json:"channel_id"`
		Version   uint64 `json:"connection_version"`
		Operation string `json:"operation"`
		store.SharedTaskReceipt
	}
	if json.Unmarshal(raw, &event) != nil || event.Channel == 0 || event.Version == 0 || !sharedTaskOperation.MatchString(event.Operation) ||
		!event.Found || !sharedTaskExternalID.MatchString(event.ExternalID) || event.Revision == 0 {
		problem(w, 422, "invalid_task_event")
		return
	}
	if err = s.store.ApplySharedTaskCallback(r.Context(), event.Channel, event.Version, event.Operation, event.SharedTaskReceipt); err != nil {
		s.fail(w, r, err)
		return
	}
	write(w, 200, map[string]bool{"received": true})
}
