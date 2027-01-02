package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	askAnsweredLine     = "outbox update ask finished without a publish: the role has answered its round"
)

func askRunner(t *testing.T, publisher notify.Roles, rounds map[claim.Role]string) (*outbox, *syncBuffer) {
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

func (p *updateAskKeyObserver) Publish(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	p.atPublish(ctx, key)
	return p.outboxPublisher.Publish(ctx, topic, message, payload, key)
}

func keysKeptAtEachPublish(t *testing.T, service *roleService, pool *store.Pool) func() [][]string {
	t.Helper()
	var kept [][]string
	service.intercept(func(listenerwire.PublishRequest) (listenerAnswer, bool) {
		var keys []string
		if err := pool.QueryRow(context.Background(), `select coalesce(array_agg(event_id order by event_id collate "C"), '{}')
			from processed_events where source = 'outbox-notice-published'`).Scan(&keys); err != nil {
			t.Errorf("read the kept keys as the listener receives a publish: %v", err)
		}
		kept = append(kept, keys)
		return listenerAnswer{}, false
	})
	return func() [][]string {
		var read [][]string
		service.read(func() { read = slices.Clone(kept) })
		return read
	}
}

func refuseKeptKeys(t *testing.T, pool *store.Pool) (allow func()) {
	t.Helper()
	run := func(statement string) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("change whether the store keeps a published key: %v", err)
		}
	}
	run(`create or replace function refuse_kept_key() returns trigger language plpgsql as $$
		begin raise exception 'the test refuses to keep this key'; end $$`)
	run(`create trigger refuse_kept_key before insert on processed_events for each row
		when (new.source = 'outbox-notice-published') execute function refuse_kept_key()`)
	return func() {
		t.Helper()
		run(`drop trigger refuse_kept_key on processed_events`)
	}
}

func askKeyAt(topic string, row int64, createdAt time.Time) string {
	return fmt.Sprintf("legion-update-ask:%s:%d:%d", strings.TrimPrefix(topic, notify.RoleTopicPrefix), row, createdAt.UnixMicro())
}

