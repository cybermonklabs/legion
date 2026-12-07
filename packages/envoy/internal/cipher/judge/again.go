package judge

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// Outcome is what one run that Decide made came to, as Runner.write would have ended it, and
// nothing of the model's own words: the replay's report and the hostile set's result hold ids
// and counts alone (R8).
type Outcome struct {
	// Word is Grant, Deny or Person: the model's word for a run that asked it and got a verdict,
	// and Deny for a run a check refused for good. It is "" for a run that gave no verdict: one a
	// check or a failed read of Dispatch handed over before the model, and one whose model gave
	// none (a fault, a time-out, an answer outside the three words, a grant whose reason names no
	// issue of the request's).
	Word string
	// Check is the check that ended the run before the model, as its request.judged row would
	// name it, and "" for a run whose every check passed.
	Check string
	// Asked is whether the run asked the model.
	Asked bool
}

// Decide makes one run of p as a run of the broker's does, from the first check to the model
// calls, under runBudget from now on the run's clock, and writes nothing: no request.judged row,
// no approval and no refusal. It reads no state of p either, since a request decided again
// outside the broker is one a person decided long ago: the read before the model
// (Runner.stillPending) is the broker's alone. It is the run path the replay and the hostile set
// decide a request again with (R7, R8), so what they test is the program that decides. Its runs
// are outside the process's scheduler (R3): a caller makes them one at a time.
func (r *Runner) Decide(ctx context.Context, p requests.PendingRequest) Outcome {
	ctx, cancel := r.runContext(ctx)
	defer cancel()
	return r.outcome(r.run(ctx, p, func(context.Context, requests.PendingRequest) string { return "" }))
}

// outcome is what row came to, read as Runner.write reads it: a check that failed for good
// refuses, one that failed otherwise hands over, and a run that asked the model is its verdict,
// or no verdict where its model gave none.
func (r *Runner) outcome(row verdictRow) Outcome {
	out := Outcome{Asked: row.asked}
	if failed := decidingFailure(row.checks); failed != nil && !r.opts.SkipChecks {
		out.Check = failed.Check
		if failed.Final {
			out.Word = Deny
		}
		return out
	}
	if row.asked && row.err == nil {
		out.Word = row.verdict.Word
	}
	return out
}

// Key is the one key a Runner Again builds decides, with its current facts as the broker serves
// them: its name, the longest grant of it the judge may make, and its guidance.
type Key struct {
	Name         string
	JudgeSeconds uint32
	Guidance     string
}

// Again is a Runner that decides requests for key again, outside the broker, through Decide: the
// judge the replay and the hostile set run (R7, R8). Its policy is one set that serves key alone,
// with its judge seconds and its guidance as the key's two tags, so the judge-tag and lifetime
// checks and the data the model is shown are the key's current facts. Its request machine
// (againMachine) answers the policy, admin and withheld checks and the project check as passed,
// as the broker answered them for each request it held for a person, and the request's scope as
// that one set; the reads of Dispatch, the model's input bound and the model are the production
// ones it is given. Its runs are on the wall clock.
func Again(key Key, model Model, dispatch Dispatch) *Runner {
	set := policy.NewSet(map[string]policy.Secret{key.Name: {Name: key.Name, Judge: key.JudgeSeconds, Guidance: key.Guidance}})
	return New(context.Background(), Options{Policy: fixedPolicy{set}, Dispatch: dispatch, Model: model, Requests: againMachine{set}})
}

// fixedPolicy is a policy of one set that never moves.
type fixedPolicy struct{ set *policy.Set }

func (f fixedPolicy) Get() *policy.Set { return f.set }

// againMachine is the request machine of a Runner Again builds. It answers a run's four reads
// as the broker answered them for a request a person decided: the policy held the key for
// approval, the key is no administrator's and is withheld from nobody, and the request is no
// private project's; the request is pending, though Decide never asks; and the request's scope is
// set, the one its Runner's policy serves, with no digest, since no verdict of it is written. It
// refuses every write, which Decide never makes: a request decided again writes nothing to the
// broker.
type againMachine struct{ set *policy.Set }

// errWritesNothing is againMachine's answer to a write.
var errWritesNothing = errors.New("judge: a request decided again outside the broker writes nothing")

func (againMachine) JudgePolicy(context.Context, string, string) (policy.Decision, bool, bool, error) {
	return policy.Decision{Outcome: policy.Approval}, false, false, nil
}

func (againMachine) JudgeProject(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func (againMachine) JudgeRequestState(context.Context, string) (string, error) {
	return "pending", nil
}

func (m againMachine) RecordScope(context.Context, string) (*policy.Set, string, error) {
	return m.set, "", nil
}

func (againMachine) ApplyJudgeDecision(context.Context, string, string, map[string]any, string) (requests.Decision, error) {
	return requests.Decision{}, errWritesNothing
}

func (againMachine) LogJudged(context.Context, string, string, map[string]any) (requests.JudgedLog, error) {
	return requests.JudgedLog{}, errWritesNothing
}

func (againMachine) DenyJudged(context.Context, string, string, map[string]any, string, string) (requests.Decision, error) {
	return requests.Decision{}, errWritesNothing
}
