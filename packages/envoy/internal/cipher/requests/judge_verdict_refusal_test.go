// packages/envoy/internal/cipher/requests/judge_verdict_refusal_test.go
// A refusal cipher-judge posts (CommitVerdict, the production route of POST /v1/judge/verdicts)
// is held to the checks the decision makes again under its fenced set, and a refusal whose COMMIT
// lost its answer is reconciled on that route as the in-process write path reconciled it.
package requests

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// verdictOn is a decide verdict of the judge's on recordID, naming the scope digest and the
// committed revision the held answer gives now, with checks and keys as the run made them.
func verdictOn(t *testing.T, m *Machine, recordID string, checks []wire.JudgeCheck, keys []wire.JudgeVerdictKey) wire.JudgeVerdict {
	t.Helper()
	v := wire.JudgeVerdict{
		RecordID: recordID, ScopeDigest: m.scopeForDecision(t.Context(), recordID), PolicyRevision: m.Policy.Get().Head.Revision,
		Model: judgeModel, Outcome: wire.VerdictDecide, Checks: checks, Keys: keys, Calls: []wire.JudgeCall{},
	}
	for _, k := range keys {
		v.Calls = append(v.Calls, wire.JudgeCall{Key: k.Name, Verdict: "denied", Reason: k.Reason})
	}
	return v
}

// modelDenied is the verdict of a run whose model denied DEEL_API_KEY (DeniedByVerdict).
func modelDenied(t *testing.T, m *Machine, recordID string) wire.JudgeVerdict {
	t.Helper()
	return verdictOn(t, m, recordID, []wire.JudgeCheck{}, []wire.JudgeVerdictKey{{Name: "DEEL_API_KEY", Word: wire.VerdictDeny, Reason: "the reason names no approved post"}})
}

// checkDenied is the verdict of a run whose check failed DEEL_API_KEY for good, so it asked no
// model (DeniedByCheck).
func checkDenied(t *testing.T, m *Machine, recordID, check, detail string) wire.JudgeVerdict {
	t.Helper()
	return verdictOn(t, m, recordID, []wire.JudgeCheck{{Check: check, Detail: detail, Final: true}}, []wire.JudgeVerdictKey{})
}

// postedDecisionRow is a request's decided state as its row holds it.
func postedDecisionRow(t *testing.T, m *Machine, requestID string) (state, decidedBy, detail string, held bool) {
	t.Helper()
	if err := m.Store.Pool.QueryRow(t.Context(), `select state, coalesce(decided_by,''), coalesce(decision_detail,''), judge_until is not null
		from requests where id=$1`, requestID).Scan(&state, &decidedBy, &detail, &held); err != nil {
		t.Fatalf("read request %s: %v", requestID, err)
	}
	return state, decidedBy, detail, held
}

// notAppliedOf is the not_applied of each request.judged row of recordID, in order.
func notAppliedOf(t *testing.T, m *Machine, recordID string) []string {
	t.Helper()
	var notApplied []string
	if err := m.Store.Pool.QueryRow(t.Context(), `select coalesce(array_agg(coalesce(a.detail->>'not_applied','') order by a.id), '{}')
		from audit a join requests r on r.id=a.request_id where r.record_id=$1 and a.kind='request.judged'`, recordID).Scan(&notApplied); err != nil {
		t.Fatalf("read the request.judged rows' not_applied: %v", err)
	}
	return notApplied
}

