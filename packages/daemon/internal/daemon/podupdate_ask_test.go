package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const (
	askedRound = "pod:9d3f0c7a"
	askedPod   = "9d3f0c7a"
	askedText  = "The daemon must replace the pod that runs this issue's roles. The reasons are: image a, now b."
)

const (
	askPublishedLine    = "outbox update ask published to the role topic"
	askNoHolderLine     = "outbox update ask finished undelivered: no live session holds the role"
	askLeftLine         = "outbox update ask finished without a publish: the claim no longer records its round"
	askSessionEndedLine = "outbox update ask finished without a publish: the claim's session has ended"
	askClaimFailedLine  = "outbox update ask finished without a publish: the claim failed"
	askAnsweredLine     = "outbox update ask finished without a publish: the role has answered its round"
)

func askRunner(t *testing.T, publisher outboxNotices, rounds map[claim.Role]string) (*outbox, *syncBuffer) {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	for role, round := range rounds {
		if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role), Project: "legion",
			Tree: "LEGION-208", Issue: "LEGION-208", Role: role, State: supervise.StateQueued, UpdateRound: round}); err != nil {
			t.Fatalf("create the %s's claim: %v", role, err)
		}
	}
	logs := &syncBuffer{}
	return &outbox{project: "legion", pool: isolatedOutboxPool(t), records: record.NewStore(), notices: publisher, supervisor: sup, log: jsonLogger(logs), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}, logs
}

func askRow(t *testing.T, runner *outbox, role claim.Role) record.OutboxRow {
	t.Helper()
	return leasedOutboxRow(t, runner.pool, runner.records,
		mustOutboxRow(t, "LEGION-208", record.UpdateAsk{Role: role, Round: askedRound, Pod: askedPod, Text: askedText}, time.Now()))
}

func TestPodUpdateAskReachesEachRoleOnItsOwnTopic(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleArchitect} {
		t.Run(string(role), func(t *testing.T) {
			publisher := &outboxPublisher{}
			runner, logs := askRunner(t, publisher, map[claim.Role]string{role: askedRound})
			row := askRow(t, runner, role)
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("run the ask to the %s: %v", role, err)
			}
			token := mustClaimToken(t, "LEGION-208", role)
			topic := notify.RoleTopicPrefix + string(token)
			published := publisher.publishes()
			if len(published) != 1 {
				t.Fatalf("publishes = %#v, want the one ask", published)
			}
			if got := published[0]; got.topic != topic || got.message != askedText || got.payload != any(askedText) {
				t.Fatalf("the ask went as %#v, want %q on %s", got, askedText, topic)
			}
			other := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			key := published[0].key
			_, ownKey := record.CanonicalUpdateAskKey(token, key)
			_, otherKey := record.CanonicalUpdateAskKey(other, key)
			if key != record.UpdateAskKey(token, row.ID, row.CreatedAt) || !ownKey || otherKey {
				t.Fatalf("the ask went under the key %q, want the %s's update-ask key of row %d, %q, which the implementer's claim does not read as its own",
					key, role, row.ID, record.UpdateAskKey(token, row.ID, row.CreatedAt))
			}
			lines := loggedLines(t, logs.String(), `"msg":"`+askPublishedLine+`"`)
			if len(lines) != 1 {
				t.Fatalf("lines %q = %d in\n%s\nwant one", askPublishedLine, len(lines), logs.String())
			}
			want := map[string]any{"row": float64(row.ID), "issue": "LEGION-208", "round": askedRound, "pod": askedPod, "claim": string(token), "role": string(role), "topic": topic}
			for field, value := range want {
				if lines[0][field] != value {
					t.Errorf("the line's %s = %v, want %v", field, lines[0][field], value)
				}
			}
			if lines[0]["level"] != "INFO" {
				t.Errorf("the line's level = %v, want INFO", lines[0]["level"])
			}
			t.Logf("the %s was asked on %s: %v", role, topic, lines[0])
		})
	}
}

type updateAskKeyObserver struct {
	outboxPublisher
	atPublish func(context.Context, string)
}

func (p *updateAskKeyObserver) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	p.atPublish(ctx, key)
	return p.outboxPublisher.Publish(ctx, topic, message, payload, key)
}

