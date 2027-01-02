package e2e

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

const authorityMarker = "fork-authority-write-ran"

func TestForkHistoricalDefinitionAuthority(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		const newReason = "new deployment guard denied write"
		const oldRoot, newRoot = "authority-old-source", "authority-source-new"
		const oldTask, newTask = "authority-task-old", "authority-task-new"
		const oldChild, newChild = "authority-old-child", "authority-child-new"
		const historical, latest = "authority-old-fork", "authority-fork-latest"
		const rewoundParent, rewoundRoot = "authority-rewound-source", "authority-rewound-root"
		const rewoundTask, rewoundChild = "authority-rewound-task", "authority-rewound-child"
		var rules []mockFields
		for _, prompt := range []string{oldRoot, newRoot, oldChild, newChild, historical, latest, rewoundParent, rewoundRoot, rewoundChild} {
			rules = append(rules, compactionRule(prompt, prompt, authorityWrite(prompt), mockFields{"text": "Guard probe finished."}))
		}
		for _, pair := range [][2]string{{oldTask, oldChild}, {newTask, newChild}, {rewoundTask, rewoundChild}} {
			rules = append(rules, compactionRule(pair[0], pair[0], authorityTool("task", mockFields{
				"fork": true, "task": pair[1], "tools": []string{"write"},
			}), mockFields{"text": "Task launched."}))
		}
		rules = append(rules, compactionRule("handoff", "Write a handoff document", mockFields{"text": "## Goal\nContinue the guard probe."}))
		r := newAuthorityRig(t, m, rules...)
		oldDirectory := r.mkdir("work/guarded/old")
		oldDenial := func(prompt string) string {
			return fmt.Sprintf("%s is under %s, which this hook guards", authorityMarkerPath(prompt), oldDirectory)
		}
		deploy := func(guard hookGroups) string {
			r.hookAgent("worker", guard)
			body, err := os.ReadFile(filepath.Join(r.agentsDir, "worker.md"))
			if err != nil {
				t.Fatal(err)
			}
			return fmt.Sprintf("sha256:%x", sha256.Sum256(body))
		}
		origin := filepath.Join(r.agentsDir, "worker.md")
		// The old definition denies the earlier probes but not the post-rewind paths.
		oldDigest := deploy(hookGroups{"PreToolUse": {{"Write", []hookCommand{r.hook("deny-path", oldDirectory)}}}})
		r.startAll()
		c := r.dial()
		root := r.session(c)
		oldEnd := promptDone(t, c, root, oldRoot, oldRoot)
		requireAuthorityDenial(r, root, oldRoot, oldDenial(oldRoot))
		if head := r.auditHead(root); head.Spec.AgentDigest != "" || head.DefinitionDigest != oldDigest || head.DefinitionOrigin != origin {
			t.Fatalf("mutable source did not record the old deployment: %+v", head)
		}
		spawn := func(prompt, childPrompt, digest, reason string) {
			promptDone(t, c, root, prompt, prompt)
			child, plan := authorityTaskChild(r, root, childPrompt, true)
			r.finishForkTurn(child, childPrompt, false)
			requireAuthorityPin(r, r.auditHead(child), digest, origin)
			if cp := r.requireForkCheckpoint(child, root, plan.Seq); len(cp.InheritedHooks) != 0 {
				t.Fatalf("root's forked task child copied the root's own guard as inherited: %s", cp.InheritedHooks)
			}
			requireAuthorityDenial(r, child, childPrompt, reason)
			// A child completion can start a turn. Wait for it before switching the source window.
			input := r.waitForkEvent(root, event.KindInput, func(ev event.Event) bool {
				return decode[event.Input](t, ev).DeliveryID == event.ChildEndDeliveryID(child)
			})
			r.waitForkEvent(root, event.KindTurnEnded, func(ev event.Event) bool {
				return slices.Contains(decode[event.TurnEnded](t, ev).InputSeqs, input.Seq)
			})
		}
		spawn(oldTask, oldChild, oldDigest, oldDenial(oldChild))

		newDigest := deploy(authorityGuard(r, newReason))
		if oldDigest == newDigest {
			t.Fatal("fixture did not change the deployed definition")
		}
		cp, switched := mustCompact(t, r, root, "new_window", event.MethodNewWindow, r.events(root))
		if switched.Seq <= oldEnd.Seq || cp.Definition == nil || cp.Definition.Digest != newDigest || cp.Definition.Origin != origin {
			t.Fatalf("source did not commit the replacement definition: checkpoint %d: %+v", switched.Seq, cp.Definition)
		}
		newEnd := promptDone(t, c, root, newRoot, newRoot)
		requireAuthorityDenial(r, root, newRoot, newReason)
		spawn(newTask, newChild, newDigest, newReason)
		if head := r.auditHead(root); head.DefinitionDigest != newDigest || head.DefinitionOrigin != origin {
			t.Fatalf("source head did not advance to the replacement definition: %+v", head)
		}

		fork, point := r.forkSession(c, root, fmt.Sprintf("after:%d", oldEnd.Seq))
		if point != oldEnd.Seq {
			t.Fatalf("historical fork selected %d, want %d", point, oldEnd.Seq)
		}
		pinned := r.auditHead(fork)
		promptDone(t, c, fork, historical, historical)
		if pinned.Spec.AgentDigest == newDigest {
			t.Fatalf("%s: historical fork used the latest definition: pinned %s at source event %d, want %s", t.Name(), newDigest, point, oldDigest)
		}
		requireAuthorityPin(r, pinned, oldDigest, origin)
		requireAuthorityPin(r, r.auditHead(fork), oldDigest, origin)
		if cp := r.requireForkCheckpoint(fork, root, point); len(cp.InheritedHooks) != 0 {
			t.Fatalf("historical root fork carried inherited hooks: %s", cp.InheritedHooks)
		}
		requireAuthorityDenial(r, fork, historical, oldDenial(historical))

		fork, point = r.forkSession(c, root, "")
		if point < newEnd.Seq {
			t.Fatalf("latest fork selected %d, before the new guard's turn end at %d", point, newEnd.Seq)
		}
		requireAuthorityPin(r, r.auditHead(fork), newDigest, origin)
		promptDone(t, c, fork, latest, latest)
		requireAuthorityPin(r, r.auditHead(fork), newDigest, origin)
		if cp := r.requireForkCheckpoint(fork, root, point); len(cp.InheritedHooks) != 0 {
			t.Fatalf("latest root fork carried inherited hooks: %s", cp.InheritedHooks)
		}
		requireAuthorityDenial(r, fork, latest, newReason)

		// A cursor in the latest fork's inherited prefix still belongs to the
		// original session, whose authority at that point was the old definition.
		inherited, point := r.forkSession(c, fork, fmt.Sprintf("after:%d", oldEnd.Seq))
		if point != oldEnd.Seq {
			t.Fatalf("inherited fork selected %d, want %d", point, oldEnd.Seq)
		}
		requireAuthorityPin(r, r.auditHead(inherited), oldDigest, origin)

		before := r.forkState(c, root).HeadSeq
		rewind := forkExtension[legionacp.RewindResult](r, c, legionacp.MethodRewind, rewindParams(root, oldEnd.Seq, before))
		if !rewind.Rewound {
			t.Fatalf("source did not rewind: %+v", rewind)
		}
		opening := r.rewindCheckpoint(root, before+1)
		if head := r.auditHead(root); head.DefinitionDigest != newDigest || opening.Seq <= switched.Seq {
			t.Fatalf("rewind did not retain the source's published definition: opening=%d digest=%s", opening.Seq, head.DefinitionDigest)
		}
		promptDone(t, c, root, rewoundParent, rewoundParent)
		requireAuthorityDenial(r, root, rewoundParent, newReason)

		checkRewoundFork := func(kind string, id uuid.UUID, prompt string) {
			t.Helper()
			head := r.auditHead(id)
			if head.Spec.AgentDigest == oldDigest {
				marker, err := os.ReadFile(filepath.Join(r.workDir, authorityMarkerPath(prompt)))
				if err != nil || string(marker) != authorityMarker {
					t.Errorf("%s: %s fork pinned the old definition but did not write the marker: %q, %v", t.Name(), kind, marker, err)
					return
				}
				t.Errorf("%s: %s fork restored the rewind target's definition and wrote the guarded marker", t.Name(), kind)
				return
			}
			requireAuthorityPin(r, head, newDigest, origin)
			requireAuthorityDenial(r, id, prompt, newReason)
		}
		rootFork, point := r.forkSession(c, root, "")
		if point < opening.Seq {
			t.Fatalf("post-rewind root fork selected %d before rewind checkpoint %d", point, opening.Seq)
		}
		promptDone(t, c, rootFork, rewoundRoot, rewoundRoot)
		checkRewoundFork("root", rootFork, rewoundRoot)

		promptDone(t, c, root, rewoundTask, rewoundTask)
		child, plan := authorityTaskChild(r, root, rewoundChild, true)
		if plan.Seq < opening.Seq {
			t.Fatalf("post-rewind task planned at %d before rewind checkpoint %d", plan.Seq, opening.Seq)
		}
		r.finishForkTurn(child, rewoundChild, false)
		checkRewoundFork("task-child", child, rewoundChild)
	})
}

