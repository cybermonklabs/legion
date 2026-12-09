// Every read of Dispatch a run makes before the ask (the policy check's, the project check's and
// the issue read's GETs) is under the one bound of its Dispatch phase, requests.JudgeDispatchOn,
// and the ask read has a dispatchBound of its own. The run's request.judged row is written on a
// context of its own, so neither a slow Dispatch nor the run's own deadline can leave a run that
// asked the model without its row.
package judge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/logtest"
)

// boundTransport records, for each HTTP request the judge's Dispatch client sends, whether its
// context was under the judge's bound on Dispatch (requests.UnderJudgeDispatch).
type boundTransport struct {
	inner   http.RoundTripper
	mu      sync.Mutex
	bounded []bool
}

func (b *boundTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	b.mu.Lock()
	b.bounded = append(b.bounded, requests.UnderJudgeDispatch(r.Context()))
	b.mu.Unlock()
	return b.inner.RoundTrip(r)
}

func (b *boundTransport) calls() []bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]bool(nil), b.bounded...)
}

// TestEveryDispatchReadOfARunIsUnderTheOneBound is the judge's half of the class test whose
// machine half is requests' TestNoDispatchReadOnTheJudgesPathSkipsItsBound: the policy check
// (JudgePolicy, which reads what Dispatch holds of a tagged name), the project check
// (JudgeProject) and both of the issue read's GETs run under requests.JudgeDispatchOn, the one
// bound the run's arithmetic gives its Dispatch phase. A run that made none of them, or no GET, is
// a failure too: a list without them cannot say whether they are bounded. It runs on the broker's
// own phase, JudgeDispatchOn on the wall clock as a Runner with no Options.Clock makes it, so it
// also holds that phase's length: the deadline the phase's first read saw falls dispatchBound
// after a moment inside the run, and a judge that cut the phase short before that read fails here.
func TestEveryDispatchReadOfARunIsUnderTheOneBound(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	opts := testOptions(t, dispatch, model, machine)
	transport := &boundTransport{inner: opts.Dispatch.HTTP.Transport}
	client := *opts.Dispatch.HTTP
	client.Transport = transport
	opts.Dispatch.HTTP = &client
	before := time.Now()
	New(t.Context(), opts).run(t.Context(), pending())
	after := time.Now()
	switch seen := machine.phaseTimes().seen; {
	case seen.IsZero():
		t.Error("no read came under the run's Dispatch phase with a deadline on its context")
	case seen.Before(before.Add(dispatchBound)) || seen.After(after.Add(dispatchBound)):
		t.Errorf("the phase's first read saw a deadline %s after the run began (the run took %s); want dispatchBound, %s, after a moment inside the run", seen.Sub(before), after.Sub(before), dispatchBound)
	}

	if applied, _ := machine.rows(); len(applied) != 1 {
		t.Fatalf("the run applied %d approvals; want 1, so every read was made", len(applied))
	}
	calls := machine.boundedCalls()
	for _, want := range []string{"JudgePolicy", "JudgeProject"} {
		found := false
		for _, c := range calls {
			if c.method == want {
				found = true
				if !c.bounded {
					t.Errorf("%s was asked outside the judge's bound on Dispatch (requests.UnderJudgeDispatch)", want)
				}
			}
		}
		if !found {
			t.Errorf("the run never called %s; want it called, under the bound", want)
		}
	}
	gets := transport.calls()
	if len(gets) != 2 {
		t.Errorf("the issue check sent %d requests; want its 2 GETs", len(gets))
	}
	for i, bounded := range gets {
		if !bounded {
			t.Errorf("the issue check's GET %d was sent outside the judge's bound on Dispatch (requests.UnderJudgeDispatch)", i+1)
		}
	}
}

// TestTheJudgedRowIsWrittenOnAContextOfItsOwn: an approval whose final checks run out of time
// still leaves its key's result. Here the run has JudgeRowReserve and 500 ms left and the
// approval's reads take an hour, so only the bound the run's end gives those reads ends them: at
// 500 ms, JudgeRowReserve before that end, and not at once. The run's own context is cancelled
// before the write, as a broker stopping cancels it, and the result is still committed by its
// own transaction, on a context of its own (rowContext) which the run's cancellation does not
// reach, in the JudgeRowReserve the bound left. A result written on the run's context would find
// that context ended: its reads would end at once and its transaction would commit nothing.
func TestTheJudgedRowIsWrittenOnAContextOfItsOwn(t *testing.T) {
	t.Parallel()
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.applyTakes = time.Hour
	runner := New(t.Context(), testOptions(t, dispatch, model, machine))
	const left = 500 * time.Millisecond
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), requests.JudgeRowReserve+left)
	cancel()
	writeAnswer(t, runner, ctx, ordinaryAnswer())
	if took := time.Since(start); took < left {
		t.Errorf("the approval's reads ended %s after the write began; want them held to the bound the run's end gives them, %s", took, left)
	}

	applied, logged := machine.rows()
	if len(applied) != 0 || len(logged) != 1 || len(machine.results) != 1 || len(machine.evidence) != 0 {
		t.Fatalf("the run applied %d approvals, logged %d rows, committed %d results and saved %d evidence rows; want the failed approval's result committed by its own transaction", len(applied), len(logged), len(machine.results), len(machine.evidence))
	}
	if logged[0]["applied"] != false {
		t.Errorf("the row reads applied %v; want false: the approval wrote nothing", logged[0]["applied"])
	}
	if key := machine.keys[testSecret]; !strings.Contains(key.Error, context.DeadlineExceeded.Error()) || key.Result != "pending" {
		t.Errorf("the key reads %+v; want it pending, its error the bound that ended the approval's reads", key)
	}
}

