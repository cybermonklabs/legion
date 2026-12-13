//go:build hotreadsprocess

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

func membershipBodyConfig(t *testing.T, f approvalFixture) string {
	t.Helper()
	secret := policytest.TypeSecret("APP_KEY", ada, policy.TierHuman, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	data := struct {
		Secrets []memory.Secret `json:"secrets"`
	}{[]memory.Secret{policytest.Secret(approvalSecretName, ada, policy.TierHuman, approvalSecretValue), secret, policytest.Secret("AUTO_KEY", "shared", policy.TierAgent, "synthetic")}}
	pendingJSON(t, f.secrets, data)
	path := filepath.Join(t.TempDir(), "profiles.json")
	if err := os.WriteFile(path, []byte(policytest.ProfilesFile(policytest.AppProfile("APP_KEY"))), 0600); err != nil {
		t.Fatal("write synthetic body profile")
	}
	return path
}
func membershipSigned(t testing.TB, base string, pod podclient.Pod, method, path string, body any) (int, map[string]json.RawMessage) {
	t.Helper()
	signed, err := proof.Sign(pod.Key, pod.EnrollmentID, method, base+path, time.Now())
	if err != nil {
		t.Fatal("sign real source writer")
	}
	req, err := http.NewRequestWithContext(t.Context(), method, base+path, membershipJSONReader(t, body))
	if err != nil {
		t.Fatal("construct source request")
	}
	req.Header.Set("Proof", signed)
	req.Header.Set("Content-Type", "application/json")
	response, err := brokerHTTP.Do(req)
	if err != nil {
		t.Fatal("source request failed outside its assertion")
	}
	defer response.Body.Close()
	var answer map[string]json.RawMessage
	if response.StatusCode != 204 && json.NewDecoder(response.Body).Decode(&answer) != nil {
		t.Fatal("source writer returned an undecodable answer")
	}
	return response.StatusCode, answer
}
func membershipRenewEnrollment(t testing.TB, e *membershipEvidence, base string, pods podclient.Pods, pod podclient.Pod) {
	t.Helper()
	status, _ := membershipSigned(t, base, pod, http.MethodPost, "/v1/enrollments/"+pod.EnrollmentID+"/renew", map[string]any{"pod_token": pods.Token(approvalPodAccount, pod.RuntimeID)})
	e.write(t, map[string]any{"kind": "supported-body-enrollment-renewal", "status": status, "renewed": status == http.StatusOK})
	if status != http.StatusOK {
		t.Fatalf("supported-body enrollment renewal failed: status=%d, want 200", status)
	}
}
func membershipBodyPopulation(t testing.TB, e *membershipEvidence, f approvalFixture, base string, pods podclient.Pods, pod podclient.Pod) {
	t.Helper()
	status, _ := membershipSigned(t, base, pod, http.MethodGet, "/v1/enrollments/self", nil)
	e.write(t, map[string]any{"kind": "supported-body-enrollment-precondition", "status": status, "live": status == http.StatusOK})
	if status != http.StatusOK {
		t.Fatalf("supported-body enrollment precondition failed before sample 0: status=%d, want 200", status)
	}
	runes := make([]rune, 0, 400)
	x := uint32(0x8227cafe)
	for len(runes) < 400 {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		r := rune(0x10000 + x%0x100000)
		if !record.ReasonRefuses(r) && utf8.RuneLen(r) == 4 {
			runes = append(runes, r)
		}
	}
	locations := make([]string, 100)
	for i := range locations {
		suffix := membershipTextDigest(fmt.Sprintf("final-location-%03d", i))
		locations[i] = fmt.Sprintf("https://github.com/ada/final-%03d-%s%s", i, suffix, suffix[:26])
	}
	type bodyShape struct {
		class, reason string
		locations     int
	}
	samples := []bodyShape{}
	for n := 0; n <= 400; n++ {
		samples = append(samples, bodyShape{"four_byte_reason_sweep", string(runes[:n]), 0})
	}
	for n := 0; n <= 100; n++ {
		samples = append(samples, bodyShape{"ascii_full_limit_location_sweep", strings.Repeat("a", 400), n})
	}
	for n := 1; n <= 100; n++ {
		samples = append(samples, bodyShape{"four_byte_full_limit_location_sweep", string(runes), n})
	}
	samples = append(samples, bodyShape{"real_writer/four-byte-0", string(runes), 0}, bodyShape{"real_writer/ascii-0", strings.Repeat("a", 400), 0}, bodyShape{"real_writer/four-byte-100", string(runes), 100}, bodyShape{"real_writer/ascii-100", strings.Repeat("a", 400), 100})
	accepted := []string{}
	denied := 0
	for i, sample := range samples {
		signed, err := record.Sign(pod.Key, base, record.SecretDetails([]string{"APP_KEY"}, locations[:sample.locations]), sample.reason, "", nil, time.Now())
		if err != nil {
			t.Fatal("sign supported body")
		}
		status, body := membershipSigned(t, base, pod, "POST", "/v1/requests", map[string]any{"request": signed})
		var state, id, request string
		_ = json.Unmarshal(body["state"], &state)
		_ = json.Unmarshal(body["record_id"], &id)
		_ = json.Unmarshal(body["request_id"], &request)
		e.write(t, map[string]any{"kind": "supported-body", "index": i, "class": sample.class, "runes": utf8.RuneCountInString(sample.reason), "locations": sample.locations, "request_sha256": membershipTextDigest(signed), "record_id": id, "request_id": request, "status": status, "state": state})
		if sample.reason == "" {
			if status != 200 || state != "denied" || id != "" {
				t.Fatalf("empty-reason body refusal changed: index=%d status=%d state=%q record_id=%q request_id=%q", i, status, state, id, request)
			}
			denied++
		} else {
			if status != 200 || state != "pending" || id == "" {
				t.Fatalf("supported signed body was refused: index=%d status=%d state=%q record_id=%q request_id=%q", i, status, state, id, request)
			}
			accepted = append(accepted, id)
			pods.Cancel(pod, request)
		}
	}
	if len(samples) != 606 || len(accepted) != 605 || denied != 1 {
		t.Fatal("supported body matrix must retain 602 inputs and four real writer controls")
	}
}

func (s *membershipSuite) onlineWriters(t *testing.T) {
	s.onlineWritersScale(t, "source_write_latency_and_lock_waits_during_backfill", 1)
	if s.selected("source_write_latency_and_lock_waits_during_backfill/tenfold") {
		s.onlineWritersScale(t, "source_write_latency_and_lock_waits_during_backfill/tenfold", 10)
	}
}

type membershipRelationChurn struct {
	Relation       string `json:"relation"`
	Inserts        int64  `json:"n_tup_ins"`
	Updates        int64  `json:"n_tup_upd"`
	Deletes        int64  `json:"n_tup_del"`
	StatLiveTuples int64  `json:"n_live_tup"`
	StatDeadTuples int64  `json:"n_dead_tup"`
	ExactRows      int64  `json:"exact_rows"`
}

// Statistics are asynchronous and include backfill, not just the measured writers.
// Request the next flush only on the driver's reading db connection, not the separate
// lock observer or writers. Committed per-record transitions supply exact churn counts.
func membershipChurnSnapshot(t testing.TB, db *pgx.Conn) (map[string]membershipRelationChurn, error) {
	t.Helper()
	_, _ = db.Exec(t.Context(), `select pg_stat_force_next_flush()`)
	if _, err := db.Exec(t.Context(), `select pg_stat_clear_snapshot()`); err != nil {
		return nil, err
	}
	rows, err := db.Query(t.Context(), `with counts(relation,exact_rows) as (
 select 'pending_memberships',count(*) from pending_memberships union all
 select 'pending_membership_entries',count(*) from pending_membership_entries
 ) select x.relation,s.n_tup_ins,s.n_tup_upd,s.n_tup_del,s.n_live_tup,s.n_dead_tup,x.exact_rows
 from counts x join pg_stat_user_tables s on s.relid=to_regclass(x.relation) order by x.relation`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	snapshot := map[string]membershipRelationChurn{}
	for rows.Next() {
		var r membershipRelationChurn
		if err := rows.Scan(&r.Relation, &r.Inserts, &r.Updates, &r.Deletes, &r.StatLiveTuples, &r.StatDeadTuples, &r.ExactRows); err != nil {
			return nil, err
		}
		snapshot[r.Relation] = r
	}
	return snapshot, rows.Err()
}

// membershipChurnObservation is one online-writer scale's churn reading: both
// statistics snapshots and the committed per-record active transitions of its
// create/cancel pairs. Inserts counts a create whose record then held its active
// entry; Deletes counts a cancel whose record then held none, after that create.
type membershipChurnObservation struct {
	Before, After       map[string]membershipRelationChurn
	BeforeErr, AfterErr error
	Pairs               int64
	Inserts, Deletes    int64
}

// complete judges churn from the committed transitions and exact row counts alone.
// The tuple counters are asynchronous: a baseline can read committed rows whose
// writers have not published their counts, and a later backend exit can publish
// work committed before that baseline, so they never decide completion.
func (o membershipChurnObservation) complete() bool {
	if o.BeforeErr != nil || o.AfterErr != nil || o.Pairs <= 0 || o.Inserts != o.Pairs || o.Deletes != o.Pairs {
		return false
	}
	anchorsBefore, anchorsBeforeOK := o.Before["pending_memberships"]
	entriesBefore, entriesBeforeOK := o.Before["pending_membership_entries"]
	anchorsAfter, anchorsAfterOK := o.After["pending_memberships"]
	entriesAfter, entriesAfterOK := o.After["pending_membership_entries"]
	return anchorsBeforeOK && entriesBeforeOK && anchorsAfterOK && entriesAfterOK &&
		entriesBefore.ExactRows <= anchorsBefore.ExactRows && entriesAfter.ExactRows <= anchorsAfter.ExactRows &&
		anchorsAfter.ExactRows-anchorsBefore.ExactRows >= o.Pairs
}

// deltas is each relation's after-minus-before reading, for evidence only.
func (o membershipChurnObservation) deltas() map[string]membershipRelationChurn {
	deltas := make(map[string]membershipRelationChurn, len(o.After))
	for relation, after := range o.After {
		before := o.Before[relation]
		deltas[relation] = membershipRelationChurn{Relation: relation, Inserts: after.Inserts - before.Inserts, Updates: after.Updates - before.Updates,
			Deletes: after.Deletes - before.Deletes, StatLiveTuples: after.StatLiveTuples - before.StatLiveTuples,
			StatDeadTuples: after.StatDeadTuples - before.StatDeadTuples, ExactRows: after.ExactRows - before.ExactRows}
	}
	return deltas
}

type membershipWriterLatencyObservation struct {
	Attempt                       membershipAttempt
	Overlap, ListsEqual           bool
	ImagesOK, ChurnOK             bool
	P95, P99                      float64
	Cause                         bool
	QueryErrors, AddedQueryErrors []string
}

// Contextual rows keep their original latency predicate and query-error behavior.
// Only selected rows also require valid images and committed churn observations.
func (s *membershipSuite) judgeWriterLatency(t testing.TB, row string, o membershipWriterLatencyObservation, evidence map[string]any) {
	t.Helper()
	ok := o.Overlap && o.Attempt.Exit == 0 && o.ListsEqual && o.P95 <= 0.5 && o.P99 <= 2
	queryErrors := o.QueryErrors
	if s.selected(row) {
		queryErrors = append(queryErrors, o.AddedQueryErrors...)
		ok = ok && o.ImagesOK && o.ChurnOK && len(queryErrors) == 0
	}
	if s.e.label != "head" && !membershipSucceeded(o.Attempt) {
		s.e.unknown(t, row, evidence)
	} else {
		s.e.judgeLegacy(t, row, ok, o.Cause, queryErrors, evidence)
	}
}

func (s *membershipSuite) onlineWritersScale(t *testing.T, row string, factor int) {
	dsn := s.clone(t, factor)
	db := membershipConnect(t, dsn)
	observer := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	gate := proxy.arm("backfill_stage", 1)
	defer gate.open()
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-online-backfill", proxy)
	marker := membershipAwaitGate(t, gate, r)
	selected := s.selected(row)
	var churnObserved membershipChurnObservation
	if selected {
		churnObserved.Before, churnObserved.BeforeErr = membershipChurnSnapshot(t, db)
	}
	imagesOK := true
	var latencies []float64
	var samples []map[string]any
	var lockObservations []membershipSourceLock
	var queryErrors []string
	var addedQueryErrors []string
	overlap := true
	writersComplete := true
	var overlapProgress []membershipProgress
	for _, which := range []string{"old", "head"} {
		f, front := s.fixture, s.origin
		binary := "broker"
		if which == "old" {
			binary = "baseline-broker"
		}
		app := "membership-online-" + which
		writerProxy := membershipDatabaseProxy(t, dsn)
		p := membershipStartBroker(t, f, filepath.Join(s.inputs, "bin", binary), writerProxy.url(t, membershipDSN(t, dsn, "application_name", app)), front.URL)
		front.route(t, p)
		pods := f.pods(t, front.URL)
		launch := pods.LogIn(approvalLauncherService, approvalLauncherAccount)
		ok, targetsValid, staleWrites := true, true, 0
		var imageSamples []map[string]any
		var imageErrors []string
		if which == "old" {
			// Boot finishes before releasing backfill, so its lock interval
			// cannot be spent merely stalling broker startup.
			gate.open()
		}
		for range 100 {
			pod := pods.Enroll(launch, "online-"+uuid.NewString(), approvalPodAccount)
			if selected {
				churnObserved.Pairs++
			}
			var reply podclient.RequestReply
			create := membershipWatchSourceWrite(t, observer, writerProxy, app, marker.PID, func() { reply = pods.Ask(pod, approvalSecretName) })
			latencies = append(latencies, create.Seconds)
			if reply.RecordID == nil {
				t.Fatal("native online request has no immutable record")
			}
			createAssociated := create.associate("source_record_insert", *reply.RecordID)
			lockObservations = append(lockObservations, create.Locks...)
			queryErrors = append(queryErrors, create.QueryErrors...)
			before, beforeErr := membershipReadTarget(t.Context(), db, *reply.RecordID)
			var activeAfterCreate int64
			var createEntryErr error
			if selected {
				createEntryErr = db.QueryRow(t.Context(), `select count(*) from pending_membership_entries where record_id=$1`, *reply.RecordID).Scan(&activeAfterCreate)
			}
			cancel := membershipWatchSourceWrite(t, observer, writerProxy, app, marker.PID, func() { pods.Cancel(pod, reply.RequestID) })
			latencies = append(latencies, cancel.Seconds)
			cancelAssociated := cancel.associate("source_request_update", reply.RequestID)
			lockObservations = append(lockObservations, cancel.Locks...)
			queryErrors = append(queryErrors, cancel.QueryErrors...)
			if !createAssociated || !cancelAssociated {
				imageErrors = append(imageErrors, "source_operation_unattributed")
			}
			after, afterErr := membershipReadTarget(t.Context(), db, *reply.RecordID)
			var activeAfterCancel int64
			var cancelEntryErr error
			if selected {
				cancelEntryErr = db.QueryRow(t.Context(), `select count(*) from pending_membership_entries where record_id=$1`, *reply.RecordID).Scan(&activeAfterCancel)
			}
			imageErrors = append(imageErrors, membershipQueryErrors(beforeErr, afterErr)...)
			valid := beforeErr == nil && afterErr == nil && before.Found && after.Found && before.Anchor && after.Anchor && before.Computed && after.Computed &&
				before.SourceState == "pending" && before.RequestState == "pending" && before.SourceStored && !after.SourceStored && after.RequestState == "cancelled"
			targetsValid = targetsValid && valid
			if valid && (before.stale() && !before.Active || after.Revision <= before.Revision) {
				staleWrites++
			}
			ok = ok && before.Active && after.Revision > before.Revision
			sample := map[string]any{"image": which, "create_seconds": create.Seconds, "decision_seconds": cancel.Seconds, "record_id": *reply.RecordID, "request_id": reply.RequestID, "revision_before": before.Revision, "revision_after": after.Revision, "before_cancel": before, "after_cancel": after, "create": create, "cancel": cancel, "create_associated": createAssociated, "cancel_associated": cancelAssociated}
			if selected {
				addedQueryErrors = append(addedQueryErrors, membershipQueryErrors(createEntryErr, cancelEntryErr)...)
				created := createAssociated && beforeErr == nil && createEntryErr == nil && before.Found && before.Anchor && before.Computed &&
					before.SourceState == "pending" && before.RequestState == "pending" && before.SourceStored && activeAfterCreate == 1
				deleted := created && cancelAssociated && afterErr == nil && cancelEntryErr == nil && after.Found && after.Anchor && after.Computed &&
					!after.SourceStored && after.RequestState == "cancelled" && after.Revision > before.Revision && activeAfterCancel == 0
				if created {
					churnObserved.Inserts++
				}
				if deleted {
					churnObserved.Deletes++
				}
				sample["active_after_create"], sample["active_after_cancel"] = activeAfterCreate, activeAfterCancel
				sample["committed_active_insert"], sample["committed_active_delete"] = created, deleted
			}
			samples = append(samples, sample)
			imageSamples = append(imageSamples, sample)
		}
		progress := membershipRead(t, db)
		overlapProgress = append(overlapProgress, progress)
		writersComplete = writersComplete && targetsValid
		overlap = overlap && progress.Stage == "backfill" && progress.Uncomputed > 0 && !progress.Ready
		select {
		case <-r.p.Exited:
			overlap = false
		default:
		}
		imagesOK = imagesOK && ok && targetsValid && len(imageErrors) == 0
		if factor == 1 {
			s.e.judgeLegacy(t, "writers/"+which+"-during-backfill", ok, targetsValid && staleWrites > 0 && len(imageSamples) == 100, imageErrors,
				map[string]any{"process_pid": p.Cmd.Process.Pid, "operations": 100, "source": binary, "stale_writes": staleWrites, "targets": imageSamples})
		}
		queryErrors = append(queryErrors, imageErrors...)
		membershipStopBroker(t, p)
	}
	a := r.finish(t, db)
	var churn map[string]any
	churnOK := false
	if selected {
		// Every writer broker and the migrate process have stopped. The relation
		// statistics stay asynchronous diagnostics; exact transitions decide churn.
		churnObserved.After, churnObserved.AfterErr = membershipChurnSnapshot(t, db)
		churnOK = churnObserved.complete()
		deltas := churnObserved.deltas()
		entryDelta := deltas["pending_membership_entries"]
		statisticsMatch := entryDelta.Inserts >= churnObserved.Inserts && entryDelta.Deletes >= churnObserved.Deletes && entryDelta.ExactRows == entryDelta.Inserts-entryDelta.Deletes
		churn = map[string]any{"before": churnObserved.Before, "after": churnObserved.After, "relation_deltas": deltas,
			"active_inserts": churnObserved.Inserts, "active_deletes": churnObserved.Deletes, "expected_create_cancel_pairs": churnObserved.Pairs,
			"exact_entry_row_delta": entryDelta.ExactRows, "statistics_are_asynchronous": true,
			"diagnostic_statistics_match": statisticsMatch, "diagnostic_only_not_completion_gate": true,
			"count_source": "committed per-record entry presence after create and absence after cancel", "complete": churnOK}
		addedQueryErrors = append(addedQueryErrors, membershipQueryErrors(churnObserved.BeforeErr, churnObserved.AfterErr)...)
	}
	slices.Sort(latencies)
	p95, p99 := latencies[(len(latencies)*95-1)/100], latencies[(len(latencies)*99-1)/100]
	queries := &membershipHistoryQueries{Querier: db}
	equal := membershipLists(t, queries)
	cause := overlap && writersComplete && membershipSucceeded(a) && equal && membershipSourceLockViolation(lockObservations, marker.PID, p95, p99, len(latencies))
	evidence := map[string]any{"scale": factor, "p95_seconds": p95, "p99_seconds": p99, "samples": samples, "source_lock_observations": lockObservations, "backfill_still_active_after_writes": overlap, "overlap_progress": overlapProgress, "attempt": a, "lists_equal": equal}
	if selected {
		evidence["churn"] = churn
	}
	s.judgeWriterLatency(t, row, membershipWriterLatencyObservation{Attempt: a, Overlap: overlap, ListsEqual: equal, ImagesOK: imagesOK, ChurnOK: churnOK,
		P95: p95, P99: p99, Cause: cause, QueryErrors: append(queryErrors, queries.errors...), AddedQueryErrors: addedQueryErrors}, evidence)
}

// TestMembershipChurnCompletionIgnoresAsynchronousStatistics drives the completion predicate
// onlineWritersScale uses: lagging or early-published tuple counters cannot fail exact committed
// transitions, while a missing transition, an incomplete pair, a failed or missing relation
// reading and an impossible anchor or active count fail it.
func TestMembershipChurnCompletionIgnoresAsynchronousStatistics(t *testing.T) {
	t.Parallel()
	reading := func(anchors, entries, inserts, deletes int64) map[string]membershipRelationChurn {
		return map[string]membershipRelationChurn{
			"pending_memberships":        {Relation: "pending_memberships", Inserts: anchors, ExactRows: anchors},
			"pending_membership_entries": {Relation: "pending_membership_entries", Inserts: inserts, Deletes: deletes, ExactRows: entries},
		}
	}
	valid := func() membershipChurnObservation {
		return membershipChurnObservation{Before: reading(1000, 300, 900, 600), After: reading(1200, 310, 1110, 800), Pairs: 200, Inserts: 200, Deletes: 200}
	}
	for _, tc := range []struct {
		name   string
		change func(*membershipChurnObservation)
		want   bool
	}{
		{"exact_with_matching_statistics", func(*membershipChurnObservation) {}, true},
		{"statistics_not_yet_published", func(o *membershipChurnObservation) { o.After = reading(1200, 310, 900, 600) }, true},
		{"statistics_published_from_before_the_baseline", func(o *membershipChurnObservation) { o.After = reading(1200, 310, 5000, 3000) }, true},
		{"statistics_lower_than_the_baseline", func(o *membershipChurnObservation) { o.After = reading(1200, 310, 0, 0) }, true},
		{"missing_create_transition", func(o *membershipChurnObservation) { o.Inserts-- }, false},
		{"missing_cancel_transition", func(o *membershipChurnObservation) { o.Deletes-- }, false},
		{"no_pairs", func(o *membershipChurnObservation) { o.Pairs, o.Inserts, o.Deletes = 0, 0, 0 }, false},
		{"pair_without_its_transitions", func(o *membershipChurnObservation) { o.Pairs++; o.After = reading(1201, 310, 1110, 800) }, false},
		{"failed_baseline_read", func(o *membershipChurnObservation) { o.BeforeErr = errors.New("read failed") }, false},
		{"failed_final_read", func(o *membershipChurnObservation) { o.AfterErr = errors.New("read failed") }, false},
		{"missing_final_entries_relation", func(o *membershipChurnObservation) { delete(o.After, "pending_membership_entries") }, false},
		{"missing_baseline_entries_relation", func(o *membershipChurnObservation) { delete(o.Before, "pending_membership_entries") }, false},
		{"missing_baseline_anchor_relation", func(o *membershipChurnObservation) { delete(o.Before, "pending_memberships") }, false},
		{"more_entries_than_anchors", func(o *membershipChurnObservation) { o.After = reading(1200, 1201, 1110, 800) }, false},
		{"more_baseline_entries_than_anchors", func(o *membershipChurnObservation) { o.Before = reading(1000, 1001, 900, 600) }, false},
		{"fewer_new_anchors_than_pairs", func(o *membershipChurnObservation) { o.After = reading(1199, 310, 1110, 800) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := valid()
			tc.change(&o)
			if got := o.complete(); got != tc.want {
				t.Fatalf("complete()=%t, want %t for %+v", got, tc.want, o)
			}
		})
	}
}

func membershipDevice(t *testing.T, f approvalFixture, base string) (string, string) {
	t.Helper()
	key := proofKey(t)
	thumb, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal("device key thumbprint")
	}
	signed, err := record.Sign(key, base, []record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: "membership-device"}}, "", ada, nil, time.Now())
	if err != nil {
		t.Fatal("sign actual device input")
	}
	form := url.Values{"client_id": {oauthwire.ClientID}, "scope": {oauthwire.Scope}, "dpop_jkt": {thumb}, "request": {signed}}
	req, err := http.NewRequestWithContext(t.Context(), "POST", base+"/v1/oauth/device_authorization", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := brokerHTTP.Do(req)
	if err != nil {
		t.Fatal("native device route failed")
	}
	defer response.Body.Close()
	var answer struct {
		Code string `json:"user_code"`
	}
	if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&answer) != nil || answer.Code == "" {
		t.Fatal("native device authorization did not return its confirmation code")
	}
	status, lookup := membershipHTTP(t, base, f.dispatchToken(t), "POST", "/v1/machine-logins/lookup", map[string]string{"code": answer.Code, "approver": ada})
	var id string
	_ = json.Unmarshal(lookup["record_id"], &id)
	if status != 200 || id == "" {
		t.Fatal("native device login lookup failed")
	}
	return id, answer.Code
}
func membershipDeviceLogin(t *testing.T, f approvalFixture, base string, db *pgx.Conn) bool {
	id, _ := membershipDevice(t, f, base)
	var n int
	err := db.QueryRow(t.Context(), `select count(*)from requests where record_id=$1`, id).Scan(&n)
	return err == nil && n == 0 && membershipLists(t, db)
}

