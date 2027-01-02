package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type btwWireRequest struct {
	System   json.RawMessage   `json:"system"`
	Tools    json.RawMessage   `json:"tools"`
	Choice   json.RawMessage   `json:"tool_choice"`
	Messages []json.RawMessage `json:"messages"`
	Input    []json.RawMessage `json:"input"`
}

func readBTWWire(t *testing.T, req modelRequest) btwWireRequest {
	t.Helper()
	var wire btwWireRequest
	if err := json.Unmarshal(req.RequestBytes, &wire); err != nil || len(wire.Tools) == 0 {
		t.Fatalf("not a recorded provider request with tools (%v): %s", err, req.RequestBytes)
	}
	return wire
}

func canonicalChoice(t *testing.T, raw json.RawMessage) []byte {
	t.Helper()
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	normalized, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return normalized
}

func checkBTWPrefix(t *testing.T, base, changed btwWireRequest, responses bool) {
	t.Helper()
	if !bytes.Equal(base.Tools, changed.Tools) {
		t.Fatalf("the BTW request changed tools bytes:\nsource: %s\nfork: %s", base.Tools, changed.Tools)
	}
	a, b := base.Messages, changed.Messages
	sourceHead, forkHead := base.System, changed.System
	if responses {
		a, b = base.Input, changed.Input
		sourceHead, forkHead = nil, nil
		if len(a) != 0 {
			sourceHead = a[0]
		}
		if len(b) != 0 {
			forkHead = b[0]
		}
	}
	if len(sourceHead) == 0 || bytes.Equal(sourceHead, []byte("null")) || !bytes.Equal(sourceHead, forkHead) {
		t.Fatalf("the BTW request changed system bytes:\nsource: %s\nfork: %s", sourceHead, forkHead)
	}
	normalized := func(items []json.RawMessage) []map[string]any {
		raw, err := json.Marshal(items)
		if err != nil {
			t.Fatal(err)
		}
		return providerMessagesWithoutCache(t, raw)
	}
	source, fork := normalized(a), normalized(b)
	if len(fork) < len(source) {
		t.Fatalf("fork sent only %d messages from a %d-message source", len(fork), len(source))
	}
	// Consecutive user inputs can share one provider message. The question may add a
	// block to the source's last user message, but cannot change any of its blocks.
	i := len(source) - 1
	prior, _ := source[i]["content"].([]any)
	later, _ := fork[i]["content"].([]any)
	if source[i]["role"] == "user" && fork[i]["role"] == "user" && len(prior) > 0 && len(later) > len(prior) {
		fork[i]["content"] = later[:len(prior)]
	}
	requireMessagePrefix(t, fork, source)
}

