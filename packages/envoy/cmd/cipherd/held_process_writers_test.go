//go:build heldreadsprocess

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const heldPersonPodAccount = "system:serviceaccount:held-proof:person"

type heldStored struct {
	ID                                  string `json:"request_id"`
	State                               string `json:"state"`
	Enrollment                          string `json:"enrollment_id"`
	Grant, Record, Approver, By, Detail *string
	Lifetime                            int `json:"lifetime_seconds"`
	DecidedAt, JudgeUntil               *time.Time
	Audits, Events                      int
}

func heldStoredRows(t *testing.T, ctx context.Context, db *pgx.Conn, ids []string) []heldStored {
	t.Helper()
	rows, err := db.Query(ctx, `select r.id::text, r.state, r.enrollment_id::text, g.id::text, r.record_id,
		cr.approver, r.decided_by, r.decision_detail, r.lifetime_seconds, r.decided_at, r.judge_until,
		(select count(*) from audit a where a.request_id=r.id),
		(select count(*) from credential_request_events e where e.record_id=r.record_id)
		from requests r left join grants g on g.request_id=r.id and g.revoked_at is null
		left join credential_requests cr on cr.id=r.record_id where r.id=any($1::uuid[]) order by r.id`, ids)
	if err != nil {
		t.Fatal("cannot read independent request/audit/event snapshot")
	}
	defer rows.Close()
	var result []heldStored
	for rows.Next() {
		var row heldStored
		if rows.Scan(&row.ID, &row.State, &row.Enrollment, &row.Grant, &row.Record, &row.Approver, &row.By, &row.Detail,
			&row.Lifetime, &row.DecidedAt, &row.JudgeUntil, &row.Audits, &row.Events) != nil {
			t.Fatal("cannot decode independent request/audit/event snapshot")
		}
		result = append(result, row)
	}
	if rows.Err() != nil || len(result) != len(ids) {
		t.Fatal("independent request snapshot is incomplete")
	}
	return result
}

func heldSQL(t *testing.T, ctx context.Context, db *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(ctx, sql, args...); err != nil {
		t.Fatal("owned fixture SQL did not complete (statement and parameters are not logged)")
	}
}

func heldLaunch(act func() heldAnswer) <-chan heldAnswer {
	result := make(chan heldAnswer, 1)
	go func() {
		answer := heldAnswer{}
		defer func() { result <- answer }()
		answer = act()
	}()
	return result
}

func heldBefore(t *testing.T, ctx context.Context, answer <-chan heldAnswer, by time.Time) (heldAnswer, bool) {
	t.Helper()
	// Evidence persistence can outlast the bound after an on-time response arrived.
	// Judge the recorded completion, not select's choice between two ready cases.
	select {
	case got := <-answer:
		return got, got.Complete && !got.At.After(by)
	default:
	}
	timer := time.NewTimer(max(0, time.Until(by)))
	defer timer.Stop()
	select {
	case got := <-answer:
		return got, got.Complete && !got.At.After(by)
	case <-timer.C:
		select {
		case got := <-answer:
			return got, got.Complete && !got.At.After(by)
		default:
			return heldAnswer{}, false
		}
	case <-ctx.Done():
		t.Fatal("UNKNOWN: held response observation ended before its bound")
		return heldAnswer{}, false
	}
}

func heldRequireResponse(t *testing.T, answer heldAnswer) {
	t.Helper()
	if !answer.Complete || answer.Status >= http.StatusInternalServerError {
		t.Fatal("UNKNOWN: original held response failed outside its measured assertion")
	}
}

func heldMatchesStored(answer heldAnswer, row heldStored, snapshot *heldStatusSnapshot, public string) bool {
	if !heldMatchesStatus(answer, snapshot, public) || snapshot.ID != row.ID || answer.State != row.State ||
		!reflect.DeepEqual(answer.GrantID, row.Grant) || !reflect.DeepEqual(answer.RecordID, row.Record) ||
		!reflect.DeepEqual(answer.Approver, row.Approver) || answer.Lifetime != row.Lifetime ||
		!heldTimesEqual(answer.DecidedAt, row.DecidedAt) || !reflect.DeepEqual(answer.Detail, row.Detail) ||
		!heldTimesEqual(snapshot.JudgeUntil, row.JudgeUntil) {
		return false
	}
	if row.By == nil || row.DecidedAt == nil {
		if answer.Decision != nil {
			return false
		}
	} else if answer.Decision == nil || answer.Decision.By != *row.By || !answer.Decision.At.Equal(*row.DecidedAt) {
		return false
	}
	return true
}

func heldTimesEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func heldWriter(t *testing.T, root, inputs, name string, e *heldEvidence) {
	t.Helper()
	ctx, cancel := heldContext(t)
	defer cancel()
	s := heldStartStack(t, root, inputs, e)
	prefix := "writer/" + name + "/"
	process := s.writer
	var model *heldModelGate
	judged := strings.HasPrefix(name, "judge_") || name == "rollback_judge_handover"
	if judged {
		text := "not a structured verdict"
		if name == "judge_approve" || name == "judge_unknown" {
			text = `{"verdict":"grant","reason":"synthetic proof permits it"}`
		} else if name == "judge_deny" {
			text = `{"verdict":"deny","reason":"synthetic proof refuses it"}`
		}
		process, model = s.judge(t, text)
	}
	claim := ""
	if name == "adoption_same_owner" || name == "handover_same_owner" {
		claim = "held-proof-claim"
	}
	sessionName := "held-proof-" + uuid.NewString()
	var session heldProofSession
	if strings.HasPrefix(name, "resolved_person_pod_owner_") {
		session = heldEnrollPerson(t, process, s.personLauncher(t, process), "person-before", sessionName)
		mapping := "ada@example.com"
		if strings.HasSuffix(name, "_unmapped") {
			mapping = ""
		} else if strings.HasSuffix(name, "_remapped") {
			mapping = "another@example.com"
		}
		override := ""
		if mapping != "" {
			override = mapping + "=" + heldPersonPodAccount
		}
		if !heldStop(t, s.receiver.Process, false) {
			e.cleanupFailed = true
		}
		ownerSettings := map[string]string{"BROKER_POD_OPERATORS": override,
			"BROKER_SERVICE_LOGINS": s.env["BROKER_SERVICE_LOGINS"] + " held-person=" + heldPersonPodAccount}
		s.receiver = s.peer(t, "resolved-owner-receiver", s.receiverDB, ownerSettings)
		s.receiverDB = s.receiver.proxy
		process = s.peer(t, "resolved-owner-writer", s.writerDB, ownerSettings)
	} else {
		session = s.session(t, process, "held-initial", sessionName, claim)
	}
	secret := "HELD_HUMAN"
	if judged {
		secret = "HELD_JUDGED"
	}
	var asked heldAnswer
	var reusedGrant *string
	if name == "broker_moved" || name == "broker_moved_reused_grant" {
		if name == "broker_moved_reused_grant" {
			grant := s.ask(t, process, session, "HELD_HUMAN")
			page := heldPageDecision(t, process, *grant.RecordID, true)()
			if !page.Complete || page.Status != http.StatusSeeOther {
				t.Fatal("broker-move live-grant fixture was not approved through the real page")
			}
			current := heldSignedCall(t, process, session, http.MethodGet, "/v1/requests/"+grant.RequestID, nil, false)()
			if !current.Complete || current.State != "granted" || current.GrantID == nil {
				t.Fatal("broker-move fixture has no actual live grant")
			}
			reusedGrant = current.GrantID
		}
		old := s.peer(t, "previous-public-url", s.writerDB, map[string]string{"BROKER_PUBLIC_URL": "http://127.0.0.1:1"})
		if name == "broker_moved_reused_grant" {
			asked = s.ask(t, old, session, "HELD_HUMAN", "HELD_SHARED")
		} else {
			asked = s.ask(t, old, session, "HELD_HUMAN")
		}
	} else {
		asked = s.ask(t, process, session, secret)
	}
	if asked.State != "pending" {
		t.Fatal("required writer fixture is not pending")
	}
	if model != nil {
		heldReceive(t, ctx, "the actual judge's canonical model-provider request", model.entered)
	}
	ids := []string{asked.RequestID}
	if name == "batch_1000" {
		st, err := store.Open(ctx, s.databaseURL)
		if err != nil {
			t.Fatal("cannot open batch fixture store")
		}
		storetest.ClonePendingRecords(t, st, *asked.RecordID, 1000)
		st.Close()
		rows, err := s.db.Query(ctx, `select id::text from requests where state='pending' order by id`)
		if err != nil {
			t.Fatal("cannot read batch fixture identities")
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(ids) != 1000 {
			t.Fatal("batch fixture did not contain exactly 1000 request identities")
		}
	}
	terminal := name == "already_terminal" || name == "adoption_terminal" || name == "judge_terminal"
	var terminalReplay func() heldAnswer
	if terminal {
		if judged {
			answer := heldSignedCall(t, s.writer, session, http.MethodPost, "/v1/requests/"+asked.RequestID+"/cancel", nil, false)()
			if !answer.Complete || answer.Status != http.StatusOK {
				t.Fatal("terminal judge fixture was not cancelled through the real broker")
			}
			heldSQL(t, ctx, s.db, `update requests set judge_until=now()+interval '10 minutes' where id=$1`, asked.RequestID)
		} else {
			first := heldPageDecision(t, process, *asked.RecordID, name == "adoption_terminal")
			if name == "already_terminal" {
				terminalReplay = heldPageDecision(t, process, *asked.RecordID, false)
			}
			answer := first()
			if !answer.Complete || answer.Status != http.StatusSeeOther {
				t.Fatal("terminal fixture was not decided through the real approval page")
			}
		}
	}
	if name == "judge_no_hold" {
		heldSQL(t, ctx, s.db, `update requests set judge_until=null where id=$1`, asked.RequestID)
	}
	if name == "judge_lapsed_hold" {
		heldSQL(t, ctx, s.db, `update requests set judge_until=now()-interval '1 minute' where id=$1`, asked.RequestID)
	}
	_ = s.notes.drain(t, ctx, s.db)
	reads := map[string]<-chan heldAnswer{}
	var immediate map[string]heldAnswer
	if terminal {
		immediate = map[string]heldAnswer{}
	}
	var pageAction func() heldAnswer
	if name == "approve" || name == "deny" || name == "rollback_decision" {
		pageAction = heldPageDecision(t, process, *asked.RecordID, name != "deny")
	}
	// Finish every peer's boot before starting the measured requests. The real
	// boot sweep is paused at its first enrollment selector, on its own proxy.
	// All other sweepers stop at that same read if their next normal tick arrives;
	// no SQL write is dropped, and all gates are released after this observation.
	for _, peer := range s.processes {
		pause := peer.proxy.armSweep()
		defer pause.open()
	}
	var bootSweep *heldPGGate
	if slices.Contains([]string{"zero_rows", "expiry", "batch_1000", "signin_off", "enrollment_lease", "enrollment_carry"}, name) {
		proxy := heldDatabaseProxy(t, ctx, s.databaseURL)
		bootSweep = proxy.armSweep()
		defer bootSweep.open()
		overrides := map[string]string{}
		if name == "signin_off" {
			for _, setting := range signInOffEnv() {
				key, value, _ := strings.Cut(setting, "=")
				overrides[key] = value
			}
			overrides["BROKER_SWEEP_SECONDS"] = "60"
		}
		process = s.peer(t, "staged-boot-writer", proxy, overrides)
		heldReceive(t, ctx, "intended process's first real sweep selector", bootSweep.entered)
	}
	starts := make(map[string]time.Time, len(ids))
	wait := 20
	for _, id := range ids {
		starts[id] = time.Now()
		read, _ := heldStartRead(t, s.receiver, session, id, wait)
		reads[id] = read
		if terminal {
			immediate[id] = heldReceive(t, ctx, "the terminal initial response", read)
		}
	}
	heldAwait(t, ctx, "every process-pinned initial request-row snapshot", func() bool {
		for _, id := range ids {
			rows := s.receiverDB.count(id)
			if len(rows) == 0 || rows[0].Done.IsZero() {
				return false
			}
		}
		return true
	})
	for _, id := range ids {
		if !terminal {
			select {
			case <-reads[id]:
				t.Fatal("held request answered before the actual writer operation")
			default:
			}
		}
	}
	recordStarted := func() {
		e.row(t, prefix+"started", "PASS", map[string]any{"request_ids": ids, "receiver_pid": s.receiver.pid,
			"writer_pid": process.pid, "client_started_at": starts, "wait_seconds": wait, "boot_sweep": gateSnapshot(bootSweep),
			"shared_database": true, "signing": "query-free path; receiver-pinned ciphertest transport",
			"project_access": "unset", "aws_receiver_endpoint_distinct": s.writerStand.URL() != s.receiverStand.URL()})
	}

	// Prepare deadlines, carry facts and ownership fixtures only after the real held
	// request authenticated. None of these updates substitutes for an ending writer.
	nonwake := terminal || slices.Contains([]string{"zero_rows", "judge_unknown", "judge_no_hold", "judge_lapsed_hold", "enrollment_dormant", "adoption_same_owner", "handover_same_owner", "resolved_person_pod_owner_mapped"}, name) || strings.HasPrefix(name, "rollback_")
	wantForbidden := name == "adoption_changed_owner" || name == "resolved_person_pod_owner_unmapped" || name == "resolved_person_pod_owner_remapped"
	if strings.HasPrefix(name, "enrollment_") && name != "enrollment_carry" && name != "enrollment_dormant" || name == "credential_revoke" || name == "rollback_enrollment_end" {
		heldSQL(t, ctx, s.db, `update enrollments set session_id=null, carry_principal=null where id=$1`, session.id)
	}
	if name == "enrollment_lease" || name == "enrollment_conflict" {
		heldSQL(t, ctx, s.db, `update enrollments set lease_expires_at=now()-interval '1 hour' where id=$1`, session.id)
	}
	if name == "enrollment_carry" || strings.HasPrefix(name, "adoption_") || name == "rollback_adoption" || strings.HasPrefix(name, "resolved_person_pod_owner_") {
		answer := heldSignedCall(t, process, session, http.MethodDelete, "/v1/enrollments/"+session.id, nil, true)()
		if !answer.Complete || answer.Status != http.StatusNoContent {
			t.Fatal("real launcher did not put the predecessor into carry")
		}
		if notes := s.notes.drain(t, ctx, s.db); len(notes) != 0 {
			t.Fatal("predecessor carry unexpectedly emitted an ending hint")
		}
	}
	if name == "enrollment_carry" {
		heldSQL(t, ctx, s.db, `update enrollments set dormant_since=now()-interval '2 days' where id=$1`, session.id)
	}
	if strings.HasPrefix(name, "resolved_person_pod_owner_") {
		heldSQL(t, ctx, s.db, `update enrollments set kind='pod', subject=$2 where id=$1`, session.id, heldPersonPodAccount)
	}
	if name == "handover_same_owner" {
		_ = s.enroll(t, process, session, "held-successor", "held-next-session", claim)
	}
	var action func() heldAnswer
	switch {
	case name == "approve" || name == "deny" || name == "rollback_decision":
		action = pageAction
	case name == "cancel":
		action = heldSignedCall(t, process, session, http.MethodPost, "/v1/requests/"+asked.RequestID+"/cancel", nil, false)
	case name == "already_terminal":
		action = terminalReplay
	case bootSweep != nil:
		action = func() heldAnswer {
			if name == "expiry" || name == "batch_1000" {
				heldSQL(t, ctx, s.db, `update requests set pending_expires_at=now()-interval '1 minute' where id=any($1::uuid[])`, ids)
			}
			bootSweep.open()
			if name == "zero_rows" {
				process.proxy.awaitSweep(t, ctx)
			}
			return heldAnswer{Complete: true, Status: http.StatusOK, At: time.Now()}
		}
	case strings.HasPrefix(name, "judge_") || name == "rollback_judge_handover":
		action = func() heldAnswer {
			model.once.Do(func() { close(model.release) })
			return heldAnswer{Complete: true, Status: http.StatusOK, At: time.Now()}
		}
	case name == "broker_moved" || name == "broker_moved_reused_grant":
		action = func() heldAnswer { return s.ask(t, process, session, "HELD_HUMAN") }
	case name == "credential_revoke":
		token, err := os.ReadFile(filepath.Join(s.exports["DEV_BROKER_DIR"], "account-token"))
		if err != nil {
			t.Fatal("missing canonical API account token")
		}
		action = heldCall(t, process, http.MethodPost, "/v1/launcher-credentials/"+session.launcherID+"/revoke-by-approver",
			map[string]string{"Authorization": "Bearer " + strings.TrimSpace(string(token))}, map[string]string{"approver": "ada@example.com"})
	case strings.HasPrefix(name, "adoption_") || name == "rollback_adoption" || name == "enrollment_conflict":
		action = func() heldAnswer {
			runtime, nextSession := "held-successor", sessionName
			if name == "enrollment_conflict" {
				runtime, nextSession = session.runtime, ""
			}
			if name == "adoption_same_owner" {
				nextSession = "held-next-session"
			}
			return heldEnrollAnswer(t, s, process, session, runtime, nextSession, claim)
		}
	case strings.HasPrefix(name, "resolved_person_pod_owner_"):
		action = func() heldAnswer {
			_ = heldEnrollPerson(t, process, session, "person-after", sessionName)
			return heldAnswer{Complete: true, Status: http.StatusCreated, At: time.Now()}
		}
	default:
		action = heldSignedCall(t, process, session, http.MethodDelete, "/v1/enrollments/"+session.id, nil, true)
	}
	rollback := strings.HasPrefix(name, "rollback_")
	if rollback {
		heldSQL(t, ctx, s.db, `create function held_refuse_commit() returns trigger language plpgsql as $$
		begin raise exception 'held proof deferred commit refusal'; end $$;
		create constraint trigger held_refuse_commit after insert on audit deferrable initially deferred
		for each row execute function held_refuse_commit()`)
	}
	before := heldStoredRows(t, ctx, s.db, ids)
	priorIndex := make(map[string]int, len(before))
	for index, row := range before {
		priorIndex[row.ID] = index
	}
	_ = s.notes.drain(t, ctx, s.db)
	if name == "judge_unknown" {
		recordStarted()
		heldUnknownJudge(t, ctx, s, process, action, ids, reads, starts, wait, before, prefix, e)
		return
	}
	gateExpected := name != "zero_rows" && name != "already_terminal"
	var gate *heldPGGate
	if gateExpected {
		gate = process.proxy.armCommit()
		defer gate.open()
	}
	early := map[string]heldAnswer{}
	zeroBefore := process.proxy.zeroRowCount()
	finished := heldLaunch(action)
	atomic := false
	commitAt := time.Now()
	var operation heldAnswer
	var afterOperation []heldStored
	if gate != nil {
		heldReceive(t, ctx, "actual writer's pre-COMMIT gate", gate.entered)
		precommit := heldStoredRows(t, ctx, s.db, ids)
		notes := s.notes.drain(t, ctx, s.db)
		atomic = reflect.DeepEqual(before, precommit) && len(notes) == 0
		if !terminal {
			for _, id := range ids {
				select {
				case answer := <-reads[id]:
					early[id] = answer
					atomic = false
				default:
				}
			}
		}
		gate.open()
		commitAt = time.Now()
		heldReceive(t, ctx, "actual PostgreSQL COMMIT completion", gate.done)
		commit := gate.snapshot()
		commitAt = commit.Released
		atomic = atomic && (commit.Committed != rollback)
		operation = heldReceive(t, ctx, "actual writer operation completion", finished)
	} else {
		operation = heldReceive(t, ctx, "actual no-change operation completion", finished)
		afterOperation = heldStoredRows(t, ctx, s.db, ids)
		atomic = reflect.DeepEqual(before, afterOperation)
		if terminal {
			atomic = atomic && operation.Status == http.StatusSeeOther
		} else {
			atomic = atomic && operation.Status == http.StatusOK
		}
	}
	if !operation.Complete {
		t.Fatal("UNKNOWN: actual writer did not finish its API/boot operation")
	}
	answers := early
	woke := len(early) == 0
	if !nonwake {
		// Collect every original reply before any post-COMMIT query or evidence write,
		// so this driver's own work does not compete with the client completions it
		// measures. Each recorded completion is judged against the same bound; no timer
		// can race a reply whose completion the client already recorded.
		bound := commitAt.Add(time.Second)
		for _, id := range ids {
			if _, done := answers[id]; done {
				continue
			}
			answer := heldReceive(t, ctx, "original held HTTP completion", reads[id])
			answers[id] = answer
			woke = woke && answer.Complete && !answer.At.After(bound)
		}
	}
	if afterOperation == nil {
		afterOperation = heldStoredRows(t, ctx, s.db, ids)
	}
	if name == "zero_rows" {
		zeroAfter := process.proxy.zeroRows()
		if len(zeroAfter) <= zeroBefore {
			t.Fatal("UNKNOWN: intended process executed no zero-row request writer")
		}
		for _, write := range zeroAfter[zeroBefore:] {
			atomic = atomic && write.PID != 0 && write.Rows == 0 && !write.At.Before(starts[ids[0]]) && !write.At.After(operation.At)
		}
	}
	recordStarted()
	notes := s.notes.drain(t, ctx, s.db)
	atomic = atomic && (gate != nil || len(notes) == 0)
	wanted := slices.Clone(ids)
	if nonwake {
		wanted = nil
	}
	var payloads []string
	attributed := true
	for _, note := range notes {
		payloads = append(payloads, note.ID)
		if gate != nil && note.PID != gate.snapshot().PID {
			attributed = false
		}
	}
	slices.Sort(payloads)
	slices.Sort(wanted)
	e.judge(t, prefix+"atomicity", atomic, map[string]any{"before": before, "after_operation": afterOperation,
		"commit": gateSnapshot(gate), "rollback_expected": rollback, "writer_pid": process.pid, "zero_row_updates": process.proxy.zeroRows()[zeroBefore:]})
	e.judge(t, prefix+"notifications", slices.Equal(payloads, wanted) && attributed, map[string]any{"committed": notes, "expected_ids": wanted, "writer_backend_attributed": attributed})
	if nonwake {
		for _, id := range ids {
			if terminal {
				answers[id] = immediate[id]
				snapshots := heldResponseReads(t, s.receiverDB, id, starts[id], immediate[id])
				woke = woke && !immediate[id].At.Before(starts[id]) && !immediate[id].At.After(starts[id].Add(time.Second)) &&
					heldMatchesStored(immediate[id], before[priorIndex[id]], snapshots[len(snapshots)-1].Status, s.receiver.public)
				continue
			}
			// The independent LISTEN marker has drained the real commit. With no
			// hint, the still-pending read keeps its original deadline and cadence.
			select {
			case got := <-reads[id]:
				answers[id] = got
				woke = false
			default:
			}
		}
	}
	for _, id := range ids {
		if _, done := answers[id]; !done {
			answers[id] = heldReceive(t, ctx, "original held HTTP completion", reads[id])
		}
	}
	if nonwake && !terminal {
		for _, id := range ids {
			woke = woke && heldRetainsDeadline(answers[id], starts[id], s.receiverDB.count(id)[0].At, wait)
		}
	}
	e.judge(t, prefix+"wake", woke, map[string]any{"bound_ms": 1000, "commit": commitAt, "nonwake": nonwake,
		"terminal_immediate": terminal, "client_started_at": starts, "wait_seconds": wait, "answers": answers})
	after := heldStoredRows(t, ctx, s.db, ids)
	responseOK, budgetOK := true, true
	finalReads := make(map[string]heldPGRead, len(ids))
	if name == "broker_moved_reused_grant" {
		responseOK = operation.State == "granted" && reusedGrant != nil && reflect.DeepEqual(operation.GrantID, reusedGrant)
	}
	for _, row := range after {
		answer := answers[row.ID]
		heldRequireResponse(t, answer)
		snapshots := heldResponseReads(t, s.receiverDB, row.ID, starts[row.ID], answer)
		final := snapshots[len(snapshots)-1]
		finalReads[row.ID] = final
		expectedState := before[priorIndex[row.ID]].State
		switch name {
		case "approve", "judge_approve":
			expectedState = "granted"
		case "deny", "judge_deny", "signin_off":
			expectedState = "denied"
		case "expiry", "batch_1000":
			expectedState = "expired"
		case "cancel", "broker_moved", "broker_moved_reused_grant", "enrollment_end", "enrollment_lease", "enrollment_carry", "enrollment_conflict", "credential_revoke":
			expectedState = "cancelled"
		}
		responseOK = responseOK && row.State == expectedState
		if name == "judge_handover" {
			responseOK = responseOK && !final.Status.Judging && row.JudgeUntil == nil
		}
		if strings.HasPrefix(name, "adoption_") || name == "handover_same_owner" || strings.HasPrefix(name, "resolved_person_pod_owner_") {
			prior := before[priorIndex[row.ID]]
			responseOK = responseOK && row.Enrollment != prior.Enrollment
		}
		if wantForbidden {
			responseOK = responseOK && answer.Complete && answer.Status == http.StatusForbidden && answer.Code == "NOT_YOURS"
		} else {
			// A terminal request's answer arrived before the before rows were read and before the
			// writer started, so its Status read saw the before row, as the wake row also judges.
			// The writer may still change that row (judge_terminal clears a stale deadline);
			// row.State above holds the stored row after it.
			answered := row
			if terminal {
				answered = before[priorIndex[row.ID]]
			}
			responseOK = responseOK && heldMatchesStored(answer, answered, final.Status, s.receiver.public)
		}
		rows := s.receiverDB.count(row.ID)
		budgetOK = budgetOK && len(rows) <= wait/5+2
		for _, read := range rows {
			if read.Failed || read.Done.IsZero() {
				t.Fatal("UNKNOWN: request-row execution did not complete successfully")
			}
			budgetOK = budgetOK && !read.Secret
		}
		if rollback {
			prior := before[priorIndex[row.ID]]
			responseOK = responseOK && reflect.DeepEqual(prior, row)
		}
	}
	e.judge(t, prefix+"response", responseOK, map[string]any{"answers": answers, "stored": after,
		"final_status_reads": finalReads, "writer_status": operation.Status})
	e.judge(t, prefix+"budget", budgetOK, map[string]any{"wait_seconds": wait, "budget_per_id": wait/5 + 2, "request_row_statements": heldReadCounts(s.receiverDB, ids)})
}

func gateSnapshot(gate *heldPGGate) any {
	if gate == nil {
		return nil
	}
	return gate.snapshot()
}

func heldReadCounts(proxy *heldPGProxy, ids []string) map[string]int {
	result := make(map[string]int, len(ids))
	for _, id := range ids {
		result[id] = len(proxy.count(id))
	}
	return result
}

func heldEnrollAnswer(t *testing.T, s *heldStack, process *heldProcess, by heldProofSession, runtime, session, claim string) heldAnswer {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	thumb, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal("cannot thumbprint successor key")
	}
	token, err := os.ReadFile(filepath.Join(s.exports["DEV_BROKER_DIR"], "pod-token"))
	if err != nil {
		t.Fatal("missing canonical pod issuer input")
	}
	body := map[string]any{"kind": "pod", "runtime_id": s.exports["DEV_BROKER_POD_UID"], "slot": runtime,
		"thumbprint": thumb, "pod_token": strings.TrimSpace(string(token))}
	if session != "" {
		body["session_id"] = session
	}
	if claim != "" {
		body["claim"] = claim
	}
	return heldSignedCall(t, process, by, http.MethodPost, "/v1/enrollments", body, true)()
}

