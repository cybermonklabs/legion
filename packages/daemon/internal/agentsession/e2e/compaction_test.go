package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type mockFields = map[string]any

const (
	compactSeed = "d8-prepare-history"
	compactNext = "d8-first-after-compaction"
	compactFact = "D8-READABLE-FACT"
)

func TestCompactionMethods(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		for _, row := range []struct {
			name   string
			method event.Method
			api    string
			want   string
		}{
			{"shake", event.MethodShake, "anthropic-messages", "was cleared at a compaction"},
			{"soft", event.MethodSoft, "anthropic-messages", "D8-SOFT-SUMMARY"},
			{"remote_openai", event.MethodRemote, "openai-responses", `"encrypted_content"`},
			{"remote_anthropic", event.MethodRemote, "anthropic-messages", `"compaction"`},
			{"snapcompact", event.MethodSnapcompact, "anthropic-messages", "Earlier history of this session"},
			{"handoff", event.MethodHandoff, "anthropic-messages", "D8-HANDOFF-SUMMARY"},
			{"new_window", event.MethodNewWindow, "anthropic-messages", "A new context window starts here"},
		} {
			t.Run(row.name, func(t *testing.T) {
				var extra []mockFields
				if row.method == event.MethodShake {
					extra = []mockFields{shakePressureRule(compactSeed)}
				}
				r, c, sid := startCompactionCase(t, m, row.api, row.method == event.MethodSnapcompact, nil, extra)
				compactionPrompt(t, c, sid, compactSeed+" "+compactFact)
				switch row.method {
				case event.MethodShake:
					compactionPrompt(t, c, sid, shakeProtectedTail())
				case event.MethodSoft:
					compactionPrompt(t, c, sid, softPressure())
				}
				if row.method == event.MethodSnapcompact || row.name == "remote_openai" {
					compactionPrompt(t, c, sid, strings.Repeat("ordinary ledger entries ", 2000))
				}
				before := r.events(sid)
				cp, ev := mustCompact(t, r, sid, string(row.method), row.method, before)
				if row.method == event.MethodSnapcompact && cp.Frames == 0 {
					t.Fatal("snapcompact checkpoint wrote no frames")
				}
				if row.method == event.MethodRemote {
					if cp.Provider == nil || cp.Provider.ModelID != "d8-model" || cp.Provider.ServedModel == cp.Provider.ModelID || cp.Provider.ServedModel == "" ||
						cp.Provider.ReplayScope == "" || len(compactionRaw(t, r, ev)) == 0 {
						t.Fatalf("remote checkpoint did not keep the requested and distinct served models and the native item: %+v", cp.Provider)
					}
				}
				if row.name == "remote_openai" {
					r.kill9(r.driverRole())
					r.driverArgs = append(r.driverArgs, "--compact-at", strconv.Itoa(cp.TokensBefore/2))
					r.start(r.driverRole())
					if m == together {
						c = r.dial()
					}
				}
				compactionPrompt(t, c, sid, compactNext)
				if count := compactionCount(r.events(sid)); count != 1 {
					t.Fatalf("the next model request compacted again: %d compaction checkpoints", count)
				}
				assertRequestContains(t, r, compactNext, row.want)
				if row.method == event.MethodSnapcompact {
					assertRequestContains(t, r, compactNext, `"image"`)
				}
			})
		}
		t.Run("offered_methods_match", func(t *testing.T) { testOfferedCompactionMethods(t, m) })
		t.Run("covered_contents_unchanged", func(t *testing.T) { testCoveredCompactionContents(t, m) })
		t.Run("default_order_falls_through", func(t *testing.T) { testCompactionFallthrough(t, m) })
		t.Run("automatic_shake_uses_unseen_tail_budget", func(t *testing.T) { testAutomaticShakeTail(t, m) })
		t.Run("handoff_withdraws_tools", func(t *testing.T) { testHandoffWithdrawal(t, m) })
		t.Run("foreign_provider_item", func(t *testing.T) { testForeignCompactionItem(t, m) })
		t.Run("repeated_responses", func(t *testing.T) { testRepeatedResponsesCompaction(t, m) })
		t.Run("native_retry_preserves_unseen_result", func(t *testing.T) {
			for _, api := range []string{"anthropic-messages", "openai-responses"} {
				t.Run(api, func(t *testing.T) { testNativeCompactionRetry(t, m, api) })
			}
		})
		t.Run("new_window_notes", func(t *testing.T) { testCompactionNotes(t, m) })
		t.Run("crash_before_checkpoint", func(t *testing.T) { testCompactionCrash(t, m) })
		t.Run("compaction_failed", func(t *testing.T) { testCompactionFailure(t, m, true) })
		t.Run("compaction_failed_idle", func(t *testing.T) { testCompactionFailure(t, m, false) })
	})
}

