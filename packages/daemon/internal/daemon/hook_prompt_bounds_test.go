package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAHookPromptPastItsHourOrToARoleNotComingIsNeverPublished(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		age       time.Duration
		failed    bool
		delivered int
		says      string
	}{
		{name: "control: a held role inside the hour", age: time.Minute, delivered: 1},
		{name: "a held role past the hour", age: 2 * time.Hour, says: "the hour after the hook fired passed and no session of the implementer took it"},
		{name: "a held role whose claim failed", age: time.Minute, failed: true, says: "the implementer's claim failed to start, so no session of it will hold the role again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			publisher := &holderPublisher{}
			runner, sup, pool := hookRunner(t, publisher)
			if tc.failed {
				failedClaim(t, sup, claim.RoleImplementer)
			}
			hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-tc.age))

			drainAt(t, runner, 0, "drain the hook prompt")

			if reached := deliveriesTo(publisher, notify.RoleTopicPrefix+string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))); reached != tc.delivered {
				t.Fatalf("the prompt reached the implementer %d times, want %d, and no publish at all of a prompt that ended", reached, tc.delivered)
			}
			if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
				t.Fatalf("hook-prompt rows left = %d, want the row finished", left)
			}
			held := heldMessages(t, pool)
			if tc.says == "" {
				if len(held) != 0 {
					t.Fatalf("comments on the issue = %+v, want none for a delivered prompt", held)
				}
				return
			}
			if len(held) != 1 {
				t.Fatalf("comments on the issue = %+v, want one", held)
			}
			requireSays(t, held[0].body, tc.says, firedHook.Prompt)
		})
	}
}

func TestAMessageRowAPostTriedIsNoOpenWindow(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	failedClaim(t, sup, claim.RoleImplementer)
	posting := &outboxDispatch{postErr: errors.New("the answer was lost after Dispatch committed the message")}
	runner.dispatch = posting
	hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-time.Minute))
	opened := drainAt(t, runner, 0, "the first prompt's end")
	drainAt(t, runner, time.Hour+time.Second, "the message's first post")
	retried := heldMessages(t, pool)
	if len(posting.messages) != 1 || len(retried) != 1 || !retried[0].due.After(opened.Add(time.Hour+time.Second)) {
		t.Fatalf("UNKNOWN: %d posts and message rows %+v, not one post with the row on its retry backoff, so the row tests nothing", len(posting.messages), retried)
	}
	posting.bodies = append(posting.bodies, posting.messages[0])
	posting.postErr = nil

	hookRowMadeAt(t, runner, pool, loopHook, time.Now())
	drainAt(t, runner, time.Hour+2*time.Second, "the second prompt's end")
	drainAt(t, runner, 2*time.Hour+3*time.Second, "the second message's post")
	named := 0
	for _, body := range posting.messages {
		if strings.Contains(body, loopHook.Prompt) {
			named++
			if strings.Contains(body, firedHook.Prompt) {
				t.Fatalf("the second prompt was posted inside the tried message: %s", body)
			}
		}
	}
	if named != 1 {
		t.Fatalf("posts = %q, want the second prompt named in one post of its own", posting.messages)
	}
}

type heldMessageBarrier struct {
	record.Store
	arrived chan struct{}
	release chan struct{}
}

func (s *heldMessageBarrier) NameUndeliveredHookPrompt(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, paragraph string, now time.Time, window time.Duration) (time.Time, bool, error) {
	posts, opened, err := s.Store.NameUndeliveredHookPrompt(ctx, tx, issue, role, paragraph, now, window)
	if err != nil || !opened {
		return posts, opened, err
	}
	s.arrived <- struct{}{}
	select {
	case <-s.release:
	case <-ctx.Done():
		return time.Time{}, false, ctx.Err()
	}
	return posts, opened, nil
}