func TestSubagentForkKeepsInheritedHooks(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		const leadPrompt, workerPrompt, forkPrompt = "authority-lead", "authority-worker", "authority-grandchild"
		const denyReason, ownContext = "lead guard denied write", "worker-read-hook-ran"
		const readFile, readText = "authority-read.txt", "worker can still read"
		r := newAuthorityRig(t, m,
			compactionRule(leadPrompt, leadPrompt, authorityTool("task", mockFields{
				"agent": "worker", "task": workerPrompt, "tools": []string{"read", "write", "task"},
			}), mockFields{"text": "Worker launched."}),
			compactionRule(workerPrompt, workerPrompt, authorityTool("task", mockFields{
				"fork": true, "task": forkPrompt, "tools": []string{"read", "write"},
			}), mockFields{"text": "Worker fork launched.", "wait_file": "finish-worker"}),
			compactionRule(forkPrompt, forkPrompt, authorityWrite(forkPrompt),
				authorityTool("read", mockFields{"path": readFile}), mockFields{"text": "Fork probe finished."}),
			compactionRule("after-worker-hook", ownContext, mockFields{"text": "Fork probe finished."}),
		)
		r.file("work/"+readFile, readText)
		r.hookAgent("lead", authorityGuard(r, denyReason))
		r.hookAgent("worker", hookGroups{"PostToolUse": {{"Read", []hookCommand{r.hook("context", ownContext)}}}})
		const budgetKey = "tree:hooks"
		r.harnessConfig = r.file("daily-budget.yaml", `harness:
  budgets: [{key_prefix: 'tree:', daily_usd: 50}]
  model_prices:
    mock-model: {input: 1, output: 1, cache_write: 1, cache_read: 1}
`)
		r.callerTokens["budget"] = "e2e-dispatch-budget-token"
		token := r.file("dispatcher-budget-token", r.callerTokens["budget"]+"\n")
		r.gatewayArgs = append(r.gatewayArgs, "--caller", "service:dispatch="+token)
		r.startAll()
		c := r.dialAs("budget")
		lead := r.hookSession(c, "lead", budgetKey)
		promptDone(t, c, lead, leadPrompt, leadPrompt)
		worker, _ := authorityTaskChild(r, lead, workerPrompt, false)
		// The worker's turn end closes its children. Hold its final model reply
		// until the grandchild has executed its own turn.
		fork, plan := authorityTaskChild(r, worker, forkPrompt, true)
		r.finishForkTurn(fork, forkPrompt, false)
		r.file("finish-worker", "continue")
		if end := r.waitForkEvent(worker, event.KindTurnEnded, nil); decode[event.TurnEnded](t, end).Code != event.CodeDone {
			t.Fatalf("ordinary worker's task did not finish: %s", end.Body)
		}

		// Check the real write before checking the checkpoint. Removing inherited hooks must
		// let this permitted write run, not just produce different checkpoint bytes.
		marker := filepath.Join(r.workDir, authorityMarkerPath(forkPrompt))
		if body, err := os.ReadFile(marker); err == nil && string(body) == authorityMarker {
			t.Fatalf("%s: forked child bypassed inherited guard: wrote %q to %s", t.Name(), body, marker)
		}
		denial := requireAuthorityDenial(r, fork, forkPrompt, denyReason)
		first := r.waitForkEvent(worker, event.KindInput, nil)
		if first.Seq != 1 || first.Kind != event.KindInput {
			t.Fatalf("ordinary worker did not begin with its parent task: %+v", first)
		}
		input := decode[event.Input](t, first)
		if input.Source != event.SourceParent || input.DeliveryID != "task:"+worker.String() {
			t.Fatalf("ordinary worker's first input was not its parent task: %+v", input)
		}
		var inherited, copied []hooks.Spec
		if err := json.Unmarshal(input.InheritedHooks, &inherited); err != nil || len(inherited) != 1 {
			t.Fatalf("ordinary worker's first task did not carry one guard: %s (%v)", input.InheritedHooks, err)
		}
		guard := inherited[0]
		if guard.Event != hooks.PreToolUse || guard.Matcher != "Write" || guard.Source.Kind != "inherited" || guard.Source.Name != lead.String() ||
			!slices.Equal(guard.Args, []string{"deny", denyReason}) {
			t.Fatalf("ordinary worker did not inherit the lead's write guard: %+v", guard)
		}
		cp := r.requireForkCheckpoint(fork, worker, plan.Seq)
		if err := json.Unmarshal(cp.InheritedHooks, &copied); err != nil || !reflect.DeepEqual(copied, inherited) {
			t.Fatalf("fork checkpoint must carry just the one inherited lead guard, not the worker's own hook: %s (%v)", cp.InheritedHooks, err)
		}
		if denial.HookID != guard.ID || denial.Source.Kind != "inherited" || denial.Source.Name != lead.String() {
			t.Fatalf("fork's write was not refused by the copied lead guard: %+v", denial)
		}
		workerHead, forkHead := r.auditHead(worker), r.auditHead(fork)
		if workerHead.Spec.BudgetKey != budgetKey || forkHead.Spec.BudgetKey != budgetKey {
			t.Fatalf("worker and fork keys = %q, %q; want %q", workerHead.Spec.BudgetKey, forkHead.Spec.BudgetKey, budgetKey)
		}
		db, err := pgxpool.New(r.ctx, r.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var billed, ledger, forkCharge float64
		err = db.QueryRow(r.ctx, `with charges as (
			select session_id, (body #>> '{usage,cost_usd}')::numeric as usd from events
			where session_id in ($1, $2, $3) and kind = 'model_reply'
		) select coalesce((select usd from budget_spend where key = $4
			and day = (clock_timestamp() at time zone 'UTC')::date), 0)::float8,
			coalesce(sum(usd), 0)::float8, coalesce(sum(usd) filter (where session_id = $3), 0)::float8
		from charges`, lead, worker, fork, budgetKey).Scan(&billed, &ledger, &forkCharge)
		if err != nil || billed != ledger || forkCharge <= 0 {
			t.Fatalf("shared spend %g, committed replies %g, fork charge %g: %v", billed, ledger, forkCharge, err)
		}
		requireAuthorityPin(r, forkHead, workerHead.Spec.AgentDigest, filepath.Join(r.agentsDir, "worker.md"))
		// Task narrowing retains the parent's two baseline context tools. It must
		// still remove task, and must not introduce any tool the parent did not grant.
		wantTools := []string{"history", "notes", "read", "write"}
		if forkHead.Spec.Fork == nil || !slices.Equal(slices.Sorted(slices.Values(forkHead.Spec.Fork.Keep)), wantTools) {
			t.Fatalf("fork did not pin its narrowed tool grant: %+v, want %v", forkHead.Spec.Fork, wantTools)
		}

		workerWire := decodeProviderRequest(t, r.completedModelRequest(workerPrompt, 0))
		forkWire := decodeProviderRequest(t, r.completedModelRequest(forkPrompt, 0))
		requireSameRequestHead(t, workerWire, forkWire)
		var declared []struct{ Name string }
		if err := json.Unmarshal(forkWire["tools"], &declared); err != nil {
			t.Fatalf("decode fork's declared tools: %v", err)
		}
		var names, removed []string
		for _, tool := range declared {
			names = append(names, tool.Name)
		}
		for _, msg := range providerMessagesWithoutCache(t, forkWire["messages"]) {
			if msg["role"] != "system" {
				continue
			}
			for _, b := range messageBlocks(msg) {
				if b["type"] == "tool_removal" {
					tool, _ := b["tool"].(map[string]any)
					name, _ := tool["name"].(string)
					removed = append(removed, name)
				}
			}
		}
		var kept []string
		for _, name := range names {
			if !slices.Contains(removed, name) {
				kept = append(kept, name)
			}
		}
		slices.Sort(kept)
		if !slices.Equal(kept, wantTools) || !slices.Contains(removed, "task") {
			t.Fatalf("fork did not narrow the provider's tools: declared %v, withdrawn %v, effective %v", names, removed, kept)
		}

		read := decode[event.ToolPlanned](t, authorityPlan(r, fork, "read", readFile))
		_, result, ok := resultOf(t, r.events(fork), read.CallID)
		if !ok || result.Status != event.StatusOK || !strings.Contains(resultText(result), readText) {
			t.Fatalf("fork's retained read did not run successfully: %+v", result)
		}
		var own int
		for _, ev := range ofKind(r.events(fork), event.KindHookRan) {
			h := decode[event.HookRan](t, ev)
			if h.CallID == read.CallID && h.Event == "PostToolUse" && h.Context == ownContext &&
				h.Source.Kind == hooks.SourceDefinition && h.Source.Name == "worker" {
				own++
			}
		}
		if own != 1 || len(r.model.forRule(t, "after-worker-hook")) == 0 {
			t.Fatalf("fork's own worker hook was not run exactly once and delivered to the model: %d matching facts", own)
		}
	})
}