func checkBTWWithdrawal(t *testing.T, req modelRequest, wire btwWireRequest, provider string, inline bool) {
	t.Helper()
	messages := wire.Messages
	if provider == "responses" {
		messages = wire.Input
	}
	var systems []int
	for i, m := range messages {
		var role struct {
			Role string `json:"role"`
		}
		if err := json.Unmarshal(m, &role); err != nil {
			t.Fatal(err)
		}
		// OpenAI Responses carries the copied system prompt as its first input item.
		if role.Role == "system" && !(provider == "responses" && i == 0) {
			systems = append(systems, i)
		}
	}
	wantChoice := `{"type":"none"}`
	if provider == "responses" {
		wantChoice = `"none"`
	}
	if provider != "mock" || !inline {
		if len(systems) != 0 || string(wire.Choice) != wantChoice {
			t.Fatalf("BTW withdrawal: added system offsets %v, choice %s; want no added system messages and choice %s", systems, wire.Choice, wantChoice)
		}
		return
	}
	if !strings.Contains(req.Headers.Get("anthropic-beta"), "inline-tools-2026-09-15") {
		t.Fatalf("tool removal was sent without the inline tools beta: %v", req.Headers)
	}
	if len(systems) != 1 || systems[0] != len(messages)-1 || !bytes.Contains(messages[len(messages)-2], []byte("g10-btw-question")) {
		t.Fatalf("want one system message immediately after the question: %s", req.Request)
	}
	var msg struct {
		Content []struct {
			Type string `json:"type"`
			Tool struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"tool"`
		} `json:"content"`
	}
	if err := json.Unmarshal(messages[systems[0]], &msg); err != nil {
		t.Fatal(err)
	}
	var declared []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(wire.Tools, &declared); err != nil || len(declared) == 0 {
		t.Fatalf("no declared tools (%v): %s", err, wire.Tools)
	}
	var want, removed []string
	for _, tool := range declared {
		want = append(want, tool.Name)
	}
	for _, block := range msg.Content {
		if block.Type != "tool_removal" || block.Tool.Type != "tool_reference" {
			t.Fatalf("unexpected withdrawal block: %+v", block)
		}
		removed = append(removed, block.Tool.Name)
	}
	slices.Sort(want)
	slices.Sort(removed)
	if !slices.Equal(want, removed) {
		t.Fatalf("withdrew %v; want every declared tool %v", removed, want)
	}
}

func TestBTWForkKeepsCacheRunMockBasicPlain(t *testing.T) {
	checkBTW(t, together, "mock", "mock-basic", false)
}

func TestBTWForkKeepsCacheRunMockBasicKill(t *testing.T) {
	checkBTW(t, together, "mock", "mock-basic", true)
}

func TestBTWForkKeepsCacheRunMockModelPlain(t *testing.T) {
	checkBTW(t, together, "mock", "mock-model", false)
}

func TestBTWForkKeepsCacheRunMockModelKill(t *testing.T) {
	checkBTW(t, together, "mock", "mock-model", true)
}

func TestBTWForkKeepsCacheRunResponsesBasicPlain(t *testing.T) {
	checkBTW(t, together, "responses", "mock-basic", false)
}

func TestBTWForkKeepsCacheRunResponsesBasicKill(t *testing.T) {
	checkBTW(t, together, "responses", "mock-basic", true)
}

func TestBTWForkKeepsCacheRunResponsesModelPlain(t *testing.T) {
	checkBTW(t, together, "responses", "mock-model", false)
}

func TestBTWForkKeepsCacheRunResponsesModelKill(t *testing.T) {
	checkBTW(t, together, "responses", "mock-model", true)
}

func TestBTWForkKeepsCacheSplitMockBasicPlain(t *testing.T) {
	checkBTW(t, apart, "mock", "mock-basic", false)
}

func TestBTWForkKeepsCacheSplitMockBasicKill(t *testing.T) {
	checkBTW(t, apart, "mock", "mock-basic", true)
}

func TestBTWForkKeepsCacheSplitMockModelPlain(t *testing.T) {
	checkBTW(t, apart, "mock", "mock-model", false)
}

func TestBTWForkKeepsCacheSplitMockModelKill(t *testing.T) {
	checkBTW(t, apart, "mock", "mock-model", true)
}

func TestBTWForkKeepsCacheSplitResponsesBasicPlain(t *testing.T) {
	checkBTW(t, apart, "responses", "mock-basic", false)
}

func TestBTWForkKeepsCacheSplitResponsesBasicKill(t *testing.T) {
	checkBTW(t, apart, "responses", "mock-basic", true)
}

func TestBTWForkKeepsCacheSplitResponsesModelPlain(t *testing.T) {
	checkBTW(t, apart, "responses", "mock-model", false)
}

func TestBTWForkKeepsCacheSplitResponsesModelKill(t *testing.T) {
	checkBTW(t, apart, "responses", "mock-model", true)
}

func checkBTW(t *testing.T, m mode, provider, model string, kill bool) {
	t.Helper()
	r := newForkRig(t, m)
	r.file("agents/worker.md", fmt.Sprintf("---\nname: worker\ndescription: A by-the-way test agent.\nmodel: %s/%s\n---\nAnswer the question.\n", provider, model))
	r.file("work/btw.txt", "the one tool can read this\n")
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	c.prompt(sid, "g10-first", "first").wait(t, forkTestBound)
	c.submit(t, sid, "g10-btw-source", "source")
	source := r.waitModelStart("g10-btw-source")
	before := r.forkState(c, sid)
	if before.OpenTurn == 0 {
		t.Fatal("the source was not running at the fork point")
	}
	base := readBTWWire(t, source)
	q := legionacp.BTWParams{SessionID: sid.String(), Question: heldPrompt("g10-btw-question", kill), DeliveryID: "question"}
	var initialFork uuid.UUID
	if kill {
		ctx, cancel := context.WithCancel(c.ctx)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := callForkExtension[legionacp.BTWResult](ctx, c, legionacp.MethodBTW, q)
			done <- err
		}()
		r.waitModelStart(q.Question)
		initialFork = r.btwFork(sid, q.DeliveryID)
		r.trackSession(initialFork)
		if len(ofKind(r.events(initialFork), event.KindModelReply)) != 0 {
			t.Fatal("the BTW model reply already committed before the crash")
		}
		r.killForkProcess(r.driverRole())
		cancel()
		<-done
		r.start(r.driverRole())
		c = r.dial()
	}
	got := forkExtension[legionacp.BTWResult](r, c, legionacp.MethodBTW, q)
	fid, err := uuid.Parse(got.SessionID)
	if err != nil || got.Code != string(event.CodeDone) || got.Answer != "The by-the-way reply." {
		t.Fatalf("BTW replied %+v, session identifier error %v", got, err)
	}
	if kill && fid != initialFork {
		t.Fatalf("retry created another BTW fork %s; want %s", fid, initialFork)
	}
	r.trackSession(fid)
	if seen := r.btwFork(sid, q.DeliveryID); seen != fid {
		t.Fatalf("BTW delivery %q names %s in the log, not %s", q.DeliveryID, seen, fid)
	}
	changed := r.requireModelLine(q.Question, []string{q.Question}, nil)
	wire := readBTWWire(t, changed)
	checkBTWPrefix(t, base, wire, provider == "responses")
	checkBTWWithdrawal(t, changed, wire, provider, model == "mock-model")
	if after := r.forkState(c, sid); after.HeadSeq != before.HeadSeq {
		t.Fatalf("BTW changed source log head from %d to %d", before.HeadSeq, after.HeadSeq)
	}
	requireDeliveries(r, sid, "first", "source")
	requireDeliveries(r, fid, q.DeliveryID)
	requireUniqueStarts(r, sid)
	requireUniqueStarts(r, fid)
	if model == "mock-basic" {
		checkBTWBasic(r, c, sid, base, provider)
	}
	if !kill && provider == "mock" && model == "mock-model" {
		checkBTWRefusesWithdrawnBash(r, c, sid, base)
	}
}

func checkBTWRefusesWithdrawnBash(r *rig, c *client, source uuid.UUID, base btwWireRequest) {
	t := r.t
	t.Helper()
	before := r.forkState(c, source)
	q := legionacp.BTWParams{SessionID: source.String(), Question: "g10-btw-withdrawn", DeliveryID: "withdrawn"}
	answer := forkExtension[legionacp.BTWResult](r, c, legionacp.MethodBTW, q)
	if answer.Code != string(event.CodeDone) || answer.Answer != "The by-the-way reply without Bash." {
		t.Fatalf("failed to answer the question after refusing Bash: %+v", answer)
	}
	sid, err := uuid.Parse(answer.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	r.trackSession(sid)
	if _, err := os.Stat(filepath.Join(r.workDir, "g10-btw-withdrawn.marker")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a withdrawn tool ran in a BTW fork: marker check returned %v", err)
	}
	events := r.events(sid)
	results := ofKind(events, event.KindToolResult)
	if len(results) != 1 || !decode[event.ToolResult](t, results[0]).Refused || len(ofKind(events, event.KindToolStarted)) != 0 {
		t.Fatalf("want one refusal and no tool start in the BTW fork, got %v", events)
	}
	var reqs []modelRequest
	testwait.WithinPolling(t, forkTestBound, testwait.Poll, "both withdrawal replies to be recorded", func() bool {
		reqs = r.model.forRule(t, "btw-withdrawn")
		return len(reqs) >= 2
	})
	if len(reqs) != 2 || !slices.Equal(reqs[0].Calls, []string{"bash"}) {
		t.Fatalf("fixture did not call Bash and then answer: %+v", reqs)
	}
	if !bytes.Equal(readBTWWire(t, reqs[0]).Tools, base.Tools) {
		t.Fatal("BTW changed the declared tool list")
	}
	if after := r.forkState(c, source); before.HeadSeq != after.HeadSeq {
		t.Fatalf("BTW with a refused tool changed the source log from %d to %d", before.HeadSeq, after.HeadSeq)
	}
}

func (r *rig) btwFork(source uuid.UUID, delivery string) uuid.UUID {
	r.t.Helper()
	conn, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(r.ctx))
	var fid uuid.UUID
	if err := conn.QueryRow(r.ctx, `select id from sessions where fork_session = $1 and create_key = $2`,
		source, "btw:"+source.String()+":"+delivery).Scan(&fid); err != nil {
		r.t.Fatal(err)
	}
	var count int
	if err := conn.QueryRow(r.ctx, `select count(*) from sessions where fork_session = $1`, source).Scan(&count); err != nil || count != 1 {
		r.t.Fatalf("found %d forks for BTW delivery %q, want one: %v", count, delivery, err)
	}
	return fid
}

func checkBTWBasic(r *rig, c *client, sid uuid.UUID, base btwWireRequest, provider string) {
	t := r.t
	t.Helper()
	read := legionacp.BTWParams{SessionID: sid.String(), Question: "g10-btw-read", DeliveryID: "read", Tools: []string{"read"}}
	got := forkExtension[legionacp.BTWResult](r, c, legionacp.MethodBTW, read)
	if got.Answer != "The by-the-way reply after reading." || got.Code != string(event.CodeDone) {
		t.Fatalf("fallback with one tool did not answer: %+v", got)
	}
	fid, err := uuid.Parse(got.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	r.trackSession(fid)
	var requests []modelRequest
	testwait.WithinPolling(t, forkTestBound, testwait.Poll, "both btw-read replies to be recorded", func() bool {
		requests = r.model.forRule(t, "btw-read")
		return len(requests) >= 2
	})
	if len(requests) != 2 {
		t.Fatalf("keeping read made %d model requests, want a tool call and its follow-up", len(requests))
	}
	forced, none := `{"type":"tool","name":"read"}`, `{"type":"none"}`
	if provider == "responses" {
		forced, none = `{"type":"function","name":"read"}`, `"none"`
	}
	for i, want := range []string{forced, none} {
		wire := readBTWWire(t, requests[i])
		if !bytes.Equal(wire.Tools, base.Tools) || !bytes.Equal(canonicalChoice(t, wire.Choice), canonicalChoice(t, json.RawMessage(want))) {
			t.Errorf("step %d changed tools or sent choice %s, want %s", i, wire.Choice, want)
		}
	}
	if !bytes.Contains(requests[1].Request, []byte("the one tool can read this")) {
		t.Errorf("follow-up lacked the output of read: %s", requests[1].Request)
	}
	if starts := ofKind(r.events(fid), event.KindToolStarted); len(starts) != 1 {
		t.Errorf("read started %d times, want once", len(starts))
	}
	requireDeliveries(r, fid, read.DeliveryID)
	p := read
	p.Question, p.DeliveryID, p.Tools = "g10-btw-two", "two", []string{"read", "write"}
	ctx, cancel := context.WithTimeout(r.ctx, forkTestBound)
	defer cancel()
	_, err = callForkExtension[legionacp.BTWResult](ctx, c, legionacp.MethodBTW, p)
	var rpc *acp.RequestError
	if !errors.As(err, &rpc) {
		t.Fatalf("fallback with two tools returned %v, want tools_unsupported", err)
	}
	raw, marshalErr := json.Marshal(rpc.Data)
	var data legionacp.ErrorData
	if marshalErr != nil || json.Unmarshal(raw, &data) != nil || data.Code != legionacp.ErrToolsUnsupported || !strings.Contains(data.Detail, "mock-basic") {
		t.Errorf("fallback refusal does not name the model and tools_unsupported: %s", raw)
	}
	for _, req := range readModelRequests(t, r.model.record+".started") {
		if req.Prompt == p.Question {
			t.Errorf("the unsupported two-tool request reached the model: %s", req.Request)
		}
	}
}
