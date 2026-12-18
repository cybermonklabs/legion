//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// This file is part of the driver of scripts/e2e/legion-state-snapshot.sh
// (legion_state_snapshot_live_test.go): the stages of checks k1, k2 and k5, and the two stages of
// the implementer's evidence over k5's Dispatch, rollback and earlierDispatch.

// ---- k1 -----------------------------------------------------------------------------------------

// k1Records: Dispatch of this checkout, and TESTP's daemon of this checkout with no setting; one
// issue admitted and moved one phase; the board, the issue's Legion read, the rows and the log.
func (r *snapshotRun) k1Records(tr *snapshotTranscript) {
	t := r.t
	d := r.startDispatch("k1-k2", snapshotBuildHead)
	scratchProject(t, d.base, snapshotP, snapshotRepo)
	scratchProject(t, d.base, snapshotQ, snapshotRepo)
	tr.say("Dispatch of this checkout on a database of its own, events on the run's bus; projects %s and %s, neither naming a daemon", snapshotP, snapshotQ)
	if setting := r.daemonSetting(tr, "TESTP's setting before its daemon boots", snapshotP); setting != "null" {
		t.Fatalf("GET /api/v1/projects/TESTP/legion/daemon answered %s before anything wrote it; want null", setting)
	}
	mark := d.mark()
	r.testp = r.localDaemon(snapshotP, 2, r.listeners[snapshotBuildHead], r.proxy.url())
	r.testp.boot()
	tr.say("TESTP's daemon of this checkout serves %s, its NATS through the proxy, its state through the listener %s", r.testp.d.base, r.listeners[snapshotBuildHead])
	r.within(snapshotWait, "TESTP's board to answer 200 from its daemon's first state message", func() (string, bool) {
		status, body := dispatchAnswerWith(t, d.base, http.MethodGet, "/api/v1/projects/TESTP/legion/board", nil, signedInAsThePerson)
		return fmt.Sprintf("%d %s", status, body), status == http.StatusOK
	})
	issue := r.createIssue(tr, "p1", snapshotP, "Ledger export cadence")
	r.move(tr, r.testp, "admit", issue.Key)
	board := r.awaitBoardCard(tr, snapshotP, issue.Key, snapshotPhasePlanning, true)
	phaseOnBoard, slot, _ := snapshotCard(board, issue.Key)
	status, body := r.get(tr, "the issue's Legion read", "/api/v1/issues/"+issue.Key+"/legion")
	var read struct {
		Configured bool `json:"configured"`
		State      *struct {
			Phase string `json:"phase"`
			Slot  *int   `json:"slot"`
		} `json:"state"`
	}
	if err := json.Unmarshal(body, &read); err != nil || status != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/%s/legion = %d %s (%v)", issue.Key, status, body, err)
	}
	if !read.Configured || read.State == nil || read.State.Phase != snapshotPhasePlanning || read.State.Slot == nil {
		t.Fatalf("the issue's Legion read = %s; want configured, at planning with a slot", body)
	}
	rows := r.awaitPhases(tr, "the rows after the move", snapshotP, issue.Key, r.moves[issue.Key])
	if row := r.settingRow(tr, snapshotP); row != "" {
		t.Fatalf("Dispatch holds a legion_settings row of TESTP, which nothing wrote: %s", row)
	}
	if setting := r.daemonSetting(tr, "TESTP's setting after the move", snapshotP); setting != "null" {
		t.Fatalf("GET /api/v1/projects/TESTP/legion/daemon answered %s; want null", setting)
	}
	reads := r.logExcerpt(tr, mark, snapshotWholeReadLine, snapshotP)
	if !slices.ContainsFunc(reads, func(line snapshotLogRecord) bool {
		return line.attrs["ok"] == "true" && line.attrs["transport"] == "snapshot"
	}) {
		t.Fatalf("Dispatch logged no good whole read of TESTP by snapshot")
	}
	if dropped := d.records(mark, "legion intake: a state message for a key that is no Dispatch project is dropped", snapshotP); len(dropped) > 0 {
		t.Fatalf("Dispatch dropped a state message of TESTP: %s", dropped[0].line)
	}
	tr.say("k1 (first part) holds: with no setting written, TESTP's board answers %s at %s, slot %s; its Legion read is configured at %s, slot %s; the rows hold its moves %v; GET daemon answers null and no legion_settings row exists",
		issue.Key, phaseOnBoard, snapshotSlot(slot), read.State.Phase, snapshotSlot(read.State.Slot), snapshotPhases(rows, issue.Key))
}

