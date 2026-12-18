//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// This file is part of the driver of scripts/e2e/legion-state-snapshot.sh
// (legion_state_snapshot_live_test.go): the negative control of each of checks k1, k2, k5 and k6,
// which LEGION_E2E_SNAPSHOT_MODE=negative-controls runs in place of the checks.

// ---- the negative controls ----------------------------------------------------------------------

// snapshotControl prints the line the script reads for check's negative control.
func snapshotControl(check, format string, args ...any) {
	fmt.Printf("CONTROL %s fails as predicted: %s\n", check, fmt.Sprintf(format, args...))
}

// k1Control: k1's first part with Dispatch of the base commit: TESTP's board answers 404
// LEGION_NOT_CONFIGURED and the log holds the line of a message for a project with no setting.
func (r *snapshotRun) k1Control(tr *snapshotTranscript) {
	t := r.t
	d := r.startDispatch("k1-k2", snapshotBuildBase)
	scratchProject(t, d.base, snapshotP, snapshotRepo)
	scratchProject(t, d.base, snapshotQ, snapshotRepo)
	tr.say("Dispatch of the base commit; projects %s and %s, neither naming a daemon", snapshotP, snapshotQ)
	mark := d.mark()
	r.testp = r.localDaemon(snapshotP, 2, r.listeners[snapshotBuildHead], r.proxy.url())
	r.testp.boot()
	issue := r.createIssue(tr, "p1", snapshotP, "Ledger export cadence")
	r.move(tr, r.testp, "admit", issue.Key)
	dropped := r.awaitRecord(tr, mark, snapshotNoSettingLine, snapshotP, "the base build's drop of a state message of TESTP", nil)
	status, body := r.get(tr, "TESTP's board", "/api/v1/projects/TESTP/legion/board")
	if status == http.StatusOK {
		t.Fatalf("the control did not bite: TESTP's board answered 200 on Dispatch of the base commit: %s", body)
	}
	if status != http.StatusNotFound || snapshotErrorCode(body) != snapshotNotConfigured {
		t.Fatalf("TESTP's board answered %d %s; the control predicts 404 %s", status, body, snapshotNotConfigured)
	}
	r.recordRows(tr, "TESTP's rows", snapshotP)
	snapshotControl("k1", "GET /api/v1/projects/TESTP/legion/board answered %d %s, and Dispatch's log holds %q", status, snapshotErrorCode(body), dropped.line)
}

// k2Control: a setting naming the daemon's old port on Dispatch of the base commit, the daemon
// restarted at another port and the same sequence gap forced: the whole read fails at the old port
// and the board does not show the move.
func (r *snapshotRun) k2Control(tr *snapshotTranscript) {
	t := r.t
	r.need("TESTP's daemon and its issue", r.testp != nil && r.issues["p1"].Key != "")
	first := r.issues["p1"].Key
	oldBase := r.testp.d.base
	status, body := r.send(tr, "a setting naming the daemon's port", http.MethodPut, "/api/v1/projects/TESTP/legion/daemon", map[string]string{"state_url": oldBase})
	if status != http.StatusOK {
		t.Fatalf("PUT /api/v1/projects/TESTP/legion/daemon answered %d %s", status, body)
	}
	r.awaitBoardCard(tr, snapshotP, first, snapshotPhasePlanning, true)
	second := r.createIssue(tr, "p2", snapshotP, "Billing reconciliation sweep")
	r.move(tr, r.testp, "admit", second.Key)
	r.awaitBoardCard(tr, snapshotP, second.Key, snapshotPhasePlanning, true)
	r.testp.stop()
	rebindHeldPorts(r.top, &r.testp.cfg)
	r.testp.boot()
	tr.say("restarted TESTP's daemon at %s; the setting still names %s", r.testp.d.base, oldBase)
	r.disp.halt()
	end := r.laneEnd(snapshotP)
	r.move(tr, r.testp, "hold", second.Key)
	r.drop(tr, snapshotP, second.Key, snapshotPhaseHeld, end)
	mark := r.disp.mark()
	r.disp.begin()
	r.move(tr, r.testp, "hold", first)
	failed := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotP, "the base build's whole read the gap forced", func(attrs map[string]string) bool {
		return attrs["ok"] == "false"
	})
	path := "/api/v1/projects/TESTP/legion/board"
	if testwait.Holds(snapshotQuiet, snapshotWaitPoll, func() bool {
		_, body := dispatchAnswerWith(t, r.disp.base, http.MethodGet, path, nil, signedInAsThePerson)
		got, _, _ := snapshotCard(body, first)
		return got == snapshotPhaseHeld
	}) {
		t.Fatalf("the control did not bite: TESTP's board shows %s held after the read at the old port", first)
	}
	_, body = r.get(tr, "TESTP's board after watching it for "+snapshotQuiet.String(), path)
	got, _, _ := snapshotCard(body, first)
	r.recordRows(tr, "TESTP's rows", snapshotP)
	snapshotControl("k2", "the whole read the gap forced failed at the old address %s, which the setting names, while the daemon serves %s (%s); TESTP's board shows %s at %q, not the move to held",
		oldBase, r.testp.d.base, failed.attrs["error"], first, got)
}