func TestCompactionCancellation(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r, c, sid := startCompactionCase(t, m, "anthropic-messages", false, []string{"soft"}, []mockFields{
			compactionRule("held-summary", "The conversation to summarize:",
				mockFields{"text": "summary", "signal_file": "summary-started", "wait_file": "release-summary"}),
		})
		compactionPrompt(t, c, sid, softPressure())
		r.kill9(r.driverRole())
		r.driverArgs = append(r.driverArgs, "--compact-at", "4000")
		r.start(r.driverRole())
		c = r.dial()

		prompt := c.prompt(sid, "Trigger a soft compaction.", "")
		testwait.Until(t, "the soft summary to reach the provider", func() (bool, bool) {
			_, err := os.Stat(filepath.Join(r.dir, "summary-started"))
			return err == nil, err == nil
		})
		if err := c.conn.Cancel(c.ctx, acp.CancelNotification{SessionId: acp.SessionId(sid.String())}); err != nil {
			t.Fatal(err)
		}
		testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "cancel to stop the held summary without releasing it", func() bool {
			tried := r.model.forRule(t, "held-summary")
			return len(tried) == 1 && tried[0].Canceled
		})
		if end := prompt.wait(t, 5*time.Second); end.Code != string(event.CodeCancelled) {
			t.Fatalf("turn ended %s, want cancelled", end.Code)
		}
		evs := r.events(sid)
		failures := ofKind(evs, event.KindCompactionFailed)
		if len(failures) != 1 || compactionCount(evs) != 0 {
			t.Fatalf("cancel wrote %d compaction failures and %d checkpoints, want one failure and no compaction checkpoint",
				len(failures), compactionCount(evs))
		}
		if failure := decode[event.CompactionFailed](t, failures[0]); !strings.Contains(failure.Reason, "cancel") {
			t.Fatalf("compaction failed for %q, want cancellation", failure.Reason)
		}
		r.file("release-summary", "continue")
		compactionPrompt(t, c, sid, compactNext)
	})
}

func startCompactionCase(t *testing.T, m mode, api string, vision bool, order []string, extra []mockFields) (*rig, *client, uuid.UUID) {
	t.Helper()
	r := newConfiguredRig(t, m, rigOptions{scenario: func(r *rig) string {
		provider := "anthropic"
		if api == "openai-responses" {
			provider = "openai"
		}
		fixture, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "envoy", "agentloop", "testdata", "compaction-"+provider+".sse"))
		if err != nil {
			t.Fatal(err)
		}
		r.file("provider.sse", string(fixture))
		rules := append(extra,
			mockFields{"name": "remote", "compact": true, "steps": []mockFields{{"sse_file": "provider.sse"}}},
			compactionRule("soft", "The conversation to summarize:", mockFields{"text": "D8-SOFT-SUMMARY"}),
			compactionRule("handoff", "Write a handoff document", mockFields{"text": "## Goal\nD8-HANDOFF-SUMMARY"}),
			compactionRule("seed", compactSeed,
				mockFields{"calls": []mockFields{{"name": "bash", "input": mockFields{"command": "printf D8-COVERED-TOOL-RESULT"}}}},
				mockFields{"text": "D8 seed finished"}))
		return r.file("compaction.json", string(compactionJSON(t, mockFields{"rules": rules})))
	}})
	r.driverArgs = []string{"--compact-at", "0"}
	models := fmt.Sprintf(`providers:
  mock:
    api: %s
    base_url: %s
    token_file: %s
    models:
      d8-model: {vision: %t, image_limit: 32, remote_compaction: true, output_limit: 32000, tool_changes: true}
  fallback:
    api: anthropic-messages
    base_url: %s
    token_file: %s
`, api, r.model.url, filepath.Join(r.dir, "model-token"), vision, r.model.url, filepath.Join(r.dir, "model-token"))
	r.modelsFile = r.file("models.yaml", models)
	model := "[mock/d8-model]"
	if slices.ContainsFunc(extra, func(rule mockFields) bool { return rule["name"] == "foreign-failure" }) {
		model = "[mock/d8-model, fallback/d8-fallback]"
	}
	front := "---\nname: worker\nmodel: " + model + "\n"
	if len(order) > 0 {
		path := r.file("compaction-config.yaml", "harness:\n  compaction:\n    order: ["+strings.Join(order, ", ")+"]\n")
		r.driverArgs = append(r.driverArgs, "--config", path)
	}
	r.file("agents/worker.md", front+"---\nYou are a model fixture participant.\n")
	r.startAll()
	c := r.dial()
	return r, c, r.session(c)
}

