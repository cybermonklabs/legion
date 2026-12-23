//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// oldSubcase is one OLD turn that the swap from OLD to the selected server keeps. OLD, a release
// that still holds one claim's phase task while another claim of the issue is in a turn in the
// working copy they share, never has the early retro and the merger mid-turn together: each runs on
// an issue and store of its own.
type oldSubcase string

const (
	// oldEarlyRetro holds the implementer's early retro across the swap. OLD keeps the merger's
	// merging task back behind that turn, so the merger takes it after the selected server's
	// supervision has relaunched it.
	oldEarlyRetro       oldSubcase = "old-early-retro"
	oldRetroBeforeMerge oldSubcase = "old-retro-before-merge"
	// oldHeldMerger lets OLD take the early retro's report, then holds the merger's merging turn
	// across the swap and drives its first owed completion in verifying.
	oldHeldMerger oldSubcase = "old-held-merger"
)

// oldTurnHoldLog is the line an OLD release logs when it holds a claim's phase task while another
// claim of the issue is in a turn.
const oldTurnHoldLog = "supervise: a claim of this issue is in a turn; the phase task waits rather than adopt the working copy they share"

type twoTreeOldTurn struct {
	merger, retro twoTreePane
	held, idle    twoTreePane
	turn          map[string]any
	call          *paneCall
}

func (r *lateCompletionLive) armOldRetro() *paneCall {
	if r.oldSubcase == "" {
		return nil
	}
	summary := "The early retro is complete."
	if r.twoTreeInputs.ViaSupport && r.twoTreeInputs.Old.Contract < 312 {
		summary = "The retro before merge is complete."
	}
	return r.panes[r.token(claim.RoleImplementer)].arm("Phase: retro.", map[string]any{"op": "handoff_complete",
		"summary": summary, "plan_rating": 5, "plan_reason": "The plan kept the review and merge on their own stored work."},
		r.oldSubcase == oldEarlyRetro || r.oldSubcase == oldRetroBeforeMerge || r.twoTreeInputs.ViaSupport)
}

// swapOverOldRetro holds the early retro under OLD, sees OLD hold the merger's merging task behind
// that turn, swaps to the selected server, and has the retained OLD retro report under its
// mid-turn exemption.
func (r *lateCompletionLive) swapOverOldRetro(retro *paneCall) *twoTreeOldTurn {
	r.heldTurn(claim.RoleImplementer, phase.Retro, retro)
	merger, implementer := r.token(claim.RoleMerger), r.token(claim.RoleImplementer)
	r.await("the OLD merger to register", 2*time.Minute, func() bool {
		return slices.ContainsFunc(r.d.claims(), func(c api.OperatorClaim) bool { return c.Token == merger && c.Session != "" })
	})
	r.await("OLD to hold the merger's merging task behind the early retro's turn", 2*time.Minute, func() bool {
		return slices.ContainsFunc(daemonMessages(r.t, r.twoTree.logs.String(), oldTurnHoldLog), func(line map[string]any) bool {
			return line["claim"] == string(merger) && line["inTurn"] == string(implementer)
		})
	})
	before := r.upgradeOldPanes(claim.RoleImplementer, retro)
	if r.twoTreeInputs.ViaSupport {
		r.completeRetainedOldRetro(retro, before)
		return before
	}
	mark := time.Now()
	retro.release()
	answer := retro.awaitResult(r.t, 2*time.Minute)
	line := r.settledAnswer("the OLD early-retro report under the new server", mark, implementer)
	r.note("OLD early-retro tool answer (error %t): %s; daemon: %s", answer.isError, answer.text, answeredLine(line))
	if answer.isError || line.Attrs["status"] != float64(http.StatusOK) {
		r.t.Fatalf("old-plugins-early-retro: %s, tool %+v", answeredLine(line), answer)
	}
	r.note("actual OLD early-retro report recorded under new server: %+v", r.reportedRetro())
	return before
}