// k5Control: k5's first part, TESTR's setting deleted before the Dispatch upgrade, which the base
// daemon has no other source than: the move made while TESTR's daemon is on the base build is
// missing from the rows. What Dispatch of this checkout does with that move's message is recorded
// as its log says it: a whole read no daemon accepts, or the drop of the message.
func (r *snapshotRun) k5Control(tr *snapshotTranscript) {
	t := r.t
	r.k5Base(tr)
	key := r.issues["r1"].Key
	status, body := r.send(tr, "the DELETE of TESTR's setting on Dispatch of the base commit", http.MethodDelete, "/api/v1/projects/TESTR/legion/daemon", nil)
	if status != http.StatusNoContent {
		t.Fatalf("DELETE /api/v1/projects/TESTR/legion/daemon answered %d %s", status, body)
	}
	mark := r.disp.mark()
	r.disp.restartAs(snapshotBuildHead)
	r.move(tr, r.hosted, "release", key)
	taken := r.awaitRecord(tr, mark, "", snapshotR, "what Dispatch of this checkout did with the base daemon's message", func(attrs map[string]string) bool {
		return attrs["msg"] == snapshotWholeReadLine || strings.HasSuffix(attrs["msg"], " is dropped")
	})
	if testwait.Holds(snapshotQuiet, snapshotWaitPoll, func() bool {
		return slices.Equal(snapshotPhases(r.observations(snapshotR), key), r.moves[key])
	}) {
		t.Fatalf("the control did not bite: the rows hold every move %v", r.moves[key])
	}
	rows := r.recordRows(tr, "TESTR's rows", snapshotR)
	r.settingRow(tr, snapshotR)
	r.cursorRow(tr, "Dispatch's cursor of TESTR", snapshotR)
	snapshotControl("k5", "the rows hold %s's moves %v, not %v: the move to %s made while TESTR's daemon is on the base build is missing; Dispatch's log: %s",
		key, snapshotPhases(rows, key), r.moves[key], r.moves[key][len(r.moves[key])-1], taken.line)
	r.hosted.stop()
	r.hosted = nil
}

