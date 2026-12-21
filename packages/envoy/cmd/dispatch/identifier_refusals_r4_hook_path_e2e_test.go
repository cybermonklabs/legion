//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func init() {
	registerR4Case(r4Case{
		Name:  "outputs/context-end-path",
		PRow:  "P06",
		DRows: []string{"D13"},
		Run:   r4HookPathCase,
	})
}

const (
	r4HookPathCaseID = "r4/outputs/context-end-path"
	// r4HookPathMsg is the line a test-hooked Dispatch writes when a request's context ends while
	// its route's handler runs (api's reportsContextEnd).
	r4HookPathMsg    = "dispatch: test hook: a request's context ended while its handler ran"
	r4HookPathStream = "context_end"
	r4HookPathSeed   = "r4-hook-path-seed.md"
	r4HookPathName   = "HOOKPATHAA\rHOOKPATHBB.md"
	r4HookPathReadUA = "r4-hook-path-read"
)

// r4HookPathSide is what one build wrote for the cancelled read: its context-end line, that line's
// attributes and its observation, every Dispatch line from the read's send to its access line, the
// local address of the read's connection and the read's path, decoded.
type r4HookPathSide struct {
	obs     r4Observation
	line    string
	fields  map[string]string
	lines   []string
	remote  string
	decoded string
}

// r4HookPathCase holds the line a test-hooked Dispatch writes when a request's context ends while
// its handler runs to D13's words for a path. On B and H a read of a document whose name holds a
// lone CR, by that name, is cancelled while its handler waits: B's line names the decoded path in
// the escaped spelling slog's text handler writes, and H's names the words for a path that holds a
// lone carriage return in its place, with every other attribute B's.
func r4HookPathCase(t *testing.T, h *identifierRefusalsHarness) {
	tokens := r4NativeLoneCRTokens("path", r4HookPathName)
	h.Rig.protectTokens(tokens...)
	raw := r4ExpectsRaw(h)
	t.Logf("w-absent case=%s: W writes no line when a request's context ends, so the case runs no W", r4HookPathCaseID)
	var base *r4HookPathSide
	if identifierRunsBase(h) {
		b := r4HookPathObserve(t, h, "B", h.Inputs.Base)
		base = &b
		if b.fields["path"] != b.decoded || !strings.Contains(b.line, " path="+strconv.Quote(b.decoded)+" ") {
			t.Errorf("B's context-end line names path %s, want its decoded path in slog's escaped spelling", r4PreparedShape(b.fields["path"]))
		}
	}
	head := r4HookPathObserve(t, h, "H", h.Inputs.Head)
	switch {
	case raw:
		if base == nil {
			t.Fatalf("%s: the rehearsal holds the head to B, which the case did not observe", r4HookPathCaseID)
		}
		r4RequireRaw(t, "H context-end path", "D13", base.fields["path"], head.fields["path"])
	case head.fields["path"] != r4LoneCRPathWords || !strings.Contains(head.line, " path="+strconv.Quote(r4LoneCRPathWords)+" "):
		t.Errorf("H's context-end line names path %s, want %q", r4PreparedShape(head.fields["path"]), r4LoneCRPathWords)
	}
	var baseShown r4NativeShown
	if base != nil {
		baseShown.lines = base.lines
	}
	r4NativeAssertShown(t, raw, r4HookPathCaseID, "D13", baseShown, r4NativeShown{lines: head.lines}, tokens, nil)
	if base == nil {
		r4NativeHeadUncompared(t, r4HookPathCaseID, "W writes no line when a request's context ends and production mode runs no B")
		return
	}
	bh := r4ComparisonConfig{
		LogTimestampAttrs: map[string]identifierTimestampBinding{r4HookPathStream + ".time": {}},
		LogRunScopedAttrs: map[string]func(string, string) error{
			r4HookPathStream + ".remote": func(left, right string) error {
				if left != base.remote || right != head.remote {
					return fmt.Errorf("remote is not its side's read's connection (left %q of %q, right %q of %q)", left, base.remote, right, head.remote)
				}
				return nil
			},
		},
		Permitted: []r4PermittedTransform{{
			RuleID: "D13", Location: r4LogLocation(r4HookPathStream, 0, "path"), Kind: r4TransformRequestPath,
		}},
	}
	r4NativeAssertHead(t, raw, r4HookPathCaseID, nil, &base.obs, head.obs, r4ComparisonConfig{}, bh)
}