// oldRetroReported has OLD take the early retro's report before the merger's merging task reaches
// the merger's pane; mark is the moment before the retro's task could start. The implementer's
// pane is already running when the issue enters merging and the merger's is launched then, so OLD
// delivers the retro's task first and holds the merger's behind that short turn.
func (r *lateCompletionLive) oldRetroReported(retro *paneCall, mark time.Time) {
	var pane twoTreePane
	var turn map[string]any
	if r.twoTreeInputs.ViaSupport {
		r.heldTurn(claim.RoleImplementer, phase.Retro, retro)
		pane = r.twoTree.pane(r.token(claim.RoleImplementer))
		turn = r.oldTurnEvidence(pane.Claim.Token)
		mark = time.Now()
		retro.release()
	}
	answer := retro.awaitResult(r.t, 2*time.Minute)
	line := r.settledAnswer("the early-retro report under OLD", mark, r.token(claim.RoleImplementer))
	r.note("early-retro tool answer under OLD (error %t): %s; daemon: %s", answer.isError, answer.text, answeredLine(line))
	if answer.isError || line.Attrs["status"] != float64(http.StatusOK) {
		r.t.Fatalf("old-plugins-retro-under-old: %s, tool %+v", answeredLine(line), answer)
	}
	if r.twoTreeInputs.ViaSupport {
		r.twoTree.captureServerObservations()
		r.twoTree.observe("old-retro-completion", map[string]any{
			"claim": twoTreeClaimEvidence(pane.Claim), "pane": twoTreePaneEvidence(pane), "turn": turn,
			"input": retro.input, "callID": retro.id, "answer": line.Attrs, "toolError": answer.isError, "toolResult": answer.text,
			"legacyBeforeMerge": r.twoTreeInputs.Old.Contract < 312, "phase": r.waitPhase(phase.Merging).Phase,
		})
	}
}

func (r *lateCompletionLive) reportedRetro() *record.RunRetro {
	var recorded *record.RunRetro
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		recorded, err = r.records.NewestRunRetro(ctx, tx, r.key)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	legacy := r.twoTreeInputs.ViaSupport && r.twoTreeInputs.Old.Contract < 312
	if recorded == nil || legacy && (recorded.RetroBesideMerge || recorded.RetroStartedAt == nil) ||
		!legacy && (recorded.EndedAt == nil || recorded.EndedBy != record.RetroEndReport) {
		r.t.Fatalf("old-plugins-early-retro-state: %+v", recorded)
	}
	return recorded
}

// upgradeOldPanes swaps OLD's daemon for the selected server and helpers with both OLD panes still
// running. midTurn's pane is in its held turn: it must keep its session, processes and plugin files
// and its working OLD claim under the server's mid-turn exemption. The other pane is idle, so the
// server's own supervision may relaunch it at once; finishOldPaneUpgrade reads that relaunch.
func (r *lateCompletionLive) upgradeOldPanes(midTurn claim.Role, call *paneCall) *twoTreeOldTurn {
	h := r.twoTree
	if r.twoTreeInputs.ViaSupport {
		return r.upgradeOldViaSupport(midTurn, call)
	}
	before := &twoTreeOldTurn{merger: h.pane(r.token(claim.RoleMerger)), retro: h.pane(r.token(claim.RoleImplementer))}
	want := before.retro
	if midTurn == claim.RoleMerger {
		want = before.merger
	}
	old := r.twoTreeInputs.Old
	r.note("OLD panes before the swap, build %s contract %d, the %s held mid-turn: merger %+v; implementer %+v",
		old.Commit, old.Contract, midTurn, before.merger, before.retro)
	h.stop()
	r.d = h.boot(r.twoTreeInputs.Server, r.twoTreeInputs.Client, nil)
	token := r.token(midTurn)
	got := h.pane(token)
	if got.Session != want.Session || got.PanePID != want.PanePID || got.ShimPID != want.ShimPID || got.BridgePID != want.BridgePID ||
		got.HostPID != want.HostPID || got.HostStart != want.HostStart ||
		got.ShimDigest != want.ShimDigest || got.BridgeDigest != want.BridgeDigest || !reflect.DeepEqual(got.PluginDigests, want.PluginDigests) {
		r.t.Fatalf("old-plugins-retained-mid-turn: %s before %+v after %+v", token, want, got)
	}
	if got.Claim.PluginContract != old.Contract || got.Claim.State != "working" {
		r.t.Fatalf("old-plugins-mid-turn-exemption: %s no longer holds its real OLD working claim: %+v", token, got.Claim)
	}
	return before
}

