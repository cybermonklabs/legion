package judge

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// Outcome is what one run that Decide made came to, as cipherd would read its verdict, and nothing
// of the model's own words: the replay's report and the hostile set's result hold ids and counts
// alone (R8).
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

// Decide makes one run of rec as a run of serve's does, from the first check to the model calls,
// under runBudget from now on the run's clock, and posts nothing: no verdict reaches cipherd. It
// reads rec nowhere again either, since a request decided again outside cipherd is one a person
// decided long ago: the read before the model (Runner.reread) is serve's alone. It is the run path
// the replay and the hostile set decide a request again with (R7, R8), so what they test is the
// program that decides. Its runs are outside the process's scheduler (R3): a caller makes them one
// at a time.
func (r *Runner) Decide(ctx context.Context, rec wire.JudgeHeldRecord) Outcome {
	ctx, cancel := r.runContext(ctx)
	defer cancel()
	return r.outcome(r.run(ctx, newRequest(rec), func(_ context.Context, p request) (request, error) { return p, nil }))
}

// outcome is what row came to, read as cipherd reads its verdict: a check that failed for good
// refuses, one that failed otherwise hands over, and a run that asked the model is its verdict,
// or no verdict where its model gave none.
func (r *Runner) outcome(row verdictRow) Outcome {
	out := Outcome{Asked: row.asked}
	if failed := decidingFailure(row.checks); failed != nil && (!r.opts.SkipChecks || !row.asked) {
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
// them: its name, the longest grant of it the judge may make, its guidance, and the kind of target
// it declares (wire.JudgeKey.TargetKind), "" for none, which the target check holds a request to.
type Key struct {
	Name         string
	JudgeSeconds uint32
	Guidance     string
	TargetKind   string
}

// Held is a request for k alone, record and request id, its signed reason, lifetime and target
// (nil for none), from a requester whose credential names projects (nil for none), which the issue
// check holds the reason's issue to, as cipherd's held answer would answer it on the key's current
// facts: k of tier judge, with its guidance, judge seconds and target kind, which the policy held
// for approval, which is no administrator's, is withheld from nobody and belongs to no private
// project, as the broker answered each request it held for a person.
func (k Key) Held(id, reason string, lifetime *int, target *wire.JudgeTarget, projects []string) wire.JudgeHeldRecord {
	return wire.JudgeHeldRecord{
		RecordID: id, RequestID: id, Names: []string{k.Name}, Reason: reason, Projects: append([]string{}, projects...), LifetimeSeconds: lifetime,
		Target: target,
		Keys: []wire.JudgeKey{{
			Name: k.Name, Tier: wire.JudgeTier, Guidance: k.Guidance, GuidanceDigest: Digest([]byte(k.Guidance)),
			MaxGrantSeconds: int64(k.JudgeSeconds), TargetKind: k.TargetKind,
		}},
		Checks: []wire.JudgeKeyChecks{{Name: k.Name, Decided: true, JudgeSeconds: int64(k.JudgeSeconds), Outcome: outcomeApproval}},
	}
}

// Again is a Runner that decides requests for key again, outside cipherd, through Decide: the
// judge the replay and the hostile set run (R7, R8). It decides each request Key.Held answers, on
// the key's current facts, with the reads of Dispatch, the model's input bound and the model it
// is given, the production ones, and its admitted check names key under its guidance now, model
// and this judge's prompt, as the live judge's would once the key's replay admitted it. Its broker
// refuses everything, which Decide never asks. Its runs are on the wall clock.
func Again(key Key, model Model, dispatch Dispatch) *Runner {
	return New(context.Background(), Options{Broker: againBroker{}, Dispatch: dispatch, Model: model, Admitted: admittedAs(key, model.ID)})
}

// againBroker is the broker of a Runner Again builds, which a request decided again outside cipherd
// never reaches.
type againBroker struct{}

// errWritesNothing is againBroker's answer to every call.
var errWritesNothing = errors.New("judge: a request decided again outside cipherd reads and writes nothing of cipherd's")

func (againBroker) Held(context.Context, string) (wire.JudgeHeldResponse, error) {
	return wire.JudgeHeldResponse{}, errWritesNothing
}

func (againBroker) Record(context.Context, string) (wire.JudgeHeldRecord, error) {
	return wire.JudgeHeldRecord{}, errWritesNothing
}

func (againBroker) Verdict(context.Context, wire.JudgeVerdict) (wire.JudgeVerdictResponse, error) {
	return wire.JudgeVerdictResponse{}, errWritesNothing
}