// k1CatchesUp: the daemon's whole read made unreachable, one state message dropped, one more
// change published: the read is logged with TESTP and its reason, and the next whole read once the
// daemon is reachable again records the change.
func (r *snapshotRun) k1CatchesUp(tr *snapshotTranscript) {
	t := r.t
	r.need("TESTP's daemon and its first issue", r.testp != nil && r.issues["p1"].Key != "")
	first := r.issues["p1"].Key
	second := r.createIssue(tr, "p2", snapshotP, "Billing reconciliation sweep")
	r.move(tr, r.testp, "admit", second.Key)
	r.awaitBoardCard(tr, snapshotP, second.Key, snapshotPhasePlanning, true)
	tr.say("%s is the rig's second issue: its moves are the messages the run drops, so the change after each gap is one of %s's", second.Key, first)
	r.proxy.cut(true)
	tr.say("cut the daemon's NATS connection at the proxy: no snapshot request reaches it, and its state still reaches the bus through the listener")
	r.disp.halt()
	after := r.laneEnd(snapshotP)
	r.move(tr, r.testp, "hold", second.Key)
	r.drop(tr, snapshotP, second.Key, snapshotPhaseHeld, after)
	mark := r.disp.mark()
	r.disp.begin()
	r.move(tr, r.testp, "hold", first)
	failed := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotP, "the whole read the gap called for, which no daemon could answer",
		func(attrs map[string]string) bool {
			return attrs["ok"] == "false" && strings.Contains(attrs["error"], snapshotNotAccepted)
		})
	held := r.awaitRecord(tr, mark, snapshotHeldLine, snapshotP, "the message that holds the owed read, with its project and reason", nil)
	streamSeq, err := strconv.ParseUint(held.attrs["streamSeq"], 10, 64)
	if err != nil {
		t.Fatalf("the hand-back line names no stream sequence: %s", held.line)
	}
	holder := r.laneMessage(streamSeq)
	tr.say("the message that needed the whole read: %s", holder.describe())
	r.get(tr, "TESTP's board while no whole read can be made", "/api/v1/projects/TESTP/legion/board")
	r.recordRows(tr, "the rows while no whole read can be made", snapshotP)
	r.proxy.cut(false)
	tr.say("restored the daemon's NATS connection at the proxy")
	good := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotP, "the next whole read once the daemon is reachable",
		func(attrs map[string]string) bool { return attrs["ok"] == "true" })
	r.awaitBoardCard(tr, snapshotP, first, snapshotPhaseHeld, true)
	r.within(snapshotWait, "the rows to record every phase the held message moved", func() (string, bool) {
		rows := r.observations(snapshotP)
		for _, event := range holder.Events {
			for _, change := range event.Changes {
				if change.Field == "phase" && snapshotLatest(rows, event.Issue, "phase") != string(change.New) {
					return fmt.Sprintf("%s phase %s, the message moved it to %s", event.Issue, snapshotLatest(rows, event.Issue, "phase"), change.New), false
				}
			}
		}
		return "every phase the message moved is the newest row", true
	})
	rows := r.recordRows(tr, "the rows after the next whole read", snapshotP)
	if got := snapshotLatest(rows, first, "phase"); got != strconv.Quote(snapshotPhaseHeld) {
		t.Fatalf("after the next whole read the rows hold %s at %s; want held", first, got)
	}
	tr.say("k1 (second part) holds: the read the gap called for is logged with project=%s reason=%s reasons=%s error=%q; the message that held it (%s) moved %s to held, and after the next whole read (reason=%s ok=%s transport=%s) the rows hold that move",
		failed.attrs["project"], failed.attrs["reason"], failed.attrs["reasons"], failed.attrs["error"], holder.describe(), first,
		good.attrs["reason"], good.attrs["ok"], good.attrs["transport"])
}