func TestUpdateAskKeepsTheEffectiveKeyBeforePublishing(t *testing.T) {
	t.Parallel()
	for _, release := range []bool{false, true} {
		t.Run(fmt.Sprintf("project release %t", release), func(t *testing.T) {
			ctx := t.Context()
			const issue, role = "LEGION-208", claim.RoleImplementer
			publisher := &updateAskKeyObserver{}
			runner, _ := askRunner(t, publisher, map[claim.Role]string{role: askedRound})
			token := mustClaimToken(t, issue, role)
			now, round := time.Now(), askedRound
			var reached claim.Token
			if release {
				const releaseID = 1
				round = projectReleaseRound(releaseID)
				runner.release = &projectRelease{}
				runner.release.mark()
				runner.release.recorded(releaseAskHook{id: releaseID, bound: now.Add(time.Minute),
					reached: func(token claim.Token) { reached = token }})
			}
			row := leasedOutboxRow(t, runner.pool, runner.records,
				mustOutboxRow(t, issue, record.UpdateAsk{Role: role, Round: round, Pod: askedPod, Text: askedText}, now))
			generated := record.UpdateAskKey(token, row.ID, row.CreatedAt)
			want := generated
			if release {
				want = fmt.Sprintf("legion-update-ask:%s:%d", token, row.ID)
				if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := runner.records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, record.FirstPublish{
						Message: askedText, Payload: fmt.Sprintf("%q", askedText), DedupeKey: want,
					})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if kept, err := store.PublishedNoticeKeyKept(ctx, runner.pool, want); err != nil || kept {
				t.Fatalf("the key %q was already kept before the executor ran: %t, %v", want, kept, err)
			}
			publisher.atPublish = func(ctx context.Context, key string) {
				t.Helper()
				kept, err := store.PublishedNoticeKeyKept(ctx, runner.pool, key)
				if key != want || !kept || err != nil {
					t.Errorf("when publishing %q the ledger answered %t, %v; want %q already kept", key, kept, err, want)
				}
			}
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("execute the update ask: %v", err)
			}
			if published := publisher.publishes(); len(published) != 1 || published[0].key != want {
				t.Fatalf("publishes = %+v, want one under %q", published, want)
			}
			if release {
				if reached != token {
					t.Fatalf("release marked %q reached, want %q", reached, token)
				}
				if kept, err := store.PublishedNoticeKeyKept(ctx, runner.pool, generated); err != nil || kept {
					t.Fatalf("the unused regenerated key %q was kept: %t, %v", generated, kept, err)
				}
			}
		})
	}
}

func TestPodUpdateAskNobodyHoldsFinishesTheRow(t *testing.T) {
	t.Parallel()
	publisher := &outboxPublisher{err: fmt.Errorf("publish to the tester's topic: %w", notify.ErrNoHolder)}
	runner, logs := askRunner(t, publisher, map[claim.Role]string{claim.RoleTester: askedRound})
	row := askRow(t, runner, claim.RoleTester)
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the ask no session holds = %v, want the row finished", err)
	}
	lines := loggedLines(t, logs.String(), `"msg":"`+askNoHolderLine+`"`)
	if len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["row"] != float64(row.ID) || lines[0]["round"] != askedRound || lines[0]["pod"] != askedPod {
		t.Fatalf("lines %q = %v in\n%s\nwant one Info line naming row %d, its round and its pod", askNoHolderLine, lines, logs.String(), row.ID)
	}
	if published := loggedLines(t, logs.String(), `"msg":"`+askPublishedLine+`"`); len(published) != 0 {
		t.Fatalf("the ask nobody took logged %v, want no published line", published)
	}
}

func TestPodUpdateAskOfAClaimThatRunsNoSessionPublishesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
		line  string
	}{
		{"the claim's session has ended", supervise.StateQueued, askSessionEndedLine},
		{"the claim failed", supervise.StateFailed, askClaimFailedLine},
	} {
		for _, published := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, published before %t", tc.name, published), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				publisher := &outboxPublisher{}
				runner, logs := askRunner(t, publisher, nil)
				if _, _, err := createPinnedForTest(t, runner.supervisor, ctx, supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleTester),
					Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleTester, State: tc.state, Generation: 1, UpdateRound: askedRound}); err != nil {
					t.Fatal(err)
				}
				row := askRow(t, runner, claim.RoleTester)
				if published {
					if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
						kept, err := runner.records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, record.FirstPublish{Message: askedText, Payload: "{}", DedupeKey: "an-earlier-attempt"})
						row.FirstPublish = &kept
						return err
					}); err != nil {
						t.Fatal(err)
					}
				}
				err := runner.execute(ctx, row)
				if waits := errors.Is(err, wait.ErrWaiting); waits != published || !published && err != nil {
					t.Fatalf("the ask = %v, want its row kept only where an earlier attempt may have reached the role", err)
				}
				if got := publisher.publishes(); len(got) != 0 {
					t.Errorf("publishes = %+v, want none: the claim runs no session", got)
				}
				if ended := loggedLines(t, logs.String(), `"msg":"`+tc.line+`"`); (len(ended) == 1) == published {
					t.Errorf("lines %q = %v, want one only where the row finished", tc.line, ended)
				}
			})
		}
	}
}

