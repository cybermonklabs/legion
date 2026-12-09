package requests

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// finalGrantLines is each record among records whose message is message, as its level and its
// attributes' texts by key.
func finalGrantLines(records []slog.Record, message string) []map[string]string {
	var lines []map[string]string
	for _, r := range records {
		if r.Message != message {
			continue
		}
		line := map[string]string{"level": r.Level.String()}
		r.Attrs(func(a slog.Attr) bool {
			line[a.Key] = a.Value.String()
			return true
		})
		lines = append(lines, line)
	}
	return lines
}

// TestTheSweepRunsAFailedFinalGrantCheckAgain: a request whose two keys are both granted, but
// whose final grant check at its last key's result met a stale group read, stays pending with both
// keys' results kept, and so it stays through every sweep while the read is stale, the sweep
// logging the check's cause once. Once the group is read fresh, the next sweep grants it once and
// wakes its session once. A request whose recheck meets a deterministic denial instead, an
// excluded requester on the later key while the earlier key's group is still stale, is denied once
// with that reason. DEEL_API_KEY is a group's, which a member approves once the key is handed to
// its person; SECOND_JUDGED_KEY is a person's, which the judge grants last, its own admission
// reading no group.
func TestTheSweepRunsAFailedFinalGrantCheckAgain(t *testing.T) {
	t.Parallel()
	for _, ending := range []string{"granted", "denied"} {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			f := newGroupFixture(t)
			m := f.m
			m.Judge = func(PendingRequest) {}
			retag(t, m,
				policytest.Judged(policytest.Secret("DEEL_API_KEY", approversForm, policy.TierJudge, "deel-v1"), 900, "ordinary"),
				policytest.Judged(policytest.Secret(secondJudgeKey, groupOwner, policy.TierJudge, "second-v1"), 900, "ordinary"))
			r := scopedPending(t, m, f.asker, f.askerKey, "DEEL_API_KEY", secondJudgeKey)
			if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{"DEEL_API_KEY"}, "no verdict", false); err != nil {
				t.Fatal(err)
			}
			session, err := m.signInToThePage(t.Context(), groupMember)
			if err != nil {
				t.Fatal(err)
			}
			if d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, "DEEL_API_KEY"), true, session); err != nil || d.Key.Result != "granted" || d.GrantID != "" {
				t.Fatalf("the member's approval of the group's key = %+v, %v; want it granted and the request pending", d, err)
			}
			f.directory.MarkStale(approversGroup)
			last, err := m.ApplyJudgeKeyResult(t.Context(), keyClaim(t, m, r, secondJudgeKey), JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant", Reason: "the guidance admits this work"})
			if err != nil || last.AdmissionError != nil || last.Key.Result != "granted" || last.State != "pending" || last.GrantID != "" || last.FinalizeError == nil {
				t.Fatalf("the last key's grant behind a stale group = %+v, %v; want the key granted, the request pending and the final check's cause", last, err)
			}
			kept := keyState(t, m, r)

			capture := &logtest.Recorder{}
			var woken []wakeCall
			sweeper := &Sweeper{Enrollments: enrollments(t, m.Store), Machine: m, MachineLogins: machineLogins(t, m), OAuth: oauthstore.New(m.Store.Pool),
				Interval: time.Hour, Log: slog.New(capture), Wake: func(_ context.Context, enrollmentID, requestID, state string) {
					woken = append(woken, wakeCall{enrollmentID, requestID, state})
				}}
			for range 2 {
				sweeper.Tick(t.Context())
			}
			if s := keyState(t, m, r); s.State != "pending" || !reflect.DeepEqual(s.Keys, kept.Keys) {
				t.Fatalf("sweeps while the group is stale left the request %s with keys %+v; want it pending with %+v", s.State, s.Keys, kept.Keys)
			}
			if g, e, a := terminalCounts(t, m, r); g != 0 || e != 0 || a != 0 || len(woken) != 0 {
				t.Fatalf("sweeps while the group is stale wrote grants/events/audits %d/%d/%d and woke %+v; want none", g, e, a, woken)
			}
			stale := finalGrantLines(capture.Records(), FinalGrantFailedMessage)

			switch ending {
			case "granted":
				f.directory.Set(approversGroup, groupMember, secondMember)
			case "denied":
				excluded := policytest.Judged(policytest.Secret(secondJudgeKey, groupOwner, policy.TierJudge, "second-v1"), 900, "ordinary")
				excluded.Tags[policy.TagRequesters] = groupOwner
				retag(t, m, excluded)
			}
			for range 2 {
				sweeper.Tick(t.Context())
			}
			s := keyState(t, m, r)
			if !reflect.DeepEqual(s.Keys, kept.Keys) {
				t.Fatalf("the sweep's check changed the keys to %+v; want %+v", s.Keys, kept.Keys)
			}
			grants := 0
			if ending == "granted" {
				grants = 1
			}
			if g, e, a := terminalCounts(t, m, r); s.State != ending || g != grants || e != 1 || a != 1 {
				t.Fatalf("after the sweeps the request is %s with grants/events/audits %d/%d/%d; want %s once", s.State, g, e, a, ending)
			}
			if ending == "denied" {
				reason := (&policyDenial{name: secondJudgeKey, reason: policy.CallerReason(policy.ReasonRequesterNotListed)}).Error()
				if s.DecidedBy != PolicyDeniedActor || s.Detail != reason {
					t.Fatalf("the request was denied by %q for %q; want %q for %q", s.DecidedBy, s.Detail, PolicyDeniedActor, reason)
				}
			}
			if !slices.Equal(woken, []wakeCall{{f.asker, r.ID, ending}}) {
				t.Fatalf("the sweeps woke %+v; want the request's session once, %s", woken, ending)
			}
			want := []map[string]string{{"level": "WARN", "record": *r.RecordID, "request": r.ID, "error": last.FinalizeError.Error()}}
			if !reflect.DeepEqual(stale, want) {
				t.Fatalf("two sweeps while the group was stale logged %v; want the check's cause once: %v", stale, want)
			}
			if got := finalGrantLines(capture.Records(), FinalGrantFailedMessage); !reflect.DeepEqual(got, want) {
				t.Fatalf("the sweeps logged the check's failure as %v; want it once, before the request ended: %v", got, want)
			}
			ended := []map[string]string{{"level": "INFO", "record": *r.RecordID, "request": r.ID, "state": ending, "detail": s.Detail}}
			if got := finalGrantLines(capture.Records(), FinalGrantEndedMessage); !reflect.DeepEqual(got, ended) {
				t.Fatalf("the sweeps logged %v; want the request's end once: %v", got, ended)
			}
		})
	}
}