func compactionRule(name, match string, steps ...mockFields) mockFields {
	return mockFields{"name": name, "match": match, "steps": steps}
}

// Shake needs to free 4,000 tokens outside its protected newest 16,000 tokens.
func shakePressureRule(match string) mockFields {
	return compactionRule("shake-pressure", match, mockFields{"calls": []mockFields{
		{"name": "bash", "input": mockFields{"command": `head -c 26000 /dev/zero | tr '\0' x`}},
	}}, mockFields{"text": "pressure tool finished"})
}

func shakeProtectedTail() string {
	return strings.Repeat("recent retained text ", 3500)
}

func testAutomaticShakeTail(t *testing.T, m mode) {
	r, c, sid := startCompactionCase(t, m, "anthropic-messages", false, nil, []mockFields{
		compactionRule("automatic-shake-pressure", compactSeed, mockFields{"calls": []mockFields{
			{"name": "bash", "input": mockFields{"command": `head -c 44000 /dev/zero | tr '\0' x`}},
		}}, mockFields{"text": "pressure tool finished"}),
	})
	compactionPrompt(t, c, sid, compactSeed)
	r.kill9(r.driverRole())
	r.driverArgs = append(r.driverArgs, "--compact-at", "26000")
	r.start(r.driverRole())
	if m == together {
		c = r.dial()
	}
	const tail = "unseen pressure"
	compactionPrompt(t, c, sid, tail+" "+shakeProtectedTail())
	events := r.events(sid)
	if len(ofKind(events, event.KindCompactRequested)) != 0 {
		t.Fatal("automatic compaction was requested manually")
	}
	var cp event.Checkpoint
	for _, ev := range ofKind(events, event.KindCheckpoint) {
		if candidate := decode[event.Checkpoint](t, ev); candidate.Method != event.MethodOpen {
			cp = candidate
			break
		}
	}
	if cp.Method != event.MethodShake {
		t.Fatalf("automatic checkpoint method = %q, want shake; attempts = %+v", cp.Method, cp.Attempts)
	}
	if cp.TokensAfter >= cp.TokensBefore || len(cp.Attempts) != 1 || cp.Attempts[0].Outcome != "chosen" {
		t.Fatalf("automatic shake did not reclaim context directly: %+v", cp.Attempts)
	}
	assertRequestContains(t, r, tail, "was cleared at a compaction")
}

// A single oldest message larger than the 20,000-token soft tail cannot be kept verbatim.
func softPressure() string {
	return strings.Repeat("earlier history stays in the log ", 2600)
}

func compactionJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func compactionCLI(t *testing.T, r *rig, sid uuid.UUID, method string) (string, int) {
	t.Helper()
	args := []string{"compact", "--session", sid.String(), "--gateway", r.gatewayAddr,
		"--token-file", filepath.Join(r.dir, "gateway-token-owner")}
	if method != "" {
		args = append(args, "--method", method)
	}
	out, err := exec.CommandContext(r.ctx, binary(t, "legion-harness"), args...).CombinedOutput()
	if err == nil {
		return strings.TrimSpace(string(out)), 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return strings.TrimSpace(string(out)), exit.ExitCode()
	}
	t.Fatalf("run legion-harness compact: %v", err)
	return "", -1
}

func compactionPrompt(t *testing.T, c *client, sid uuid.UUID, text string) {
	t.Helper()
	end, err := c.prompt(sid, text, "").end(time.Minute)
	if err != nil || end.Code != string(event.CodeDone) {
		t.Fatalf("prompt %.80q: ended %+v, error %v; want done", text, end, err)
	}
}

func mustCompact(t *testing.T, r *rig, sid uuid.UUID, method string, want event.Method, before []event.Event) (event.Checkpoint, event.Event) {
	t.Helper()
	loadCompactionHistoryRaw(t, r, before)
	out, code := compactionCLI(t, r, sid, method)
	if code != 0 || !strings.HasPrefix(out, "method="+string(want)+" covers_to=") || strings.Count(out, "\n") != 0 {
		for _, ev := range ofKind(r.events(sid), event.KindCompactionFailed) {
			t.Logf("compaction failure at %d: %+v", ev.Seq, decode[event.CompactionFailed](t, ev))
		}
		t.Fatalf("legion-harness compact --method %s: exit %d, %s; want one %s summary line", method, code, out, want)
	}
	cp, ev := readOneCompaction(t, r, sid, want, before)
	line := fmt.Sprintf("method=%s covers_to=%d tokens_before=%d tokens_after=%d frames=%d attempts=%s",
		cp.Method, cp.CoversToSeq, cp.TokensBefore, cp.TokensAfter, cp.Frames, strings.Join(attemptNames(cp), ","))
	if out != line {
		t.Fatalf("legion-harness compact printed %q; want the committed checkpoint summary %q", out, line)
	}
	return cp, ev
}

