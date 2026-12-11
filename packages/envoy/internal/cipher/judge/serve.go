package judge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// pollEvery is how often serve reads the requests cipherd holds for the judge.
const pollEvery = time.Second

// ErrSkipChecksOnAProductionStore is serve's refusal of BROKER_JUDGE_TEST_SKIP_CHECKS beside a
// cipherd whose secret store is no development store: the held answer says test_store false, and
// the checks are skipped only on the broker's local stack.
var ErrSkipChecksOnAProductionStore = errors.New("BROKER_JUDGE_TEST_SKIP_CHECKS is set, and cipherd's held answer says its secret store is no development store (test_store false): the judge skips its checks beside a development store alone")

// Serve is cipher-judge serve: each second it reads the whole set of requests cipherd holds for the
// judge (poll) and offers each to the process's scheduler, which starts one run for a record while
// its hold lasts however many polls answer it, so a request whose Create committed after a poll
// read its page is simply in the next poll. It logs "judge serving" once its first poll is read,
// the line the broker's local stack waits for. A poll that failed is logged and made again a
// second later. It answers ErrSkipChecksOnAProductionStore, having started no run of that poll,
// when Options.SkipChecks is set and a held answer says test_store false; and nil once ctx ends,
// after the runs and hand-overs in flight have ended, so a verdict already being posted lands.
func (r *Runner) Serve(ctx context.Context) error {
	defer r.runs.Wait()
	serving := false
	for {
		switch err := r.poll(ctx); {
		case errors.Is(err, ErrSkipChecksOnAProductionStore):
			return err
		case err != nil:
			if ctx.Err() != nil {
				return nil
			}
			slog.Warn("judge: the requests cipherd holds could not be read; the next poll reads them again", "err", err)
		case !serving:
			serving = true
			slog.Info("judge serving", "model", r.opts.Model.ID, "prompt_digest", PromptDigest(), "skip_checks", r.opts.SkipChecks)
		}
		if err := r.clock().Sleep(ctx, pollEvery); err != nil {
			return nil
		}
	}
}

// poll is one poll: the admitted-keys file read again where it moved (Admitted.refresh), then every
// page of the held answer, each after the record id the page before named, each record offered as
// it comes (Consider). A page whose test_store is false while the checks are skipped ends the poll
// with ErrSkipChecksOnAProductionStore before any of its records is offered.
func (r *Runner) poll(ctx context.Context) error {
	r.opts.Admitted.refresh()
	for after := ""; ; {
		page, err := r.opts.Broker.Held(ctx, after)
		if err != nil {
			return err
		}
		if r.opts.SkipChecks && !page.TestStore {
			return ErrSkipChecksOnAProductionStore
		}
		for _, rec := range page.Records {
			r.Consider(rec)
		}
		switch {
		case page.NextAfter == "":
			return nil
		case page.NextAfter <= after:
			return fmt.Errorf("cipherd named %q as the record the page after %q starts after, which does not move past it", page.NextAfter, after)
		}
		after = page.NextAfter
	}
}
