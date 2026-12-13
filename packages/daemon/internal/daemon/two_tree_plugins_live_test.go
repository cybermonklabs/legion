//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type twoTreeOldTurn struct {
	merger, retro twoTreePane
}

func (r *lateCompletionLive) holdOldRetro() *paneCall {
	if r.twoTreeInputs == nil || r.twoTreeInputs.Old == nil {
		return nil
	}
	return r.panes[r.token(claim.RoleImplementer)].arm("Phase: retro.", map[string]any{"op": "handoff_complete",
		"summary": "The early retro held through the daemon upgrade is complete.", "plan_rating": 5, "plan_reason": "The plan kept the review and merge on their own stored work."}, true)
}

func (r *lateCompletionLive) upgradeHeldOldPanes(retro *paneCall) *twoTreeOldTurn {
	if retro == nil {
		return nil
	}
	r.heldTurn(claim.RoleImplementer, phase.Retro, retro)
	h := r.twoTree
	before := &twoTreeOldTurn{merger: h.pane(r.token(claim.RoleMerger)), retro: h.pane(r.token(claim.RoleImplementer))}
	old := r.twoTreeInputs.Old
	r.note("OLD panes held mid-turn: build %s contract %d; merger %+v; early retro %+v", old.Commit, old.Contract, before.merger, before.retro)
	h.stop()
	r.d = h.boot(r.twoTreeInputs.Server, r.twoTreeInputs.Client, nil)
	for token, want := range map[claim.Token]twoTreePane{r.token(claim.RoleMerger): before.merger, r.token(claim.RoleImplementer): before.retro} {
		got := h.pane(token)
		if got.Session != want.Session || got.PanePID != want.PanePID || got.ShimPID != want.ShimPID || got.BridgePID != want.BridgePID ||
			got.HostPID != want.HostPID || got.HostStart != want.HostStart ||
			got.ShimDigest != want.ShimDigest || got.BridgeDigest != want.BridgeDigest || !reflect.DeepEqual(got.PluginDigests, want.PluginDigests) {
			r.t.Fatalf("old-plugins-retained-mid-turn: %s before %+v after %+v", token, want, got)
		}
		if got.Claim.PluginContract != old.Contract || got.Claim.State != "working" {
			r.t.Fatalf("old-plugins-mid-turn-exemption: %s no longer holds its real OLD working claim: %+v", token, got.Claim)
		}
	}
	mark := time.Now()
	retro.release()
	answer := retro.awaitResult(r.t, 2*time.Minute)
	line := r.settledAnswer("the OLD early-retro report under the new server", mark, r.token(claim.RoleImplementer))
	r.note("OLD early-retro tool answer (error %t): %s; daemon: %s", answer.isError, answer.text, answeredLine(line))
	if answer.isError || line.Attrs["status"] != float64(http.StatusOK) {
		r.t.Fatalf("old-plugins-early-retro: %s, tool %+v", answeredLine(line), answer)
	}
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
	r.note("actual OLD early-retro report recorded under new server: %+v", recorded)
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
		for _, line := range loggedMessages(r.t, h.logs.String(), "") {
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
