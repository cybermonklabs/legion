package main

import (
	"strings"
	"testing"
)

func TestAnInfraDrainKeepsEachRequestAndItsDownstreamEffect(t *testing.T) {
	t.Parallel()
	t.Run("one completed request does not finish two other parents for the same pull", func(t *testing.T) {
		t.Parallel()
		store := storeWithBaseReads(t)
		target := "[" + pull("205", currentFence, "") + "]"
		alter(t, store, baseReadRow, 2001, target)
		alter(t, store, baseReadRow, 2002, target)
		alter(t, store, baseReadRow, 2003, target)
		alter(t, store, `update outbox set next_at = now() + interval '1 hour' where id = 2003`)
		alter(t, store, `insert into base_merge_read_outcomes (outbox_id, repo, number, outcome)
			values (2001, 'acme/widgets', 205, 'no_answer')`)
		o := checkStore(t, store, options{})
		requireRefused(t, o, "versions", "20261225192954")
		requireRefused(t, o, "versions", "base_merge_read_outcomes", "1 row(s) of 1 open request(s)")
		requireRefused(t, o, "base reads", "2 target(s) are still owed an answer")
		for _, when := range []string{"before: ", "after:  "} {
			if !strings.Contains(o.stdout, when+"outcomes in the table: answered=0 no_answer=1 superseded=0") {
				t.Errorf("the completed no_answer receipt was absent from %q", when)
			}
		}
	})

	t.Run("a pending forward comparison holds after the three input queues empty", func(t *testing.T) {
		t.Parallel()
		store := storeWithBaseReads(t)
		alter(t, store, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
			values (2011, 'forward_merge_read', 'FIX-1', jsonb_build_object('id', 'pending-comparison',
				'generation', 1, 'task', 'default', 'repo', 'acme/widgets', 'number', 205,
				'baseBranch', 'main', 'from', repeat('3', 40), 'head', repeat('4', 40), 'carry', true),
				0, now() + interval '10 minutes', '')`)
		o := checkStore(t, store, options{})
		requireRefused(t, o, "versions", "20261225192954")
		requireRefused(t, o, "versions", "base_merge_read_outcomes", "0 row(s) of 0 open request(s)")
		requireRefused(t, o, "base reads", "forward_merge_read")
		if strings.Contains(o.stdout, "the store holds no base read") {
			t.Error("the checker declared the drain empty while its forward comparison was still queued")
		}
	})
}