// k1Silent: a second daemon, for TESTQ, that publishes nothing: TESTQ's board answers not
// configured.
func (r *snapshotRun) k1Silent(tr *snapshotTranscript) {
	t := r.t
	r.need("k1's Dispatch", r.disp != nil)
	mark := r.disp.mark()
	r.testq = r.localDaemon(snapshotQ, 1, "http://"+testport.Refused(t), r.proxy.url())
	r.testq.boot()
	tr.say("TESTQ's daemon of this checkout serves %s; its listener is a port nothing answers, so it publishes nothing", r.testq.d.base)
	path := "/api/v1/projects/TESTQ/legion/board"
	var status int
	var body []byte
	if testwait.Holds(snapshotQuiet, snapshotWaitPoll, func() bool {
		status, body = dispatchAnswerWith(t, r.disp.base, http.MethodGet, path, nil, signedInAsThePerson)
		return status != http.StatusNotFound || snapshotErrorCode(body) != snapshotNotConfigured
	}) {
		t.Fatalf("TESTQ's board answered %d %s while its daemon published nothing; want 404 %s", status, body, snapshotNotConfigured)
	}
	status, body = r.get(tr, "TESTQ's board after watching it for "+snapshotQuiet.String(), path)
	if status != http.StatusNotFound || snapshotErrorCode(body) != snapshotNotConfigured {
		t.Fatalf("TESTQ's board answered %d %s; want 404 %s", status, body, snapshotNotConfigured)
	}
	if setting := r.daemonSetting(tr, "TESTQ's setting", snapshotQ); setting != "null" {
		t.Fatalf("GET /api/v1/projects/TESTQ/legion/daemon answered %s; want null", setting)
	}
	if rows := r.recordRows(tr, "TESTQ's rows", snapshotQ); len(rows) > 0 {
		t.Fatalf("Dispatch holds %d rows of TESTQ, whose daemon published nothing", len(rows))
	}
	r.logExcerpt(tr, mark, snapshotWholeReadLine, snapshotQ)
	if messages := r.laneMessages(snapshotQ, 0); len(messages) > 0 {
		t.Fatalf("TESTQ's state lane holds %d messages: %s", len(messages), messages[0].describe())
	}
	tr.say("k1 (third part) holds: TESTQ's daemon published nothing, and TESTQ's board answers 404 %s", snapshotNotConfigured)
	r.testq.stop()
	r.testq = nil
}

// ---- k2 -----------------------------------------------------------------------------------------