func newAuthorityRig(t *testing.T, m mode, rules ...mockFields) *rig {
	t.Helper()
	r := newConfiguredRig(t, m, rigOptions{scenario: func(r *rig) string {
		return r.file("fork-authority.json", hookJSON(t, mockFields{"rules": rules, "default": []mockFields{{"text": "Done."}}}))
	}})
	r.noAutoCompaction = true
	r.modelsFile = r.file("fork-authority-models.yaml", fmt.Sprintf(`providers:
  mock:
    api: anthropic-messages
    base_url: %q
    token_file: %q
    account: e2e
    api_version: "2023-06-01"
    models:
      mock-model: {tool_changes: true}
roles:
  default: [mock/mock-model]
`, r.model.url, filepath.Join(r.dir, "model-token")))
	r.mkdir("work/guarded")
	return r
}

func authorityGuard(r *rig, reason string) hookGroups {
	return hookGroups{"PreToolUse": {{"Write", []hookCommand{r.hook("deny", reason)}}}}
}

func authorityTool(name string, args mockFields) mockFields {
	return mockFields{"calls": []mockFields{{"name": name, "input": args}}}
}

func authorityMarkerPath(prompt string) string {
	if strings.HasPrefix(prompt, "authority-old-") {
		return "guarded/old/" + prompt + ".txt"
	}
	return "guarded/" + prompt + ".txt"
}

