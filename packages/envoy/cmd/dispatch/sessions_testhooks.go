//go:build testhooks

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func testHookSessions(state *startupState) {
	if testHooksOff || state.boot.EnvoyStandIn == "" {
		return
	}
	slog.Info("dispatch: the test stand-in for Envoy answers for sessions and takes what goes to them")
	standIn := &standInSessions{url: state.boot.EnvoyStandIn + "/__envoy/"}
	caller, err := dispatchenvoy.NewRoleCaller(cmp.Or(state.boot.MachineID, "stand-in"))
	if err != nil {
		slog.Error("dispatch: name the caller that the stand-in for Envoy answers about roles", "error", err)
		state.exitBoot()
	}
	sender, holders := dispatchenvoy.NewRoleClients(caller, standInRoles{standIn}, clock.Real(), slog.Default())
	if state.runner.allows(jobOutboxPublisher) {
		state.roleSender = sender
	}
	state.roleHolders = holders
	state.reachSessions(standIn, standIn, clock.Real(), slog.Default())
}

type standInRoles struct{ envoy *standInSessions }

func (r standInRoles) ask(ctx context.Context, question string, body []byte) (envoybus.RoleServiceAnswer, error) {
	answer, err := askStandIn[json.RawMessage](ctx, r.envoy, question, json.RawMessage(body))
	return envoybus.RoleServiceAnswer{Body: answer}, err
}

func (r standInRoles) Read(ctx context.Context, _ string, body []byte) (envoybus.RoleServiceAnswer, error) {
	return r.ask(ctx, "role-read", body)
}

func (r standInRoles) Holders(ctx context.Context, _ string, body []byte) (envoybus.RoleServiceAnswer, error) {
	return r.ask(ctx, "role-holders", body)
}

func (r standInRoles) Request(ctx context.Context, body []byte, limitPassed func() bool) (envoybus.RoleServiceAnswer, error) {
	if limitPassed != nil && limitPassed() {
		return envoybus.RoleServiceAnswer{}, envoybus.ErrLimitPassed
	}
	return r.ask(ctx, "role-send", body)
}

func (standInRoles) MaxPayload() int64 { return 0 }

type standInSessions struct{ url string }

type standInPresence struct {
	SessionID string        `json:"session_id"`
	StoredAt  int64         `json:"stored_at"`
	Record    standInRecord `json:"record"`
}

type standInRecord struct {
	SessionID        string               `json:"session_id"`
	ClientInstanceID string               `json:"client_instance_id"`
	Plugin           string               `json:"plugin"`
	PluginVersion    string               `json:"plugin_version"`
	MachineID        string               `json:"machine_id"`
	Host             string               `json:"host"`
	MachineLabel     string               `json:"machine_label"`
	Dir              string               `json:"dir"`
	Title            string               `json:"title"`
	Capabilities     []string             `json:"capabilities"`
	TmuxPlace        *native.TmuxPlace    `json:"tmux_place"`
	Mail             *native.PresenceMail `json:"mail"`
}

func askStandIn[Answer any](ctx context.Context, s *standInSessions, question string, request any) (answer Answer, err error) {
	err = s.ask(ctx, question, request, &answer)
	return answer, err
}

func (s *standInSessions) ask(ctx context.Context, question string, request, answer any) error {
	body, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("encode the question %s: %w", question, err)
	}
	asked, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url+question, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("ask %s: %w", question, err)
	}
	response, err := http.DefaultClient.Do(asked)
	if err != nil {
		return &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: err}
	}
	defer func() { _ = response.Body.Close() }()
	content, err := io.ReadAll(response.Body)
	if err != nil {
		return &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: err}
	}
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusServiceUnavailable:
		var away struct {
			Error        string `json:"error"`
			Reason       string `json:"reason"`
			RetryAfterMs int64  `json:"retry_after_ms"`
		}
		if err := json.Unmarshal(content, &away); err != nil {
			return fmt.Errorf("decode the refusal of %s: %w: %s", question, err, content)
		}
		return &envoybus.ErrUnavailable{
			Reason: away.Reason, RetryAfter: time.Duration(away.RetryAfterMs) * time.Millisecond, Err: errors.New(away.Error),
		}
	case http.StatusGatewayTimeout:
		if question == "store" {
			return fmt.Errorf("%w: %s", envoybus.ErrUnacknowledged, content)
		}
		return &envoybus.ErrMayHaveActed{Err: fmt.Errorf("the stand-in for Envoy: %s", content)}
	default:
		return fmt.Errorf("the stand-in for Envoy answered %s to %s: %s", response.Status, question, content)
	}
	if err := json.Unmarshal(content, answer); err != nil {
		return fmt.Errorf("decode the answer to %s: %w: %s", question, err, content)
	}
	return nil
}