// k2Moved: TESTP's daemon restarted at another port, nothing written to Dispatch; a whole read
// forced by a sequence gap; one more move. The board shows it, GET daemon answers null, and the
// forced read's line names the transport snapshot, TESTP, and the restarted daemon's store and run.
func (r *snapshotRun) k2Moved(tr *snapshotTranscript) {
	t := r.t
	r.need("TESTP's daemon and its two issues", r.testp != nil && r.issues["p1"].Key != "" && r.issues["p2"].Key != "")
	first, second := r.issues["p1"].Key, r.issues["p2"].Key
	before := r.testp.d.state().Daemon
	oldBase := r.testp.d.base
	r.testp.stop()
	rebindHeldPorts(r.top, &r.testp.cfg)
	r.testp.boot()
	after := r.testp.d.state().Daemon
	tr.say("restarted TESTP's daemon at %s (it served %s): run %s became %s, store %s; nothing was written to Dispatch", r.testp.d.base, oldBase, before.StateRun, after.StateRun, after.StateID)
	// The restarted daemon's boot event follows its store's last event, so it calls for no whole
	// read: Dispatch applies it as an event, and its cursor follows the new run from then on.
	r.within(snapshotWait, "Dispatch's cursor of TESTP to follow the restarted daemon's run", func() (string, bool) {
		run := r.cursorRun(snapshotP)
		return run, run == after.StateRun
	})
	r.cursorRow(tr, "Dispatch's cursor of TESTP after the restart", snapshotP)
	r.disp.halt()
	end := r.laneEnd(snapshotP)
	r.move(tr, r.testp, "release", second)
	r.drop(tr, snapshotP, second, snapshotPhasePlanning, end)
	mark := r.disp.mark()
	r.disp.begin()
	r.move(tr, r.testp, "release", first)
	forced := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotP, "the whole read the sequence gap forced", func(attrs map[string]string) bool {
		return attrs["ok"] == "true" && strings.Contains(attrs["reason"]+" "+attrs["reasons"], "gap")
	})
	r.awaitBoardCard(tr, snapshotP, first, snapshotPhasePlanning, true)
	if setting := r.daemonSetting(tr, "TESTP's setting after the restart", snapshotP); setting != "null" {
		t.Fatalf("GET /api/v1/projects/TESTP/legion/daemon answered %s; want null", setting)
	}
	if row := r.settingRow(tr, snapshotP); row != "" {
		t.Fatalf("Dispatch holds a legion_settings row of TESTP: %s", row)
	}
	r.recordRows(tr, "the rows after the move", snapshotP)
	if forced.attrs["transport"] != "snapshot" || forced.attrs["project"] != snapshotP ||
		forced.attrs["stateId"] != after.StateID || forced.attrs["stateRun"] != after.StateRun {
		t.Fatalf("the forced read's line = %s; want transport snapshot, project TESTP, stateId %s and stateRun %s", forced.line, after.StateID, after.StateRun)
	}
	tr.say("k2 holds: the board shows %s at planning, moved after the restart; GET daemon answers null; the forced read's line names transport=%s project=%s stateId=%s stateRun=%s, the restarted daemon's store and run",
		first, forced.attrs["transport"], forced.attrs["project"], forced.attrs["stateId"], forced.attrs["stateRun"])
}

// ---- k5 -----------------------------------------------------------------------------------------