func (r *lateCompletionLive) finishOldPaneUpgrade(before *twoTreeOldTurn) {
	if before == nil {
		return
	}
	if r.twoTreeInputs.ViaSupport {
		r.finishOldViaSupport(before)
		return
	}
	h := r.twoTree
	old, current := r.twoTreeInputs.Old, r.twoTreeInputs.Client
	for token, previous := range map[claim.Token]twoTreePane{r.token(claim.RoleMerger): before.merger, r.token(claim.RoleImplementer): before.retro} {
		if old.Contract == current.Contract {
			actual := h.pane(token)
			if actual.PanePID != previous.PanePID || actual.ShimPID != previous.ShimPID || actual.Session != previous.Session {
				r.t.Fatalf("old-plugins-no-relaunch: %s before %+v after %+v", token, previous, actual)
			}
			r.note("matching contract %d: observed no relaunch of %s, session %s PID %d", current.Contract, token, actual.Session, actual.ShimPID)
			r.oldTaskWaited(token, previous, nil)
			continue
		}
		r.await("the normal stale refusal/relaunch of "+string(token), 2*time.Minute, func() bool {
			for _, c := range r.d.claims() {
				if c.Token == token && c.PluginContract == current.Contract && c.Generation > previous.Claim.Generation && c.Locator != nil &&
					c.Locator.Incarnation != previous.Claim.Locator.Incarnation && c.Session != "" {
					return true
				}
			}
			return false
		})
		actual := h.pane(token)
		observed := false
		for _, line := range daemonMessages(r.t, h.logs.String(), "") {
			if line["claim"] == string(token) &&
				line["msg"] == "supervise: the process speaks another plugin contract; relaunching it onto the current plugin" &&
				line["pluginContract"] == float64(old.Contract) && line["daemonApiVersion"] == float64(current.Contract) {
				r.note("actual stale-plugin lifecycle: %v", line)
				observed = true
			}
		}
		if !observed {
			r.t.Fatalf("old-plugins-stale-lifecycle: %s replaced its process but logged no stale refusal/relaunch", token)
		}
		if actual.ShimDigest != current.Digests["legion"] {
			r.t.Fatalf("old-plugins-current-helper: %s %+v", token, actual)
		}
		r.note("OLD %s contract %d -> current %s contract %d: session %s/%s PID %d/%d, plugins %v/%v", old.Commit, old.Contract, current.Commit, current.Contract,
			previous.Session, actual.Session, previous.ShimPID, actual.ShimPID, previous.PluginDigests, actual.PluginDigests)
		r.oldTaskWaited(token, previous, &actual)
	}
	result, _ := r.repeatCompletion(claim.RoleImplementer, "take the next task after the plugin upgrade", map[string]any{"op": "read_build"})
	if result.isError {
		r.t.Fatalf("old-plugins-next-task: %s", result.text)
	}
	var build struct {
		PluginContract int  `json:"pluginContract"`
		DaemonContract *int `json:"daemonContract"`
	}
	if err := json.Unmarshal([]byte(result.text), &build); err != nil {
		r.t.Fatalf("old-plugins-next-task: read_build is not its actual JSON response: %v: %s", err, result.text)
	}
	if build.PluginContract != current.Contract || build.DaemonContract == nil || *build.DaemonContract != h.currentServer.Contract {
		r.t.Fatalf("old-plugins-next-task: loaded plugin/server contracts %+v, want %d/%d: %s", build, current.Contract, h.currentServer.Contract, result.text)
	}
	r.note("the next task's real read_build reports loaded plugin contract %d and server contract %d: %s", build.PluginContract, *build.DaemonContract, result.text)
}

// envoyGateMessage is the selected server's line for a task it holds back from a claim whose
// plugin registered below the contract whose session takes its tasks from Envoy cards
// (supervise's sendPending, api.DaemonAPIEnvoyTaskDelivery).
const envoyGateMessage = "supervise: the claim's plugin reads no task from an Envoy card; the task waits for the process that replaces it"