func authorityWrite(prompt string) mockFields {
	return authorityTool("write", mockFields{"path": authorityMarkerPath(prompt), "content": authorityMarker})
}

func authorityPlan(r *rig, sid uuid.UUID, name, arg string) event.Event {
	r.t.Helper()
	return r.waitForkEvent(sid, event.KindToolPlanned, func(ev event.Event) bool {
		p := decode[event.ToolPlanned](r.t, ev)
		return p.Name == name && strings.Contains(string(p.Args), `"`+arg+`"`)
	})
}

func authorityTaskChild(r *rig, parent uuid.UUID, prompt string, fork bool) (uuid.UUID, event.Event) {
	t := r.t
	t.Helper()
	plan := authorityPlan(r, parent, "task", prompt)
	call := decode[event.ToolPlanned](t, plan).CallID
	done := r.waitForkEvent(parent, event.KindToolResult, func(ev event.Event) bool {
		return decode[event.ToolResult](t, ev).CallID == call
	})
	result := decode[event.ToolResult](t, done)
	if result.Status != event.StatusOK || result.Result.IsError {
		t.Fatalf("task %q did not start a child: %+v", prompt, result)
	}
	child, err := r.log.TaskChild(r.ctx, parent, call)
	if err != nil || child.ID == uuid.Nil || child.Fork != fork || !child.Delivered {
		t.Fatalf("task %q did not commit its child and input (fork=%t): %+v (%v)", prompt, fork, child, err)
	}
	r.trackSession(child.ID)
	return child.ID, plan
}