// k5Upgrades: TESTR's issue moved across both releases, from Dispatch and daemon of the base commit
// with a hand-written setting to both of this checkout, every move kept in order; then PUT and
// DELETE, and the route's documentation.
func (r *snapshotRun) k5Upgrades(tr *snapshotTranscript) {
	t := r.t
	address := r.k5Base(tr)
	key := r.issues["r1"].Key

	mark := r.disp.mark()
	r.disp.restartAs(snapshotBuildHead)
	tr.say("replaced Dispatch with this checkout's build over the same database and port; TESTR's daemon stays on the base build")
	addressRead := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotR, "the whole read of TESTR's daemon of the base build", func(attrs map[string]string) bool {
		return attrs["ok"] == "true" && attrs["transport"] == "address"
	})
	r.move(tr, r.hosted, "release", key)
	r.awaitPhases(tr, "the rows after the move under Dispatch of this checkout", snapshotR, key, r.moves[key])
	r.awaitBoardCard(tr, snapshotR, key, snapshotPhasePlanning, true)
	if addressRead.attrs["transport"] != "address" {
		t.Fatalf("the whole read of the base daemon = %s; want transport address", addressRead.line)
	}

	r.hosted.stop()
	r.hosted = nil
	tr.say("stopped TESTR's daemon of the base build")
	spec := r.spec
	spec.Envoy = r.listeners[snapshotBuildHead]
	spec.Log = filepath.Join(r.evidence, "daemon-TESTR-head.log")
	r.testr = newSnapshotDaemon(r.top, r.t, "TESTR's daemon of this checkout", spec)
	holdPortAt(r.top, "127.0.0.1", spec.Port)
	r.testr.holdState.Store(true)
	r.testr.boot()
	tr.say("TESTR's daemon of this checkout booted at %s over the same store, its state rows held in its outbox: a daemon's boot reads Dispatch, so it booted while Dispatch ran", r.testr.d.base)
	r.disp.halt()
	end := r.laneEnd(snapshotR)
	r.testr.holdState.Store(false)
	r.move(tr, r.testr, "hold", key)
	r.move(tr, r.testr, "release", key)
	var lane []snapshotLaneMessage
	r.within(time.Minute, "TESTR's state lane to hold the daemon's boot and both moves made while Dispatch is stopped", func() (string, bool) {
		lane = r.laneMessages(snapshotR, end)
		booted, held := -1, -1
		for i, message := range lane {
			switch {
			case message.boots() && booted < 0:
				booted = i
			case message.movesPhase(key, snapshotPhaseHeld) && booted >= 0 && held < 0:
				held = i
			case message.movesPhase(key, snapshotPhasePlanning) && held >= 0:
				return fmt.Sprintf("%d messages", len(lane)), true
			}
		}
		return fmt.Sprintf("%d messages after stream sequence %d", len(lane), end), false
	})
	described := make([]string, len(lane))
	for i, message := range lane {
		described[i] = message.describe()
	}
	tr.block("TESTR's state lane while Dispatch was stopped", strings.Join(described, "\n"))
	mark = r.disp.mark()
	r.disp.begin()
	r.move(tr, r.testr, "hold", key)
	r.awaitPhases(tr, "the rows after both upgrades", snapshotR, key, r.moves[key])
	r.awaitBoardCard(tr, snapshotR, key, snapshotPhaseHeld, true)
	setting := r.within(snapshotWait, "GET /api/v1/projects/TESTR/legion/daemon to answer null once TESTR's daemon runs this checkout's build", func() (string, bool) {
		status, body := dispatchAnswerWith(t, r.disp.base, http.MethodGet, "/api/v1/projects/TESTR/legion/daemon", nil, signedInAsThePerson)
		return fmt.Sprintf("%d %s", status, strings.TrimSpace(string(body))), status == http.StatusOK && strings.TrimSpace(string(body)) == "null"
	})
	r.daemonSetting(tr, "TESTR's setting once its daemon runs this checkout's build", snapshotR)
	r.settingRow(tr, snapshotR)
	reads := r.logExcerpt(tr, mark, snapshotWholeReadLine, snapshotR)
	r.logExcerpt(tr, mark, snapshotRetiredLine, snapshotR)
	if !slices.ContainsFunc(reads, func(line snapshotLogRecord) bool {
		return line.attrs["ok"] == "true" && line.attrs["transport"] == "snapshot"
	}) {
		t.Fatalf("Dispatch logged no good whole read of TESTR by snapshot once its daemon ran this checkout's build")
	}
	tr.say("k5 (upgrades) holds: the rows record %s's moves %v in order, the two made while Dispatch was stopped among them; the base daemon's read named transport=address; GET daemon answers %s and the read of this checkout's daemon names transport=snapshot",
		key, r.moves[key], setting)

	status, body := r.send(tr, "PUT of TESTR's daemon on Dispatch of this checkout", http.MethodPut, "/api/v1/projects/TESTR/legion/daemon", map[string]string{"state_url": address})
	if status != http.StatusOK && status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		t.Fatalf("PUT /api/v1/projects/TESTR/legion/daemon answered %d %s", status, body)
	}
	status, body = r.send(tr, "DELETE of TESTR's daemon", http.MethodDelete, "/api/v1/projects/TESTR/legion/daemon", nil)
	if status != http.StatusNoContent && status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /api/v1/projects/TESTR/legion/daemon answered %d %s", status, body)
	}
	r.get(tr, "TESTR's board after the DELETE", "/api/v1/projects/TESTR/legion/board")
	r.move(tr, r.testr, "release", key)
	r.awaitBoardCard(tr, snapshotR, key, snapshotPhasePlanning, true)
	if row := r.settingRow(tr, snapshotR); row != "" {
		t.Fatalf("after the DELETE Dispatch holds a legion_settings row of TESTR, which nothing wrote since: %s", row)
	}
	r.awaitPhases(tr, "the rows after the move that follows the DELETE", snapshotR, key, r.moves[key])
	r.routeDocumentation(tr)
	tr.say("k5 (override) holds: after the DELETE the next move made TESTR's board answer again with no write; the route's documentation is printed above for the person who records k5 to read")
}