// k6Control: TESTU's steps with Dispatch of the base commit plus a log-only probe and TESTU's
// daemon of the base commit, its address typed because the base reads no project over the bus.
// Each attempt settles the durable and cursor before counting distinct probe messages. More
// than 16 must pass the cap, and that attempt's stored history must be a strict ordered subset
// of its own inputs, with no extra or repeated moves.
func (r *snapshotRun) k6Control(tr *snapshotTranscript) {
	t := r.t
	r.startDispatch("k6", snapshotBuildBase)
	scratchProject(t, r.disp.base, snapshotU, snapshotRepo)
	tr.say("Dispatch of the base commit plus a log-only probe on a database of its own; project %s", snapshotU)
	spec := r.daemonSpec(snapshotU, 2, r.listeners[snapshotBuildBase], r.proxy.url(), r.freePort(), filepath.Join(r.evidence, "daemon-TESTU-base.log"))
	r.hosted = startSnapshotHost(r, "TESTU's daemon of the base commit", spec)
	address := r.hosted.d.base
	tr.say("TESTU's daemon of the base commit serves %s in the base driver's process, its state through the base listener %s", address, spec.Envoy)
	if status, body := r.send(tr, "TESTU's address typed by hand", http.MethodPut, "/api/v1/projects/TESTU/legion/daemon", map[string]string{"state_url": address}); status != http.StatusOK {
		t.Fatalf("PUT /api/v1/projects/TESTU/legion/daemon answered %d %s", status, body)
	}
	r.within(snapshotWait, "TESTU's board to answer 200 from the read of its address", func() (string, bool) {
		status, body := dispatchAnswerWith(t, r.disp.base, http.MethodGet, "/api/v1/projects/TESTU/legion/board", nil, signedInAsThePerson)
		return fmt.Sprintf("%d %s", status, body), status == http.StatusOK
	})
	u := r.createIssue(tr, "u1", snapshotU, "Payout schedule digest").Key
	r.move(tr, r.hosted, "admit", u)
	r.awaitPhases(tr, "TESTU's rows, recorded through its address", snapshotU, u, r.moves[u])

	settle := func(through uint64) {
		t.Helper()
		drained := r.within(snapshotWait, fmt.Sprintf("Dispatch's Legion durable to drain through TESTU's stream sequence %d", through), func() (string, bool) {
			consumer, err := r.admin.PushConsumer(t.Context(), snapshotStream, snapshotIntakeDurable)
			if err != nil {
				return err.Error(), false
			}
			info, err := consumer.Info(t.Context())
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("ack floor at stream sequence %d, %d pending, %d pending acknowledgement", info.AckFloor.Stream, info.NumPending, info.NumAckPending),
				info.AckFloor.Stream >= through && info.NumPending == 0 && info.NumAckPending == 0
		})
		tr.say("the durable %s drained through TESTU's final state-lane stream sequence %d: %s", snapshotIntakeDurable, through, drained)
		r.awaitCaughtUp(tr, snapshotU, u, r.hosted)
	}
	settle(r.laneEnd(snapshotU))
	type probeMessage struct {
		project   string
		streamSeq uint64
	}
	counts := make([]int, 0, snapshotRunsAtMost)
	moves := snapshotStoppedMoves
	for run := 1; ; run++ {
		before := snapshotPhases(r.recordRows(tr, fmt.Sprintf("TESTU's settled rows before run %d", run), snapshotU), u)
		from := len(r.moves[u])
		r.disp.halt()
		end := r.laneEnd(snapshotU)
		r.toggle(tr, r.hosted, u, moves)
		lane := r.awaitLaneThrough(tr, snapshotU, end, r.hosted)
		mark := r.disp.mark()
		r.disp.begin()
		settle(lane[len(lane)-1].StreamSeq)
		distinct := map[probeMessage]struct{}{}
		for _, line := range r.logExcerpt(tr, mark, snapshotControlProbe, snapshotU) {
			seq, err := strconv.ParseUint(line.attrs["streamSeq"], 10, 64)
			if err != nil || seq == 0 {
				t.Fatalf("a control probe names no valid stream sequence: %s", line.line)
			}
			distinct[probeMessage{project: line.attrs["project"], streamSeq: seq}] = struct{}{}
		}
		past := len(distinct)
		counts = append(counts, past)
		tr.say("TESTU's run %d: %d moves while Dispatch was stopped; %d distinct project/streamSeq pairs from the log-only probe after this attempt's log mark", run, moves, past)
		stored := snapshotPhases(r.recordRows(tr, fmt.Sprintf("TESTU's settled rows after run %d", run), snapshotU), u)
		movesTable(tr, fmt.Sprintf("TESTU's complete history after run %d", run), u, r.moves[u], stored, from)
		if past <= snapshotCapMessages {
			if run == snapshotRunsAtMost {
				t.Fatalf("in none of TESTU's %d runs did more than %d distinct messages pass the waiting cap: the runs counted %v", run, snapshotCapMessages, counts)
			}
			moves += snapshotMoreMoves
			continue
		}
		if len(stored) < len(before) || !slices.Equal(stored[:len(before)], before) {
			t.Fatalf("TESTU's run %d changed its settled pre-attempt history: before %v, after %v", run, before, stored)
		}
		made, newlyStored := r.moves[u][from:], stored[len(before):]
		first := movesTable(tr, fmt.Sprintf("TESTU's qualifying run %d alone", run), u, made, newlyStored, 0)
		if first < 0 {
			t.Fatalf("the control did not bite: qualifying run %d stored every one of its own %d moves in order", run, len(made))
		}
		next := 0
		for _, move := range made {
			if next < len(newlyStored) && move == newlyStored[next] {
				next++
			}
		}
		if next != len(newlyStored) || len(newlyStored) >= len(made) {
			t.Fatalf("qualifying run %d did not show only missing moves: made %v, newly stored %v; require an ordered subset with no extra or repeated moves", run, made, newlyStored)
		}
		snapshotControl("k6", "base commit plus a log-only probe; qualifying run %d counted %d distinct TESTU project/streamSeq pairs past the waiting cap (more than %d); after the durable and cursor settled, its new rows hold %d of that attempt's %d ordered moves, missing %d with no extras or repeats, and first differ at attempt move %d",
			run, past, snapshotCapMessages, len(newlyStored), len(made), len(made)-len(newlyStored), first+1)
		break
	}
	r.hosted.stop()
	r.hosted = nil
}