func readOneCompaction(t *testing.T, r *rig, sid uuid.UUID, want event.Method, before []event.Event) (event.Checkpoint, event.Event) {
	t.Helper()
	snapshot, err := r.log.Load(r.ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	after, err := r.log.Range(r.ctx, sid, 1, snapshot.Head.HeadSeq)
	if err != nil {
		t.Fatal(err)
	}
	last := before[len(before)-1].Seq
	var found []event.Event
	for _, e := range after {
		if e.Seq > last && e.Kind == event.KindCheckpoint {
			found = append(found, e)
		}
	}
	if len(found) != 1 {
		t.Fatalf("compaction committed %d checkpoints; want exactly one", len(found))
	}
	cp := decode[event.Checkpoint](t, found[0])
	if cp.Method != want {
		t.Fatalf("checkpoint method %q; want %q, attempts %+v", cp.Method, want, cp.Attempts)
	}
	assertCoveredEvents(t, r, before, after, cp.CoversToSeq)
	if after[len(after)-1].Seq != snapshot.Head.HeadSeq {
		t.Fatalf("history stopped at %d; want the committed head %d", after[len(after)-1].Seq, snapshot.Head.HeadSeq)
	}
	return cp, found[0]
}

// A range read returns the size of raw data, so fetch it explicitly for the byte-for-byte witness.
func compactionRaw(t *testing.T, r *rig, ev event.Event) []byte {
	t.Helper()
	if ev.RawSize == 0 {
		return nil
	}
	raw, err := r.log.Raw(r.ctx, ev.Session, ev.Seq)
	if err != nil || len(raw) != ev.RawSize {
		t.Fatalf("read raw event %d: got %d bytes, want %d (error %v)", ev.Seq, len(raw), ev.RawSize, err)
	}
	return raw
}

func loadCompactionHistoryRaw(t *testing.T, r *rig, evs []event.Event) {
	t.Helper()
	for i := range evs {
		evs[i].Raw = compactionRaw(t, r, evs[i])
	}
}

func assertCoveredEvents(t *testing.T, r *rig, before, after []event.Event, covers int64) {
	t.Helper()
	if len(after) == 0 {
		t.Fatal("range returned no events")
	}
	for i, ev := range after {
		if ev.Seq != int64(i)+1 {
			t.Fatalf("history range jumped from seq %d to %d", i, ev.Seq)
		}
	}
	for _, ev := range before {
		if ev.Seq > covers {
			break
		}
		if ev.Seq > int64(len(after)) || after[ev.Seq-1].Kind != ev.Kind || !bytes.Equal(after[ev.Seq-1].Body, ev.Body) ||
			!bytes.Equal(compactionRaw(t, r, after[ev.Seq-1]), ev.Raw) {
			t.Fatalf("a covered event's contents changed at seq %d", ev.Seq)
		}
	}
}

func assertRequestContains(t *testing.T, r *rig, prompt, want string) modelRequest {
	t.Helper()
	for _, req := range r.model.requests(t) {
		if strings.HasSuffix(req.Prompt, prompt) && bytes.Contains(req.Request, []byte(want)) {
			return req
		}
	}
	t.Fatalf("request after compaction with prompt %q did not contain %q", prompt, want)
	return modelRequest{}
}

func compactionCount(evs []event.Event) int {
	n := 0
	for _, ev := range ofKind(evs, event.KindCheckpoint) {
		cp, err := event.Decode[event.Checkpoint](ev.Body)
		if err == nil && cp.Method != event.MethodOpen {
			n++
		}
	}
	return n
}

func testOfferedCompactionMethods(t *testing.T, m mode) {
	want := []string{"shake", "remote", "snapcompact", "handoff", "soft", "new_window"}
	help, err := exec.Command(binary(t, "legion-harness"), "compact", "--help").CombinedOutput()
	if err != nil {
		t.Fatalf("compact help: %v\n%s", err, help)
	}
	_, text, ok := strings.Cut(string(help), "allowed methods: ")
	methods, _, end := strings.Cut(text, ";")
	if !ok || !end || !slices.Equal(strings.Split(methods, ", "), want) {
		t.Fatalf("an undocumented compaction method is offered or one is missing: %q; want %v", methods, want)
	}
	r, _, sid := startCompactionCase(t, m, "anthropic-messages", false, want, nil)
	if out, code := compactionCLI(t, r, sid, "open"); code != 2 || !strings.Contains(out, "unknown compaction method") {
		t.Fatalf("compact accepted a non-compaction method: exit %d, %s", code, out)
	}
}

func testCoveredCompactionContents(t *testing.T, m mode) {
	r, c, sid := startCompactionCase(t, m, "anthropic-messages", false, nil, nil)
	compactionPrompt(t, c, sid, compactSeed)
	compactionPrompt(t, c, sid, softPressure())
	before := r.events(sid)
	loadCompactionHistoryRaw(t, r, before)
	if len(ofKind(before, event.KindToolResult)) == 0 {
		t.Fatal("covered-content fixture has no tool result")
	}
	out, code := compactionCLI(t, r, sid, "soft")
	if code != 0 || !strings.HasPrefix(out, "method=soft") {
		t.Fatalf("compaction failed: exit %d, %s", code, out)
	}
	faultPath := os.Getenv("LEGION_TEST_COMPACTION_HISTORY_FAULT_FILE")
	if faultPath == "" {
		faultPath = filepath.Join("testdata", "covered-events.txt")
	}
	command, err := os.ReadFile(faultPath)
	if err != nil {
		t.Fatal(err)
	}
	switch fault := strings.TrimSpace(string(command)); fault {
	case "preserve":
	case "delete", "blank":
		conn, err := pgxConnect(r.ctx, r.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(r.ctx)
		stmt := "UPDATE events SET body = '{}'::jsonb WHERE session_id = $1 AND kind = 'tool_result'"
		if fault == "delete" {
			stmt = "DELETE FROM events WHERE session_id = $1 AND kind = 'tool_result'"
		}
		tag, err := conn.Exec(r.ctx, stmt, sid)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("history control changed %d rows: %v", tag.RowsAffected(), err)
		}
	default:
		t.Fatalf("unknown covered-events control %q", fault)
	}
	readOneCompaction(t, r, sid, event.MethodSoft, before)
}

func testCompactionFallthrough(t *testing.T, m mode) {
	r, c, sid := startCompactionCase(t, m, "anthropic-messages", false, nil, []mockFields{
		{"name": "remote-refusal", "compact": true, "steps": []mockFields{{"fail": "bad_request"}}},
		compactionRule("bad-handoff", "Write a handoff document", mockFields{"text": "No goal heading"}),
	})
	compactionPrompt(t, c, sid, softPressure())
	r.kill9(r.driverRole())
	r.driverArgs = []string{"--compact-at", "300"}
	r.start(r.driverRole())
	cp, _ := mustCompact(t, r, sid, "", event.MethodSoft, r.events(sid))
	want := []string{"shake:too_little", "remote:failed", "snapcompact:unavailable", "handoff:failed", "soft:chosen"}
	if got := attemptNames(cp); !slices.Equal(got, want) {
		t.Fatalf("default order tried %q, want %q", got, want)
	}
	if !strings.Contains(cp.Attempts[0].Detail, "nothing eligible") {
		t.Fatalf("text-only fixture did not exhaust the shake: %+v", cp.Attempts[0])
	}
}

func attemptNames(cp event.Checkpoint) []string {
	out := make([]string, 0, len(cp.Attempts))
	for _, a := range cp.Attempts {
		out = append(out, string(a.Method)+":"+a.Outcome)
	}
	return out
}

func testHandoffWithdrawal(t *testing.T, m mode) {
	for _, api := range []string{"anthropic-messages", "openai-responses"} {
		t.Run(api, func(t *testing.T) {
			r, c, sid := startCompactionCase(t, m, api, false, nil, nil)
			compactionPrompt(t, c, sid, "normal window with tools")
			normal := r.model.requests(t)[0]
			mustCompact(t, r, sid, "handoff", event.MethodHandoff, r.events(sid))
			handoff := r.model.forRule(t, "handoff")
			if len(handoff) != 1 {
				t.Fatalf("got %d handoff requests; want one", len(handoff))
			}
			var want, got struct {
				Tools      json.RawMessage `json:"tools"`
				ToolChoice json.RawMessage `json:"tool_choice"`
				Messages   []struct {
					Role    string
					Content json.RawMessage
				}
			}
			if err := json.Unmarshal(normal.RequestBytes, &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(handoff[0].RequestBytes, &got); err != nil {
				t.Fatal(err)
			}
			if len(want.Tools) <= 2 || !bytes.Equal(got.Tools, want.Tools) {
				t.Fatal("handoff changed the declared tools")
			}
			if api == "openai-responses" {
				if string(got.ToolChoice) != `"none"` {
					t.Fatalf("tool_choice = %s; want %q", got.ToolChoice, "none")
				}
			} else {
				if len(got.Messages) == 0 {
					t.Fatal("Anthropic handoff had no messages to withdraw tools from")
				}
				assertAnthropicWithdrawal(t, want.Tools, got.Messages[len(got.Messages)-1].Role, got.Messages[len(got.Messages)-1].Content)
			}
		})
	}
}

func assertAnthropicWithdrawal(t *testing.T, tools json.RawMessage, role string, content json.RawMessage) {
	t.Helper()
	var declared []struct{ Name string }
	var removed []struct {
		Type string
		Tool struct{ Type, Name string }
	}
	if err := json.Unmarshal(tools, &declared); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(content, &removed); err != nil || role != "system" {
		t.Fatalf("the last Anthropic message is not a tool-removal system message: %s (%v)", content, err)
	}
	var want, got []string
	for _, tool := range declared {
		want = append(want, tool.Name)
	}
	for _, item := range removed {
		if item.Type != "tool_removal" || item.Tool.Type != "tool_reference" {
			t.Fatalf("not a tool_removal reference: %+v", item)
		}
		got = append(got, item.Tool.Name)
	}
	slices.Sort(want)
	slices.Sort(got)
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Fatalf("removed tools %q, want all declared tools %q", got, want)
	}
}

func testForeignCompactionItem(t *testing.T, m mode) {
	r, c, sid := startCompactionCase(t, m, "openai-responses", false, nil, []mockFields{{
		"name": "foreign-failure", "match": compactNext, "model": "d8-model", "steps": []mockFields{{"fail": "unavailable"}},
	}})
	old := strings.Repeat("only old events contain this much text ", 4500)
	compactionPrompt(t, c, sid, old)
	if !slices.ContainsFunc(ofKind(r.events(sid), event.KindInput), func(ev event.Event) bool {
		return bytes.Contains(ev.Body, []byte(old))
	}) {
		t.Fatal("the cold byte control did not store its large input before the checkpoints")
	}
	mustCompact(t, r, sid, "soft", event.MethodSoft, r.events(sid))
	compactionPrompt(t, c, sid, compactFact)
	_, remote := mustCompact(t, r, sid, "remote", event.MethodRemote, r.events(sid))
	r.kill9(r.driverRole())
	r.start(r.driverRole())
	c = r.dial()
	bytesBefore := r.dbRead.Load()
	compactionPrompt(t, c, sid, compactNext)
	readBytes := r.dbRead.Load() - bytesBefore
	var tailBytes int64
	for _, ev := range r.events(sid) {
		if ev.Seq > remote.Seq {
			tailBytes += int64(len(ev.Body) + ev.RawSize)
		}
	}
	if readBytes == 0 {
		t.Fatal("the Postgres byte counter observed no reads during the resumed turn")
	}
	if readBytes >= tailBytes+(64<<10) {
		t.Fatalf("resuming a foreign route read %d database bytes; tail %d plus 64 KiB allowed", readBytes, tailBytes)
	}
	t.Logf("restart read %d database bytes with %d bytes of post-checkpoint events", readBytes, tailBytes)
	for _, req := range r.model.requests(t) {
		if req.Model == "d8-fallback" && strings.HasSuffix(req.Prompt, compactNext) {
			if bytes.Contains(req.Request, []byte(`"type":"compaction"`)) || bytes.Contains(req.Request, []byte(`"encrypted_content"`)) || !bytes.Contains(req.Request, []byte(compactFact)) {
				t.Fatal("foreign route saw a native item or missed the readable opening")
			}
			return
		}
	}
	t.Fatal("the fallback never received the continued turn")
}

func testRepeatedResponsesCompaction(t *testing.T, m mode) {
	r, c, sid := startCompactionCase(t, m, "openai-responses", false, []string{"remote", "shake"}, []mockFields{shakePressureRule(compactNext)})
	compactionPrompt(t, c, sid, compactSeed)
	mustCompact(t, r, sid, "remote", event.MethodRemote, r.events(sid))
	compactionPrompt(t, c, sid, compactNext)
	compactionPrompt(t, c, sid, shakeProtectedTail())
	cp, _ := mustCompact(t, r, sid, "", event.MethodShake, r.events(sid))
	if !slices.Equal(attemptNames(cp), []string{"remote:unavailable", "shake:chosen"}) || !strings.Contains(cp.Attempts[0].Detail, "window opens with this model's Responses compaction") {
		t.Fatalf("repeated Responses compaction attempts = %+v", cp.Attempts)
	}
	if n := len(r.model.forRule(t, "remote")); n != 1 {
		t.Fatalf("remote called the provider %d times; want one", n)
	}
}

func testNativeCompactionRetry(t *testing.T, m mode, api string) {
	r, c, sid := startCompactionCase(t, m, api, false, []string{"remote"}, []mockFields{
		compactionRule("pressure-tool", "d8 mid-turn pressure", mockFields{"calls": []mockFields{
			{"name": "bash", "input": mockFields{"command": `head -c 26000 /dev/zero | tr '\0' x`}},
		}}, mockFields{"text": "continued after pressure tool"}),
	})
	compactionPrompt(t, c, sid, compactSeed)
	before := r.events(sid)
	loadCompactionHistoryRaw(t, r, before)
	r.kill9(r.driverRole())
	r.driverArgs = append(r.driverArgs, "--compact-at", "4000")
	r.start(r.driverRole())
	c = r.dial()
	compactionPrompt(t, c, sid, "d8 mid-turn pressure")
	cp, ev := readOneCompaction(t, r, sid, event.MethodRemote, before)
	events := r.events(sid)
	var shown, result int64
	for _, entry := range events {
		if entry.Seq >= ev.Seq {
			break
		}
		switch entry.Kind {
		case event.KindModelReply:
			shown = max(shown, decode[event.ModelReply](t, entry).RequestSeq)
		case event.KindToolResult:
			result = entry.Seq
		}
	}
	if shown == 0 || cp.CoversToSeq != shown || result <= cp.CoversToSeq {
		t.Fatalf("checkpoint %d covers %d, want last shown %d with tool result %d retained", ev.Seq, cp.CoversToSeq, shown, result)
	}
	for _, request := range r.model.requests(t) {
		if request.Rule == "remote" || !bytes.Contains(request.Request, []byte(`"type":"compaction"`)) {
			continue
		}
		native := bytes.Index(request.Request, []byte(`"type":"compaction"`))
		outputType := `"type":"function_call_output"`
		callType := `"type":"function_call"`
		if api == "anthropic-messages" {
			if !bytes.Contains(request.Request, []byte(`"signature"`)) {
				t.Fatal("native retry did not send the Anthropic signature")
			}
			outputType, callType = `"type":"tool_result"`, `"type":"tool_use"`
		}
		call := bytes.Index(request.Request, []byte(callType))
		output := bytes.Index(request.Request, []byte(outputType))
		if native >= call || call >= output || bytes.Count(request.Request, []byte(outputType)) != 1 ||
			bytes.Count(request.Request, []byte(strings.Repeat("x", 2000))) == 0 {
			t.Fatalf("native retry did not send the opening followed by one unseen call and result: native=%d call=%d result=%d", native, call, output)
		}
		return
	}
	t.Fatal("no retry used the native compaction item")
}

type notesWireRequest struct {
	Tools    json.RawMessage
	System   json.RawMessage
	Messages []struct {
		Role    string
		Content []json.RawMessage
	}
}

func checkNotesWirePrefix(t *testing.T, before, after notesWireRequest) {
	t.Helper()
	if len(before.Tools) == 0 || !bytes.Equal(before.Tools, after.Tools) {
		t.Fatal("new-window requests did not keep the tools array byte for byte")
	}
	if len(before.System) == 0 || !bytes.Equal(before.System, after.System) {
		t.Fatal("new-window requests did not keep the system prompt byte for byte")
	}
	if len(after.Messages) < len(before.Messages) {
		t.Fatal("new-window request removed earlier messages")
	}
	for i, m := range before.Messages {
		n := after.Messages[i]
		if n.Role != m.Role || len(n.Content) < len(m.Content) ||
			(i < len(before.Messages)-1 && len(n.Content) != len(m.Content)) {
			t.Fatalf("new-window request changed earlier message %d", i)
		}
		for j, block := range m.Content {
			// Anthropic places ephemeral breakpoints against the current history and
			// newest message. Compare all other wire bytes without re-encoding JSON.
			mark := []byte(`,"cache_control":{"type":"ephemeral"}`)
			if !bytes.Equal(bytes.Replace(block, mark, nil, 1), bytes.Replace(n.Content[j], mark, nil, 1)) {
				t.Fatalf("new-window request changed earlier message %d block %d", i, j)
			}
		}
	}
}

func testCompactionNotes(t *testing.T, m mode) {
	const note = "D8-NOTES-SECOND-REVISION"
	r, c, sid := startCompactionCase(t, m, "anthropic-messages", false, nil, []mockFields{
		compactionRule("notes", "write two notes", mockFields{"calls": []mockFields{{"name": "notes", "input": mockFields{"text": "first revision"}}}},
			mockFields{"calls": []mockFields{{"name": "notes", "input": mockFields{"text": note}}}}, mockFields{"text": "notes saved"}),
	})
	compactionPrompt(t, c, sid, "write two notes")
	before := r.events(sid)
	revs := ofKind(before, event.KindDocRevision)
	if len(revs) != 2 || decode[event.DocRevision](t, revs[1]).Text != note {
		t.Fatalf("fixture did not write two notes revisions: %+v", revs)
	}
	mustCompact(t, r, sid, "new_window", event.MethodNewWindow, before)
	var previous notesWireRequest
	for _, prompt := range []string{compactNext, "d8-note-followup"} {
		compactionPrompt(t, c, sid, prompt)
		req := assertRequestContains(t, r, prompt, note)
		var body notesWireRequest
		if err := json.Unmarshal(req.Request, &body); err != nil || len(body.Messages) == 0 || len(body.Messages[0].Content) == 0 {
			t.Fatalf("request %q had no opening note block: %v", prompt, err)
		}
		first := body.Messages[0].Content[0]
		if !bytes.Contains(first, []byte(note)) {
			t.Fatalf("notes did not open request %q", prompt)
		}
		if previous.Messages != nil {
			checkNotesWirePrefix(t, previous, body)
		}
		previous = body
	}
}

func testCompactionCrash(t *testing.T, m mode) {
	r, c, sid := startCompactionCase(t, m, "openai-responses", false, nil, []mockFields{{
		"name": "held-remote", "compact": true, "steps": []mockFields{{"sse_file": "provider.sse", "signal_file": "compacting", "wait_file": "release"}},
	}})
	compactionPrompt(t, c, sid, compactSeed)
	before := r.events(sid)
	loadCompactionHistoryRaw(t, r, before)
	p := legionacp.CompactParams{SessionID: sid.String(), Method: "remote", DeliveryID: "d8-crash-compaction"}
	first := make(chan error, 1)
	go func(c *client) {
		_, err := c.conn.CallExtension(c.ctx, legionacp.MethodCompact, p)
		first <- err
	}(c)
	testwait.Until(t, "provider compaction request held", func() (bool, bool) {
		_, err := os.Stat(filepath.Join(r.dir, "compacting"))
		return err == nil, err == nil
	})
	if n := compactionCount(r.events(sid)); n != 0 {
		t.Fatalf("compaction committed %d times before the held reply", n)
	}
	r.kill9(r.driverRole())
	testwait.Until(t, "the old driver's provider request to be canceled", func() (int, bool) {
		tried := r.model.forRule(t, "held-remote")
		return len(tried), len(tried) == 1 && tried[0].Canceled
	})
	r.file("release", "continue")
	r.start(r.driverRole())
	c = r.dial()
	raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodCompact, p)
	if err != nil {
		t.Fatal(err)
	}
	_, ev := readOneCompaction(t, r, sid, event.MethodRemote, before)
	var got legionacp.CompactResult
	if err := json.Unmarshal(raw, &got); err != nil || got.Seq != ev.Seq || got.Kind != string(event.KindCheckpoint) {
		t.Fatalf("restarted compaction answered %s (%v); want checkpoint at %d", raw, err, ev.Seq)
	}
	testwait.Receive(t, "first request resolved after the driver restarted", first)
	tried := r.model.forRule(t, "held-remote")
	if len(tried) != 2 || !tried[0].Canceled || tried[1].Canceled {
		t.Fatalf("model attempts = %+v; want one canceled and one completed attempt", tried)
	}
}