// oldTaskWaited holds what the selected server did with token's task while previous, a pane of
// OLD's plugin below the contract whose session takes its tasks from Envoy cards, held the claim:
// it published nothing to that launch and charged the claim nothing. A plugin the server can
// refresh holds its task back for that relaunch with no line of its own (supervise's
// staleRefusesClaim, asked before the Envoy task contract); one it serves as it is holds it with
// envoyGateMessage. Where refreshed is the pane the refresh relaunched, the task the claim holds is
// published to that launch's session; where it is nil, the pairing never refreshes, and the wait
// is all there is to read. A server from before the Envoy task carrier sends its tasks as prompts,
// and a plugin at that contract or above takes them from cards: neither is held, and nothing is
// read here.
func (r *lateCompletionLive) oldTaskWaited(token claim.Token, previous twoTreePane, refreshed *twoTreePane) {
	r.t.Helper()
	h := r.twoTree
	envoyContract := api.DaemonAPIEnvoyTaskDelivery()
	if h.currentServer.Contract < envoyContract || previous.Claim.PluginContract >= envoyContract {
		r.note("%s: server contract %d, OLD plugin contract %d, Envoy task contract %d: no task is held for the plugin",
			token, h.currentServer.Contract, previous.Claim.PluginContract, envoyContract)
		return
	}
	for _, task := range r.envoy.tasksTo(token) {
		if task.Generation <= previous.Claim.Generation {
			r.t.Fatalf("old-plugins-task-gate: the server published delivery %s to %s's OLD launch %d (session %s): %+v",
				task.DeliveryID, token, previous.Claim.Generation, previous.Session, task)
		}
	}
	for _, line := range daemonMessages(r.t, h.logs.String(), "supervise: prompt failure") {
		if line["claim"] == string(token) {
			r.t.Fatalf("old-plugins-task-gate: the server charged %s while its OLD plugin held the claim: %v", token, line)
		}
	}
	gated := slices.ContainsFunc(daemonMessages(r.t, h.logs.String(), envoyGateMessage), func(line map[string]any) bool {
		return line["claim"] == string(token) && line["pluginContract"] == float64(previous.Claim.PluginContract)
	})
	held := r.claim(token).Pending
	if refreshed == nil {
		r.note("%s on plugin contract %d below the Envoy task contract %d was published nothing and charged nothing (the server's line that the task waits for the plugin's refresh: %t)",
			token, previous.Claim.PluginContract, envoyContract, gated)
		return
	}
	if held == nil || held.ConfirmedAt != nil {
		r.note("%s's OLD launch %d was published nothing and charged nothing; after the refresh it holds no task to publish", token, previous.Claim.Generation)
		return
	}
	var published paneTask
	r.await("the task "+string(token)+" holds to be published to the refreshed launch", 2*time.Minute, func() bool {
		for _, task := range r.envoy.tasksTo(token) {
			if task.DeliveryID == held.ID && task.Status == http.StatusOK && task.EventID != "" &&
				task.Holder == refreshed.Session && task.Generation == refreshed.Claim.Generation {
				published = task
				return true
			}
		}
		return false
	})
	r.note("%s's OLD launch %d was published nothing and charged nothing; after the refresh the server published delivery %s to launch %d, session %s, as event %s",
		token, previous.Claim.Generation, held.ID, refreshed.Claim.Generation, refreshed.Session, published.EventID)
}