// TestAPostedRefusalWhoseCommitAnswerWasLostLeavesOneRow is the posted verdict's half of
// TestAJudgesRefusalWhoseCommitAnswerWasLostLeavesOneRow and of the judge package's in-process
// TestARefusalWhoseAnswerWasLostWritesNoSecondRow. A refusal's COMMIT applies and only its answer
// is lost (testCommitCut): CommitVerdict reads that the refusal's own request.judged row is there
// (logJudged's approvalLanded), writes nothing more, and answers refused. The request keeps its
// one row, refused with applied false, whether the refusal committed as the judge's own (the
// model's deny) or as the fenced set's denial of a name a final check of the run denied.
//
// Control: let approvalLanded see only a row whose applied is true, and each row writes a second
// row beside the refusal's.
func TestAPostedRefusalWhoseCommitAnswerWasLostLeavesOneRow(t *testing.T) {
	t.Parallel()
	lost := errors.New("unexpected EOF: the COMMIT's answer was lost")
	for _, c := range []struct {
		name      string
		check     bool
		decidedBy string
	}{
		{"the model's deny", false, judgeActor},
		{"a final check the fenced set denies too", true, PolicyDeniedActor},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key := newJudgeFixture(t)
			req := pendingJudgeable(t, m, enr, key, "ACME-12: rotate the deploy key", 600, "DEEL_API_KEY")
			v := modelDenied(t, m, *req.RecordID)
			if c.check {
				retag(t, m, retagged(t, fixtureStore(m), "DEEL_API_KEY", policy.TagRequesters, otherPerson))
				v = checkDenied(t, m, *req.RecordID, "policy", "the policy denies DEEL_API_KEY to this session now")
			}
			m.testCommitCut = func() error { return lost }
			got, err := m.CommitVerdict(t.Context(), v)
			m.testCommitCut = nil
			if err != nil || got != JudgedRefused {
				t.Fatalf("CommitVerdict with the refusal's COMMIT answer lost = %q, %v; want %q", got, err, JudgedRefused)
			}
			if d := readDecided(t, m, *req.RecordID); d.state != "denied" || d.decidedBy != c.decidedBy || d.events != 1 {
				t.Fatalf("the request after the cut = %+v; want denied once by %s: the COMMIT applied", d, c.decidedBy)
			}
			if judged := readJudged(t, m, *req.RecordID); len(judged) != 1 || judged[0].verdict != JudgedRefused || judged[0].applied != "false" {
				t.Errorf("request.judged rows = %+v; want the refusal's own row alone, refused with applied false", judged)
			}
		})
	}
}

// judgeActor is what a decision the model judge made records as its decider.
const judgeActor = "judge:" + judgeModel

// TestAPostedRefusalWhoseCommitFailedLeavesTheRequestToItsPerson is the posted verdict's half of
// the judge package's in-process TestARefusalWhoseCommitFailedLeavesTheRequestToItsPerson: the
// refusal's COMMIT loses its connection before it applies (testHoldCommit ends the backend).
// CommitVerdict reads that no row of the refusal's is there, and its one row says the refusal did
// not apply (applied false, not_applied naming the COMMIT's failure), hands the request, still
// pending, to its person and ends the hold.
//
// Control: answer the uncertain COMMIT as applied without the read, and the request reads refused
// with no denial behind it.
func TestAPostedRefusalWhoseCommitFailedLeavesTheRequestToItsPerson(t *testing.T) {
	t.Parallel()
	m, enr, key := newJudgeFixture(t)
	req := pendingJudgeable(t, m, enr, key, "ACME-12: rotate the deploy key", 600, "DEEL_API_KEY")
	v := modelDenied(t, m, *req.RecordID)
	var ended bool
	// The decision's own backend, and no other: every test of every package shares one database.
	m.testHoldCommit = func(backend uint32) error {
		return m.Store.Pool.QueryRow(t.Context(), `select pg_terminate_backend($1)`, int64(backend)).Scan(&ended)
	}
	got, err := m.CommitVerdict(t.Context(), v)
	m.testHoldCommit = nil
	if !ended {
		t.Fatal("the hook ended no backend, so the COMMIT did not lose its connection and this proves nothing")
	}
	if err != nil || got != JudgedHandedOver {
		t.Fatalf("CommitVerdict whose refusal's COMMIT failed = %q, %v; want %q", got, err, JudgedHandedOver)
	}
	if state, _, _, held := postedDecisionRow(t, m, req.ID); state != "pending" || held {
		t.Fatalf("the request is %s, held %v; want pending, its hold ended", state, held)
	}
	if d := readDecided(t, m, *req.RecordID); d.events != 0 {
		t.Fatalf("the failed refusal wrote %+v; want no decision event", d)
	}
	judged, notApplied := readJudged(t, m, *req.RecordID), notAppliedOf(t, m, *req.RecordID)
	if len(judged) != 1 || judged[0].verdict != JudgedHandedOver || judged[0].applied != "false" || len(notApplied) != 1 || !strings.Contains(notApplied[0], ErrCommitUncertain.Error()) {
		t.Errorf("request.judged rows = %+v, not_applied %q; want one, handed to the person, applied false, naming the uncertain COMMIT", judged, notApplied)
	}
}

