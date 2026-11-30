package httpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/axin2024/messaging-cluster/internal/store"
)

type TaskQueue struct {
	base, token, callbackSecret string
	client                      *http.Client
}

func NewTaskQueue(base, token, callbackSecret string) (*TaskQueue, error) {
	if base == "" && token == "" && callbackSecret == "" {
		return nil, nil
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
		(parsed.Scheme != "https" && !(parsed.Scheme == "http" && net.ParseIP(parsed.Hostname()).IsLoopback())) ||
		len(token) < 32 || len(callbackSecret) < 32 || token == callbackSecret || strings.ContainsAny(token, "\r\n") {
		return nil, errors.New("invalid shared task queue configuration")
	}
	client := &http.Client{Timeout: 2500 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return &TaskQueue{base: strings.TrimRight(base, "/"), token: token, callbackSecret: callbackSecret, client: client}, nil
}

var sharedTaskExternalID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,99}$`)
var sharedTaskOperation = regexp.MustCompile(`^[0-9a-f]{32}$`)
var errSharedTaskProvider = errors.New("shared task queue unavailable")

func (p *TaskQueue) TaskRequest(ctx context.Context, action string, command store.SharedTaskCommand) (store.SharedTaskReceipt, error) {
	var out store.SharedTaskReceipt
	if p == nil {
		return out, errSharedTaskProvider
	}
	raw, err := json.Marshal(command)
	if err != nil {
		return out, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base+"/"+action, bytes.NewReader(raw))
	if err != nil {
		return out, errSharedTaskProvider
	}
	request.Header.Set("Authorization", "Bearer "+p.token)
	request.Header.Set("Content-Type", "application/json")
	response, err := p.client.Do(request)
	if err != nil {
		return out, errSharedTaskProvider
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return out, errSharedTaskProvider
	}
	var data struct {
		store.SharedTaskReceipt
		Result    *bool  `json:"found"`
		Queue     string `json:"queue"`
		Channel   uint64 `json:"channel_id"`
		Version   uint64 `json:"connection_version"`
		Operation string `json:"operation"`
	}
	raw, err = io.ReadAll(io.LimitReader(response.Body, 16385))
	if err != nil || len(raw) > 16384 || json.Unmarshal(raw, &data) != nil || data.Result == nil || data.Queue != command.Queue ||
		data.Channel != command.Channel || data.Version != command.Version || data.Operation != command.Operation ||
		(*data.Result && (data.Rejected || !sharedTaskExternalID.MatchString(data.ExternalID))) {
		return out, errSharedTaskProvider
	}
	data.Found = *data.Result
	return data.SharedTaskReceipt, nil
}

func (p *TaskQueue) verify(stamp, signature string, body []byte, now time.Time) bool {
	if p == nil || !strings.HasPrefix(signature, "sha256=") {
		return false
	}
	epoch, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || epoch < now.Unix()-300 || epoch > now.Unix()+300 {
		return false
	}
	provided, err := hex.DecodeString(strings.TrimPrefix(signature, "sha256="))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(p.callbackSecret))
	_, _ = mac.Write([]byte(stamp + "."))
	_, _ = mac.Write(body)
	return hmac.Equal(mac.Sum(nil), provided)
}