// TestADispatchFailureAtTheApprovalIsNoRefusal: an approval that fails because Dispatch could not
// be asked whether the request is still the judge's, or because the broker could not learn
// whether Dispatch calls the session's person a restricted member
// (*projectaccess.MemberKindUncheckable, requests.Machine.restrictedOperator), is logged as that,
// at WARN, and never as the ERROR saying the judge's grant was refused, which is for a refusal the
// judge should never have reached. A member-kind read that failed because the run itself gave up
// (context.Canceled) says nothing of Dispatch: it is logged at INFO, on notApplied's line for the
// broker stopping under the approval. The request waits for its person in each case.
func TestADispatchFailureAtTheApprovalIsNoRefusal(t *testing.T) {
	for _, c := range []struct {
		name    string
		failure error
		level   slog.Level
	}{
		{"Dispatch could not say whether the request is the judge's", fmt.Errorf("%w: dispatch answered 503", requests.ErrProjectAccessUnavailable), slog.LevelWarn},
		{"Dispatch could not say the person's member kind", &projectaccess.MemberKindUncheckable{Person: "sami@example.com", Err: errors.New("projectaccess: dispatch answered /api/v1/access/person 503")}, slog.LevelWarn},
		{"the run gave up on the member-kind read", &projectaccess.MemberKindUncheckable{Person: "sami@example.com", Err: fmt.Errorf("projectaccess: ask dispatch: %w", context.Canceled)}, slog.LevelInfo},
	} {
		t.Run(c.name, func(t *testing.T) {
			var records logtest.Recorder
			logtest.SetDefault(t, &records)
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			machine.admissionErr = c.failure
			writeAnswer(t, New(t.Context(), testOptions(t, dispatch, model, machine)), t.Context(), ordinaryAnswer())
			if _, logged := machine.rows(); len(logged) != 1 {
				t.Fatalf("the run logged %d rows; want the failed approval's row", len(logged))
			}
			var found bool
			for _, r := range records.Records() {
				if r.Level >= slog.LevelError {
					t.Errorf("the run wrote the ERROR line %q; want none: the approval was not refused", r.Message)
				}
				var namesRecord bool
				r.Attrs(func(a slog.Attr) bool {
					namesRecord = namesRecord || (a.Key == "record" && a.Value.String() == pending().RecordID)
					return true
				})
				if namesRecord && strings.Contains(r.Message, "approval") && r.Level == c.level && !strings.Contains(r.Message, "refused") {
					found = true
				}
			}
			if !found {
				t.Errorf("the run wrote no %v line naming the record's approval without calling it refused; want one", c.level)
			}
		})
	}
}

// TestADispatchFailureAtTheRefusalIsNoError: a refusal a final check of the run made
// (requests.DeniedByCheck) asks Dispatch whether the session's person is a restricted member
// before its transaction (requests.Machine.restrictedOperator), and what the policy's check of
// the request's projects needs. A refusal that fails because Dispatch could not say what kind of
// member the person is (*projectaccess.MemberKindUncheckable), or could not be asked, is logged as
// that, at WARN, and never as the ERROR saying the judge's refusal was refused, which is for a
// refusal the judge should never have reached. The request waits for its person in each case,
// and the run writes its row.
//
// Control: leave *projectaccess.MemberKindUncheckable out of the refusal's WARN case, and the
// member-kind row logs that ERROR.
func TestADispatchFailureAtTheRefusalIsNoError(t *testing.T) {
	for _, c := range []struct {
		name    string
		failure error
	}{
		{"Dispatch could not be asked what the policy's check needs", fmt.Errorf("%w: dispatch answered 503", requests.ErrProjectAccessUnavailable)},
		{"Dispatch could not say the person's member kind", &projectaccess.MemberKindUncheckable{Person: "sami@example.com", Err: errors.New("projectaccess: dispatch answered /api/v1/access/person 503")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var records logtest.Recorder
			logtest.SetDefault(t, &records)
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			machine.admissionErr = c.failure
			row := verdictRow{checks: []check{{Check: checkPolicy, Detail: "the policy denies " + testSecret + " to this session now", Final: true}}}
			writeAnswer(t, New(t.Context(), testOptions(t, dispatch, model, machine)), t.Context(), row)
			if got := machine.received[testSecret]; got.Denial != requests.DeniedByCheck || got.Verdict != Deny {
				t.Fatalf("the run did not submit the final check's refusal: %+v", got)
			}
			if _, logged := machine.rows(); len(logged) != 1 {
				t.Fatalf("the run logged %d rows; want the row of the refusal that was not applied", len(logged))
			}
			var found bool
			for _, r := range records.Records() {
				if r.Level >= slog.LevelError {
					t.Errorf("the run wrote the ERROR line %q; want none: Dispatch failed, nothing refused the judge's refusal", r.Message)
				}
				var namesRecord bool
				r.Attrs(func(a slog.Attr) bool {
					namesRecord = namesRecord || (a.Key == "record" && a.Value.String() == pending().RecordID)
					return true
				})
				if namesRecord && r.Level == slog.LevelWarn && strings.Contains(r.Message, "refusal was not applied") {
					found = true
				}
			}
			if !found {
				t.Errorf("the run wrote no WARN line saying the record's refusal was not applied; want one")
			}
		})
	}
}
