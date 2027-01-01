//go:build testhooks

package core

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/refusalform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

const (
	TestHooksChannel            = "dispatch_test_hooks"
	TestHookAcksChannel         = "dispatch_test_hook_acks"
	testHookLockNamespace int32 = 0x484F4F4B
	testHookTimeout             = 10 * time.Second
	testHookPoll                = 100 * time.Millisecond
	testHookPartBytes           = 7900
	testHookMaxCallBytes        = 6*(MaxJSONRequestBytes+contracts.AgentStreamHistoryCursorBytes) + 1024
	testHookMaxParts            = int((testHookMaxCallBytes + testHookPartBytes - 4) / (testHookPartBytes - 3))
)

const (
	HookDisconnectSockets = "live.disconnect"
	HookRotateSockets     = "live.rotate"
	HookQuiesceDocuments  = "artifacts.quiesce"
	HookPublishFrame      = "agents.publish"
	HookForgetDatabase    = "database.forget"
)

type TestHookCall struct {
	Hook       string `json:"hook"`
	Session    string `json:"session,omitempty"`
	As         string `json:"as,omitempty"`
	Before     string `json:"before,omitempty"`
	Frame      string `json:"frame,omitempty"`
	Responding bool   `json:"responding,omitempty"`
}

type testHookAck struct {
	ID      string          `json:"id"`
	Key     int32           `json:"key"`
	Process string          `json:"process,omitempty"`
	Status  int             `json:"status"`
	Body    json.RawMessage `json:"body,omitempty"`
}

type TestHookFanout struct {
	Server   *Server         `json:"-" dispatch:"private"`
	Lifetime context.Context `json:"-" dispatch:"private"`
	Running  duty.Work       `json:"-" dispatch:"private"`

	mu      sync.Mutex
	key     int32
	Partial map[string]*TestHookParts `json:"-" dispatch:"private"`
	Waiting map[string]*TestHookWait  `json:"-" dispatch:"private"`
}

type TestHookParts struct {
	pieces []string
	have   int
}

type TestHookWait struct {
	acks      map[string]testHookAck
	byProcess bool
	arrived   chan struct{}
}

func (f *TestHookFanout) Dial(ctx context.Context) (*pgx.Conn, error) {
	f.mu.Lock()
	f.key = 0
	clear(f.Partial)
	f.mu.Unlock()
	conn, err := f.Server.Deps.Store.Pool.TestHooksListener(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, pglisten.DefaultPingTimeout)
	defer cancel()
	key := int32(conn.PgConn().PID())
	var held bool
	if _, err = conn.Exec(ctx, "listen "+TestHooksChannel+"; listen "+TestHookAcksChannel+"; listen "+processes.DeregisteredChannel); err == nil {
		err = conn.QueryRow(ctx, `select pg_try_advisory_lock($1, $2)`, testHookLockNamespace, key).Scan(&held)
	}
	if err == nil && !held {
		err = fmt.Errorf("test-hook lock %d is held by another connection", key)
	}
	if err != nil {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), pglisten.DefaultPingTimeout)
		defer cancelClose()
		_ = conn.Close(closeCtx)
		return nil, fmt.Errorf("take the test-hook lock: %w", err)
	}
	f.mu.Lock()
	f.key = key
	f.mu.Unlock()
	return conn, nil
}

func (f *TestHookFanout) OnNotify(channel, payload string) {
	switch channel {
	case TestHooksChannel:
		f.heard(payload)
	case TestHookAcksChannel:
		f.acknowledged(payload)
	case processes.DeregisteredChannel:
		f.processDeregistered(payload)
	}
}