// r4HookPathObserve reads, on a test-hooked stack of input, a document whose name holds a lone CR
// by that name while the harness holds artifact_versions, which the read's handler reads once every
// layer has passed the read (loadArtifactDetails). Once a statement waits on that hold the harness
// cancels the read, so the request's context ends while its handler runs.
func r4HookPathObserve(t *testing.T, h *identifierRefusalsHarness, role string, input identifierRoleInput) r4HookPathSide {
	t.Helper()
	eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role: role + "-hook-path", Input: input, Rig: h.Rig,
		ExtraEnv: map[string]string{"DISPATCH_TEST_HOOKS": "1"},
	})
	defer eph.stop(t)
	s := eph.Stack
	ctx := context.Background()

	issue := r4NativeCreateIssue(t, s, "R4 hook path")
	body, _ := json.Marshal(map[string]any{
		"name": r4HookPathSeed, "content": "# Hook path\n",
		"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	upload, _, _ := s.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues/" + issue + "/artifacts", Body: string(body),
		Credential: credPersonalPerson, UserAgent: "r4-hook-path-upload",
	})
	if upload.status != http.StatusCreated {
		t.Fatalf("%s hook-path seed status=%d", role, upload.status)
	}
	if _, err := s.Pool.Exec(ctx, `UPDATE artifacts SET name = $1, slug = $1 WHERE issue_key = $2 AND name = $3`,
		r4HookPathName, issue, r4HookPathSeed); err != nil {
		t.Fatalf("%s name the document with a lone CR: %v", role, err)
	}
	path := "/api/v1/issues/" + issue + "/artifacts/" + url.PathEscape(r4HookPathName)
	decoded, err := url.PathUnescape(path)
	if err != nil {
		t.Fatalf("%s decode the read's path: %v", role, err)
	}

	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("%s acquire the hold's connection: %v", role, err)
	}
	defer conn.Release()
	hold, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("%s begin the hold: %v", role, err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	if _, err := hold.Exec(ctx, `lock table artifact_versions in access exclusive mode`); err != nil {
		t.Fatalf("%s hold artifact_versions: %v", role, err)
	}

	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	local := make(chan string, 1)
	readCtx = httptrace.WithClientTrace(readCtx, &httptrace.ClientTrace{GotConn: func(got httptrace.GotConnInfo) {
		select {
		case local <- got.Conn.LocalAddr().String():
		default:
		}
	}})
	req, err := http.NewRequestWithContext(readCtx, http.MethodGet, s.Process.url(path), nil)
	if err != nil {
		t.Fatalf("%s build the read: %v", role, err)
	}
	req.Header = s.credentialHeaders(t, credPersonalPerson, http.MethodGet, path)
	req.Header.Set("User-Agent", r4HookPathReadUA)
	req.Host = idRefCanonicalHost
	identifierRecordPresentation(req.URL.String(), req.Header)
	from := len(s.Process.Output.String())
	start := time.Now().UTC().Add(-identifierWindowMargin)
	ended := make(chan struct{})
	var status atomic.Int64
	go func() {
		defer close(ended)
		resp, err := s.DirectHTTP.Do(req)
		if err != nil {
			return
		}
		status.Store(int64(resp.StatusCode))
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()
	answeredEarly := false
	r4NativeWaitUntil(t, r4PreparedWait, role+"'s hook-path read waiting on the hold of artifact_versions", func() bool {
		select {
		case <-ended:
			answeredEarly = true
			return true
		default:
		}
		var waiting int
		_ = s.Pool.QueryRow(ctx, `
			select count(*) from pg_locks
			where not granted and relation = 'artifact_versions'::regclass
			  and database = (select oid from pg_database where datname = current_database())`).Scan(&waiting)
		return waiting > 0
	})
	if answeredEarly {
		t.Fatalf("%s's hook-path read ended (status %d) before a statement waited on the hold", role, status.Load())
	}
	var remote string
	select {
	case remote = <-local:
	default:
		t.Fatalf("%s's hook-path read waits with no connection of its own", role)
	}
	cancel()

	var line string
	r4NativeWaitUntil(t, r4PreparedWait, role+"'s context-end line of the cancelled read", func() bool {
		for _, l := range r4HookPathLines(s, from) {
			if f := parseSlogTextLine(l); f["msg"] == r4HookPathMsg && f["remote"] == remote {
				line = l
				return true
			}
		}
		return false
	})
	if err := hold.Rollback(ctx); err != nil {
		t.Fatalf("%s let artifact_versions go: %v", role, err)
	}
	select {
	case <-ended:
	case <-time.After(r4PreparedWait):
		t.Fatalf("%s's cancelled hook-path read did not return", role)
	}
	var lines []string
	r4NativeWaitUntil(t, r4PreparedWait, role+"'s access line of the cancelled read", func() bool {
		lines = r4HookPathLines(s, from)
		for _, l := range lines {
			if f := parseSlogTextLine(l); f["msg"] == identifierAccessLogMessage && f["user_agent"] == r4HookPathReadUA {
				return true
			}
		}
		return false
	})
	win := identifierTimeWindow{Start: start, End: time.Now().UTC().Add(identifierWindowMargin)}
	t.Logf("context-end line role=%s: %s", role, r4HookPathLoggedLine(line))
	return r4HookPathSide{
		obs:     r4Observation{Role: role, Window: win, Logs: map[string][]r4LogEntry{r4HookPathStream: {r4OutputsLine(line, win)}}},
		line:    line,
		fields:  parseSlogTextLine(line),
		lines:   lines,
		remote:  remote,
		decoded: decoded,
	}
}

// r4HookPathLines is each complete line s's Dispatch process wrote after the first from bytes of
// its output.
func r4HookPathLines(s *identifierRoleStack, from int) []string {
	out := s.Process.Output.String()[from:]
	out = out[:strings.LastIndexByte(out, '\n')+1]
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// r4HookPathLoggedLine is line as the run's own log may hold it: each side token of the document's
// name replaced by a marker, so that log holds none of the tokens the stop scan protects and still
// shows how the line spells the lone CR between them.
func r4HookPathLoggedLine(line string) string {
	for _, tok := range r4NativeLoneCRTokens("path", r4HookPathName) {
		line = strings.ReplaceAll(line, tok.Left, "<left token>")
		line = strings.ReplaceAll(line, tok.Right, "<right token>")
	}
	return line
}