// k5Base is k5's first part, which its negative control makes too: Dispatch and TESTR's daemon of
// the base commit, TESTR's setting written by hand, one issue admitted and moved two phases. It
// answers the address the setting names.
func (r *snapshotRun) k5Base(tr *snapshotTranscript) string {
	t := r.t
	r.startDispatch("k5", snapshotBuildBase)
	scratchProject(t, r.disp.base, snapshotR, snapshotRepo)
	tr.say("Dispatch of the base commit on a database of its own; project %s", snapshotR)
	r.spec = r.daemonSpec(snapshotR, 2, r.listeners[snapshotBuildBase], r.proxy.url(), r.freePort(), filepath.Join(r.evidence, "daemon-TESTR-base.log"))
	r.hosted = startSnapshotHost(r, "TESTR's daemon of the base commit", r.spec)
	address := r.hosted.d.base
	tr.say("TESTR's daemon of the base commit serves %s in the base driver's process, its state through the base listener %s", address, r.spec.Envoy)
	status, body := r.send(tr, "TESTR's setting written by hand", http.MethodPut, "/api/v1/projects/TESTR/legion/daemon", map[string]string{"state_url": address})
	if status != http.StatusOK {
		t.Fatalf("PUT /api/v1/projects/TESTR/legion/daemon answered %d %s", status, body)
	}
	r.daemonSetting(tr, "TESTR's setting", snapshotR)
	r.within(snapshotWait, "TESTR's board to answer 200 from the read of its address", func() (string, bool) {
		status, body := dispatchAnswerWith(t, r.disp.base, http.MethodGet, "/api/v1/projects/TESTR/legion/board", nil, signedInAsThePerson)
		return fmt.Sprintf("%d %s", status, body), status == http.StatusOK
	})
	issue := r.createIssue(tr, "r1", snapshotR, "Archive rotation window")
	r.move(tr, r.hosted, "admit", issue.Key)
	r.move(tr, r.hosted, "hold", issue.Key)
	r.awaitPhases(tr, "the rows under Dispatch and daemon of the base commit", snapshotR, issue.Key, r.moves[issue.Key])
	r.awaitBoardCard(tr, snapshotR, issue.Key, snapshotPhaseHeld, true)
	return address
}

// routeDocumentation prints the PUT and DELETE descriptions of the route in this checkout's OpenAPI
// documents, and the sentence of the source they share, into the transcript for the person who
// records k5 to read; it judges nothing of their wording.
func (r *snapshotRun) routeDocumentation(tr *snapshotTranscript) {
	t := r.t
	documents := []string{
		"packages/contracts/schemas/dispatch-openapi/paths/%2Fapi%2Fv1%2Fprojects%2F%7Bkey%7D%2Flegion%2Fdaemon.json",
		"packages/contracts/schemas/dispatch-openapi-v2/paths/%2Fapi%2Fv2%2Fprojects%2F%7Bkey%7D%2Flegion%2Fdaemon.json",
	}
	for _, document := range documents {
		raw, err := os.ReadFile(filepath.Join(r.headRoot, document))
		if err != nil {
			t.Fatalf("read %s: %v", document, err)
		}
		var operations map[string]struct {
			Description string `json:"description"`
		}
		if err := json.Unmarshal(raw, &operations); err != nil {
			t.Fatalf("decode %s: %v", document, err)
		}
		for _, method := range []string{"put", "delete"} {
			description := operations[method].Description
			tr.block(fmt.Sprintf("%s: %s's description", document, strings.ToUpper(method)), description)
		}
	}
	source := "packages/envoy/internal/dispatch/api/settings_legion.go"
	raw, err := os.ReadFile(filepath.Join(r.headRoot, source))
	if err != nil {
		t.Fatalf("read %s: %v", source, err)
	}
	text := string(raw)
	start := strings.Index(text, "const legionDaemonOverride")
	if start < 0 {
		tr.block(source+": the override the route's descriptions share", "(this checkout's file holds no legionDaemonOverride)")
		return
	}
	end := strings.Index(text[start:], "\n\n")
	if end < 0 {
		end = len(text) - start
	}
	tr.block(source+": the override the route's descriptions share", text[start:start+end])
}