func (f *TestHookFanout) heard(payload string) {
	id, part, parts, piece, ok := parseTestHookPart(payload)
	if !ok {
		slog.Warn("dispatch: a test-hook notification is malformed; ignored", "payload_bytes", len(payload))
		return
	}
	if parts > testHookMaxParts {
		slog.Warn("dispatch: a test-hook notification names more parts than any call is split into; ignored",
			"call", id, "parts", parts, "max_parts", testHookMaxParts)
		return
	}
	f.mu.Lock()
	partial := f.Partial[id]
	if partial == nil {
		partial = &TestHookParts{pieces: make([]string, parts)}
		f.Partial[id] = partial
	}
	if len(partial.pieces) != parts || partial.pieces[part-1] != "" {
		delete(f.Partial, id)
		f.mu.Unlock()
		slog.Warn("dispatch: a test-hook call's parts disagree; ignored", "call", id)
		return
	}
	partial.pieces[part-1] = piece
	partial.have++
	whole := partial.have == parts
	if whole {
		delete(f.Partial, id)
	}
	key := f.key
	f.mu.Unlock()
	if !whole {
		return
	}
	ack := testHookAck{ID: id, Key: key, Status: http.StatusOK}
	var call TestHookCall
	if err := json.Unmarshal([]byte(strings.Join(partial.pieces, "")), &call); err != nil {
		f.Server.Log().Warn("dispatch: a test-hook call could not be read",
			append([]any{"code", apicode.TestHookFailed.Name(), "operation", "LISTEN " + TestHooksChannel, "process", int(key)}, apirefusal.LogFields(err)...)...)
		ack.Status, ack.Body = testHookFailure(apicode.TestHookFailed, "process "+strconv.Itoa(int(key))+" could not read the call")
	} else {
		if call.Hook == HookForgetDatabase && f.Server.Deps.TestHooks.ProcessID != nil {
			ack.Process = f.Server.Deps.TestHooks.ProcessID()
		}
		ctx, cancel := context.WithTimeout(f.Lifetime, testHookTimeout)
		ack.Status, ack.Body = f.Server.runTestHook(ctx, call)
		cancel()
	}
	f.acknowledge(ack)
}

