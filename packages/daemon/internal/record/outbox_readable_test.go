package record

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

func sqlReadable(t *testing.T, tx pgx.Tx, row OutboxRow) bool {
	t.Helper()
	return sqlPredicate(t, tx, row, nil, string(outboxReadable))
}

// sqlPredicate is predicate over row, stored on lane (nil for none), false where it answers NULL,
// as a statement's where leaves such a row out.
func sqlPredicate(t *testing.T, tx pgx.Tx, row OutboxRow, lane *string, predicate string) bool {
	t.Helper()
	// Rolling back the probe also discards the deferred state-row insertion trigger.
	if _, err := tx.Exec(t.Context(), `savepoint readable_probe`); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := tx.QueryRow(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lane)
		values ($1, $2, $3::jsonb, 0, now(), '', $4) returning id`, string(row.Kind), row.Issue, string(row.Payload), lane).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var readable bool
	query := `select coalesce((` + predicate + `), false) from outbox where id = $1`
	if err := tx.QueryRow(t.Context(), query, id).Scan(&readable); err != nil {
		t.Fatalf("evaluate %s row %d on lane %s: %v", row.Kind, id, laneName(lane), err)
	}
	if _, err := tx.Exec(t.Context(), `rollback to savepoint readable_probe`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `release savepoint readable_probe`); err != nil {
		t.Fatal(err)
	}
	return readable
}

// laneName is lane as a message names it.
func laneName(lane *string) string {
	if lane == nil {
		return "none"
	}
	return *lane
}

// controllerNoticeSample is a valid controller notice of kind, with the fields its kind requires.
func controllerNoticeSample(kind NoticeKind, at time.Time) ControllerNotice {
	switch kind {
	case ParkedDecisionNotice:
		return ControllerNotice{Kind: kind, Decision: DecisionAskAnswered, Root: "LEGION-1", Ref: "dispatch://LEGION-1/ask/a", Actor: "user:a"}
	case ProjectPausedNotice:
		return ControllerNotice{Kind: kind, Pause: &ProjectPause{ID: 7, By: PauseActor{Kind: PauseByOperator}, At: at, Reason: "provider unavailable"}}
	case ProjectResumedNotice:
		return ControllerNotice{Kind: kind, Pause: &ProjectPause{ID: 7, By: PauseActor{Kind: PauseByController, Session: "ses_controller"}, At: at}}
	case UpdateStalledNotice:
		return ControllerNotice{Kind: kind, Reason: "the round has waited 4h0m0s", Update: &UpdateStalled{Round: "pod:9d3f0c7a", Reasons: "image v2",
			Waiting: []UpdateWaiting{{Claim: "legion-LEGION-208-implementer", Role: claim.RoleImplementer, State: "failed"}}}}
	case AgentQuestionNotice:
		return ControllerNotice{Kind: kind, Role: claim.RoleTester, Reason: "not_answered", Question: &AgentQuestion{ID: "q-1", Issue: "LEGION-208", Text: "Is PR 7 green?"}}
	case AgentDecisionNotice:
		return ControllerNotice{Kind: kind, Role: claim.RoleTester, AgentDecision: &AgentDecision{ID: "dispatch:c-9", Issue: "LEGION-208", Text: "Use B."}}
	case IntakeGaveUpNotice:
		return ControllerNotice{Kind: kind, Count: 1, GiveUps: []NoticeGiveUp{{ID: 41, Consumer: "consumer", Subject: "subject"}}}
	case CoreObligationControllerNotice, CoreObligationAlertNotice:
		return ControllerNotice{Kind: kind, Reason: "the obligation is open", Obligation: &ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1}}
	}
	return ControllerNotice{Kind: kind, Reason: "the reason the controller is told"}
}

// predicateSamples holds one valid payload of each kind, a controller notice of each kind the
// controller reads, a supervise start of each wake kind, and the other branches whose keys a
// discriminator requires.
func predicateSamples(at time.Time) []OutboxPayload {
	samples := make([]OutboxPayload, 0)
	for _, payload := range OnePayloadOfEachKind("LEGION-208", at) {
		samples = append(samples, payload)
	}
	for _, kind := range slices.Sorted(maps.Keys(controllerNoticeClasses)) {
		samples = append(samples, controllerNoticeSample(kind, at))
	}
	for _, wake := range validWakeKinds {
		start := SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Task: "a wake", WakeKind: wake}
		if wake == pods.WakePause {
			start.Pause = 7
		}
		samples = append(samples, start)
	}
	samples = append(samples,
		SuperviseRequest{Op: "end_session"},
		SuperviseRequest{Op: "compact", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3,
			Recovery: &RecoveryRef{Case: RecoveryTookNothing, Step: 1}},
		SuperviseRequest{Op: "compact", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3,
			Recovery: &RecoveryRef{Case: RecoveryProviderErrors, Step: 1}},
		SuperviseRequest{Op: "fresh_session", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3,
			Recovery: &RecoveryRef{Case: RecoveryClaimUnreachable, Step: 1}},
		SuperviseRequest{Op: "fresh_session", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3,
			Claim: "legion-legion-legion-208-implementer", PlanTask: "default", Entry: 7,
			Recovery: &RecoveryRef{Case: RecoveryFailedWorker, Step: 1, FailedLaunch: 5}},
		SuperviseRequest{Op: "step_stop"},
		SuperviseRequest{Op: "tree_close", Linger: 1},
		SuperviseRequest{Op: "issue_close"},
		SuperviseRequest{Op: "retire_task", Role: claim.RoleTester, Phase: phase.Testing},
		SuperviseRequest{Op: "retire_look", Role: claim.RoleTester, CheckLook: 1, CheckOpenedAt: at},
		SuperviseRequest{Op: "pause_stop", Role: claim.RoleTester, Pause: 1},
		Notice{Kind: AgentDecisionNotice, Role: claim.RoleTester, AgentDecision: &AgentDecision{ID: "dispatch:34", Issue: "LEGION-208", Text: "Selected: B"}},
		Notice{Kind: CoreObligationOwnerNotice, Claim: "legion-legion-legion-208-architect", Reason: "the obligation is open after its work point",
			Obligation: &ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1}},
		CoreOutage{Project: "LEGION", Action: "end", Item: 1, Effect: 5},
		CorePoint{Core: "workflow", Project: "LEGION", ID: 3, Due: at.UnixMilli(), Obligation: ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1},
			Point: "alert"},
		CorePoint{Core: "workflow", Project: "LEGION", ID: 4, Due: at.UnixMilli(), Obligation: ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1},
			Point: "outage"},
		TaskBranch{Generation: 2, Task: "b", Heads: map[string]string{"legion/LEGION-208.a": strings.Repeat("a", 40)}},
		// A merge read that has read: its progress holds the base and the candidate rows whose
		// source the build declares, which no other sample carries.
		MergeRead{Issue: "LEGION-208", Generation: 3, Requester: RequesterPerson, Request: "read the merge", Person: "sami",
			Progress: MergeReadProgress{
				Stage:      MergeReadStageCandidates,
				State:      MergeReadStateUnread,
				Bases:      []MergeReadBase{{Repo: "cybermonklabs/legion", SHA: strings.Repeat("b", 40), Source: MergeReadSourceResults}},
				Candidates: []MergeReadCandidate{{Repo: "cybermonklabs/legion", Number: 9170, Source: MergeReadSourceLink}},
			}},
	)
	return samples
}

func TestTheReadablePredicateAdmitsEveryRowTheDecoderReads(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	samples := predicateSamples(at)
	checked, nulls, removed := 0, 0, 0
	inTx(t, st, func(tx pgx.Tx) {
		for _, payload := range samples {
			kind := payload.OutboxKind()
			row, err := NewOutboxRow(exampleRowIssue(kind), payload, at)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(row.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			check := func(label string, value map[string]json.RawMessage) bool {
				encoded, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				candidate := row
				candidate.Payload = encoded
				if _, unreadable := DecodeOutboxPayload(candidate); unreadable != nil {
					return false
				}
				checked++
				if !sqlReadable(t, tx, candidate) {
					t.Errorf("%s with %s decodes but SQL rejects it: %s", kind, label, encoded)
				}
				return true
			}
			check("unchanged payload", fields)
			withCrit := make(map[string]json.RawMessage, len(fields)+1)
			for name, value := range fields {
				withCrit[name] = value
			}
			withCrit["crit"] = json.RawMessage(`[]`)
			check("empty crit", withCrit)
			names := map[string]bool{}
			for _, field := range reflect.VisibleFields(reflect.TypeOf(payload)) {
				if field.PkgPath != "" {
					continue
				}
				name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
				if name == "-" || field.Anonymous && name == "" {
					continue
				}
				if name == "" {
					name = field.Name
				}
				names[name] = true
			}
			for name := range names {
				value, present := fields[name]
				fields[name] = json.RawMessage(`null`)
				if check(fmt.Sprintf("%s = null", name), fields) {
					nulls++
				}
				delete(fields, name)
				if check(fmt.Sprintf("%s removed", name), fields) {
					removed++
				}
				if present {
					fields[name] = value
				}
			}
		}
		nullAccepted := 0
		for kind := range OnePayloadOfEachKind("LEGION-208", at) {
			candidate := OutboxRow{Kind: kind, Issue: exampleRowIssue(kind), Payload: json.RawMessage(`null`)}
			if _, unreadable := DecodeOutboxPayload(candidate); unreadable == nil {
				nullAccepted++
				if !sqlReadable(t, tx, candidate) {
					t.Errorf("%s: the predicate refused a decoder-readable top-level null", kind)
				}
			}
		}
		if nullAccepted == 0 {
			t.Fatal("the null control saw no decoder-readable kind")
		}
		bound := OutboxRow{Kind: OutboxKindCheckBound, Issue: "LEGION-208", Payload: json.RawMessage(`null`)}
		if _, unreadable := DecodeOutboxPayload(bound); unreadable != nil {
			t.Fatalf("check_bound top-level null should decode: %v", unreadable)
		}
		if !sqlReadable(t, tx, bound) {
			t.Error("the predicate refused a readable check_bound top-level null")
		}
		end := OutboxRow{Kind: OutboxKindSupervise, Issue: "LEGION-208", Payload: json.RawMessage(`{"op":"end_session"}`)}
		if _, unreadable := DecodeOutboxPayload(end); unreadable != nil {
			t.Fatalf("supervise end_session without tree or role should decode: %v", unreadable)
		}
		if !sqlReadable(t, tx, end) {
			t.Error("the predicate refused a readable supervise end_session without tree or role")
		}
		release := end
		release.Payload = json.RawMessage(`{"op":"release"}`)
		if _, unreadable := DecodeOutboxPayload(release); unreadable == nil || unreadable.Why != UnreadableValue {
			t.Errorf("retired supervise release verdict = %v, want value", unreadable)
		}
		if sqlReadable(t, tx, release) {
			t.Error("the predicate admitted the retired supervise release operation")
		}
		unknown := OutboxRow{Kind: OutboxKindSupervise, Issue: "LEGION-208", Payload: json.RawMessage(`{"op":"probe-unknown-word"}`)}
		if _, unreadable := DecodeOutboxPayload(unknown); unreadable == nil || unreadable.Why != UnreadableValue {
			t.Fatalf("unknown supervise op verdict = %v, want value", unreadable)
		}
		if !sqlPredicate(t, tx, unknown, nil, string(requiredKeysClause(OutboxKindSupervise))) {
			t.Error("the required-key clause refused an unknown supervise op")
		}
		if sqlReadable(t, tx, unknown) {
			t.Error("the enum clause admitted an unknown supervise op")
		}
	})
	if checked == 0 || nulls == 0 || removed == 0 {
		t.Fatalf("empty predicate exercise: checked=%d nulls=%d removed=%d", checked, nulls, removed)
	}
	t.Logf("predicate admitted %d decoder-readable payloads, after trying %d nulls and %d removals", checked, nulls, removed)
}

func TestTheReadablePredicateRaisesNoErrorOnAnyPayload(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	payloads := []string{`5`, `"x"`, `[]`, `null`, `{"gates":5}`, `{"steps":{"a":1}}`, `{"changes":[1]}`, `{"progress":"x"}`, `{"crit":{"a":1}}`}
	checked := 0
	inTx(t, st, func(tx pgx.Tx) {
		for kind := range OnePayloadOfEachKind("LEGION-208", at) {
			for _, payload := range payloads {
				_ = sqlReadable(t, tx, OutboxRow{Kind: kind, Issue: exampleRowIssue(kind), Payload: json.RawMessage(payload)})
				checked++
			}
		}
	})
	if checked == 0 {
		t.Fatal("no malformed payloads reached the predicate")
	}
	t.Logf("predicate returned without error for %d malformed payloads", checked)
}

// requiredKeysAreWitnessedWithinTheirDiscriminatorBranch removes each key of requiredKeys from a
// fixture of its branch, and requires that the decoder and the required-key clause both refuse it.
// TestEveryEnumeratedPayloadValueTheBuildDoesNotKnowLeavesTheRowUnread runs it as its subtest.
func requiredKeysAreWitnessedWithinTheirDiscriminatorBranch(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	samples := predicateSamples(at)
	checked := 0
	inTx(t, st, func(tx pgx.Tx) {
		for scope, keys := range requiredKeys {
			matched := 0
			for _, payload := range samples {
				if payload.OutboxKind() != scope.Kind {
					continue
				}
				row, err := NewOutboxRow(exampleRowIssue(scope.Kind), payload, at)
				if err != nil {
					t.Fatalf("fixture for %s: %v", scope.Kind, err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(row.Payload, &fields); err != nil {
					t.Fatal(err)
				}
				if scope.Discriminator != "" {
					var value string
					if err := json.Unmarshal(fields[scope.Discriminator], &value); err != nil || value != scope.Value {
						continue
					}
				}
				matched++
				for _, key := range keys {
					original, present := fields[key]
					if !present {
						t.Errorf("%s discriminator %s=%q accepts a fixture without allegedly required key %q", scope.Kind, scope.Discriminator, scope.Value, key)
						continue
					}
					delete(fields, key)
					encoded, err := json.Marshal(fields)
					if err != nil {
						t.Fatal(err)
					}
					candidate := row
					candidate.Payload = encoded
					if _, unreadable := DecodeOutboxPayload(candidate); unreadable == nil {
						t.Errorf("%s discriminator %s=%q reads a fixture without allegedly required key %q", scope.Kind, scope.Discriminator, scope.Value, key)
					}
					if sqlPredicate(t, tx, candidate, nil, string(requiredKeysClause(scope.Kind))) {
						t.Errorf("%s discriminator %s=%q required-key clause admitted absent %q", scope.Kind, scope.Discriminator, scope.Value, key)
					}
					fields[key] = original
					checked++
				}
			}
			if matched == 0 {
				t.Errorf("%s discriminator %s=%q has no fixture", scope.Kind, scope.Discriminator, scope.Value)
			}
		}
	})
	if checked == 0 {
		t.Fatal("no required-key branch was exercised")
	}
	t.Logf("checked %d required-key fixture removals across %d branches", checked, len(requiredKeys))
}

// A payload that is JSON null holds no key, so for every kind that requires a key the decoder
// refuses it and the predicate of readable rows leaves it out.
func TestANullPayloadOfAKindWithRequiredKeysIsNotReadable(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	checked := 0
	inTx(t, st, func(tx pgx.Tx) {
		for scope, keys := range requiredKeys {
			if scope.Discriminator != "" {
				continue
			}
			row := OutboxRow{Kind: scope.Kind, Issue: exampleRowIssue(scope.Kind), Payload: json.RawMessage(`null`)}
			if _, unreadable := DecodeOutboxPayload(row); unreadable == nil {
				t.Errorf("the decoder reads a null %s payload, which holds none of the keys %v it requires", scope.Kind, keys)
			}
			if sqlReadable(t, tx, row) {
				t.Errorf("the predicate admits a null %s payload, which holds none of the keys %v it requires", scope.Kind, keys)
			}
			checked++
		}
	})
	if checked == 0 {
		t.Fatal("no kind requires a key, so no null payload was judged")
	}
}

// A time field reads a JSON string alone (time.Time.UnmarshalJSON), so a time that holds any other
// JSON type makes the row one the decoder refuses, and the predicate of readable rows refuses it
// too. The comparison test cannot see this: it picks the keys it changes, and the type each takes,
// with jsonType, the function that types a time for the predicate.
func TestATimeThatHoldsNoJSONStringIsNotReadable(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	kind := OutboxKindConflictConfirm
	row, err := NewOutboxRow(exampleRowIssue(kind), OnePayloadOfEachKind("LEGION-208", at)[kind], at)
	if err != nil {
		t.Fatal(err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, value := range []string{`5`, `true`, `[]`, `{}`} {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(row.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			fields["firstReadAt"] = json.RawMessage(value)
			encoded, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			candidate := row
			candidate.Payload = encoded
			if _, unreadable := DecodeOutboxPayload(candidate); unreadable == nil {
				t.Fatalf("the decoder reads a %s whose firstReadAt is %s: %s", kind, value, encoded)
			}
			if sqlReadable(t, tx, candidate) {
				t.Errorf("the predicate admits a %s whose firstReadAt is %s, which the decoder refuses: %s", kind, value, encoded)
			}
		}
	})
}

// A row whose writer stored a lane this build does not run is in an order only that writer's build
// knows, so the predicate of readable rows leaves it out whatever its payload; a row with no stored
// lane, or a lane this build runs, is judged by its payload alone.
func TestARowOnALaneThisBuildDoesNotRunIsNotReadable(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	lanes := []*string{nil}
	for _, lane := range OutboxLanes() {
		name := string(lane)
		lanes = append(lanes, &name)
	}
	unknown := "probe_unknown_lane"
	judged := 0
	inTx(t, st, func(tx pgx.Tx) {
		for _, payload := range OnePayloadOfEachKind("LEGION-208", at) {
			row, err := NewOutboxRow(exampleRowIssue(payload.OutboxKind()), payload, at)
			if err != nil {
				t.Fatal(err)
			}
			for _, lane := range append(slices.Clone(lanes), &unknown) {
				readable := sqlPredicate(t, tx, row, lane, string(outboxReadable))
				if want := lane != &unknown; readable != want {
					t.Errorf("the predicate judges a %s row stored on lane %s %t, want %t", row.Kind, laneName(lane), readable, want)
				}
				judged++
			}
		}
	})
	if judged == 0 {
		t.Fatal("no row was judged")
	}
}

// The predicate types each key of every payload to the deepest level the payload types reach, and
// typedDepth is that level: a type that grows deeper would be read no further, and a bound above
// it would say the predicate reads deeper than anything there is. typedWalk records what the walk
// met while the predicate was built, at init.
func TestEveryPayloadTypeIsTypedToItsDeepestKey(t *testing.T) {
	t.Parallel()
	if typedWalk.cut {
		t.Errorf("a payload type nests deeper than typedDepth (%d), so the predicate leaves its deepest keys untyped; raise typedDepth", typedDepth)
	}
	if typedWalk.deepest != typedDepth {
		t.Errorf("the payload types reach level %d and typedDepth is %d; set typedDepth to %d", typedWalk.deepest, typedDepth, typedWalk.deepest)
	}
}

// readablePlanMemoryLimit bounds the server memory one prepared statement that carries the
// predicate of readable rows holds once it has run seven times. It refuses the predicate written
// over one jsonpath constant per kind again, and leaves room for more kinds.
const readablePlanMemoryLimit = 3 << 18

// pgx prepares each statement under a name on each connection that runs it, and the server keeps
// the statement and its plans for the life of that connection, so a large plan of the predicate is
// held once per statement that carries it, on every connection of the pool.
func TestAPlanOfTheReadablePredicateHoldsLittleServerMemory(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	config := st.Pool().Config().ConnConfig.Copy()
	if config.DefaultQueryExecMode != pgx.QueryExecModeCacheStatement {
		t.Fatalf("the pool runs statements in pgx mode %v, not the named prepared statements this test measures", config.DefaultQueryExecMode)
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	held := func() int64 {
		t.Helper()
		var bytes int64
		if err := conn.QueryRow(ctx, `select sum(total_bytes)::bigint from pg_backend_memory_contexts`).Scan(&bytes); err != nil {
			t.Fatal(err)
		}
		return bytes
	}
	// Load the catalog entries of outbox and of jsonpath first, so the measure holds the plan alone.
	if _, err := conn.Exec(ctx, `select count(*) from outbox where payload @@ '$.a == 1'`, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	before := held()
	statement := `select id from outbox where id = $1 and ` + string(outboxReadable)
	for range 7 {
		if _, err := conn.Exec(ctx, statement, int64(1)); err != nil {
			t.Fatal(err)
		}
	}
	added := held() - before
	var prepared int
	if err := conn.QueryRow(ctx, `select count(*) from pg_prepared_statements where statement = $1`, statement).Scan(&prepared); err != nil {
		t.Fatal(err)
	}
	if prepared != 1 {
		t.Fatalf("the connection holds %d prepared statements of the predicate, want 1: the measure would see no plan", prepared)
	}
	t.Logf("one prepared statement of the predicate added %d bytes of server memory", added)
	if added > readablePlanMemoryLimit {
		t.Errorf("one prepared statement of the predicate added %d bytes of server memory, over the limit of %d", added, readablePlanMemoryLimit)
	}
}