// TestAPostedRefusalRecordsWhatTheAgentIsTold is the posted verdict's half of the judge package's
// in-process TestTheRefusalLineSaysWhatTheAgentWasTold: a refusal a final check of the run made,
// under a fenced set that denies the request too, commits as that set's own denial, recorded by
// PolicyDeniedActor with the set's reason as the detail the agent reads; the model's deny commits
// as the judge's own, with the judge's sentence. Either answers refused, and leaves the judge's
// one row, refused.
//
// Control: commit a check's refusal as the judge's own, and the first row reads the judge's
// sentence under the judge's actor.
func TestAPostedRefusalRecordsWhatTheAgentIsTold(t *testing.T) {
	t.Parallel()
	const why = "the reason names no approved post"
	for _, c := range []struct {
		name, decidedBy, detail string
		check                   bool
	}{
		{"a final check the fenced set denies too", PolicyDeniedActor, "DEEL_API_KEY: " + policy.ReasonRequesterNotListed, true},
		{"the model's deny", judgeActor, judgeRefusal(why), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key := newJudgeFixture(t)
			capture := captureRecords(m)
			req := pendingJudgeable(t, m, enr, key, "ACME-12: rotate the deploy key", 600, "DEEL_API_KEY")
			v := modelDenied(t, m, *req.RecordID)
			if c.check {
				retag(t, m, retagged(t, fixtureStore(m), "DEEL_API_KEY", policy.TagRequesters, otherPerson))
				v = checkDenied(t, m, *req.RecordID, "policy", "the policy denies DEEL_API_KEY to this session now")
			}
			if got, err := m.CommitVerdict(t.Context(), v); err != nil || got != JudgedRefused {
				t.Fatalf("CommitVerdict = %q, %v; want %q", got, err, JudgedRefused)
			}
			if state, decidedBy, detail, _ := postedDecisionRow(t, m, req.ID); state != "denied" || decidedBy != c.decidedBy || detail != c.detail {
				t.Fatalf("the request reads %s by %s, detail %q; want denied by %s, detail %q", state, decidedBy, detail, c.decidedBy, c.detail)
			}
			lines := loggedLines(t, capture, "broker judge: wrote a verdict")
			if len(lines) != 1 || lines[0].level != slog.LevelInfo || lines[0].attrs["refusal"] != c.detail || lines[0].attrs["decided"] != "denied" {
				t.Errorf("refusal lines=%+v; want one INFO line, decided denied, naming the detail %q the agent reads", lines, c.detail)
			}
			if judged := readJudged(t, m, *req.RecordID); len(judged) != 1 || judged[0].actor != judgeActor || judged[0].verdict != JudgedRefused {
				t.Errorf("request.judged rows = %+v; want the judge's one row, refused", judged)
			}
		})
	}
}

