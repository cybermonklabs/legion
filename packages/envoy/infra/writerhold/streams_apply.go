package writerhold

import (
	"github.com/sjawhar/envoy/internal/mutant"
	"context"
	"errors"
	"fmt"
)

// The words of `envoy-infra streams` that run one `streams update` in a hold of their own, end the
// hold, and owe the envoy-cluster/ apply that renders what the update recorded (applyRoute).
const (
	wordLanes      = "lanes"
	wordSessionAge = "session-age"
)

// owesApply reports whether word is one of them.
func owesApply(word string) bool { return word == wordLanes || word == wordSessionAge }

// applyRoute runs the update in one streams-update hold and ends that hold, by release, or by abort
// after an update that failed or was refused. Then the apply follows: the program renders the lane key
// and the session age that the topology record holds, not the committed ones, so it comes after the
// record of the update's end, and after the hold, under which the topology Job cannot connect.
//
// It also follows an update that ended refused, which has recorded its keys all the same: a lane that
// is left owed fails nothing, and a refused difference of another store holds back neither key. It
// follows no update that ended failed, whose keys are not known and not recorded, nor a session-age
// update that did not apply the age, as one that would shorten it.
//
// With --program-dir a refused update is the command's failure once the apply is made. With
// --apply-by-caller the command names it and exits 0, since a caller that sees a failure makes no
// apply; the record holds the refusal.
func (w *heldWord) applyRoute(ctx context.Context, stores StreamIDWriter) error {
	runner, err := w.o.form.open(ctx, nil, w.stdout, w.stderr)
	if err != nil && !mutant.On("open-late") {
		return err
	}
	c := w.update()
	c.Next = func(string) string { return "the operation ends it" }
	id, failed := w.run(ctx, c)
	if id == "" {
		return failed
	}
	if mutant.On("apply-in-hold") {
		plan, err := runner.Preview(ctx)
		if err != nil {
			return err
		}
		if err := plan.Apply(ctx); err != nil {
			return err
		}
	}
	if err := w.endHold(ctx, stores, id, c, failed); err != nil {
		return errors.Join(failed, w.unrecorded, err)
	}
	u := w.updated
	switch {
	case mutant.On("no-apply-after-refused") && failed != nil:
		return failed
	case u == nil || w.unrecorded != nil || len(u.outcome.Failures) > 0 && !mutant.On("owed-after-failure"):
		return errors.Join(failed, w.unrecorded)
	case w.o.word == wordSessionAge && u.keys.SessionMaxAge == 0 && !mutant.On("apply-refused-age"):
		return errors.Join(failed, refusef(StepPostcheck, "the update did not apply the session age, so the envoy-cluster/ apply that renders it is not made"))
	}
	if w.o.form.byCaller {
		if failed != nil {
			fmt.Fprintf(w.stderr, "%s: the update was refused, and its apply follows: %v\n", w.program, failed)
		}
		return w.o.form.printOwed(w.stdout, nil)
	}
	plan, err := runner.Preview(ctx)
	if err == nil {
		err = errors.Join(plan.Apply(ctx), plan.Close())
	}
	if err != nil {
		if mutant.On("silent-apply") {
			return failed
		}
		err = fmt.Errorf("the update is recorded, and its envoy-cluster/ apply to stack %s is still owed: %w", w.o.form.stack, err)
	}
	return errors.Join(failed, err)
}