func testCompactionFailure(t *testing.T, m mode, running bool) {
	r, c, sid := startCompactionCase(t, m, "anthropic-messages", false, []string{"remote"}, []mockFields{
		{"name": "remote-refusal", "compact": true, "steps": []mockFields{{"fail": "bad_request"}}},
		compactionRule("held-turn", "d8-hold-running-turn", mockFields{"calls": []mockFields{
			{"name": "bash", "input": mockFields{"command": "sleep 300"}},
		}}, mockFields{"text": "late reply"}),
	})
	compactionPrompt(t, c, sid, compactSeed)
	var prompt *pending
	method := "remote"
	if running {
		method = ""
		last := r.events(sid)
		prompt = c.prompt(sid, "d8-hold-running-turn", "")
		r.waitEvent(sid, "the tool of the running turn to start", event.KindToolStarted, func(ev event.Event) bool {
			return ev.Seq > last[len(last)-1].Seq
		})
	}
	before := r.events(sid)
	out, code := compactionCLI(t, r, sid, method)
	if code != 1 || out != "compaction_failed attempts=remote:failed" {
		t.Fatalf("forcing remote: exit %d, %q; want one compaction_failed line", code, out)
	}
	if prompt != nil {
		end, err := prompt.end(time.Minute)
		if err != nil || end.Code != string(event.CodeContextOverflow) {
			t.Fatalf("running turn ended %+v, %v; want context_overflow", end, err)
		}
	}
	after := r.events(sid)[len(before):]
	ends := 0
	if running {
		ends = 1
	}
	if len(ofKind(after, event.KindCompactionFailed)) != 1 || len(ofKind(after, event.KindCheckpoint)) != 0 || len(ofKind(after, event.KindTurnEnded)) != ends {
		t.Fatalf("failure appended the wrong facts: %+v", after)
	}
}