func membershipNativeSpecialWriter(t *testing.T, f approvalFixture, p *brokerProcess, front *front, pods podclient.Pods, pod podclient.Pod, launch podclient.Launcher, db *pgx.Conn, name, id, request string) bool {
	t.Helper()
	driver := filepath.Join(os.Getenv("MEMBERSHIP_INPUTS"), "bin/driver")
	dsn := os.Getenv("MEMBERSHIP_ACTOR_DSN")
	if dsn == "" {
		dsn = db.Config().ConnString()
	}
	switch name {
	case "log_judged_handover":
		membershipSQL(t, db, `update requests set judge_until=now()+interval '1 hour'where id=$1`, request)
		exit, _ := membershipNative(t, driver, dsn, "judge_handover", id, request, front.URL)
		var cleared bool
		_ = db.QueryRow(t.Context(), `select judge_until is null from requests where id=$1`, request).Scan(&cleared)
		return exit == 0 && cleared && membershipLists(t, db)
	case "immediately_decided_no_record":
		var before, after int64
		_ = db.QueryRow(t.Context(), `select count(*)from pending_memberships`).Scan(&before)
		reply := pods.Ask(pod, "AUTO_KEY")
		_ = db.QueryRow(t.Context(), `select count(*)from pending_memberships`).Scan(&after)
		return reply.State == "granted" && reply.RecordID == nil && before == after
	case "adopt_move_held_keys_unchanged":
		machineID, code := membershipDevice(t, f, front.URL)
		status, _ := membershipHTTP(t, front.URL, f.dispatchToken(t), "POST", "/v1/credential-requests/"+machineID+"/approve", map[string]string{"approver": ada, "code": code})
		if status != http.StatusOK {
			return false
		}
		// The source fixture prepares the authenticated session's identity. The
		// process performs the actual enroll.Service.Create adoption, not an UPDATE
		// masquerading as an adoption.
		var before string
		_ = db.QueryRow(t.Context(), `select record_id||approver||created_at::text from pending_memberships where record_id=$1`, id).Scan(&before)
		exit, _ := membershipNative(t, driver, dsn, "adopt", id, request, front.URL)
		var after string
		_ = db.QueryRow(t.Context(), `select record_id||approver||created_at::text from pending_memberships where record_id=$1`, id).Scan(&after)
		var moved bool
		_ = db.QueryRow(t.Context(), `select enrollment_id<>$2::uuid from requests where id=$1`, request, pod.EnrollmentID).Scan(&moved)
		return exit == 0 && moved && before == after && membershipLists(t, db)
	}
	return false
}