func (s *standInSessions) Present(ctx context.Context, ids []string) (map[string]presence.SessionPresence, error) {
	held := make(map[string]presence.SessionPresence, len(ids))
	for _, id := range ids {
		held[id] = presence.SessionPresence{SessionID: id}
	}
	if len(ids) == 0 {
		return held, nil
	}
	rows, err := s.present(ctx, "present", map[string]any{"session_ids": ids})
	for _, row := range rows {
		held[row.SessionID] = row
	}
	return held, err
}

func (s *standInSessions) EverySession(ctx context.Context) ([]presence.SessionPresence, error) {
	return s.present(ctx, "every-session", struct{}{})
}

func (s *standInSessions) present(ctx context.Context, question string, request any) ([]presence.SessionPresence, error) {
	rows, err := askStandIn[[]standInPresence](ctx, s, question, request)
	if err != nil {
		return nil, err
	}
	held := make([]presence.SessionPresence, 0, len(rows))
	for _, row := range rows {
		record := native.Presence(row.Record)
		held = append(held, presence.SessionPresence{SessionID: row.SessionID, Present: true, Entries: []presence.PresenceEntry{{
			ClientInstanceID: record.ClientInstanceID, StoredAt: time.UnixMilli(row.StoredAt), Record: &record,
		}}})
	}
	return held, nil
}

func (s *standInSessions) Roles(ctx context.Context) (listenerwire.SessionsRolesAnswer, error) {
	return askStandIn[listenerwire.SessionsRolesAnswer](ctx, s, "roles", struct{}{})
}

func (s *standInSessions) Read(ctx context.Context, request listenerwire.SendsResolveReadRequest) (listenerwire.SendsResolveAnswer, error) {
	return askStandIn[listenerwire.SendsResolveAnswer](ctx, s, "read", request)
}

func (s *standInSessions) Resolve(ctx context.Context, request listenerwire.SendsResolveRequest, limitPassed func() bool) (listenerwire.SendsResolveAnswer, error) {
	if limitPassed != nil && limitPassed() {
		return listenerwire.SendsResolveAnswer{}, &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: envoybus.ErrLimitPassed}
	}
	return askStandIn[listenerwire.SendsResolveAnswer](ctx, s, "resolve", request)
}

func (s *standInSessions) Successors(_ context.Context, sessionID string) (listenerwire.SessionSuccessors, error) {
	return listenerwire.SessionSuccessors{SessionID: sessionID, Successors: []string{}}, nil
}

func (s *standInSessions) Follows(ctx context.Context, subject string) ([]listenerwire.InterestRow, error) {
	return askStandIn[[]listenerwire.InterestRow](ctx, s, "follows", map[string]string{"subject": subject})
}

func (s *standInSessions) Unfollow(ctx context.Context, sessionID string, topics []string, _ listenerwire.UnfollowAsker) ([]string, error) {
	return askStandIn[[]string](ctx, s, "unfollow", map[string]any{"session_id": sessionID, "topics": topics})
}

func (s *standInSessions) PublishStoredAck(ctx context.Context, subject string, item listenerwire.Envelope, publicationID string) (envoybus.StoredAck, error) {
	duplicate, err := askStandIn[bool](ctx, s, "store", map[string]any{"publication_id": publicationID, "subject": subject, "envelope": item})
	return envoybus.StoredAck{Sequence: 1, Duplicate: duplicate}, err
}

func (s *standInSessions) PublishDirectSend(ctx context.Context, subject string, item listenerwire.Envelope, publicationID string, _ listenerwire.DirectSend, _ string) (envoybus.StoredAck, error) {
	return s.PublishStoredAck(ctx, subject, item, publicationID)
}

func (s *standInSessions) RecordDirectSendOrigin(context.Context, envoybus.DirectSendAttempt, envoybus.DirectSendPublication, envoybus.StoredAck) error {
	return nil
}

var (
	_ dispatchenvoy.SessionsClient  = (*standInSessions)(nil)
	_ dispatchenvoy.PublisherClient = (*standInSessions)(nil)
)