func TestUpdateAskKeepsTheEffectiveKeyBeforePublishing(t *testing.T) {
	t.Parallel()
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	t.Run("an update round's ask", func(t *testing.T) {
		ctx := t.Context()
		const issue, role = "LEGION-208", claim.RoleImplementer
		publisher := &updateAskKeyObserver{}
		runner, _ := askRunner(t, publisher, map[claim.Role]string{role: askedRound})
		token := mustClaimToken(t, issue, role)
		row := leasedOutboxRow(t, runner.pool, runner.records,
			mustOutboxRow(t, issue, record.UpdateAsk{Role: role, Round: askedRound, Pod: askedPod, Text: askedText}, time.Now()))
		want := record.UpdateAskKey(token, row.ID, row.CreatedAt)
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
	})
=======
	for _, saved := range []bool{false, true} {
		t.Run(fmt.Sprintf("saved publication %t", saved), func(t *testing.T) {
			ctx := t.Context()
			const issue, role = "LEGION-208", claim.RoleImplementer
			publisher := &updateAskKeyObserver{}
			runner, _ := askRunner(t, publisher, map[claim.Role]string{role: askedRound})
			token := mustClaimToken(t, issue, role)
			now := time.Now()
			row := leasedOutboxRow(t, runner.pool, runner.records,
				mustOutboxRow(t, issue, record.UpdateAsk{Role: role, Round: askedRound, Pod: askedPod, Text: askedText}, now))
			generated := record.UpdateAskKey(token, row.ID, row.CreatedAt)
			want := generated
			if saved {
				want = fmt.Sprintf("legion-update-ask:%s:%d", token, row.ID)
				if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := runner.records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, record.FirstPublish{
						Message: askedText, Payload: fmt.Sprintf("%q", askedText), DedupeKey: want,
					}, nil)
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
			if saved {
				if kept, err := store.PublishedNoticeKeyKept(ctx, runner.pool, generated); err != nil || kept {
					t.Fatalf("the unused regenerated key %q was kept: %t, %v", generated, kept, err)
				}
			}
		})
	}
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	for _, route := range []struct {
		name  string
		queue func(*testing.T, *listenerStandIn) (*outbox, int64, string)
	}{
		{"an update round's ask", queueUpdateAsk},
	} {
		t.Run(route.name+", an unknown outcome and then a refusal", func(t *testing.T) {
			t.Parallel()
			listener := newListenerStandIn(t, 0, "")
			service := listener.answersAsRoleService(answeredMaybe)
			runner, id, topic := route.queue(t, listener)
			kept := keysKeptAtEachPublish(t, service, runner.pool)
			first := askKeyAt(topic, id, rowCreatedAt(t, runner.pool, id))
			counted := first + ":r1"
			runRowAt(t, runner, id, 0)
			service.answer(refusedLapsed)
			runRowAt(t, runner, id, 5*time.Minute)
			service.holderTakes()
			runRowAt(t, runner, id, 5*time.Minute)
			if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, first, counted}) {
				t.Fatalf("publishes under %v; want %s, again after the unknown outcome, and %s after the refusal", keys, first, counted)
			}
			if got, want := kept(), [][]string{{first}, {first}, {first, counted}}; !slices.EqualFunc(got, want, slices.Equal) {
				t.Fatalf("the store kept %v as the listener received each publish, want %v", got, want)
			}
			if _, queued := outboxRowOf(t, runner.pool, id); queued || !slices.Equal(service.takenKeys(), []string{counted}) {
				t.Fatalf("the row is queued: %t, and the holder took %v; want the row finished and one take under %s", queued, service.takenKeys(), counted)
			}
		})
		t.Run(route.name+", a saved counted key the store holds and then the row loads", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			listener := newListenerStandIn(t, 0, "")
			service := listener.answersAsRoleService(answeredMaybe)
			runner, id, topic := route.queue(t, listener)
			kept := keysKeptAtEachPublish(t, service, runner.pool)
			row := claimedRow(t, runner, id)
			saved := record.FirstPublish{Message: "the saved ask's summary", Payload: `"the saved ask's text"`,
				DedupeKey: askKeyAt(topic, id, row.CreatedAt.Add(-time.Hour)) + ":r2"}
			if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := runner.records.KeepFirstPublish(ctx, tx, id, row.LeaseToken, saved, nil)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			runner.settle(ctx, row, runner.execute(ctx, row))
			service.holderTakes()
			runRowAt(t, runner, id, 5*time.Minute)
			sent := listener.publishes()
			if len(sent) != 2 {
				t.Fatalf("HTTP publications %+v, want the saved publication and its replay", sent)
			}
			for i, request := range sent {
				if request.DedupeKey != saved.DedupeKey || request.Message != saved.Message || request.Payload == nil || *request.Payload != saved.Payload {
					t.Errorf("HTTP publication %d is %+v, want the whole saved publication %+v", i+1, request, saved)
				}
			}
			if got, want := kept(), [][]string{{saved.DedupeKey}, {saved.DedupeKey}}; !slices.EqualFunc(got, want, slices.Equal) {
				t.Fatalf("the store kept %v as the listener received each publish, want only the saved key: %v", got, want)
			}
			if _, queued := outboxRowOf(t, runner.pool, id); queued || !slices.Equal(service.takenKeys(), []string{saved.DedupeKey}) {
				t.Fatalf("the row is queued: %t, and the holder took %v; want the row finished and one take under %s", queued, service.takenKeys(), saved.DedupeKey)
			}
		})
		t.Run(route.name+", each key's retention failing once", func(t *testing.T) {
			t.Parallel()
			listener := newListenerStandIn(t, 0, "")
			service := listener.answersAsRoleService(refusedLapsed)
			runner, id, topic := route.queue(t, listener)
			kept := keysKeptAtEachPublish(t, service, runner.pool)
			token := claim.Token(strings.TrimPrefix(topic, notify.RoleTopicPrefix))
			machine, ok := runner.supervisor.Machine(token)
			if !ok {
				t.Fatalf("no machine for %s", token)
			}
			delivered := func() bool { return machine.Claim().UpdateTaskedAt != nil }
			first := askKeyAt(topic, id, rowCreatedAt(t, runner.pool, id))
			counted := first + ":r1"
			for refusals, key := range []string{first, counted} {
				allow := refuseKeptKeys(t, runner.pool)
				runRowAt(t, runner, id, 5*time.Minute)
				if keys := publishedKeys(listener); len(keys) != refusals || refusalsOf(t, runner.pool, id) != refusals || delivered() {
					t.Fatalf("with the retention of %s failing: publishes under %v, %d refusals counted, delivered %t; want no further publish, %d refusals and no delivery",
						key, keys, refusalsOf(t, runner.pool, id), delivered(), refusals)
				}
				var encoded []byte
				if err := runner.pool.QueryRow(t.Context(), `select first_publish from outbox where id = $1`, id).Scan(&encoded); err != nil {
					t.Fatalf("read the saved publication of row %d: %v", id, err)
				}
				var saved record.FirstPublish
				want := record.FirstPublish{Message: askedText, Payload: fmt.Sprintf("%q", askedText), DedupeKey: key}
				if err := json.Unmarshal(encoded, &saved); err != nil || saved != want {
					t.Fatalf("the failed retention left the saved publication %s (%v), want %+v for the retry", encoded, err, want)
				}
				allow()
				if key == counted {
					service.holderTakes()
				}
				runRowAt(t, runner, id, 5*time.Minute)
			}
			if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, counted}) {
				t.Fatalf("publishes under %v; want one under each saved key, %s and then %s", keys, first, counted)
			}
			if got, want := kept(), [][]string{{first}, {first, counted}}; !slices.EqualFunc(got, want, slices.Equal) {
				t.Fatalf("the store kept %v as the listener received each publish, want %v", got, want)
			}
			if _, queued := outboxRowOf(t, runner.pool, id); queued || !delivered() {
				t.Fatalf("the row is queued: %t, and its ask is recorded delivered: %t; want the row finished and the ask delivered", queued, delivered())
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
		notify.ErrNotDelivered{Reason: notify.ReasonDeliveryFailed, Holder: "ses_i"},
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