// ---- rollback and the earlier Dispatch ----------------------------------------------------------

// rollbackReads: TESTR's address written again and retired by its daemon's snapshot answer; then
// Dispatch of the base commit, started again over that database, reads TESTR over HTTP at the
// retired address and records the next move.
func (r *snapshotRun) rollbackReads(tr *snapshotTranscript) {
	t := r.t
	r.need("k5's Dispatch and TESTR's daemon of this checkout", r.disp != nil && r.testr != nil && r.issues["r1"].Key != "")
	first := r.issues["r1"].Key
	second := r.createIssue(tr, "r2", snapshotR, "Quota report digest")
	r.move(tr, r.testr, "admit", second.Key)
	r.awaitBoardCard(tr, snapshotR, second.Key, snapshotPhasePlanning, true)
	tr.say("%s is the rig's second issue of TESTR: its move is the message this stage drops", second.Key)
	mark := r.disp.mark()
	status, body := r.send(tr, "TESTR's address written again", http.MethodPut, "/api/v1/projects/TESTR/legion/daemon", map[string]string{"state_url": r.testr.d.base})
	if status != http.StatusOK {
		t.Fatalf("PUT /api/v1/projects/TESTR/legion/daemon answered %d %s", status, body)
	}
	r.awaitRecord(tr, mark, snapshotRetiredLine, snapshotR, "the retirement of TESTR's address", nil)
	if setting := r.daemonSetting(tr, "TESTR's setting once retired", snapshotR); setting != "null" {
		t.Fatalf("GET /api/v1/projects/TESTR/legion/daemon answered %s once the address retired; want null", setting)
	}
	r.settingRow(tr, snapshotR)
	r.disp.halt()
	end := r.laneEnd(snapshotR)
	r.move(tr, r.testr, "hold", second.Key)
	r.drop(tr, snapshotR, second.Key, snapshotPhaseHeld, end)
	mark = r.disp.mark()
	r.disp.as(snapshotBuildBase)
	r.disp.begin()
	tr.say("started Dispatch of the base commit over the database this checkout's Dispatch migrated, in which TESTR's address is retired")
	r.move(tr, r.testr, "hold", first)
	read := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotR, "the base build's whole read of TESTR", func(attrs map[string]string) bool {
		return attrs["ok"] == "true"
	})
	r.awaitBoardCard(tr, snapshotR, first, snapshotPhaseHeld, true)
	rows := r.recordRows(tr, "the rows after the base build's read", snapshotR)
	if got := snapshotLatest(rows, first, "phase"); got != strconv.Quote(snapshotPhaseHeld) {
		t.Fatalf("the base build recorded %s at %s; want held", first, got)
	}
	tr.say("rollback holds: Dispatch of the base commit read TESTR at its retired address over HTTP (%s) and recorded %s's move to held", read.line, first)
}

