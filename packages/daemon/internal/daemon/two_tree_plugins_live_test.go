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

// oldSubcase is one OLD turn that the swap from OLD to the selected server keeps. OLD holds one
// claim's phase task while another claim of the issue is in a turn in the working copy they share
// (supervise's adoptionHeldByTurn), so the early retro and the merger are never mid-turn together:
// each runs on an issue and store of its own.
type oldSubcase string

const (
	// oldEarlyRetro holds the implementer's early retro across the swap. OLD keeps the merger's
	// merging task back behind that turn, so the merger takes it after the selected server's
	// supervision has relaunched it.
	oldEarlyRetro oldSubcase = "old-early-retro"
	// oldHeldMerger lets OLD take the early retro's report, then holds the merger's merging turn
	// across the swap and drives its first owed completion in verifying.
	oldHeldMerger oldSubcase = "old-held-merger"
)

// adoptionTurnHoldLog is the line a daemon logs when it holds a claim's phase task while another
// claim of the issue is in a turn.
const adoptionTurnHoldLog = "supervise: a claim of this issue is in a turn; the phase task waits rather than adopt the working copy they share"

type twoTreeOldTurn struct {
	merger, retro twoTreePane
}

// armOldRetro arms the implementer's early retro on an OLD run: held across the swap for
// oldEarlyRetro, answered at once for oldHeldMerger, nil for a run without OLD.
func (r *lateCompletionLive) armOldRetro() *paneCall {
	if r.oldSubcase == "" {
		return nil
	}
	return r.panes[r.token(claim.RoleImplementer)].arm("Phase: retro.", map[string]any{"op": "handoff_complete",
		"summary": "The early retro is complete.", "plan_rating": 5, "plan_reason": "The plan kept the review and merge on their own stored work."},
		r.oldSubcase == oldEarlyRetro)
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
		return slices.ContainsFunc(daemonMessages(r.t, r.twoTree.logs.String(), adoptionTurnHoldLog), func(line map[string]any) bool {
			return line["claim"] == string(merger) && line["inTurn"] == string(implementer)
		})
	})
	before := r.upgradeOldPanes(claim.RoleImplementer)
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
	answer := retro.awaitResult(r.t, 2*time.Minute)
	line := r.settledAnswer("the early-retro report under OLD", mark, r.token(claim.RoleImplementer))
	r.note("early-retro tool answer under OLD (error %t): %s; daemon: %s", answer.isError, answer.text, answeredLine(line))
	if answer.isError || line.Attrs["status"] != float64(http.StatusOK) {
		r.t.Fatalf("old-plugins-retro-under-old: %s, tool %+v", answeredLine(line), answer)
	}
}

// reportedRetro is the issue's newest retro, read in the selected server's store, which must have
// ended by its report.
func (r *lateCompletionLive) reportedRetro() *record.RunRetro {
	var recorded *record.RunRetro
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		recorded, err = r.records.NewestRunRetro(ctx, tx, r.key)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	if recorded == nil || recorded.EndedAt == nil || recorded.EndedBy != record.RetroEndReport {
		r.t.Fatalf("old-plugins-early-retro-state: %+v", recorded)
	}
	return recorded
}

// upgradeOldPanes swaps OLD's daemon for the selected server and helpers with both OLD panes still
// running. midTurn's pane is in its held turn: it must keep its session, processes and plugin files
// and its working OLD claim under the server's mid-turn exemption. The other pane is idle, so the
// server's own supervision may relaunch it at once; finishOldPaneUpgrade reads that relaunch.
func (r *lateCompletionLive) upgradeOldPanes(midTurn claim.Role) *twoTreeOldTurn {
	h := r.twoTree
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
	h := r.twoTree
	old, current := r.twoTreeInputs.Old, r.twoTreeInputs.Client
	for token, previous := range map[claim.Token]twoTreePane{r.token(claim.RoleMerger): before.merger, r.token(claim.RoleImplementer): before.retro} {
		if old.Contract == current.Contract {
			actual := h.pane(token)
			if actual.PanePID != previous.PanePID || actual.ShimPID != previous.ShimPID || actual.Session != previous.Session {
				r.t.Fatalf("old-plugins-no-relaunch: %s before %+v after %+v", token, previous, actual)
			}
			r.note("matching contract %d: observed no relaunch of %s, session %s PID %d", current.Contract, token, actual.Session, actual.ShimPID)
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