// TestAPostedCheckRefusalOfAWithheldNameLeavesTheRequestToItsPerson is the posted verdict's half
// of TestAJudgeCheckDenialOfAWithheldNameLeavesTheRequestToItsPerson: the run's withheld check
// refuses for good a request whose name the session's operator withheld, and the fenced set gives
// that name to its owner to approve. The judge settles no withheld name a person may approve, so
// cipherd writes no denial: one request.judged row hands the request, still pending, to its person,
// its applied false and not_applied naming the refusal's answer, and the owner may approve it.
//
// Control: let the withheld branch of currentPolicyAdmits answer a check's refusal as a denial, and
// the request reads denied.
func TestAPostedCheckRefusalOfAWithheldNameLeavesTheRequestToItsPerson(t *testing.T) {
	t.Parallel()
	m, enr, key := newJudgeFixture(t)
	req := pendingJudgeable(t, m, enr, key, "ACME-12: rotate the deploy key", 600, "DEEL_API_KEY")
	if _, err := m.Store.Pool.Exec(t.Context(), `insert into withheld_secrets (enrollment_id, name) values ($1,'DEEL_API_KEY')`, enr); err != nil {
		t.Fatalf("withhold the name: %v", err)
	}
	got, err := m.CommitVerdict(t.Context(), checkDenied(t, m, *req.RecordID, "withheld", "DEEL_API_KEY is withheld from this session"))
	if err != nil || got != JudgedHandedOver {
		t.Fatalf("CommitVerdict of the withheld check's refusal = %q, %v; want %q", got, err, JudgedHandedOver)
	}
	if state, _, _, held := postedDecisionRow(t, m, req.ID); state != "pending" || held {
		t.Fatalf("the request is %s, held %v; want pending, its hold ended", state, held)
	}
	if d := readDecided(t, m, *req.RecordID); d.events != 0 {
		t.Fatalf("the declined refusal wrote %+v; want no decision event", d)
	}
	judged, notApplied := readJudged(t, m, *req.RecordID), notAppliedOf(t, m, *req.RecordID)
	if len(judged) != 1 || judged[0].verdict != JudgedHandedOver || judged[0].applied != "false" || len(notApplied) != 1 || !strings.Contains(notApplied[0], "withheld") {
		t.Errorf("request.judged rows = %+v, not_applied %q; want one, handed to the person, applied false, naming the withheld name", judged, notApplied)
	}
	if person, err := m.ApplyDecision(t.Context(), *req.RecordID, true, fixtureOperator); err != nil || person.State != "granted" || person.GrantID == "" {
		t.Fatalf("the owner's approval of the withheld name = %+v, %v; want it granted", person, err)
	}
}

// TestAPostedCheckRefusalWhoseDispatchReadFailsLeavesTheRequestToItsPerson is the posted
// verdict's half of the judge package's in-process TestADispatchFailureAtTheRefusalIsNoError: a
// refusal a final check of the run made asks Dispatch what kind of member the session's person is
// before its transaction, and a Dispatch that does not answer decides nothing. cipherd hands the
// request, still pending, to its person with one row naming the failure, and answers handed over,
// which the judge logs as the verdict cipherd wrote. Control: the model's deny asks Dispatch
// nothing for a request of no tagged secret, and commits while Dispatch is down.
func TestAPostedCheckRefusalWhoseDispatchReadFailsLeavesTheRequestToItsPerson(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		check bool
		want  string
	}{
		{"a final check's refusal", true, JudgedHandedOver},
		{"the model's deny (control)", false, JudgedRefused},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key := newJudgeFixture(t)
			capture := captureRecords(m)
			req := pendingJudgeable(t, m, enr, key, "ACME-12: rotate the deploy key", 600, "DEEL_API_KEY")
			v := modelDenied(t, m, *req.RecordID)
			if c.check {
				retag(t, m, retagged(t, fixtureStore(m), "DEEL_API_KEY", policy.TagRequesters, otherPerson))
				v = checkDenied(t, m, *req.RecordID, "policy", "the policy denies DEEL_API_KEY to this session now")
			}
			answerFrom(t, m, dispatchRows(publicTeam)).SetDown(true)
			got, err := m.CommitVerdict(t.Context(), v)
			if err != nil || got != c.want {
				t.Fatalf("CommitVerdict while Dispatch is down = %q, %v; want %q", got, err, c.want)
			}
			judged, notApplied := readJudged(t, m, *req.RecordID), notAppliedOf(t, m, *req.RecordID)
			if !c.check {
				if len(judged) != 1 || judged[0].verdict != JudgedRefused || notApplied[0] != "" {
					t.Errorf("request.judged rows = %+v, not_applied %q; want the refusal's own row, refused", judged, notApplied)
				}
				return
			}
			if state, _, _, held := postedDecisionRow(t, m, req.ID); state != "pending" || held {
				t.Fatalf("the request is %s, held %v; want pending, its hold ended", state, held)
			}
			if d := readDecided(t, m, *req.RecordID); d.events != 0 {
				t.Fatalf("the refusal Dispatch could not check wrote %+v; want no decision event", d)
			}
			if len(judged) != 1 || judged[0].verdict != JudgedHandedOver || judged[0].applied != "false" || len(notApplied) != 1 || notApplied[0] == "" {
				t.Errorf("request.judged rows = %+v, not_applied %q; want one, handed to the person, applied false, naming the failed read", judged, notApplied)
			}
			var warned bool
			for _, r := range capture.Records() {
				if r.Level >= slog.LevelError {
					t.Errorf("the refusal logged ERROR %q; want none for a failed Dispatch read", r.Message)
				}
				warned = warned || r.Level == slog.LevelWarn && strings.Contains(r.Message, "refusal was not applied")
			}
			if !warned {
				t.Error("the refusal logged no WARN saying it was not applied after Dispatch failed")
			}
		})
	}
}