func TestPodUpdateAskForARoundTheClaimLeftPublishesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		rounds  map[claim.Role]string
		current string
	}{
		{name: "a claim another round replaced it on", rounds: map[claim.Role]string{claim.RoleTester: "pod:51c2e8aa"}, current: "pod:51c2e8aa"},
		{name: "a claim whose round ended", rounds: map[claim.Role]string{claim.RoleTester: ""}, current: ""},
		{name: "a role this daemon supervises no claim of", rounds: map[claim.Role]string{}, current: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			publisher := &outboxPublisher{}
			runner, logs := askRunner(t, publisher, tc.rounds)
			row := askRow(t, runner, claim.RoleTester)
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("the ask of a round the claim left = %v, want the row finished", err)
			}
			if published := publisher.publishes(); len(published) != 0 {
				t.Fatalf("publishes = %#v, want none: the round is not the claim's", published)
			}
			lines := loggedLines(t, logs.String(), `"msg":"`+askLeftLine+`"`)
			if len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["row"] != float64(row.ID) ||
				lines[0]["round"] != askedRound || lines[0]["pod"] != askedPod || lines[0]["current"] != tc.current {
				t.Fatalf("lines %q = %v in\n%s\nwant one Info line naming row %d, its round, its pod and the claim's %q", askLeftLine, lines, logs.String(), row.ID, tc.current)
			}
		})
	}
}

func TestPodUpdateAskKeepsItsRetryOnEveryOtherFailure(t *testing.T) {
	t.Parallel()
	publisher := &outboxPublisher{}
	runner, logs := askRunner(t, publisher, map[claim.Role]string{claim.RoleImplementer: askedRound})
	row := askRow(t, runner, claim.RoleImplementer)
	for _, cause := range []error{
		notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_i"},
		notify.ErrRefusedByHolder{Holder: "ses_i"},
		notify.ErrPublishDenied{Message: "envoy: the message bus denied the publish"},
	} {
		publisher.err = fmt.Errorf("publish to the implementer's topic: %w", cause)
		err := runner.execute(context.Background(), row)
		if err == nil || !errors.Is(err, cause) {
			t.Fatalf("the ask answered %v = %v, want the answer as a failure, retried", cause, err)
		}
		t.Logf("%T: %v", cause, err)
	}
	if published := loggedLines(t, logs.String(), `"msg":"`+askPublishedLine+`"`); len(published) != 0 {
		t.Fatalf("the failed asks logged %v, want no published line", published)
	}
	second := askRow(t, runner, claim.RoleImplementer)
	if err := runner.execute(context.Background(), second); err == nil {
		t.Fatalf("the ask of row %d was taken while every publish fails, want its retry", second.ID)
	}
	publisher.err = nil
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the attempt of row %d once the publish goes through = %v, want the row finished", row.ID, err)
	}
	token, tester := mustClaimToken(t, "LEGION-208", claim.RoleImplementer), mustClaimToken(t, "LEGION-208", claim.RoleTester)
	keys := publisher.keys()
	if len(keys) != 5 {
		t.Fatalf("the attempts published under the keys %q, want five: row %d's four and row %d's one", keys, row.ID, second.ID)
	}
	if first := keys[0]; keys[1] != first || keys[2] != first || keys[4] != first || keys[3] == first {
		t.Fatalf("the attempts published under the keys %q, want row %d's one key on each of its attempts and row %d's own key",
			keys, row.ID, second.ID)
	}
	for _, key := range []string{keys[0], keys[3]} {
		_, ownKey := record.CanonicalUpdateAskKey(token, key)
		_, otherKey := record.CanonicalUpdateAskKey(tester, key)
		if !ownKey || otherKey {
			t.Fatalf("the key %q is not the implementer's update-ask key alone", key)
		}
	}
}