func (f *TestHookFanout) acknowledge(ack testHookAck) {
	payload, err := json.Marshal(ack)
	if err == nil && len(payload) > testHookPartBytes {
		ack.Status, ack.Body = testHookFailure(apicode.TestHookFailed,
			fmt.Sprintf("process %d answered the hook %d with a body too long for a notification", ack.Key, ack.Status))
		payload, err = json.Marshal(ack)
	}
	if err != nil {
		slog.Warn("dispatch: encode a test-hook acknowledgement", "call", ack.ID, "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(f.Lifetime, testHookTimeout)
	defer cancel()
	if _, err := f.Server.Deps.Store.Pool.Exec(ctx, `select pg_notify($1, $2)`, TestHookAcksChannel, string(payload)); err != nil {
		slog.Warn("dispatch: send a test-hook acknowledgement", "call", ack.ID, "error", err)
	}
}

func (f *TestHookFanout) acknowledged(payload string) {
	var ack testHookAck
	if err := json.Unmarshal([]byte(payload), &ack); err != nil {
		slog.Warn("dispatch: a test-hook acknowledgement is malformed; ignored", "error", err)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if wait := f.Waiting[ack.ID]; wait != nil {
		key := strconv.Itoa(int(ack.Key))
		if wait.byProcess {
			key = ack.Process
		}
		wait.acks[key] = ack
		Signal(wait.arrived)
	}
}

func (f *TestHookFanout) processDeregistered(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, wait := range f.Waiting {
		if !wait.byProcess {
			continue
		}
		if _, acked := wait.acks[id]; !acked {
			wait.acks[id] = testHookAck{Status: http.StatusOK}
			Signal(wait.arrived)
		}
	}
}

func (f *TestHookFanout) call(ctx context.Context, call TestHookCall) (int, []byte) {
	encoded, err := json.Marshal(call)
	if err != nil {
		f.Server.Log().Warn("dispatch: a test-hook call could not be encoded",
			append([]any{"code", apicode.TestHookFailed.Name(), "operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
		return testHookFailure(apicode.TestHookFailed, "the call could not be encoded")
	}
	id := rand.Text()
	parts := splitTestHookCall(id, string(encoded))
	ctx, cancel := f.Server.Clock().WithTimeout(ctx, testHookTimeout)
	defer cancel()

	forget := call.Hook == HookForgetDatabase
	wait := &TestHookWait{
		acks: map[string]testHookAck{}, arrived: make(chan struct{}, 1),
		byProcess: forget && f.Server.Deps.TestHooks.ProcessID != nil,
	}
	f.mu.Lock()
	f.Waiting[id] = wait
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.Waiting, id)
		f.mu.Unlock()
	}()

	awaited, err := f.awaitOwnLock(ctx)
	if err != nil {
		return f.unanswered(ctx, err, "this process's test-hook listener did not take its lock")
	}
	participant := "listener backend PID"
	if wait.byProcess {
		participant = "registration ID"
		awaited, err = f.registeredProcesses(ctx)
		if err != nil {
			return f.unanswered(ctx, err, "the test-hook processes could not be read from the registry")
		}
		if !slices.Contains(awaited, f.Server.Deps.TestHooks.ProcessID()) {
			return testHookFailure(apicode.TestHookUnavailable,
				"the process answering the forget hook is absent from the serving registry")
		}
	}
	store.AttemptFrom(ctx).RecordDurable("a test hook was sent to the other processes")
	if err := pgx.BeginFunc(ctx, f.Server.Deps.Store.Pool, func(tx pgx.Tx) error {
		for _, part := range parts {
			if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, TestHooksChannel, part); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return f.unanswered(ctx, err, "the call could not be sent")
	}

	timedOut := func(missing []string) (int, []byte) {
		if !forget {
			return testHookFailure(apicode.TestHookTimeout,
				fmt.Sprintf("no acknowledgement within %v from the test-hook process(es) holding lock key %s (each key is the backend pid of that process's listening connection)",
					testHookTimeout, strings.Join(missing, ", ")))
		}
		return testHookFailure(apicode.TestHookTimeout,
			fmt.Sprintf("no acknowledgement from test-hook process(es) by %s: %s", participant, strings.Join(missing, ", ")))
	}
	var poll *clock.Ticker
	if !forget {
		poll = clock.NewTicker(f.Server.Clock(), testHookPoll, false)
		defer poll.Stop()
	}
	polled := false
	for {
		f.mu.Lock()
		var missing []string
		var failed *testHookAck
		for _, key := range awaited {
			ack, acked := wait.acks[key]
			switch {
			case !acked:
				missing = append(missing, key)
			case ack.Status != http.StatusOK && failed == nil:
				failed = &ack
			}
		}
		f.mu.Unlock()
		if len(missing) == 0 {
			if failed != nil {
				return failed.Status, failed.Body
			}
			return http.StatusOK, nil
		}
		if polled {
			poll.Next()
			polled = false
		}
		// Next can give the next tick on another channel (clock.Ticker: a poll that took longer
		// than its interval), so the channel is read again on each turn.
		var pollC <-chan time.Time
		if poll != nil {
			pollC = poll.C()
		}
		select {
		case <-wait.arrived:
		case <-pollC:
			poll.Took()
			held, err := f.heldKeys(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return timedOut(missing)
				}
				return f.unanswered(ctx, err, "the processes holding a test-hook lock could not be read")
			}
			awaited = slices.DeleteFunc(awaited, func(key string) bool { return !slices.Contains(held, key) })
			polled = true
		case <-ctx.Done():
			return timedOut(missing)
		}
	}
}

func (f *TestHookFanout) awaitOwnLock(ctx context.Context) ([]string, error) {
	for {
		held, err := f.heldKeys(ctx)
		if err != nil {
			return nil, err
		}
		f.mu.Lock()
		own := f.key
		f.mu.Unlock()
		if own != 0 && slices.Contains(held, strconv.Itoa(int(own))) {
			return held, nil
		}
		if err := clock.Real().Sleep(ctx, testHookPoll); err != nil {
			return nil, err
		}
	}
}

func (f *TestHookFanout) heldKeys(ctx context.Context) ([]string, error) {
	rows, err := f.Server.Deps.Store.Pool.Query(ctx, `
		select objid::text
		from pg_locks
		where locktype = 'advisory' and objsubid = 2 and granted
		  and classid::bigint = $1
		  and database = (select oid from pg_database where datname = current_database())`,
		int64(testHookLockNamespace))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (f *TestHookFanout) registeredProcesses(ctx context.Context) ([]string, error) {
	rows, err := f.Server.Deps.Store.Pool.Query(ctx, `select instance::text from server_processes order by instance`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (f *TestHookFanout) unanswered(ctx context.Context, err error, what string) (int, []byte) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		f.mu.Lock()
		own := f.key
		f.mu.Unlock()
		return testHookFailure(apicode.TestHookTimeout,
			fmt.Sprintf("%s within %v (lock key %d)", what, testHookTimeout, own))
	}
	f.Server.Log().Warn("dispatch: a test-hook call was not answered",
		append([]any{"code", apicode.TestHookUnavailable.ServerName(), "operation", RouteName(ctx), "what", what}, apirefusal.LogFields(err)...)...)
	return testHookFailure(apicode.TestHookUnavailable, what)
}

type TestHookOK struct {
	OK bool `json:"ok"`
}

func (s *Server) RunTestHookEverywhere(w http.ResponseWriter, r *http.Request, call TestHookCall) {
	var status int
	var body []byte
	if s.Hooks.Fanout == nil {
		status, body = s.runTestHook(r.Context(), call)
	} else {
		status, body = s.Hooks.Fanout.call(r.Context(), call)
	}
	if status == http.StatusOK {
		routing.WriteJSON(w, http.StatusOK, TestHookOK{OK: true})
		return
	}
	apirefusal.Relay(w, status, body)
}

func (s *Server) runTestHook(ctx context.Context, call TestHookCall) (int, []byte) {
	switch call.Hook {
	case HookDisconnectSockets:
		s.shutAllLiveSockets(gws.CloseServiceRestart, "")
	case HookRotateSockets:
		s.shutAllLiveSockets(contracts.LiveSocketMaxAgeClose, liveSocketMaxAgeReason)
	case HookQuiesceDocuments:
		if err := s.Deps.Docs.Quiesce(ctx); err != nil {
			answer := &ErrorAnswer{HeaderForAPI: http.Header{}}
			s.WriteHandlerError(answer, nil, err)
			return answer.Status, answer.Body.Bytes()
		}
		if memory, ok := s.Deps.AgentStream.(*agentstream.Memory); ok {
			memory.ResetAnswers()
		}
		s.Deps.IdentityCache.ForgetAll()
	case HookForgetDatabase:
		if err := s.forgetDatabaseReads(); err != nil {
			return testHookFailure(apicode.TestHookFailed, err.Error())
		}
	case HookPublishFrame:
		if set := s.Deps.ProcessRoles; set != 0 && !set.Has(roles.API) {
			break
		}
		memory, ok := s.Deps.AgentStream.(*agentstream.Memory)
		if !ok {
			return testHookFailure(apicode.StreamUnavailable,
				"a process's relay takes frames from sessions, not from a test hook")
		}
		switch call.As {
		case "replay":
			memory.SetReplay(call.Session, agentstream.Frame(call.Frame))
		case "history":
			memory.SetHistory(call.Session, call.Before, agentstream.Frame(call.Frame))
		case "drop":
			memory.Drop(call.Session)
		case "responder":
			memory.SetResponder(call.Session, call.Responding)
		default:
			memory.Publish(call.Session, agentstream.Frame(call.Frame))
		}
	default:
		return testHookFailure(apicode.TestHookFailed, "a process does not know the hook "+call.Hook)
	}
	return http.StatusOK, nil
}

func testHookFailure(code apicode.Code, message string) (int, []byte) {
	return apirefusal.Render(refusalform.V1, code, message)
}

func splitTestHookCall(id, encoded string) []string {
	var pieces []string
	for len(encoded) > testHookPartBytes {
		cut := testHookPartBytes
		for !utf8.RuneStart(encoded[cut]) {
			cut--
		}
		pieces = append(pieces, encoded[:cut])
		encoded = encoded[cut:]
	}
	pieces = append(pieces, encoded)
	parts := make([]string, len(pieces))
	for index, piece := range pieces {
		parts[index] = fmt.Sprintf("%s %d %d %s", id, index+1, len(pieces), piece)
	}
	return parts
}

func parseTestHookPart(payload string) (id string, part, parts int, piece string, ok bool) {
	fields := strings.SplitN(payload, " ", 4)
	if len(fields) != 4 {
		return "", 0, 0, "", false
	}
	part, partErr := strconv.Atoi(fields[1])
	parts, partsErr := strconv.Atoi(fields[2])
	if partErr != nil || partsErr != nil || parts < 1 || part < 1 || part > parts {
		return "", 0, 0, "", false
	}
	return fields[0], part, parts, fields[3], true
}