// TestARefusalCutByAStopOrItsCommitIsNoError ports the old in-process regression to CommitVerdict.
// A stop before the refusal commits is INFO, a COMMIT that applied but lost its answer is INFO
// and leaves no second row, and an uncertain COMMIT that did not apply or could not be read is
// WARN. A failed project or member-kind read is WARN too, never the ERROR for an invalid refusal.
func TestARefusalCutByAStopOrItsCommitIsNoError(t *testing.T) {
	t.Parallel()
	uncertain := fmt.Errorf("%w: unexpected EOF", ErrCommitUncertain)
	for _, c := range []struct {
		name   string
		err    error
		landed bool
		unread bool
		want   string
		level  slog.Level
	}{
		{"broker stopped", context.Canceled, false, false, JudgedHandedOver, slog.LevelInfo},
		{"commit applied", uncertain, true, false, JudgedRefused, slog.LevelInfo},
		{"commit not applied", uncertain, false, false, JudgedHandedOver, slog.LevelWarn},
		{"commit unread", uncertain, false, true, AppliedUnknown, slog.LevelWarn},
		{"Dispatch project read failed", fmt.Errorf("%w: dispatch answered 503", ErrProjectAccessUnavailable), false, false, JudgedHandedOver, slog.LevelWarn},
		{"Dispatch member kind unread", &projectaccess.MemberKindUncheckable{Person: fixtureOperator, Err: errors.New("dispatch answered 503")}, false, false, JudgedHandedOver, slog.LevelWarn},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key := newJudgeFixture(t)
			req := pendingJudgeable(t, m, enr, key, "ACME-12: rotate the deploy key", 600, "DEEL_API_KEY")
			capture := captureRecords(m)
			if c.landed {
				m.testCommitCut = func() error { return c.err }
			} else {
				m.testHoldCommit = func(uint32) error { return c.err }
			}
			if c.unread {
				m.testLandedRead = func(uint32) error { return errors.New("the refusal's row could not be read") }
			}
			got, err := m.CommitVerdict(t.Context(), modelDenied(t, m, *req.RecordID))
			if err != nil || got != c.want {
				t.Fatalf("CommitVerdict = %q, %v; want %q", got, err, c.want)
			}
			var found bool
			for _, r := range capture.Records() {
				if r.Level >= slog.LevelError {
					t.Errorf("the refusal logged ERROR %q; want none", r.Message)
				}
				found = found || r.Level == c.level && strings.Contains(r.Message, "refusal")
			}
			if !found {
				t.Errorf("the refusal logged no %s line; want its reconciled outcome at that level", c.level)
			}
			rows := readJudged(t, m, *req.RecordID)
			if len(rows) != 1 || rows[0].verdict != c.want {
				t.Fatalf("judged rows=%+v; want the one row, %s", rows, c.want)
			}
			applied := "false"
			if c.unread {
				applied = AppliedUnknown
			}
			if rows[0].applied != applied {
				t.Errorf("applied=%q; want %q", rows[0].applied, applied)
			}
			if !c.landed {
				if d := readDecided(t, m, *req.RecordID); d.events != 0 || d.state != "pending" {
					t.Errorf("the failed refusal decided %+v; want no event and pending", d)
				}
			}
		})
	}
}