func heldEnrollPerson(t *testing.T, process *heldProcess, by heldProofSession, runtime, session string) heldProofSession {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	thumb, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal("cannot thumbprint person-session key")
	}
	status, raw := process.client.Launcher(t, by.launcherKey, by.launcherID, http.MethodPost, "/v1/enrollments",
		map[string]any{"kind": "session", "runtime_id": runtime, "session_id": session, "thumbprint": thumb})
	var reply struct {
		ID string `json:"enrollment_id"`
	}
	if status != http.StatusCreated || json.Unmarshal(raw, &reply) != nil || reply.ID == "" {
		t.Fatal("real person-session fixture enrollment did not finish")
	}
	return heldProofSession{id: reply.ID, key: key, runtime: runtime, launcherID: by.launcherID, launcherKey: by.launcherKey}
}

// The original approval's connection is lost to its client immediately before COMMIT,
// while the observer retains that real transaction's row lock. The real judge's landing
// read times out, writes applied-unknown on another connection, and must not clear/wake
// the hold. Only then is the abandoned approval connection closed and rolled back.
func heldUnknownJudge(t *testing.T, ctx context.Context, s *heldStack, process *heldProcess, action func() heldAnswer, ids []string,
	reads map[string]<-chan heldAnswer, starts map[string]time.Time, wait int, before []heldStored, prefix string, e *heldEvidence) {
	t.Helper()
	gate := process.proxy.armCommit()
	gate.disconnect = true
	defer gate.open()
	finished := heldLaunch(action)
	heldReceive(t, ctx, "uncertain approval's actual pre-COMMIT disconnect", gate.entered)
	heldAwait(t, ctx, "real judge's applied-unknown audit commit", func() bool {
		var n int
		if s.db.QueryRow(ctx, `select count(*) from audit where request_id=$1 and kind='request.judged' and detail->>'applied'='unknown'`, ids[0]).Scan(&n) != nil {
			return false
		}
		return n == 1
	})
	after := heldStoredRows(t, ctx, s.db, ids)
	notes := s.notes.drain(t, ctx, s.db)
	gate.open()
	_ = heldReceive(t, ctx, "uncertain judge action completion", finished)
	unchanged := after[0].State == before[0].State && heldTimesEqual(after[0].JudgeUntil, before[0].JudgeUntil) && after[0].Audits == before[0].Audits+1
	e.judge(t, prefix+"atomicity", unchanged, map[string]any{"pending_approval_not_committed": true, "before": before, "after_unknown_audit": after})
	e.judge(t, prefix+"notifications", len(notes) == 0, notes)
	answer := heldReceive(t, ctx, "unchanged hold's original deadline", reads[ids[0]])
	retainedDeadline := heldRetainsDeadline(answer, starts[ids[0]], s.receiverDB.count(ids[0])[0].At, wait)
	e.judge(t, prefix+"wake", retainedDeadline, map[string]any{"client_started_at": starts[ids[0]],
		"wait_seconds": wait, "answer": answer, "applied_unknown_commit_observed": true})
	after = heldStoredRows(t, ctx, s.db, ids)
	heldRequireResponse(t, answer)
	snapshots := heldResponseReads(t, s.receiverDB, ids[0], starts[ids[0]], answer)
	final := snapshots[len(snapshots)-1]
	e.judge(t, prefix+"response", retainedDeadline && heldTimesEqual(after[0].JudgeUntil, before[0].JudgeUntil) &&
		heldMatchesStored(answer, after[0], final.Status, s.receiver.public), map[string]any{"answer": answer, "final_status_read": final})
	rows, requestOnly := heldProofReadRows(t, s.receiverDB, ids[0])
	e.judge(t, prefix+"budget", requestOnly && len(rows) <= wait/5+2, map[string]any{"request_rows": rows, "wait_seconds": wait, "budget": wait/5 + 2})
}

func heldProofReadRows(t *testing.T, proxy *heldPGProxy, id string) ([]heldPGRead, bool) {
	t.Helper()
	rows := proxy.count(id)
	requestOnly := true
	for _, read := range rows {
		if read.Failed || read.Done.IsZero() {
			t.Fatal("UNKNOWN: held request-row observation is incomplete")
		}
		requestOnly = requestOnly && !read.Secret
	}
	return rows, requestOnly
}

// HTTP arrival lies between client start and the first observed row execution.
// Keep that original deadline bracket and the existing one-second completion
// bound; a pending response at some arbitrary later fallback is not sufficient.
func heldRetainsDeadline(answer heldAnswer, started, firstRow time.Time, wait int) bool {
	duration := time.Duration(wait) * time.Second
	return !answer.At.Before(started.Add(duration)) && !answer.At.After(firstRow.Add(duration+time.Second))
}