func (h *twoTreeHarness) storeEvidence() map[string]any {
	ctx := context.Background()
	var database string
	if err := h.store.Pool().QueryRow(ctx, `select current_database()`).Scan(&database); err != nil {
		h.t.Fatal(err)
	}
	rows, err := h.store.Pool().Query(ctx, `select version::bigint from schema_version order by version`)
	if err != nil {
		h.t.Fatal(err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		h.t.Fatal(err)
	}
	var hasRetros bool
	if err := h.store.Pool().QueryRow(ctx, `select to_regclass('run_retros') is not null`).Scan(&hasRetros); err != nil {
		h.t.Fatal(err)
	}
	runs := []map[string]any{}
	if hasRetros {
		var body []byte
		if err := h.store.Pool().QueryRow(ctx, `select coalesce(jsonb_agg(to_jsonb(r) order by generation), '[]'::jsonb)
			from run_retros r where issue = $1`, h.issue).Scan(&body); err != nil {
			h.t.Fatal(err)
		}
		if err := json.Unmarshal(body, &runs); err != nil {
			h.t.Fatal(err)
		}
	}
	return map[string]any{"database": database, "migrations": versions, "runRetrosPresent": hasRetros, "runs": runs}
}

func (r *lateCompletionLive) oldTurnEvidence(token claim.Token) map[string]any {
	var body []byte
	if err := r.st.Pool().QueryRow(context.Background(), `select jsonb_build_object(
		'generation', d.generation, 'entry', d.entry, 'deliveryID', d.delivery_id, 'phase', d.phase,
		'retroRun', coalesce(to_jsonb(d)->'retro_run', '0'::jsonb),
		'servingGeneration', to_jsonb(c)->'serving_generation', 'servedEntry', to_jsonb(c)->'served_entry',
		'lastTurnStart', to_jsonb(c)->'last_turn_start', 'lastTurnEnd', to_jsonb(c)->'last_turn_end')
		from claims c join pending_task_deliveries d on d.claim_token = c.token where c.token = $1`, token).Scan(&body); err != nil {
		r.t.Fatal(err)
	}
	var turn map[string]any
	if err := json.Unmarshal(body, &turn); err != nil {
		r.t.Fatal(err)
	}
	if turn["generation"] == nil || turn["generation"] == float64(0) || turn["deliveryID"] == "" ||
		turn["lastTurnStart"] == nil {
		r.t.Fatalf("old-held-turn: %s has no actual running delivery: %s", token, body)
	}
	return turn
}

func (r *lateCompletionLive) upgradeOldViaSupport(role claim.Role, call *paneCall) *twoTreeOldTurn {
	h, input := r.twoTree, r.twoTreeInputs
	token, idleToken := r.token(role), r.token(claim.RoleTester)
	r.await("the OLD tester's completed turn to be idle", time.Minute, func() bool {
		state := r.claim(idleToken).State
		return state == "idle" || state == "ready"
	})
	before := &twoTreeOldTurn{held: h.pane(token), idle: h.pane(idleToken)}
	turn := r.oldTurnEvidence(token)
	if call == nil || call.held == nil {
		r.t.Fatal("old-held-turn: the actual OLD native call is not held")
	}
	select {
	case <-call.held:
		r.t.Fatal("old-held-turn: the native call was released before support")
	default:
	}
	before.turn, before.call = turn, call
	h.observe("old-held-origin", map[string]any{"pane": twoTreePaneEvidence(before.held), "turn": turn,
		"callID": call.id, "input": call.input, "task": call.task})
	previousIdle := before.idle
	for _, build := range []twoTreeBuild{input.Server, input.Client} {
		h.stop()
		r.d = h.boot(build, build, nil)
		got := h.pane(token)
		actualTurn := r.oldTurnEvidence(token)
		if !sameOldPane(before.held, got) || got.Claim.State != "working" ||
			got.Claim.PluginContract != input.Old.Contract || !reflect.DeepEqual(turn, actualTurn) {
			r.t.Fatalf("old-held-turn: original OLD process/session/run changed across %s: before %+v turn %v; after %+v turn %v",
				build.Commit, before.held, turn, got, actualTurn)
		}
		select {
		case <-call.held:
			r.t.Fatal("old-held-turn: the native call was released between boots")
		default:
		}
		h.observe("old-held-retained", map[string]any{"before": twoTreePaneEvidence(before.held),
			"after": twoTreePaneEvidence(got), "turn": actualTurn, "callID": call.id, "callHeld": true})
		previousIdle = r.oldReplacement(previousIdle, build)
		r.oldRuntimeBuild(claim.RoleTester, build)
	}
	return before
}

func sameOldPane(before, after twoTreePane) bool {
	return before.Session == after.Session && before.Claim.Token == after.Claim.Token &&
		before.Claim.Generation == after.Claim.Generation && before.Claim.Locator != nil && after.Claim.Locator != nil &&
		before.Claim.Locator.Incarnation == after.Claim.Locator.Incarnation &&
		before.PanePID == after.PanePID && before.ShimPID == after.ShimPID && before.BridgePID == after.BridgePID &&
		before.HostPID == after.HostPID && before.HostStart == after.HostStart &&
		before.PluginCommit == after.PluginCommit && before.ShimDigest == after.ShimDigest && before.BridgeDigest == after.BridgeDigest &&
		reflect.DeepEqual(before.PluginPaths, after.PluginPaths) && reflect.DeepEqual(before.PluginDigests, after.PluginDigests)
}

func (r *lateCompletionLive) oldReplacement(previous twoTreePane, build twoTreeBuild) twoTreePane {
	h, token := r.twoTree, previous.Claim.Token
	h.await("the native idle replacement of "+string(token), func() bool {
		for _, c := range r.d.claims() {
			if c.Token == token && c.Session != "" && c.PluginContract == build.Contract && c.Locator != nil &&
				c.Generation > previous.Claim.Generation && c.Locator.Incarnation != previous.Claim.Locator.Incarnation &&
				(c.State == "idle" || c.State == "ready") {
				return true
			}
		}
		return false
	})
	got := h.pane(token)
	if got.PluginCommit != build.Commit || got.ShimDigest != build.Digests["legion"] ||
		got.PanePID == previous.PanePID || got.ShimPID == previous.ShimPID || got.HostPID == previous.HostPID {
		r.t.Fatalf("old-idle-replacement: previous %+v replacement %+v, want %s", previous, got, build.Commit)
	}
	h.captureServerObservations()
	if !slices.ContainsFunc(daemonMessages(r.t, h.logs.String(), ""), func(line map[string]any) bool {
		return line["claim"] == string(token) &&
			line["msg"] == "supervise: the process speaks another plugin contract; relaunching it onto the current plugin" &&
			line["pluginContract"] == float64(previous.Claim.PluginContract) && line["daemonApiVersion"] == float64(build.Contract)
	}) {
		r.t.Fatalf("old-idle-replacement: %s lacks the native stale relaunch from %d to %d", token, previous.Claim.PluginContract, build.Contract)
	}
	h.observe("old-idle-replacement", map[string]any{"previous": twoTreePaneEvidence(previous), "replacement": twoTreePaneEvidence(got)})
	return got
}

func (r *lateCompletionLive) oldRuntimeBuild(role claim.Role, build twoTreeBuild) {
	h, token := r.twoTree, r.token(role)
	before := h.pane(token)
	answer, _ := r.repeatCompletion(role, "read the build owned by this boot", map[string]any{"op": "read_build"})
	after := h.pane(token)
	var read struct {
		Plugin, Version string
		PluginContract  int `json:"pluginContract"`
		DaemonContract  int `json:"daemonContract"`
	}
	if err := json.Unmarshal([]byte(answer.text), &read); err != nil {
		r.t.Fatalf("old-runtime-build: %v: %s", err, answer.text)
	}
	pkg := before.Packages["pi-legion"]
	if before.BridgePID != 0 {
		pkg = before.Packages["claude-envoy"]
	}
	if answer.isError || !sameOldPane(before, after) || read.Plugin != pkg.Name || read.Version != pkg.Version ||
		read.PluginContract != build.Contract || read.DaemonContract != build.Contract {
		r.t.Fatalf("old-runtime-build: before %+v after %+v response %+v tool-error %t", before, after, read, answer.isError)
	}
	h.observe("old-runtime-build", map[string]any{"pane": twoTreePaneEvidence(after), "input": map[string]any{"op": "read_build"},
		"toolError": answer.isError, "raw": answer.text, "pluginContract": read.PluginContract, "daemonContract": read.DaemonContract})
	r.await("the replacement's read_build turn to finish", time.Minute, func() bool {
		state := r.claim(token).State
		return state == "idle" || state == "ready"
	})
}

func (r *lateCompletionLive) finishOldViaSupport(before *twoTreeOldTurn) {
	r.oldReplacement(before.held, r.twoTreeInputs.Client)
	r.oldRuntimeBuild(before.held.Claim.Role, r.twoTreeInputs.Client)
}

func (r *lateCompletionLive) completeRetainedOldRetro(call *paneCall, before *twoTreeOldTurn) {
	pane, turn := before.held, before.turn
	mark := time.Now()
	r.releaseOldTurn(before)
	answer := call.awaitResult(r.t, 2*time.Minute)
	line := r.settledAnswer("the retained OLD retro completion under H", mark, pane.Claim.Token)
	if answer.isError || line.Attrs["status"] != float64(http.StatusOK) {
		r.t.Fatalf("old-retro-completion: %s, tool %+v", answeredLine(line), answer)
	}
	r.waitPhase(phase.Merging)
	retro := r.reportedRetro()
	r.twoTree.captureServerObservations()
	r.twoTree.observe("old-retro-completion", map[string]any{
		"claim": twoTreeClaimEvidence(pane.Claim), "pane": twoTreePaneEvidence(pane), "turn": turn,
		"input": call.input, "callID": call.id, "answer": line.Attrs, "toolError": answer.isError, "toolResult": answer.text,
		"legacyBeforeMerge": r.twoTreeInputs.Old.Contract < 312, "phase": phase.Merging, "runRetro": retro,
	})
}

func (r *lateCompletionLive) releaseOldTurn(before *twoTreeOldTurn) {
	h := r.twoTree
	pane := h.pane(before.held.Claim.Token)
	turn := r.oldTurnEvidence(before.held.Claim.Token)
	if !sameOldPane(before.held, pane) || pane.Claim.State != "working" || !reflect.DeepEqual(before.turn, turn) {
		r.t.Fatalf("old-held-release: original OLD process or turn changed before its native call: before %+v turn %v; after %+v turn %v",
			before.held, before.turn, pane, turn)
	}
	select {
	case <-before.call.held:
		r.t.Fatal("old-held-release: native call was released before its final identity observation")
	default:
	}
	h.observe("old-held-release", map[string]any{"pane": twoTreePaneEvidence(pane), "turn": turn,
		"callID": before.call.id, "heldBeforeRelease": true})
	before.call.release()
}