// earlierTakesSnapshot: a snapshot request published as a newer Dispatch publishes it, which
// TESTR's daemon of this checkout answers; Dispatch of the base commit takes each part, logs its
// decode line, acknowledges it, and applies the next move.
func (r *snapshotRun) earlierTakesSnapshot(tr *snapshotTranscript) {
	t := r.t
	r.need("Dispatch of the base commit and TESTR's daemon of this checkout", r.disp != nil && r.disp.build == snapshotBuildBase && r.testr != nil)
	key := r.issues["r1"].Key
	end := r.laneEnd(snapshotR)
	mark := r.disp.mark()
	request := uuid.NewString()
	r.publishSnapshotRequest(tr, snapshotR, request)
	var parts []snapshotLaneMessage
	r.within(time.Minute, "TESTR's daemon to answer the snapshot request on its state lane", func() (string, bool) {
		parts = parts[:0]
		for _, message := range r.laneMessages(snapshotR, end) {
			if message.Snapshot != nil && message.Snapshot.RequestID == request {
				parts = append(parts, message)
			}
		}
		if len(parts) == 0 {
			return "no part", false
		}
		last := parts[len(parts)-1].Snapshot
		return fmt.Sprintf("%d parts", len(parts)), last.Error != "" || (last.Part > 0 && last.Part == last.Parts)
	})
	described := make([]string, len(parts))
	for i, part := range parts {
		described[i] = part.describe()
	}
	tr.block("the daemon's answer on TESTR's state lane", strings.Join(described, "\n"))
	subject := snapshotLane(t, snapshotR)
	var decoded []snapshotLogRecord
	r.within(time.Minute, "Dispatch of the base commit to log a decode line for each part", func() (string, bool) {
		decoded = decoded[:0]
		for _, line := range r.disp.records(mark, snapshotDecodeLine, "") {
			if line.attrs["subject"] == subject {
				decoded = append(decoded, line)
			}
		}
		return fmt.Sprintf("%d decode lines for %d parts", len(decoded), len(parts)), len(decoded) >= len(parts)
	})
	lines := make([]string, len(decoded))
	for i, line := range decoded {
		lines[i] = line.line
	}
	tr.block("Dispatch of the base commit's decode lines", strings.Join(lines, "\n"))
	last := parts[len(parts)-1].StreamSeq
	floor := r.within(time.Minute, "Dispatch's Legion durable to acknowledge every part", func() (string, bool) {
		consumer, err := r.admin.PushConsumer(t.Context(), snapshotStream, snapshotIntakeDurable)
		if err != nil {
			return err.Error(), false
		}
		info, err := consumer.Info(t.Context())
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("ack floor at stream sequence %d, %d pending acknowledgement", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream >= last
	})
	tr.say("the durable %s: %s; the last part is stream sequence %d", snapshotIntakeDurable, floor, last)
	r.move(tr, r.testr, "release", key)
	r.awaitBoardCard(tr, snapshotR, key, snapshotPhasePlanning, true)
	rows := r.recordRows(tr, "the rows after the next move", snapshotR)
	if got := snapshotLatest(rows, key, "phase"); got != strconv.Quote(snapshotPhasePlanning) {
		t.Fatalf("Dispatch of the base commit recorded %s at %s; want planning", key, got)
	}
	tr.say("earlierDispatch holds: Dispatch of the base commit logged %d decode lines for the %d parts, acknowledged them, and applied %s's next move", len(decoded), len(parts), key)
}

// publishSnapshotRequest publishes a snapshot request for project on Dispatch's lane, as a newer
// Dispatch publishes one: an Envoy envelope of source dispatch whose ids are the request id, under
// that id as the stream's message id.
func (r *snapshotRun) publishSnapshotRequest(tr *snapshotTranscript, project, request string) {
	t := r.t
	now := time.Now().UTC()
	subject := "notifications.dispatch.project." + project + ".legion_state.requested"
	payload, err := json.Marshal(map[string]string{"project": project, "requestId": request, "requestedAt": now.Format(time.RFC3339Nano)})
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(map[string]any{
		"event_id": request, "source": "dispatch", "source_event_id": request, "topic": subject,
		"dedupe_key": request, "issued_at": now.UnixMilli(), "payload_summary": project + " legion_state.requested",
		"payload": string(payload), "trace_id": request,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.admin.Publish(t.Context(), subject, envelope, jetstream.WithMsgID(request)); err != nil {
		t.Fatalf("publish the snapshot request on %s: %v", subject, err)
	}
	tr.say("published a snapshot request %s for %s on %s, as a newer Dispatch publishes one", request, project, subject)
}
