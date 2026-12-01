package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/axin2024/messaging-cluster/internal/credential"
	"github.com/axin2024/messaging-cluster/internal/store"
)

func (s *Server) dutyRoster(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.authSharedAdmin(w, r)
	if !ok {
		return
	}
	channel, valid := parseID(r.PathValue("channel"))
	if !valid {
		problem(w, 422, "invalid_channel")
		return
	}
	if r.Method == http.MethodGet {
		var after uint64
		if cursor := r.URL.Query().Get("after"); cursor != "" {
			var err error
			after, err = strconv.ParseUint(cursor, 10, 64)
			if err != nil {
				problem(w, 422, "invalid_after")
				return
			}
		}
		shifts, err := s.store.DutyRoster(r.Context(), actor, channel, after)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		write(w, 200, map[string]any{"items": shifts})
		return
	}
	var parent uint64
	if param := r.PathValue("shift"); param != "" {
		parent, valid = parseID(param)
		if !valid {
			problem(w, 422, "invalid_shift")
			return
		}
	}
	var input store.DutyShiftInput
	if !read(w, r, &input) {
		return
	}
	if parent == 0 && !credential.ValidKey(input.Desk) {
		problem(w, 422, "invalid_desk")
		return
	}
	id, err := s.store.PlanDuty(r.Context(), actor, channel, parent, input)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	write(w, 201, map[string]uint64{"id": id})
}

func (s *Server) currentDuty(w http.ResponseWriter, r *http.Request) {
	session, ok := s.authSharedSession(w, r)
	if !ok {
		return
	}
	channel, valid := parseID(r.PathValue("channel"))
	if !valid {
		problem(w, 422, "invalid_channel")
		return
	}
	seats, err := s.store.CurrentDuty(r.Context(), session, channel)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	write(w, 200, map[string]any{"items": seats})
}

func (s *Server) dutyBulletins(w http.ResponseWriter, r *http.Request) {
	session, ok := s.authSharedSession(w, r)
	if !ok {
		return
	}
	channel, valid := parseID(r.PathValue("channel"))
	if !valid {
		problem(w, 422, "invalid_channel")
		return
	}
	if r.Method == http.MethodGet {
		var after uint64
		if value := r.URL.Query().Get("after"); value != "" {
			var err error
			after, err = strconv.ParseUint(value, 10, 64)
			if err != nil {
				problem(w, 422, "invalid_after")
				return
			}
		}
		items, err := s.store.BulletinFeed(r.Context(), session, channel, after)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		write(w, 200, map[string]any{"items": items})
		return
	}
	var id uint64
	if key := r.PathValue("bulletin"); key != "" {
		id, valid = parseID(key)
		if !valid {
			problem(w, 422, "invalid_bulletin")
			return
		}
	}
	var in store.BulletinInput
	if !read(w, r, &in) {
		return
	}
	if !credential.ValidKey(in.RequestKey) || strings.TrimSpace(in.Body) == "" || utf8.RuneCountInString(in.Body) > 2000 ||
		len(in.Recipients) == 0 || len(in.Recipients) > 1000 || in.Deadline.IsZero() || in.Previous >= 4294967295 {
		problem(w, 422, "invalid_bulletin")
		return
	}
	out, err := s.store.PublishBulletin(r.Context(), session, channel, id, in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	write(w, 201, out)
}

func (s *Server) dutyHandovers(w http.ResponseWriter, r *http.Request) {
	session, ok := s.authSharedSession(w, r)
	if !ok {
		return
	}
	channel, ok := parseID(r.PathValue("channel"))
	if !ok {
		problem(w, 422, "invalid_channel")
		return
	}
	key := r.PathValue("handover")
	if key == "" && r.Method == http.MethodGet {
		var after uint64
		if cursor := r.URL.Query().Get("after"); cursor != "" {
			var err error
			after, err = strconv.ParseUint(cursor, 10, 64)
			if err != nil {
				problem(w, 422, "invalid_after")
				return
			}
		}
		items, err := s.store.Handovers(r.Context(), session, channel, after)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		write(w, 200, map[string]any{"items": items})
		return
	}
	if key == "" {
		var in store.HandoverInput
		if !read(w, r, &in) {
			return
		}
		if !credential.ValidKey(in.RequestKey) {
			problem(w, 422, "invalid_handover")
			return
		}
		out, err := s.store.CreateHandover(r.Context(), session, channel, in)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		write(w, 201, out)
		return
	}
	id, ok := parseID(key)
	if !ok {
		problem(w, 422, "invalid_handover")
		return
	}
	action := "read"
	var input struct {
		Revision uint64 `json:"revision"`
	}
	if r.Method == http.MethodPost {
		action = r.PathValue("action")
		switch action {
		case "refresh", "send", "accept":
		default:
			problem(w, 404, "unknown_action")
			return
		}
		if !read(w, r, &input) {
			return
		}
	}
	out, err := s.store.HandoverAction(r.Context(), session, channel, id, input.Revision, action)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	write(w, 200, out)
}

func (s *Server) dutyReport(w http.ResponseWriter, r *http.Request) {
	session, ok := s.authSharedSession(w, r)
	if !ok {
		return
	}
	channel, ok := parseID(r.PathValue("channel"))
	if !ok {
		problem(w, 422, "invalid_channel")
		return
	}
	start, e1 := time.Parse(time.RFC3339, r.URL.Query().Get("start"))
	end, e2 := time.Parse(time.RFC3339, r.URL.Query().Get("end"))
	if e1 != nil || e2 != nil || !start.Before(end) || end.Sub(start) > 31*24*time.Hour {
		problem(w, 422, "invalid_report_period")
		return
	}
	report, err := s.store.DutyReport(r.Context(), session, channel, start, end)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="duty-report.json"`)
	}
	w.Header().Set("Cache-Control", "no-store")
	write(w, 200, report)
}

func (s *Server) dutyBulletinAction(w http.ResponseWriter, r *http.Request) {
	session, ok := s.authSharedSession(w, r)
	if !ok {
		return
	}
	channel, ch := parseID(r.PathValue("channel"))
	id, b := parseID(r.PathValue("bulletin"))
	version, v := parseID(r.PathValue("version"))
	if !ch || !b || !v {
		problem(w, 422, "invalid_bulletin")
		return
	}
	if r.Method == http.MethodGet {
		out, err := s.store.BulletinReceipts(r.Context(), session, channel, id, version)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		write(w, 200, out)
		return
	}
	action := r.PathValue("action")
	switch action {
	case "delivered", "open", "confirm", "withdraw":
	default:
		problem(w, 404, "unknown_action")
		return
	}
	if err := s.store.BulletinAction(r.Context(), session, channel, id, version, action); err != nil {
		s.fail(w, r, err)
		return
	}
	write(w, 200, map[string]any{"id": id, "version": version, "action": action})
}