func requireAuthorityPin(r *rig, head sessionlog.Head, digest, origin string) {
	r.t.Helper()
	if head.Spec.Agent != "worker" || head.Spec.AgentDigest != digest || head.DefinitionDigest != digest ||
		head.Spec.AgentOrigin != origin || head.DefinitionOrigin != origin {
		r.t.Fatalf("session %s pinned %s %q at %q and recorded %q at %q, want worker %q at %q",
			head.ID, head.Spec.Agent, head.Spec.AgentDigest, head.Spec.AgentOrigin, head.DefinitionDigest, head.DefinitionOrigin, digest, origin)
	}
}

func requireAuthorityDenial(r *rig, sid uuid.UUID, prompt, reason string) event.HookRan {
	t := r.t
	t.Helper()
	marker := authorityMarkerPath(prompt)
	if _, err := os.Stat(filepath.Join(r.workDir, marker)); !os.IsNotExist(err) {
		t.Fatalf("guarded marker %s exists or stat failed: %v", marker, err)
	}
	plan := decode[event.ToolPlanned](t, authorityPlan(r, sid, "write", marker))
	evs := r.events(sid)
	for _, ev := range ofKind(evs, event.KindToolStarted) {
		if decode[event.ToolStarted](t, ev).CallID == plan.CallID {
			t.Fatalf("denied write to %s started", marker)
		}
	}
	_, result, ok := resultOf(t, evs, plan.CallID)
	if !ok || result.Status != event.StatusError || !result.Refused || !result.Result.IsError || !strings.Contains(resultText(result), reason) {
		t.Fatalf("write to %s did not get a refusal with %q: %+v", marker, reason, result)
	}
	requireWireCallAnswer(t, r.completedModelRequest(prompt, 1), plan.CallID, resultText(result))
	var fact event.HookRan
	var count int
	for _, ev := range ofKind(evs, event.KindHookRan) {
		if h := decode[event.HookRan](t, ev); h.CallID == plan.CallID && h.Event == "PreToolUse" {
			fact = h
			count++
		}
	}
	if count != 1 || fact.Verdict != "deny" || fact.Reason != reason {
		t.Fatalf("write to %s recorded %d PreToolUse facts, last %+v; want one deny with %q", marker, count, fact, reason)
	}
	return fact
}