func TestTwoPromptsThatEndTogetherOpenOneWindow(t *testing.T) {
	t.Parallel()
	for _, concurrent := range []bool{false, true} {
		name := "one after the other"
		if concurrent {
			name = "at the same moment"
		}
		t.Run(name, func(t *testing.T) {
			runner, _, pool := hookRunner(t, &holderPublisher{})
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			rows := []record.OutboxRow{
				leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, time.Now())),
				leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", loopHook, time.Now())),
			}
			cause := &keptRoleMessageUndelivered{why: "the implementer's claim failed", cause: notify.ErrNoHolder}
			if !concurrent {
				for _, row := range rows {
					if err := runner.finishRefused(ctx, row, cause); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				barrier := &heldMessageBarrier{Store: runner.records, arrived: make(chan struct{}, 2), release: make(chan struct{})}
				runner.records = barrier
				results := make(chan error, 2)
				for _, row := range rows {
					go func(row record.OutboxRow) { results <- runner.finishRefused(ctx, row, cause) }(row)
				}
				select {
				case <-barrier.arrived:
				case <-ctx.Done():
					t.Fatal("no finish looked for a window")
				}
				select {
				case <-barrier.arrived:
					close(barrier.release)
					for range 2 {
						<-results
					}
					t.Fatal("both finishes found no window at once: the second did not wait for the first's lock")
				case <-time.After(500 * time.Millisecond):
				}
				close(barrier.release)
				for range 2 {
					if err := <-results; err != nil {
						t.Fatal(err)
					}
				}
			}
			held := heldMessages(t, pool)
			if len(held) != 1 {
				t.Fatalf("the two finishes opened %d message windows, want one", len(held))
			}
			requireSays(t, held[0].body, firedHook.Prompt, loopHook.Prompt)
		})
	}
}

func TestAHookPromptWindowIsFoundByItsDataAndNotByItsWords(t *testing.T) {
	t.Parallel()
	runner, _, pool := hookRunner(t, &holderPublisher{})
	ctx := context.Background()
	cause := &keptRoleMessageUndelivered{why: "the implementer's claim failed", cause: notify.ErrNoHolder}
	if err := runner.finishRefused(ctx, leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, time.Now())), cause); err != nil {
		t.Fatal(err)
	}
	var window int64
	if err := pool.QueryRow(ctx, `select id from outbox where issue = 'LEGION-208' and kind = $1`, string(record.OutboxKindDispatchMessage)).Scan(&window); err != nil {
		t.Fatalf("UNKNOWN: the first prompt's end wrote no one message row to test: %v", err)
	}
	const otherWords = "An earlier release worded this message otherwise.\n\nIts closing was other words as well."
	if _, err := pool.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{body}', to_jsonb($2::text)) where id = $1`, window, otherWords); err != nil {
		t.Fatalf("reword the window: %v", err)
	}
	const wordsAlone = "Legion hook prompts to the implementer of LEGION-208 were not delivered. Somebody quoted it.\n\n" +
		"No session of the implementer received these words, and the daemon will not send them again."
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.MessagePost{Body: wordsAlone}, time.Now().Add(time.Hour)))

	if err := runner.finishRefused(ctx, leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", loopHook, time.Now())), cause); err != nil {
		t.Fatal(err)
	}
	held := heldMessages(t, pool)
	if len(held) != 2 {
		t.Fatalf("the outbox holds messages %+v, want the window and the message with no data, and no third", held)
	}
	if held[1].body != wordsAlone {
		t.Fatalf("the message that carries no hook-prompt data took the prompt: its body is now\n\t%s", held[1].body)
	}
	requireSays(t, held[0].body, firedHook.Prompt, loopHook.Prompt)
	var named int
	if err := pool.QueryRow(ctx, `select coalesce(jsonb_array_length(payload->'hook_prompts'->'paragraphs'), 0) from outbox where id = $1`, window).Scan(&named); err != nil || named != 2 {
		t.Fatalf("the window's data names %d prompts (%v), want both", named, err)
	}
}
