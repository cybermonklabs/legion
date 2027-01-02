package store

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

func at(minute int) time.Time {
	return time.Date(2026, 9, 22, 18, minute, 7, 123456000, time.UTC)
}

func claimWritten(_ bool, err error) error { return err }

func tmuxClaim(token claim.Token) supervise.Claim {
	return supervise.Claim{
		Token:       token,
		Project:     "legion",
		Tree:        "LEGION-208",
		Issue:       "LEGION-209",
		Role:        claim.RoleImplementer,
		Generation:  4,
		Session:     "ses_implementer",
		SessionFile: "/state/sessions/implementer.jsonl",
		Locator: &runtime.Locator{
			Runtime:     runtime.RuntimeTmux,
			Claim:       token,
			Incarnation: "31001:900001",
			Tmux:        &runtime.TmuxLocator{Window: "@3", Pane: "%41"},
		},
		State:             supervise.StateIdle,
		Budgets:           supervise.Budgets{LaunchFailures: 1, Deaths: 2, PromptFailures: 2, PromptRetires: 1},
		BootTokenHash:     supervise.HashBootToken("boot-" + string(token)),
		CapabilityHash:    []byte{0xca, 0xfe, 0x01},
		UncertainStreak:   3,
		LastStartRow:      7,
		ServingGeneration: 4,
		ServingCheckLook:  supervise.CheckLook{Look: 2, OpenedAt: at(3)},
		DeliveredRows:     []int64{5, 6},
	}
}

func sameClaim(t *testing.T, got, want supervise.Claim) {
	t.Helper()
	gotPending, wantPending := got.Pending, want.Pending
	got.Pending, want.Pending = nil, nil
	gotOpened, wantOpened := got.ServingCheckLook.OpenedAt, want.ServingCheckLook.OpenedAt
	got.ServingCheckLook.OpenedAt, want.ServingCheckLook.OpenedAt = time.Time{}, time.Time{}
	gotFailed, wantFailed := got.FailedAt, want.FailedAt
	got.FailedAt, want.FailedAt = time.Time{}, time.Time{}
	gotHandshake, wantHandshake := got.Handshake, want.Handshake
	got.Handshake.QueuedAt, got.Handshake.ConfirmedAt = time.Time{}, time.Time{}
	want.Handshake.QueuedAt, want.Handshake.ConfirmedAt = time.Time{}, time.Time{}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("claim read back differs:\n got %+v\nwant %+v", got, want)
	}
	if !gotOpened.Equal(wantOpened) {
		t.Errorf("the served look's check opened %v, want %v", gotOpened, wantOpened)
	}
	if !gotFailed.Equal(wantFailed) {
		t.Errorf("the claim failed at %v, want %v", gotFailed, wantFailed)
	}
	if !gotHandshake.QueuedAt.Equal(wantHandshake.QueuedAt) || !gotHandshake.ConfirmedAt.Equal(wantHandshake.ConfirmedAt) {
		t.Errorf("the claim's handshake was queued at %v and confirmed at %v, want %v and %v",
			gotHandshake.QueuedAt, gotHandshake.ConfirmedAt, wantHandshake.QueuedAt, wantHandshake.ConfirmedAt)
	}
	if (gotPending == nil) != (wantPending == nil) {
		t.Fatalf("pending delivery read back = %+v, want %+v", gotPending, wantPending)
	}
	if gotPending == nil {
		return
	}
	untimed := func(d supervise.Delivery) supervise.Delivery {
		d.QueuedAt, d.DeliveredAt, d.ConfirmedAt, d.CheckLook.OpenedAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}
		return d
	}
	if !reflect.DeepEqual(untimed(*gotPending), untimed(*wantPending)) {
		t.Errorf("pending delivery read back = %+v, want %+v", *gotPending, *wantPending)
	}
	for _, field := range []struct {
		name      string
		got, want time.Time
	}{
		{"QueuedAt", gotPending.QueuedAt, wantPending.QueuedAt},
		{"DeliveredAt", gotPending.DeliveredAt, wantPending.DeliveredAt},
		{"ConfirmedAt", gotPending.ConfirmedAt, wantPending.ConfirmedAt},
		{"CheckLook.OpenedAt", gotPending.CheckLook.OpenedAt, wantPending.CheckLook.OpenedAt},
	} {
		if !field.got.Equal(field.want) {
			t.Errorf("pending delivery %s = %v, want %v", field.name, field.got, field.want)
		}
	}
}

func everyStoredClaim(ctx context.Context, s *Store) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, "read every stored claim", func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return queryClaims(ctx, tx, claimSelect+" order by c.token")
	})
}

func onlyClaim(t *testing.T, store *Store) supervise.Claim {
	t.Helper()
	claims, err := everyStoredClaim(context.Background(), store)
	if err != nil {
		t.Fatalf("claims: %v", err)
	}
	if len(claims) != 1 {
		t.Fatalf("claims = %d rows, want 1: %+v", len(claims), claims)
	}
	return claims[0]
}

func TestAClaimRoundTripsWithItsLocatorAndDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-implementer")
	want.Locator.GitHubEnrollmentThumbprint = "fixture-launch-key-thumbprint"
	want.PodSessionRegistered = want.Locator.Incarnation
	want.Pending = &supervise.Delivery{
		ID:          "delivery-1",
		Task:        "implement the plan",
		Phase:       phase.Implementing,
		Generation:  4,
		CheckLook:   supervise.CheckLook{Look: 2, OpenedAt: at(3)},
		LookID:      "LOOKIDOFLOOKTWOOFTHECHECK",
		QueuedAt:    at(1),
		DeliveredAt: at(2),
		Interrupted: true,
		MarkedBy:    "delivery-0",
	}

	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if err := store.PutDelivery(ctx, want.Token, *want.Pending); err != nil {
		t.Fatalf("put delivery: %v", err)
	}

	sameClaim(t, onlyClaim(t, store), want)
}

func TestAClaimRoundTripsTheRetroRunItServesAndTheRetroRunOfItsTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-implementer")
	want.ServingRetroRun = 6
	want.Pending = &supervise.Delivery{
		ID:          "delivery-1",
		Task:        "Continue the issue. Issue: LEGION-209. Phase: retro.",
		Generation:  4,
		CheckLook:   supervise.CheckLook{Look: 2, OpenedAt: at(3)},
		RetroRun:    5,
		QueuedAt:    at(1),
		DeliveredAt: at(2),
	}

	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if err := store.PutDelivery(ctx, want.Token, *want.Pending); err != nil {
		t.Fatalf("put delivery: %v", err)
	}

	sameClaim(t, onlyClaim(t, store), want)
}

func TestAQueuedClaimRoundTripsItsSessionAgentAndItsDeliverysAgent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-implementer")
	want.State = supervise.StateQueued
	want.SessionAgent = "step:2:b"
	want.Pending = &supervise.Delivery{
		ID:         "delivery-1",
		Task:       "implement the plan",
		Phase:      phase.Implementing,
		Generation: 4,
		CheckLook:  supervise.CheckLook{Look: 2, OpenedAt: at(3)},
		QueuedAt:   at(1),
		Agent:      "step:1:a",
	}
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if err := store.PutDelivery(ctx, want.Token, *want.Pending); err != nil {
		t.Fatalf("put delivery: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)
}

func TestADeliveryRoundTripsThePlanTaskItsStartNamed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-implementer")
	want.Pending = &supervise.Delivery{ID: "delivery-1", Task: "Continue the issue. Issue: LEGION-209. Phase: implementing.",
		Phase: phase.Implementing, Generation: 4, Entry: 2, PlanTask: "b", QueuedAt: at(1)}
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if err := store.PutDelivery(ctx, want.Token, *want.Pending); err != nil {
		t.Fatalf("put delivery: %v", err)
	}

	sameClaim(t, onlyClaim(t, store), want)

	next := *want.Pending
	next.ID, next.PlanTask = "delivery-2", ""
	if err := store.PutDelivery(ctx, want.Token, next); err != nil {
		t.Fatalf("put the next delivery: %v", err)
	}
	if got := onlyClaim(t, store).Pending; got == nil || got.ID != "delivery-2" || got.PlanTask != "" {
		t.Fatalf("the next delivery read back = %+v, want delivery-2 naming no plan task", got)
	}
}

func TestADeliverysFailedSendsRoundTripAndItsConfirmationClearsThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	failing := supervise.Delivery{
		ID: "delivery-1", Task: "implement the plan", Phase: phase.Implementing, Generation: 4, QueuedAt: at(1),
		SendFailures: 4, LastSendFailureAt: at(5),
		LastSendError: "worker-stream: legion-LEGION-209-implementer refused adopt-working-copy: " +
			"the git lock /legion/workspaces/acme/widgets/legion-209/.git/index.lock was last written 31m ago",
	}
	if err := store.PutDelivery(ctx, c.Token, failing); err != nil {
		t.Fatalf("put the failing delivery: %v", err)
	}

	got := onlyClaim(t, store).Pending
	if got == nil {
		t.Fatal("the restarted daemon read no pending delivery")
	}
	if got.SendFailures != failing.SendFailures || !got.LastSendFailureAt.Equal(failing.LastSendFailureAt) ||
		got.LastSendError != failing.LastSendError {
		t.Fatalf("delivery read back = %+v, want %d failed sends, the last at %v, with its error",
			got, failing.SendFailures, failing.LastSendFailureAt)
	}

	confirmed := failing
	confirmed.DeliveredAt, confirmed.MarkedBy, confirmed.ConfirmedAt = at(6), failing.ID, at(7)
	confirmed.SendFailures, confirmed.LastSendFailureAt, confirmed.LastSendError = 0, time.Time{}, ""
	if err := store.PutDelivery(ctx, c.Token, confirmed); err != nil {
		t.Fatalf("put the confirmed delivery: %v", err)
	}

	if got := onlyClaim(t, store).Pending; got == nil || got.SendFailures != 0 ||
		!got.LastSendFailureAt.IsZero() || got.LastSendError != "" {
		t.Fatalf("delivery read back = %+v, want its failure record cleared", got)
	}
}

func TestADeliverysSendErrorWithANULRoundTripsWithAReplacementCharacter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	const raw = "worker-stream: legion-LEGION-209-implementer refused adopt-working-copy: " +
		"Command failed (exit 1): jj metaedit: the git lock " +
		"/legion/workspaces/acme/widgets/legion-209/.git/index.lock\x00 was last written 31m ago"
	stored := strings.ReplaceAll(raw, "\x00", "\uFFFD")
	d := supervise.Delivery{
		ID: "delivery-1", Task: "implement the plan", Phase: phase.Implementing, Generation: 4, QueuedAt: at(1),
		SendFailures: 1, LastSendFailureAt: at(5), LastSendError: raw,
	}

	if err := store.PutDelivery(ctx, c.Token, d); err != nil {
		t.Fatalf("put the delivery whose send error holds a NUL: %v", err)
	}
	got := onlyClaim(t, store).Pending
	if got == nil || got.LastSendError != stored {
		t.Fatalf("delivery read back = %+v, want the send error whole with U+FFFD in place of the NUL", got)
	}
}

func TestADeliverysAnsweredFailuresRoundTripAndItsNoticeIsMarkedOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	answered := func() (int, bool) {
		t.Helper()
		got := onlyClaim(t, store).Pending
		if got == nil {
			t.Fatal("the claim holds no pending delivery")
		}
		return got.AnsweredFailures, got.AnsweredTold
	}
	told := 0
	tell := func(context.Context) error { told++; return nil }
	sends := []supervise.IssuedSend{{Request: "delivery-1.send-1", Generation: 4, Answered: true}, {Request: "delivery-1.send-2", Generation: 4}}
	d := supervise.Delivery{ID: "delivery-1", Task: "implement the plan", Phase: phase.Implementing, Generation: 4, QueuedAt: at(1),
		AnsweredFailures: 2, IssuedSends: sends}
	if err := store.PutDelivery(ctx, c.Token, d); err != nil {
		t.Fatalf("put the delivery: %v", err)
	}
	if failures, marked := answered(); failures != 2 || marked {
		t.Fatalf("the delivery reads %d answered failures, told %t; want 2, not told", failures, marked)
	}
	wantSends := func(want []supervise.IssuedSend) {
		t.Helper()
		if got := onlyClaim(t, store).Pending.IssuedSends; !reflect.DeepEqual(got, want) {
			t.Fatalf("the delivery reads its issued sends as %+v, want %+v", got, want)
		}
	}
	wantSends(sends)

	d.AnsweredFailures = 3
	d.IssuedSends = append(slices.Clone(sends), supervise.IssuedSend{Request: "delivery-1.send-3", Generation: 5})
	refused := errors.New("the notice's row was refused")
	if marked, err := store.TellAnsweredFailures(ctx, c.Token, d, func(context.Context) error { return refused }); !errors.Is(err, refused) || marked {
		t.Fatalf("a tell whose row was refused = %t, %v; want the refusal and no mark", marked, err)
	}
	if failures, marked := answered(); failures != 2 || marked {
		t.Fatalf("after the refused tell the delivery reads %d answered failures, told %t; want the row as it stood", failures, marked)
	}
	wantSends(sends)
	if marked, err := store.TellAnsweredFailures(ctx, c.Token, d, tell); err != nil || !marked || told != 1 {
		t.Fatalf("the tell = %t, %v with %d notices told; want the mark set and one notice", marked, err, told)
	}
	if marked, err := store.TellAnsweredFailures(ctx, c.Token, d, tell); err != nil || marked || told != 1 {
		t.Fatalf("a second tell of the delivery = %t, %v with %d notices told; want no mark and no second notice", marked, err, told)
	}
	if failures, marked := answered(); failures != 3 || !marked {
		t.Fatalf("after the tell the delivery reads %d answered failures, told %t; want 3, told", failures, marked)
	}
	wantSends(d.IssuedSends)

	d.AnsweredFailures = 4
	if err := store.PutDelivery(ctx, c.Token, d); err != nil {
		t.Fatalf("put the delivery over its mark: %v", err)
	}
	if failures, marked := answered(); failures != 4 || !marked {
		t.Fatalf("a write of the delivery that does not know of its mark reads %d answered failures, told %t; want 4, still told", failures, marked)
	}
	wantSends(d.IssuedSends)

	if _, err := store.Pool().Exec(ctx, `update pending_task_deliveries set delivery_id = 'delivery-2' where claim_token = $1`, string(c.Token)); err != nil {
		t.Fatal(err)
	}
	if failures, marked := answered(); failures != 0 || marked {
		t.Fatalf("a delivery an older daemon put in the row reads %d answered failures, told %t, of another delivery; want none", failures, marked)
	}
	wantSends(nil)
	if _, err := store.TellAnsweredFailures(ctx, c.Token, d, tell); !errors.Is(err, supervise.ErrOtherDelivery) || told != 1 {
		t.Fatalf("a tell of a delivery the row no longer holds = %v with %d notices told, want ErrOtherDelivery and none", err, told)
	}

	next := supervise.Delivery{ID: "delivery-3", Task: "the next task", Phase: phase.Implementing, Generation: 5, QueuedAt: at(2)}
	if err := store.PutDelivery(ctx, c.Token, next); err != nil {
		t.Fatalf("put the next delivery: %v", err)
	}
	if failures, marked := answered(); failures != 0 || marked {
		t.Fatalf("the delivery that replaces the task reads %d answered failures, told %t; want it to start at none", failures, marked)
	}
	wantSends(nil)
}

func TestARePutDeliveryCarriesItsInterruption(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	queued := supervise.Delivery{ID: "delivery-1", Task: "implement the plan", Phase: phase.Implementing, Generation: 4, QueuedAt: at(1)}
	if err := store.PutDelivery(ctx, c.Token, queued); err != nil {
		t.Fatalf("queue the delivery: %v", err)
	}
	interrupted := queued
	interrupted.ID, interrupted.Interrupted, interrupted.OutOfMemory = "delivery-2", true, true
	if err := store.PutDelivery(ctx, c.Token, interrupted); err != nil {
		t.Fatalf("mark it interrupted: %v", err)
	}

	if got := onlyClaim(t, store).Pending; got == nil || got.ID != "delivery-2" || !got.Interrupted || !got.OutOfMemory {
		t.Fatalf("delivery read back = %+v, want the re-put delivery, interrupted and out of memory", got)
	}
}

func TestADeliveryCarriesTheFactThatItNamesItsReviewRound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-212-reviewer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	named := supervise.Delivery{ID: "outbox:7", Task: "Continue. Phase: reviewing. Last reviewed commit: none. Review entry: 1.", Phase: phase.Reviewing, QueuedAt: at(1), RoundNamed: true}
	for _, put := range []supervise.Delivery{named, {ID: "outbox:8", Task: "Continue. Phase: reviewing.", Phase: phase.Reviewing, QueuedAt: at(2)}, named} {
		if err := store.PutDelivery(ctx, c.Token, put); err != nil {
			t.Fatalf("put the delivery %s: %v", put.ID, err)
		}
		if got := onlyClaim(t, store).Pending; got == nil || got.ID != put.ID || got.RoundNamed != put.RoundNamed {
			t.Fatalf("the delivery read back = %+v, want %s with the fact %v", got, put.ID, put.RoundNamed)
		}
	}
	if _, err := store.pool.Exec(ctx, `delete from pending_task_deliveries where claim_token = $1`, string(c.Token)); err != nil {
		t.Fatalf("retire the delivery: %v", err)
	}
	if _, err := store.pool.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at)
		values ($1, 'outbox:9', 'Continue. Phase: reviewing.', 'reviewing', 1, now())`, string(c.Token)); err != nil {
		t.Fatalf("write the delivery as the release before writes it: %v", err)
	}
	if got := onlyClaim(t, store).Pending; got == nil || got.ID != "outbox:9" || got.RoundNamed {
		t.Fatalf("the delivery read back = %+v, want outbox:9 with no fact: the release before named no round", got)
	}
}

func TestADeliveryKeepsItsStartAtBranchThroughARestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-213-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	branch := supervise.StartAt{Bookmark: "legion/LEGION-213", Base: "main", MergedHead: strings.Repeat("c", 40)}
	queued := at(1)
	starting := supervise.Delivery{ID: "outbox:7", Task: "Implement the next change.", Phase: phase.Implementing, QueuedAt: queued, StartAt: branch}
	if err := store.PutDelivery(ctx, c.Token, starting); err != nil {
		t.Fatalf("put the delivery %s: %v", starting.ID, err)
	}
	if got := onlyClaim(t, store).Pending; got == nil || got.ID != starting.ID || got.StartAt != branch {
		t.Fatalf("the delivery read back = %+v, want %s with the start %+v", got, starting.ID, branch)
	}

	earlier := `{"bookmark": "legion/LEGION-213", "base": "main", "mergedHead": "` + strings.Repeat("c", 40) + `", "started": {"moved": true, "from": "` +
		strings.Repeat("a", 40) + `", "at": "` + strings.Repeat("b", 40) + `", "behindBase": true}, "told": true}`
	if _, err := store.pool.Exec(ctx, `update pending_task_deliveries set start_at = $2::jsonb where claim_token = $1`, string(c.Token), earlier); err != nil {
		t.Fatalf("write the start as an earlier release wrote it: %v", err)
	}
	if got := onlyClaim(t, store).Pending; got == nil || got.ID != starting.ID || got.StartAt != branch {
		t.Fatalf("the delivery an earlier release wrote read back = %+v, want %s with the start %+v", got, starting.ID, branch)
	}

	plain := supervise.Delivery{ID: "outbox:8", Task: "Continue. Phase: implementing.", Phase: phase.Implementing, QueuedAt: queued}
	if err := store.PutDelivery(ctx, c.Token, plain); err != nil {
		t.Fatalf("put the delivery %s: %v", plain.ID, err)
	}
	if got := onlyClaim(t, store).Pending; got == nil || got.ID != plain.ID || got.StartAt != (supervise.StartAt{}) {
		t.Fatalf("the delivery read back = %+v, want %s with no start", got, plain.ID)
	}
}

func TestADeliveryCarriesTheLookIDItsTaskGives(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-213-tester")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	look := supervise.Delivery{ID: "outbox:7", Task: "Production check of LEGION-213: look 2.", CheckLook: supervise.CheckLook{Look: 2, OpenedAt: at(3)},
		LookID: "LOOKIDOFLOOKTWOOFTHECHECK", QueuedAt: at(1)}
	for _, put := range []supervise.Delivery{look, {ID: "outbox:8", Task: "Continue. Phase: testing.", Phase: phase.Testing, QueuedAt: at(2)}, look} {
		if err := store.PutDelivery(ctx, c.Token, put); err != nil {
			t.Fatalf("put the delivery %s: %v", put.ID, err)
		}
		if got := onlyClaim(t, store).Pending; got == nil || got.ID != put.ID || got.LookID != put.LookID {
			t.Fatalf("the delivery read back = %+v, want %s with the look id %q", got, put.ID, put.LookID)
		}
	}
	if _, err := store.pool.Exec(ctx, `delete from pending_task_deliveries where claim_token = $1`, string(c.Token)); err != nil {
		t.Fatalf("retire the delivery: %v", err)
	}
	if _, err := store.pool.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, check_look, check_opened_at, queued_at)
		values ($1, 'outbox:9', 'Production check of LEGION-213: look 2.', '', 1, 2, $2, now())`, string(c.Token), at(3)); err != nil {
		t.Fatalf("write the delivery as the release before writes it: %v", err)
	}
	if got := onlyClaim(t, store).Pending; got == nil || got.ID != "outbox:9" || got.CheckLook.Look != 2 || got.LookID != "" {
		t.Fatalf("the delivery read back = %+v, want outbox:9 of look 2 with no look id: the release before made none", got)
	}
}

func TestARePutDeliveryKeepsThePhaseItWasQueuedFor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-211-implementer")
	queued := supervise.Delivery{ID: "outbox:42", Task: "Continue. Phase: implementing.", Phase: phase.Implementing, QueuedAt: at(1)}
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if err := store.PutDelivery(ctx, c.Token, queued); err != nil {
		t.Fatalf("put delivery: %v", err)
	}

	retaken := queued
	retaken.Prompted = true
	if err := store.PutDelivery(ctx, c.Token, retaken); err != nil {
		t.Fatalf("re-put the delivery: %v", err)
	}

	read := onlyClaim(t, store)
	if read.Pending == nil {
		t.Fatal("the restarted daemon read no pending delivery")
	}
	if read.Pending.ID != queued.ID || read.Pending.Phase != phase.Implementing {
		t.Fatalf("delivery read back = %+v, want %s queued for %s", read.Pending, queued.ID, phase.Implementing)
	}
}

func TestADeliveryKeepsWhatItKnewOfTheShimsRecordOfItsID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-213-reviewer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	d := supervise.Delivery{ID: "outbox:43", Task: "Review it.", Phase: phase.Reviewing, QueuedAt: at(1), Prompted: true}
	for _, record := range []supervise.ShimRecord{
		{Generation: 3, News: []byte(`{"task":"Review it."}`), Known: true},
		{Generation: 3},
		{},
	} {
		d.ShimRecord = record
		if err := store.PutDelivery(ctx, c.Token, d); err != nil {
			t.Fatalf("put the delivery recording %+v: %v", record, err)
		}
		if read := onlyClaim(t, store).Pending; read == nil || read.ID != d.ID || !reflect.DeepEqual(read.ShimRecord, record) {
			t.Fatalf("delivery read back = %+v, want %s recording %+v", read, d.ID, record)
		}
	}

	d.ShimRecord = supervise.ShimRecord{Generation: 3, News: []byte(`{"task":"Review it."}`), Known: true}
	if err := store.PutDelivery(ctx, c.Token, d); err != nil {
		t.Fatalf("put the delivery: %v", err)
	}
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pending_task_deliveries set delivery_id = 'outbox:44' where claim_token = $1`, string(c.Token))
		return err
	}); err != nil {
		t.Fatalf("write another delivery over the row as an older daemon does: %v", err)
	}
	if read := onlyClaim(t, store).Pending; read == nil || read.ID != "outbox:44" || !reflect.DeepEqual(read.ShimRecord, supervise.ShimRecord{}) {
		t.Fatalf("delivery read back = %+v, want outbox:44 recording no shim record", read)
	}
}

func TestADeliveryKeepsOnlyItsOwnMinimumPluginContract(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-213-reviewer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	marked := supervise.Delivery{
		ID: "outbox:43", Task: "Review the commit.", Phase: phase.Reviewing,
		QueuedAt: at(1), MinPluginContract: 350,
	}
	check := func(id string, want int) {
		t.Helper()
		got := onlyClaim(t, store).Pending
		if got == nil || got.ID != id || got.MinPluginContract != want {
			t.Fatalf("read back delivery = %+v, want %s with minimum plugin contract %d", got, id, want)
		}
	}
	if err := store.PutDelivery(ctx, c.Token, marked); err != nil {
		t.Fatalf("put marked delivery: %v", err)
	}
	check("outbox:43", 350)
	if _, err := store.Pool().Exec(ctx, `update pending_task_deliveries
		set delivery_id = 'outbox:44', task = 'Review it.' where claim_token = $1`, string(c.Token)); err != nil {
		t.Fatalf("replace delivery as the previous release: %v", err)
	}
	check("outbox:44", 0)
	if err := store.PutDelivery(ctx, c.Token, marked); err != nil {
		t.Fatalf("put marked delivery again: %v", err)
	}
	unmarked := supervise.Delivery{ID: "outbox:45", Task: "Review it.", Phase: phase.Reviewing, QueuedAt: at(2)}
	if err := store.PutDelivery(ctx, c.Token, unmarked); err != nil {
		t.Fatalf("replace delivery without a floor: %v", err)
	}
	check("outbox:45", 0)
}

func TestADeliveryKeepsOnlyItsOwnOwnerStepRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-213-architect")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	run := supervise.OwnerStepRun{Task: "default", Kind: "step", Place: 5, Starts: 2}
	carried := supervise.Delivery{ID: "outbox:43", Task: "Accept LEGION-213.", Phase: phase.Accepting,
		QueuedAt: at(1), MinPluginContract: 350, OwnerStep: &run}
	check := func(id string, want *supervise.OwnerStepRun) {
		t.Helper()
		got := onlyClaim(t, store).Pending
		if got == nil || got.ID != id || !reflect.DeepEqual(got.OwnerStep, want) {
			t.Fatalf("read back delivery = %+v, want %s with the owner-step run %+v", got, id, want)
		}
	}
	if err := store.PutDelivery(ctx, c.Token, carried); err != nil {
		t.Fatalf("put the delivery carrying an owner step: %v", err)
	}
	check("outbox:43", &run)
	if _, err := store.Pool().Exec(ctx, `update pending_task_deliveries
		set delivery_id = 'outbox:44', task = 'Accept it.' where claim_token = $1`, string(c.Token)); err != nil {
		t.Fatalf("replace delivery as the previous release: %v", err)
	}
	check("outbox:44", nil)
	plain := supervise.Delivery{ID: "outbox:45", Task: "Accept it.", Phase: phase.Accepting, QueuedAt: at(2)}
	if err := store.PutDelivery(ctx, c.Token, plain); err != nil {
		t.Fatalf("replace delivery without an owner step: %v", err)
	}
	check("outbox:45", nil)
	if err := store.PutDelivery(ctx, c.Token, supervise.Delivery{ID: "outbox:46", Task: "Accept it.", Phase: phase.Accepting,
		QueuedAt: at(3), OwnerStep: &supervise.OwnerStepRun{Task: "default", Kind: "step", Place: 5}}); err == nil {
		t.Fatal("a delivery naming an owner-step run of no start was stored, want it refused")
	}
}

func TestAProviderErrorsLadderAndItsRunRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-212-implementer")
	c.ProviderErrorRun = 4
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	note := "Your previous turn on this task stopped because of a provider error (HTTP 529)."
	queued := supervise.Delivery{ID: "delivery-1", Task: "implement the plan", Phase: phase.Implementing, QueuedAt: at(1),
		ProviderErrorRetries: 3, ProviderErrorNote: note}
	if err := store.PutDelivery(ctx, c.Token, queued); err != nil {
		t.Fatalf("put delivery: %v", err)
	}

	read := onlyClaim(t, store)
	if read.ProviderErrorRun != 4 {
		t.Errorf("the claim's run of provider errors read back as %d, want 4", read.ProviderErrorRun)
	}
	if p := read.Pending; p == nil || p.ProviderErrorRetries != 3 || p.ProviderErrorNote != note {
		t.Fatalf("delivery read back = %+v, want three sends counted and the sentence %q", p, note)
	}

	fresh := supervise.Delivery{ID: "delivery-2", Task: "test the change", Phase: phase.Testing, QueuedAt: at(2)}
	if err := store.PutDelivery(ctx, c.Token, fresh); err != nil {
		t.Fatalf("put the newer delivery: %v", err)
	}
	if p := onlyClaim(t, store).Pending; p == nil || p.ProviderErrorRetries != 0 || p.ProviderErrorNote != "" {
		t.Fatalf("delivery read back = %+v, want a task no provider error has taken back", p)
	}
}

func TestAClaimWithNothingOptionalRoundTripsAsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := supervise.Claim{
		Token:   "legion-LEGION-210-architect",
		Project: "legion",
		Tree:    "LEGION-210",
		Issue:   "LEGION-210",
		Role:    claim.RoleArchitect,
		State:   supervise.StateQueued,
	}

	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}

	sameClaim(t, onlyClaim(t, store), want)
}

func TestPutClaimOverwritesTheClaimItNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	first := tmuxClaim("legion-LEGION-209-tester")
	if _, err := store.PutClaim(ctx, first); err != nil {
		t.Fatalf("put claim: %v", err)
	}

	second := first
	second.Generation = 5
	second.State = supervise.StateQueued
	second.Locator = nil
	second.Budgets = supervise.Budgets{}
	second.UncertainStreak = 0
	if _, err := store.PutClaim(ctx, second); err != nil {
		t.Fatalf("put claim again: %v", err)
	}

	sameClaim(t, onlyClaim(t, store), second)
}

func TestAClaimsWakePlaceSurvivesItsWritesAndAnOldReleasesWriteDropsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	place := wakepace.SavedPlace{Boot: 7, Sequence: 3, Queue: wakepace.Second, JoinedAt: at(2), Joined: 1}
	want := tmuxClaim("legion-LEGION-209-implementer")
	want.State = supervise.StateQueued
	want.WakePlace = &place
	if _, err := st.PutClaim(ctx, want); err != nil {
		t.Fatal(err)
	}
	sameClaim(t, onlyClaim(t, st), want)
	want.State, want.Generation = supervise.StateLaunching, want.Generation+1
	if _, err := st.PutClaim(ctx, want); err != nil {
		t.Fatal(err)
	}
	sameClaim(t, onlyClaim(t, st), want)
	restarted := secondStore(t, st, func(*pgxpool.Config) {})
	sameClaim(t, onlyClaim(t, restarted), want)

	stale := func(name, statement string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, string(want.Token)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var held bool
		if err := st.Pool().QueryRow(ctx, "select wake_place is not null from claims where token = $1", string(want.Token)).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if !held {
			t.Fatalf("%s cleared wake_place; the case needs the stale position still stored", name)
		}
		sameClaim(t, onlyClaim(t, restarted), want)
	}
	want.State, want.WakePlace = supervise.StateQueued, nil
	stale("the old release's state write", "update claims set state = 'queued' where token = $1")
	want.State, want.WakePlace = supervise.StateLaunching, &place
	if _, err := st.PutClaim(ctx, want); err != nil {
		t.Fatal(err)
	}
	sameClaim(t, onlyClaim(t, restarted), want)
	want.Generation, want.WakePlace = want.Generation+1, nil
	stale("the old release's launch write", "update claims set generation = generation + 1 where token = $1")
}

func TestWakePlaceMigrationRollsBackAndForwards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	c.WakePlace = &wakepace.SavedPlace{Boot: 7, Sequence: 3, Queue: wakepace.Second, JoinedAt: at(2)}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	back, err := migrations.WayBack(claimWakePlaceVersion)
	if err != nil {
		t.Fatal(err)
	}
	execAll(t, st, back)
	execAll(t, st, "update claims set session = 'old-release-session'")
	applied, err := st.Migrate(ctx)
	if err != nil || applied != 1 {
		t.Fatalf("roll forward applied %d migrations, err %v; want one", applied, err)
	}
	c.Session, c.WakePlace = "old-release-session", nil
	sameClaim(t, onlyClaim(t, st), c)
}

func TestAQueuedClaimsAnsweredModelSurvivesItsWritesAndAnOldReleasesWriteDropsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-tester")
	want.State, want.Locator, want.AnsweredModel = supervise.StateQueued, nil, "second/tester-model"
	answered := want
	if _, err := st.PutClaim(ctx, want); err != nil {
		t.Fatal(err)
	}
	sameClaim(t, onlyClaim(t, st), want)
	restarted := secondStore(t, st, func(*pgxpool.Config) {})
	sameClaim(t, onlyClaim(t, restarted), want)

	stale := func(name, statement string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, string(want.Token)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var held bool
		if err := st.Pool().QueryRow(ctx, "select answered_model is not null from claims where token = $1", string(want.Token)).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if !held {
			t.Fatalf("%s cleared answered_model; the case needs the stale model still stored", name)
		}
		sameClaim(t, onlyClaim(t, restarted), want)
		restored := answered
		restored.Generation = want.Generation
		want = restored
		if _, err := st.PutClaim(ctx, want); err != nil {
			t.Fatal(err)
		}
		sameClaim(t, onlyClaim(t, restarted), want)
	}
	want.Session, want.AnsweredModel = "old-release-session", ""
	stale("the old release's session write", "update claims set session = 'old-release-session' where token = $1")
	want.State, want.AnsweredModel = supervise.StateFailed, ""
	stale("the old release's state write", "update claims set state = 'failed' where token = $1")
	want.Generation, want.AnsweredModel = want.Generation+1, ""
	stale("the old release's launch write", "update claims set generation = generation + 1 where token = $1")
}

func TestAnsweredModelMigrationRollsBackAndForwards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-tester")
	c.State, c.Locator, c.AnsweredModel = supervise.StateQueued, nil, "second/tester-model"
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	back, err := migrations.WayBack(claimAnsweredModelVersion)
	if err != nil {
		t.Fatal(err)
	}
	execAll(t, st, back)
	applied, err := st.Migrate(ctx)
	if err != nil || applied != 1 {
		t.Fatalf("roll forward applied %d migrations, err %v; want one", applied, err)
	}
	c.AnsweredModel = ""
	sameClaim(t, onlyClaim(t, st), c)
}

func TestAClaimsPluginContractRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-pluginholder")
	want.PluginContract = 23
	want.PluginRelaunchFor = 24
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)

	want.PluginContract = 24
	want.PluginRelaunchFor = 0
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim again: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)
}

func TestAClaimsAgentResumeGenerationRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-implementer")
	want.Generation, want.SessionFile, want.AgentResumeGeneration = 7, "", 7
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)

	want.SessionFile, want.AgentResumeGeneration = "/state/sessions/implementer.jsonl", 0
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim again: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)
}

func TestAClaimsSessionAgentRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)

	for _, agent := range []plan.AgentID{"step:1:a", "key:b"} {
		want.SessionAgent = agent
		if _, err := store.PutClaim(ctx, want); err != nil {
			t.Fatalf("put claim of agent %s: %v", agent, err)
		}
		sameClaim(t, onlyClaim(t, store), want)
	}
}

func TestAClaimsLaunchFailureTimesRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-implementer")
	want.State, want.Locator = supervise.StateLaunching, nil
	want.LaunchFailureTimes = []time.Time{at(4), at(17)}
	want.Readmissions = supervise.Readmissions{"LEGION-209": 12, "LEGION-208": 17}
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	got := onlyClaim(t, store)
	if !slices.EqualFunc(got.LaunchFailureTimes, want.LaunchFailureTimes, time.Time.Equal) {
		t.Fatalf("the claim read back the failed launches %v, want %v", got.LaunchFailureTimes, want.LaunchFailureTimes)
	}
	if !maps.Equal(got.Readmissions, want.Readmissions) {
		t.Fatalf("the claim read back the re-admissions %v, want %v", got.Readmissions, want.Readmissions)
	}
	got.LaunchFailureTimes, want.LaunchFailureTimes = nil, nil
	sameClaim(t, got, want)

	want.Readmissions = nil
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim with no failed launches: %v", err)
	}
	if stored := rowsAsText(t, store, `select concat(launch_failure_times::text, ' ', readmissions::text) from claims where token = $1`,
		string(want.Token)); !slices.Equal(stored, []string{"{} {}"}) {
		t.Fatalf("the columns hold %q for a claim that counts no failed launch and took no re-admission, want the empty array and the empty object", stored)
	}
	got = onlyClaim(t, store)
	if got.LaunchFailureTimes != nil || got.Readmissions != nil {
		t.Fatalf("a claim that counts no failed launch read back %#v and the re-admissions %#v, want no slice and no map", got.LaunchFailureTimes, got.Readmissions)
	}
	sameClaim(t, got, want)
}

func TestAReviewersLaunchHeadRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-reviewer")
	want.Role = claim.RoleReviewer
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if got := onlyClaim(t, store); got.ReviewLaunchHead != "" || got.ReviewLaunchGeneration != 0 {
		t.Fatalf("a claim no launch head was written for reads back %q at %d, want neither", got.ReviewLaunchHead, got.ReviewLaunchGeneration)
	}
	want.Generation, want.ReviewLaunchHead, want.ReviewLaunchGeneration = 4, "5e7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f90", 4
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim again: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)
}

func TestAClaimsStartWorkRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-implementer")
	want.State, want.Generation, want.Locator = supervise.StateLaunching, 3, nil
	want.Start = supervise.StartWork{Phase: phase.Testing, Generation: 3}
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if got := onlyClaim(t, store); got.Start != want.Start {
		t.Fatalf("the launching claim reads back the start %+v, want %+v", got.Start, want.Start)
	}
	sameClaim(t, onlyClaim(t, store), want)

	want.Start = supervise.StartWork{}
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim again: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)
}

func TestAClaimRowFromBeforeTheReviewLaunchColumnsReadsAsNoRecordedLaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	const shape = `select column_name::text || ' ' || is_nullable::text || ' ' || coalesce(column_default::text, 'no default')
		from information_schema.columns where table_name = 'claims' and column_name like 'review_launch_%' order by column_name`
	if got := rowsAsText(t, store, shape); !reflect.DeepEqual(got, []string{"review_launch_generation YES no default", "review_launch_head YES no default"}) {
		t.Fatalf("the review launch columns are %q, want both nullable with no default", got)
	}
	want := tmuxClaim("legion-LEGION-209-reviewer")
	want.Role, want.Generation, want.ReviewLaunchHead, want.ReviewLaunchGeneration = claim.RoleReviewer, 4, "5e7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f90", 4
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if _, err := store.pool.Exec(ctx, `update claims set review_launch_head = null, review_launch_generation = null where token = $1`,
		string(want.Token)); err != nil {
		t.Fatalf("leave the row as the migration leaves a row it found: %v", err)
	}
	if got := onlyClaim(t, store); got.ReviewLaunchHead != "" || got.ReviewLaunchGeneration != 0 {
		t.Fatalf("a row from before the migration reads back %q at %d, want no recorded launch", got.ReviewLaunchHead, got.ReviewLaunchGeneration)
	}
}

func TestAClaimsTurnTimesRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if got := onlyClaim(t, store); !got.LastTurnStart.IsZero() || !got.LastTurnEnd.IsZero() {
		t.Fatalf("a claim that has taken no turn read back %v and %v, want no turn times", got.LastTurnStart, got.LastTurnEnd)
	}

	c.LastTurnStart, c.LastTurnEnd = at(3), at(9)
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the worked claim: %v", err)
	}
	got := onlyClaim(t, store)
	if !got.LastTurnStart.Equal(at(3)) || !got.LastTurnEnd.Equal(at(9)) {
		t.Fatalf("turn times read back = %v and %v, want %v and %v", got.LastTurnStart, got.LastTurnEnd, at(3), at(9))
	}
}

func TestClaimCauseTimesSurviveAReload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	put := func(what string) supervise.Claim {
		t.Helper()
		if _, err := store.PutClaim(ctx, c); err != nil {
			t.Fatalf("put the claim %s: %v", what, err)
		}
		return onlyClaim(t, store)
	}
	want := func(got supervise.Claim, what string, death, startFailure time.Time) {
		t.Helper()
		if got.LastDeathCause != c.LastDeathCause || !got.LastDeathAt.Equal(death) {
			t.Errorf("the claim %s read back the death %q at %v, want %q at %v", what, got.LastDeathCause, got.LastDeathAt, c.LastDeathCause, death)
		}
		if got.LastStartFailure != c.LastStartFailure || !got.LastStartFailureAt.Equal(startFailure) {
			t.Errorf("the claim %s read back the start failure %q at %v, want %q at %v",
				what, got.LastStartFailure, got.LastStartFailureAt, c.LastStartFailure, startFailure)
		}
	}

	want(put("that holds no cause"), "that holds no cause", time.Time{}, time.Time{})

	c.LastDeathCause, c.LastDeathAt = "gone: pod legion-legion-209 (uid 8fdd52cc) ended: OOMKilled", at(3)
	c.LastStartFailure, c.LastStartFailureAt = "init container workspace-init failed: exit 1", at(9)
	want(put("with both causes"), "with both causes", at(3), at(9))

	c.LastDeathAt = at(21)
	want(put("whose death was recorded again with the same text"), "whose death was recorded again with the same text", at(21), at(9))

	c.LastStartFailure, c.LastStartFailureAt = "", time.Time{}
	want(put("whose start failure was dropped"), "whose start failure was dropped", at(21), time.Time{})

	if _, err := store.Pool().Exec(ctx, `update claims set last_start_failure_at = $1 where token = $2`, at(30), string(c.Token)); err != nil {
		t.Fatalf("leave a start failure's time beside no start failure: %v", err)
	}
	want(onlyClaim(t, store), "holding a time beside no start failure", at(21), time.Time{})
}

func TestAStartFailureTimeBeforeTheReadyIsReadAsNone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	c.State = supervise.StateLaunching
	c.LastDeathCause, c.LastDeathAt = "gone: pod legion-legion-209 ended: OOMKilled", at(2)
	c.LastStartFailure, c.LastStartFailureAt = "the launcher refused the start: the pod was not ready", at(5)
	c.LastReady = at(10)
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the rolled-back claim: %v", err)
	}

	got := onlyClaim(t, store)
	if got.LastStartFailure != c.LastStartFailure || !got.LastStartFailureAt.IsZero() {
		t.Errorf("the rolled-back claim read back its start failure %q at %v, want %q with no time: a time before its ready %v dates an older failure",
			got.LastStartFailure, got.LastStartFailureAt, c.LastStartFailure, c.LastReady)
	}
	if !got.LastDeathAt.Equal(at(2)) {
		t.Errorf("the rolled-back claim read back its death at %v, want %v: a death before the ready is one the agent survived", got.LastDeathAt, at(2))
	}

	c.LastStartFailureAt = at(12)
	if got := putAndRead(t, store, c); !got.LastStartFailureAt.Equal(at(12)) {
		t.Errorf("a start failure recorded after the ready read back at %v, want %v", got.LastStartFailureAt, at(12))
	}
}

func TestACauseAnEarlierReleaseWroteIsReadWithNoTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	c.State = supervise.StateLaunching
	c.LastDeathCause, c.LastDeathAt = "gone: pod legion-legion-209 (uid 8fdd52cc) ended: OOMKilled", at(3)
	c.LastStartFailure, c.LastStartFailureAt = "the launcher refused the start: the pod was not ready", at(5)
	if got := putAndRead(t, store, c); !got.LastDeathAt.Equal(at(3)) || !got.LastStartFailureAt.Equal(at(5)) {
		t.Fatalf("the claim read back its death at %v and its start failure at %v, want %v and %v",
			got.LastDeathAt, got.LastStartFailureAt, at(3), at(5))
	}
	earlierWrite := func(death, startFailure string) supervise.Claim {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, `update claims set last_death_cause = $1, last_start_failure = $2 where token = $3`,
			death, startFailure, string(c.Token)); err != nil {
			t.Fatalf("write the two causes as the earlier release does: %v", err)
		}
		return onlyClaim(t, store)
	}

	got := earlierWrite(c.LastDeathCause, c.LastStartFailure)
	if got.LastDeathCause != c.LastDeathCause || !got.LastDeathAt.Equal(at(3)) {
		t.Errorf("the death the earlier release wrote again with the same text read back as %q at %v, want %q at the older time %v",
			got.LastDeathCause, got.LastDeathAt, c.LastDeathCause, at(3))
	}
	if got.LastStartFailure != c.LastStartFailure || !got.LastStartFailureAt.Equal(at(5)) {
		t.Errorf("the start failure the earlier release wrote again with the same text read back as %q at %v, want %q at the older time %v",
			got.LastStartFailure, got.LastStartFailureAt, c.LastStartFailure, at(5))
	}

	const death, startFailure = "gone: pod legion-legion-209 (uid 0b1e44a7) ended: Evicted", "init container workspace-init failed: exit 1"
	got = earlierWrite(death, startFailure)
	if got.LastDeathCause != death || !got.LastDeathAt.IsZero() {
		t.Errorf("the death the earlier release wrote with other text read back as %q at %v, want %q with no time: %v dates the death before it",
			got.LastDeathCause, got.LastDeathAt, death, at(3))
	}
	if got.LastStartFailure != startFailure || !got.LastStartFailureAt.IsZero() {
		t.Errorf("the start failure the earlier release wrote with other text read back as %q at %v, want %q with no time: %v dates the failure before it",
			got.LastStartFailure, got.LastStartFailureAt, startFailure, at(5))
	}
}

func putAndRead(t *testing.T, store *Store, c supervise.Claim) supervise.Claim {
	t.Helper()
	if _, err := store.PutClaim(context.Background(), c); err != nil {
		t.Fatalf("put claim %s: %v", c.Token, err)
	}
	return onlyClaim(t, store)
}

func TestTheCauseDigestIsTheFNV1a64OfTheCausesBytes(t *testing.T) {
	t.Parallel()
	const twoLines = "gone: pod legion-legion-209 (uid 8fdd52cc) ended: OOMKilled\n" +
		"init container workspace-init: «HEAD.lock» — prise, réessai ✓\n"
	if len(twoLines) != 129 {
		t.Fatalf("the two-line cause is %d bytes, want 129: the text the answer below was computed for changed", len(twoLines))
	}
	for _, tc := range []struct {
		cause string
		want  []byte
	}{
		{"", []byte{0xcb, 0xf2, 0x9c, 0xe4, 0x84, 0x22, 0x23, 0x25}},
		{"a", []byte{0xaf, 0x63, 0xdc, 0x4c, 0x86, 0x01, 0xec, 0x8c}},
		{"foobar", []byte{0x85, 0x94, 0x41, 0x71, 0xf7, 0x39, 0x67, 0xe8}},
		{twoLines, []byte{0x43, 0x5e, 0x4c, 0xc1, 0xfb, 0x38, 0x8a, 0x5d}},
	} {
		if got := causeDigest(tc.cause, at(1)); !bytes.Equal(got, tc.want) {
			t.Errorf("causeDigest(%q) = %x, want %x, the 64-bit FNV-1a of its bytes", tc.cause, got, tc.want)
		}
	}
	if got := causeDigest(twoLines, time.Time{}); got != nil {
		t.Errorf("causeDigest of a cause with no time = %x, want none: a row with no time holds no digest", got)
	}
}

func TestWhatAClaimsDeathWasChargedRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-deathcharged")
	want.State = supervise.StateWorking
	want.DeathCharged = true
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)

	want.DeathCharged = false
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim again: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)
}

func TestTheRoundAClaimLeftRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-leftaround")
	want.UpdateRound = supervise.PodRound("9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22")
	want.UpdateLeftRound = want.UpdateRound
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)

	want.UpdateRound = ""
	want.UpdateLeftRound = ""
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim again: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)
}

func TestTheRepositoryARoundsPodWasBuiltFromRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-repositoryround")
	want.UpdateRound = supervise.PodRound("9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22")
	want.UpdateRepository = ghrepo.MustParse("acme/widgets")
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)

	want.UpdateRound, want.UpdateRepository = "", ghrepo.Repository{}
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim again: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)
}

func TestClaimsReadARoundsRepositoryForTheRoundItWasWrittenWithAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-earlierround")
	want.UpdateRound = supervise.PodRound("9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22")
	want.UpdateRepository = ghrepo.MustParse("acme/widgets")
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	const next = "pod:4b8e1d60-3c92-4f7a-ae15-8d0c2b5f6a34"
	if _, err := store.pool.Exec(ctx, `update claims set update_round = $2, update_reasons = 'image' where token = $1`,
		string(want.Token), next); err != nil {
		t.Fatalf("write the next round as the earlier release writes it: %v", err)
	}

	got := onlyClaim(t, store)
	if got.UpdateRound != next || !got.UpdateRepository.IsZero() {
		t.Fatalf("the claim reads round %q with the repository %q, want %q with none",
			got.UpdateRound, got.UpdateRepository, next)
	}
}

func TestClaimsRefusesAStoredRoundRepositoryThatIsNoRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	stored := tmuxClaim("legion-LEGION-209-badrepository")
	stored.UpdateRound = supervise.PodRound("9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22")
	stored.UpdateRepository = ghrepo.MustParse("acme/widgets")
	if _, err := store.PutClaim(ctx, stored); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if _, err := store.pool.Exec(ctx, `update claims set update_repository = 'acme widgets' where token = $1`,
		string(stored.Token)); err != nil {
		t.Fatalf("write a repository with no slash: %v", err)
	}

	_, err := everyStoredClaim(ctx, store)
	if err == nil {
		t.Fatal("claims loaded a round's repository that is no repository")
	}
	for _, want := range []string{"legion-LEGION-209-badrepository", "acme widgets"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not name %q: %v", want, err)
		}
	}
}

func TestTheRepositoryAClaimsProcessWorksRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-workingrepository")
	for _, working := range []ghrepo.Repository{ghrepo.MustParse("acme/widgets"), {}} {
		want.WorkingRepository = &working
		if _, err := store.PutClaim(ctx, want); err != nil {
			t.Fatalf("put claim working %q: %v", working, err)
		}
		sameClaim(t, onlyClaim(t, store), want)
	}

	want.Locator, want.WorkingRepository = nil, nil
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put claim with no process: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)
}

func TestClaimsReadTheRepositoryAProcessWorksForTheIncarnationItWasRecordedForAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	stored := tmuxClaim("legion-LEGION-209-earlierrelaunch")
	working := ghrepo.MustParse("acme/widgets")
	stored.WorkingRepository = &working
	if _, err := store.PutClaim(ctx, stored); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if got := onlyClaim(t, store); got.WorkingRepository == nil || *got.WorkingRepository != working {
		t.Fatalf("the claim reads the working repository %v, want %s: the case's own premise", got.WorkingRepository, working)
	}

	const relaunched = "31002:900002"
	if _, err := store.pool.Exec(ctx, `update claims set generation = generation + 1,
		locator = jsonb_build_object('runtime', 'tmux', 'claim', token, 'incarnation', $2::text,
			'tmux', jsonb_build_object('window', '@4', 'pane', '%42'))
		where token = $1`, string(stored.Token), relaunched); err != nil {
		t.Fatalf("write the relaunch as the earlier release writes it: %v", err)
	}
	got := onlyClaim(t, store)
	if got.Locator == nil || got.Locator.Incarnation != relaunched || got.WorkingRepository != nil {
		t.Fatalf("the relaunched claim reads the process %+v working %v, want the process %s with no working repository",
			got.Locator, got.WorkingRepository, relaunched)
	}

	if _, err := store.pool.Exec(ctx, `update claims set locator = null, state = 'queued' where token = $1`,
		string(stored.Token)); err != nil {
		t.Fatalf("write the end of the session as the earlier release writes it: %v", err)
	}
	if got := onlyClaim(t, store); got.Locator != nil || got.WorkingRepository != nil {
		t.Fatalf("the queued claim reads the process %+v working %v, want neither", got.Locator, got.WorkingRepository)
	}
}

func TestClaimsRefusesAStoredWorkingRepositoryThatIsNoRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	stored := tmuxClaim("legion-LEGION-209-badworking")
	working := ghrepo.MustParse("acme/widgets")
	stored.WorkingRepository = &working
	if _, err := store.PutClaim(ctx, stored); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if _, err := store.pool.Exec(ctx, `update claims set working_repository = 'acme widgets' where token = $1`,
		string(stored.Token)); err != nil {
		t.Fatalf("write a repository with no slash: %v", err)
	}

	_, err := everyStoredClaim(ctx, store)
	if err == nil {
		t.Fatal("claims loaded a working repository that is no repository")
	}
	for _, want := range []string{"legion-LEGION-209-badworking", "acme widgets"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not name %q: %v", want, err)
		}
	}
}

func TestClaimsRefusesAStoredLocatorThatDoesNotValidate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	stored := tmuxClaim("legion-LEGION-209-reviewer")
	if _, err := store.PutClaim(ctx, stored); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if _, err := store.pool.Exec(ctx,
		`update claims set locator = '{"runtime":"tmux","claim":"legion-LEGION-209-reviewer","incarnation":"1:2"}' where token = $1`,
		string(stored.Token),
	); err != nil {
		t.Fatalf("write a locator with no tmux member: %v", err)
	}

	_, err := everyStoredClaim(ctx, store)
	if err == nil {
		t.Fatal("claims loaded a locator with no tmux member")
	}
	for _, want := range []string{"legion-LEGION-209-reviewer", "no tmux member"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not name %q: %v", want, err)
		}
	}
}

func TestClaimByBootTokenHashFindsTheClaimCarryingIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	implementer := tmuxClaim("legion-LEGION-209-implementer")
	tester := tmuxClaim("legion-LEGION-209-tester")
	for _, c := range []supervise.Claim{implementer, tester} {
		if _, err := store.PutClaim(ctx, c); err != nil {
			t.Fatalf("put claim %s: %v", c.Token, err)
		}
	}

	got, ok, err := store.ClaimByBootTokenHash(ctx, supervise.HashBootToken("boot-legion-LEGION-209-tester"))
	if err != nil {
		t.Fatalf("claim by boot token hash: %v", err)
	}
	if !ok {
		t.Fatal("no claim found for the tester's boot token hash")
	}
	sameClaim(t, got, tester)

	_, ok, err = store.ClaimByBootTokenHash(ctx, supervise.HashBootToken("a token no launch minted"))
	if err != nil {
		t.Fatalf("claim by an unknown boot token hash: %v", err)
	}
	if ok {
		t.Error("an unknown boot token hash found a claim")
	}
}

func TestReadClaimAnswersTheRowAndItsDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	pending := tmuxClaim("legion-LEGION-209-implementer")
	pending.Pending = &supervise.Delivery{ID: "delivery-1", Task: "implement the plan", Phase: phase.Implementing,
		Generation: 4, QueuedAt: at(1), DeliveredAt: at(2)}
	alone := tmuxClaim("legion-LEGION-209-tester")
	for _, c := range []supervise.Claim{pending, alone} {
		if _, err := store.PutClaim(ctx, c); err != nil {
			t.Fatalf("put claim %s: %v", c.Token, err)
		}
	}
	if err := store.PutDelivery(ctx, pending.Token, *pending.Pending); err != nil {
		t.Fatalf("put delivery: %v", err)
	}
	listed, err := everyStoredClaim(ctx, store)
	if err != nil {
		t.Fatalf("claims: %v", err)
	}
	if len(listed) != 2 {
		t.Fatalf("claims = %d rows, want 2: %+v", len(listed), listed)
	}

	for _, want := range listed {
		got, ok, err := store.ReadClaim(ctx, want.Token)
		if err != nil || !ok {
			t.Fatalf("read claim %s = %t, %v; want its row", want.Token, ok, err)
		}
		sameClaim(t, got, want)
	}
	if got, _, _ := store.ReadClaim(ctx, pending.Token); got.Pending == nil {
		t.Fatalf("read claim %s holds no delivery, want the one its row holds", pending.Token)
	}

	got, ok, err := store.ReadClaim(ctx, "legion-LEGION-209-reviewer")
	if err != nil || ok {
		t.Fatalf("read of a token no claim carries = %+v, %t, %v; want no row and no error", got, ok, err)
	}
}

func TestADeliveryIsPutConfirmedAndRetired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-merger")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	delivery := supervise.Delivery{ID: "delivery-7", Task: "merge-ready check", QueuedAt: at(3)}
	if err := store.PutDelivery(ctx, c.Token, delivery); err != nil {
		t.Fatalf("put delivery: %v", err)
	}
	c.Pending = &delivery
	sameClaim(t, onlyClaim(t, store), c)

	delivery.DeliveredAt = at(4)
	delivery.ConfirmedAt = at(5)
	if err := store.PutDelivery(ctx, c.Token, delivery); err != nil {
		t.Fatalf("put the confirmed delivery: %v", err)
	}
	c.Pending = &delivery
	sameClaim(t, onlyClaim(t, store), c)

	c.Pending = nil
	if _, err := store.RetireDelivery(ctx, c, delivery.ID); err != nil {
		t.Fatalf("retire delivery: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), c)
}

func TestGitHubRoleRetirementUsesTheProjectGateAndClearsOnlyTheExactEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := migratedStore(t)
	open := func(project string) *Store {
		t.Helper()
		st, err := OpenGated(ctx, base.Pool().Config().ConnString(), pg.Gate{Project: project}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(st.Close)
		if _, err := st.PG().TakeEpoch(ctx); err != nil {
			t.Fatal(err)
		}
		return st
	}
	first := open("Fixture/Test")
	foreign := open("Foreign")
	if _, err := base.Pool().Exec(ctx, `insert into github_role_ends (project, tree, enrollment, step) values
		('fixturetest', 'LEGION-208', '11111111-1111-4111-8111-111111111111', 'other-step'),
		('fixturetest', 'LEGION-208', '22222222-2222-4222-8222-222222222222', 'retired-step'),
		('foreign', 'LEGION-208', '11111111-1111-4111-8111-111111111111', 'retired-step')`); err != nil {
		t.Fatal(err)
	}
	c := tmuxClaim("legion-fixturetest-legion-209-implementer")
	c.Project = "fixturetest"
	c.Enrollment = &supervise.Enrollment{ID: "11111111-1111-4111-8111-111111111111", Incarnation: c.Locator.Incarnation}
	c.GitHubRole = supervise.GitHubRole{Step: "retired-step", LeaseRole: "implementer", TaskRole: c.Role,
		ClaimRole: c.Role, Session: c.Session, Incarnation: c.Locator.Incarnation}
	if _, err := first.PutClaimAndDelivery(ctx, c, supervise.Delivery{ID: "retired-step", Task: "old task", QueuedAt: at(3)}); err != nil {
		t.Fatal(err)
	}
	if _, err := first.RetireDelivery(ctx, c, "retired-step"); err != nil {
		t.Fatalf("retire the old delivery: %v", err)
	}
	old := supervise.GitHubRoleEnd{Enrollment: "11111111-1111-4111-8111-111111111111", Step: "retired-step"}
	otherStep := supervise.GitHubRoleEnd{Enrollment: "11111111-1111-4111-8111-111111111111", Step: "other-step"}
	otherEnrollment := supervise.GitHubRoleEnd{Enrollment: "22222222-2222-4222-8222-222222222222", Step: "retired-step"}
	wantEnds := func(st *Store, project string, want ...supervise.GitHubRoleEnd) {
		t.Helper()
		got, err := st.GitHubRoleEnds(ctx, project)
		if err != nil || len(got) != len(want) {
			t.Fatalf("pending role ends for %s = %v, %v; want %v", project, got, err, want)
		}
		for _, end := range want {
			if !slices.Contains(got, end) {
				t.Fatalf("pending role ends for %s = %v; missing %v", project, got, end)
			}
		}
	}
	wantEnds(first, "fixturetest", otherStep, otherEnrollment)
	if got, found, err := first.ReadClaim(ctx, c.Token); err != nil || !found || got.Pending != nil || got.GitHubRole != c.GitHubRole {
		t.Fatalf("retiring the delivery changed the live role: role %+v, pending %+v, found %t, err %v", got.GitHubRole, got.Pending, found, err)
	}
	if err := first.PutDelivery(ctx, c.Token, supervise.Delivery{ID: "current-step", Task: "new task", QueuedAt: at(4)}); err != nil {
		t.Fatal(err)
	}
	previous := c.GitHubRole
	c.GitHubRole.Step, c.GitHubRole.LeaseRole, c.GitHubRole.TaskRole = "current-step", "reviewer", claim.RoleReviewer
	if _, err := first.RetireDelivery(ctx, c, "retired-step"); !errors.Is(err, supervise.ErrOtherDelivery) {
		t.Fatalf("repeat retirement while the claim holds a new delivery: %v", err)
	}
	wantEnds(first, "fixturetest", otherStep, otherEnrollment)
	if _, err := foreign.PutClaim(ctx, c); err == nil {
		t.Fatal("changed the live role through another project's gate")
	}
	relabeled := c
	relabeled.Project = "foreign"
	if _, err := foreign.PutClaim(ctx, relabeled); err == nil {
		t.Fatal("changed the live role after relabeling the claim's project")
	}
	if got, found, err := first.ReadClaim(ctx, c.Token); err != nil || !found || got.GitHubRole != previous {
		t.Fatalf("refused role transitions changed the current role: %+v, found %t, err %v", got.GitHubRole, found, err)
	}
	if _, err := first.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	wantEnds(first, "fixturetest", old, otherStep, otherEnrollment)
	next := open("Fixture/Test")
	if err := first.ClearGitHubRoleEnd(ctx, "fixturetest", old); !errors.Is(err, pg.ErrDeposed) {
		t.Fatalf("clear from the old leader = %v, want %v", err, pg.ErrDeposed)
	}
	if ends, err := next.GitHubRoleEnds(ctx, "foreign"); err == nil || len(ends) != 0 {
		t.Fatalf("read a foreign project through the local gate = %v, %v", ends, err)
	}
	if err := next.ClearGitHubRoleEnd(ctx, "foreign", old); err == nil {
		t.Fatal("cleared a foreign project through the local gate")
	}
	wantEnds(next, "fixturetest", old, otherStep, otherEnrollment)
	for range 2 {
		if err := next.ClearGitHubRoleEnd(ctx, "fixturetest", old); err != nil {
			t.Fatalf("acknowledge the old step: %v", err)
		}
	}
	wantEnds(next, "fixturetest", otherStep, otherEnrollment)
	wantEnds(foreign, "foreign", old)
	if got, found, err := next.ReadClaim(ctx, c.Token); err != nil || !found || got.Pending == nil || got.Pending.ID != "current-step" {
		t.Fatalf("the claim's current delivery = %v, found %t, error %v", got.Pending, found, err)
	}
	if got, found, err := next.ReadClaim(ctx, c.Token); err != nil || !found || got.GitHubRole != c.GitHubRole {
		t.Fatalf("replacement role after restart and acknowledgement: %+v, found %t, err %v", got.GitHubRole, found, err)
	}
	attempt := c.GitHubRole
	attempt.Step = "attempted-step"
	c.GitHubRole.Pending = &supervise.GitHubRoleDelivery{ID: "next-delivery", Role: attempt}
	if _, err := next.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	got, found, err := next.ReadClaim(ctx, c.Token)
	if err != nil || !found || got.GitHubRole.Step != c.GitHubRole.Step ||
		got.GitHubRole.Pending == nil || got.GitHubRole.Pending.Role.Step != attempt.Step {
		t.Fatalf("claim after saving the attempted role: %+v, found %t, err %v", got.GitHubRole, found, err)
	}
	wantEnds(next, "fixturetest", otherStep, otherEnrollment)
	if err := Transact(ctx, next.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var trees []string
		err := tx.QueryRow(ctx, `select legion_take_trees('Fixture/Test', '{}', '{}', array[$1]::text[], '{}', '{}', '{}')`, c.Tree).Scan(&trees)
		if err != nil || !slices.Equal(trees, []string{c.Tree}) {
			t.Fatalf("take the claim's tree: %q, %v", trees, err)
		}
		_, err = tx.Exec(ctx, `update claims set state='queued', locator=null, agent_secrets_enrollment=null,
			agent_secrets_enrollment_incarnation=null where token=$1`, c.Token)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, found, err := next.ReadClaim(ctx, c.Token); err != nil || !found || got.GitHubRole != (supervise.GitHubRole{}) {
		t.Fatalf("role after release under its tree's fence: %+v, found %t, err %v", got.GitHubRole, found, err)
	}
	wantEnds(next, "fixturetest", otherStep, otherEnrollment,
		supervise.GitHubRoleEnd{Enrollment: old.Enrollment, Step: "current-step"},
		supervise.GitHubRoleEnd{Enrollment: old.Enrollment, Step: attempt.Step})
}

func TestRetireDeliveryRefusesADeliveryTheClaimDoesNotHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-planner")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	delivery := supervise.Delivery{ID: "delivery-new", Task: "plan it", QueuedAt: at(6)}
	if err := store.PutDelivery(ctx, c.Token, delivery); err != nil {
		t.Fatalf("put delivery: %v", err)
	}

	stale := c
	stale.ServingGeneration = 99
	_, err := store.RetireDelivery(ctx, stale, "delivery-old")
	if err == nil {
		t.Fatal("retired a delivery the claim does not hold")
	}
	if !strings.Contains(err.Error(), "delivery-old") {
		t.Errorf("refusal does not name the delivery it refused: %v", err)
	}
	c.Pending = &delivery
	sameClaim(t, onlyClaim(t, store), c)
}

func TestRetireDeliveryTellsARetirementAlreadyMadeFromARetirementUnderAnotherId(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-reviewer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}

	_, err := store.RetireDelivery(ctx, c, "delivery-retired")
	if !errors.Is(err, supervise.ErrNoSuchDelivery) {
		t.Fatalf("retiring against a row with no delivery = %v, want supervise.ErrNoSuchDelivery", err)
	}
	if errors.Is(err, supervise.ErrOtherDelivery) {
		t.Fatalf("the refusal of a row holding nothing also reads as one holding another delivery: %v", err)
	}

	other := supervise.Delivery{ID: "delivery-other", Task: "review it again", QueuedAt: at(8)}
	if err := store.PutDelivery(ctx, c.Token, other); err != nil {
		t.Fatalf("put the other delivery: %v", err)
	}

	_, err = store.RetireDelivery(ctx, c, "delivery-old")
	if !errors.Is(err, supervise.ErrOtherDelivery) {
		t.Fatalf("retiring against a row holding another delivery = %v, want supervise.ErrOtherDelivery", err)
	}
	if errors.Is(err, supervise.ErrNoSuchDelivery) {
		t.Fatalf("the refusal reads as a retirement already made, which would drop the delivery its caller holds: %v", err)
	}
	for _, want := range []string{"delivery-old", other.ID} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}

	c.Pending = &other
	sameClaim(t, onlyClaim(t, store), c)
}

func TestPutDeliveryRefusesAClaimTheStoreDoesNotHold(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	err := store.PutDelivery(context.Background(), "legion-LEGION-404-tester",
		supervise.Delivery{ID: "delivery-1", Task: "t", QueuedAt: at(7)})
	if err == nil {
		t.Fatal("put a delivery for a claim the store does not hold")
	}
}

func TestPutClaimAndDeliveryWritesBothOrNeither(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-212-tester")
	c.State = supervise.StateIdle
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}

	working := c
	working.State = supervise.StateWorking
	confirmed := supervise.Delivery{ID: "delivery-1", Task: "test it", QueuedAt: at(1),
		DeliveredAt: at(2), ConfirmedAt: at(3), Generation: math.MaxUint64}
	if _, err := store.PutClaimAndDelivery(ctx, working, confirmed); err == nil {
		t.Fatal("wrote a delivery whose generation no bigint holds")
	}

	stored := onlyClaim(t, store)
	if stored.State != supervise.StateIdle || stored.Pending != nil {
		t.Fatalf("claim read back = %s with pending %+v, want the idle row it was, unchanged",
			stored.State, stored.Pending)
	}
}

func TestAClaimsEnrollmentRoundTrips(t *testing.T) {
	t.Parallel()
	s := migratedStore(t)
	ctx := context.Background()
	c := supervise.Claim{
		Token: "legion-legion-legion-209-implementer", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209",
		Role: claim.RoleImplementer, Generation: 3, State: supervise.StateRegistered,
		Locator: &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: "legion-legion-legion-209-implementer", Incarnation: "pod-uid-3/3",
			Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: "pod-uid-3", Container: "roles", Generation: 3}},
		Enrollment: &supervise.Enrollment{ID: "enr-1", Incarnation: "pod-uid-3/3"},
	}
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	claims, err := everyStoredClaim(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 || claims[0].Enrollment == nil || *claims[0].Enrollment != *c.Enrollment {
		t.Fatalf("read back %+v", claims)
	}
	c.Enrollment = nil
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	claims, _ = everyStoredClaim(ctx, s)
	if claims[0].Enrollment != nil {
		t.Fatalf("a cleared enrollment read back as %+v", claims[0].Enrollment)
	}
}

func TestAClaimsPodSessionRegistrationRoundTripsIndependentlyOfEnrollment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	for _, marker := range []string{"", c.Locator.Incarnation, "an-older-incarnation", ""} {
		c.PodSessionRegistered = marker
		c.Enrollment = &supervise.Enrollment{ID: "enr-1", Incarnation: c.Locator.Incarnation}
		if _, err := s.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		sameClaim(t, onlyClaim(t, s), c)
		supervise.ClearEnrollment(&c)
		if _, err := s.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		sameClaim(t, onlyClaim(t, s), c)
		var stored *string
		if err := s.pool.QueryRow(ctx, `select agent_secrets_registered_incarnation from claims where token = $1`, string(c.Token)).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if marker == "" && stored != nil || marker != "" && (stored == nil || *stored != marker) {
			t.Fatalf("marker %q stored as %v, want empty as NULL and nonempty unchanged", marker, stored)
		}
	}
}

func TestAnEnrollmentWithoutAnIncarnationIsRefusedByTheSchema(t *testing.T) {
	t.Parallel()
	s := migratedStore(t)
	c := supervise.Claim{Token: "legion-LEGION-209-tester", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209",
		Role: claim.RoleTester, State: supervise.StateQueued, Enrollment: &supervise.Enrollment{ID: "enr-1"}}
	if _, err := s.PutClaim(context.Background(), c); err == nil {
		t.Fatal("an enrollment naming no incarnation was stored")
	}
}

func TestTheControllersClaimRoundTripsWithNoIssueAndNoTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	want := supervise.Claim{
		Token:         claim.ControllerToken("legion"),
		Project:       "legion",
		Role:          claim.RoleController,
		Generation:    2,
		State:         supervise.StateLaunching,
		BootTokenHash: []byte("boot-token-hash"),
	}
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put the controller's claim: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)
	found, ok, err := store.ClaimByBootTokenHash(ctx, []byte("boot-token-hash"))
	if err != nil || !ok || found.Token != want.Token {
		t.Fatalf("ClaimByBootTokenHash = %+v, %t, %v; want the controller's claim", found, ok, err)
	}
}

func TestTheSchemaRefusesAControllerClaimOnAnIssueAndAWorkflowClaimOnNone(t *testing.T) {
	t.Parallel()
	s := migratedStore(t)
	for _, c := range []supervise.Claim{
		{Token: "legion-legion-controller", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleController, State: supervise.StateQueued},
		{Token: "legion-legion-architect", Project: "legion", Role: claim.RoleArchitect, State: supervise.StateQueued},
	} {
		if _, err := s.PutClaim(context.Background(), c); err == nil {
			t.Errorf("stored %s on role %s with issue %q and tree %q", c.Token, c.Role, c.Issue, c.Tree)
		}
	}
}

func TestIssueRunsElsewhereNamesOnlyAClaimOfAnotherTreeThatHoldsAProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	elsewhere := func(tree string) string {
		t.Helper()
		got, err := store.IssueRunsElsewhere(ctx, "legion", "LEGION-209", tree)
		if err != nil {
			t.Fatalf("IssueRunsElsewhere(LEGION-209, %s): %v", tree, err)
		}
		return got
	}
	implementer := tmuxClaim("legion-LEGION-209-implementer")
	locator := implementer.Locator
	put := func(state supervise.ClaimState, withLocator bool) {
		t.Helper()
		implementer.State, implementer.Locator = state, nil
		if withLocator {
			implementer.Locator = locator
		} else {
			implementer.ProcessEnded = supervise.EndedProcess{}
		}
		if _, err := store.PutClaim(ctx, implementer); err != nil {
			t.Fatalf("put %s %s: %v", implementer.Token, state, err)
		}
	}
	for _, state := range supervise.States() {
		put(state, false)
		named := elsewhere("LEGION-209") == "legion-LEGION-209-implementer:"+string(state)
		if runs := !(supervise.Claim{State: state}).RunsNothing(); named != runs {
			t.Errorf("a %s claim of tree LEGION-208 without a locator: named %t, want %t, as RunsNothing says", state, named, runs)
		}
	}
	for _, tc := range []struct {
		name        string
		state       supervise.ClaimState
		withLocator bool
	}{
		{"a launch whose outcome is uncertain", supervise.StateLaunching, false},
		{"a queued claim that still records a locator", supervise.StateQueued, true},
		{"an idle claim with its locator", supervise.StateIdle, true},
	} {
		put(tc.state, tc.withLocator)
		if got, want := elsewhere("LEGION-209"), "legion-LEGION-209-implementer:"+string(tc.state); got != want {
			t.Errorf("%s of tree LEGION-208: IssueRunsElsewhere = %q, want %q", tc.name, got, want)
		}
		if got := elsewhere("LEGION-208"); got != "" {
			t.Errorf("%s, asked by the claim's own tree: IssueRunsElsewhere = %q, want none", tc.name, got)
		}
	}
	implementer.ProcessEnded = supervise.EndedProcess{At: time.Now(), Generation: implementer.Generation, Incarnation: locator.Incarnation}
	put(supervise.StateQueued, true)
	if got := elsewhere("LEGION-209"); got != "" {
		t.Errorf("a queued claim whose recorded process ended: IssueRunsElsewhere = %q, want none", got)
	}
	implementer.Generation++
	put(supervise.StateQueued, true)
	if got, want := elsewhere("LEGION-209"), "legion-LEGION-209-implementer:queued"; got != want {
		t.Errorf("a queued claim that records the end of an earlier process alone: IssueRunsElsewhere = %q, want %q", got, want)
	}
	other := tmuxClaim("legion-LEGION-210-implementer")
	other.Issue = "LEGION-210"
	put(supervise.StateQueued, false)
	if _, err := store.PutClaim(ctx, other); err != nil {
		t.Fatalf("put %s: %v", other.Token, err)
	}
	if got := elsewhere("LEGION-209"); got != "" {
		t.Fatalf("only another issue's claim runs: IssueRunsElsewhere = %q, want none", got)
	}
}

func TestClaimLiveIsEveryClaimTheDesiredStateCanStillWant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	live := func(token claim.Token) bool {
		t.Helper()
		got, err := store.ClaimLive(ctx, token)
		if err != nil {
			t.Fatalf("ClaimLive(%s): %v", token, err)
		}
		return got
	}
	controller := tmuxClaim(claim.ControllerToken("legion"))
	controller.Tree, controller.Issue, controller.Role, controller.Locator = "", "", claim.RoleController, nil
	if live(controller.Token) {
		t.Fatalf("ClaimLive(%s) with no claim stored = true, want false", controller.Token)
	}
	for _, state := range supervise.States() {
		controller.State = state
		if _, err := store.PutClaim(ctx, controller); err != nil {
			t.Fatalf("put %s %s: %v", controller.Token, state, err)
		}
		if !live(controller.Token) {
			t.Errorf("ClaimLive of a %s controller claim = false, want true", state)
		}
	}

	execAll(t, store, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1)`)
	worker := tmuxClaim("legion-legion-legion-208-implementer")
	worker.Locator, worker.Issue, worker.Tree = nil, "LEGION-208", "LEGION-208"
	for _, tc := range []struct {
		status string
		state  supervise.ClaimState
		want   bool
	}{
		{"in_progress", supervise.StateQueued, true},
		{"backlog", supervise.StateQueued, true},
		{"done", supervise.StateQueued, false},
		{"icebox", supervise.StateQueued, false},
		{"triage", supervise.StateQueued, false},
		{"done", supervise.StateFailed, true},
		{"done", supervise.StateIdle, true},
	} {
		execAll(t, store, `update issues set status = '`+tc.status+`' where key = 'LEGION-208'`)
		worker.State = tc.state
		if _, err := store.PutClaim(ctx, worker); err != nil {
			t.Fatalf("put %s %s: %v", worker.Token, tc.state, err)
		}
		if got := live(worker.Token); got != tc.want {
			t.Errorf("ClaimLive of a %s claim of an issue %s = %t, want %t", tc.state, tc.status, got, tc.want)
		}
	}
}

func storedActivity(t *testing.T, store *Store, token claim.Token) (at time.Time, background bool, kinds string, reminder time.Time) {
	t.Helper()
	var read, due *time.Time
	if err := store.Pool().QueryRow(context.Background(),
		`select activity_at, activity_background, activity_kinds, activity_next_reminder_at from claims where token = $1`,
		string(token)).Scan(&read, &background, &kinds, &due); err != nil {
		t.Fatalf("read the activity of %s: %v", token, err)
	}
	return orZero(read), background, kinds, orZero(due)
}

func TestAnActivityReportNeverOverwritesANewerOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}

	due := at(20)
	newest := claim.SessionActivity{
		At:             at(10),
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}},
		Phase:          claim.PhaseActivity{NextReminderAt: &due},
	}
	if known, err := store.PutClaimActivity(ctx, c.Token, c.Generation, newest); err != nil || !known {
		t.Fatalf("PutClaimActivity of the newest report = %t, %v", known, err)
	}

	stale := claim.SessionActivity{At: at(9)}
	if known, err := store.PutClaimActivity(ctx, c.Token, c.Generation, stale); err != nil || !known {
		t.Fatalf("PutClaimActivity of the stale report = %t, %v", known, err)
	}
	gotAt, background, kinds, reminder := storedActivity(t, store, c.Token)
	if !gotAt.Equal(newest.At) || !background || kinds != "async-job" || !reminder.Equal(due) {
		t.Fatalf("after the stale report the row reads %s, background %t, kinds %q, reminder %s; want the newest report kept",
			gotAt, background, kinds, reminder)
	}

	same := claim.SessionActivity{At: at(10)}
	if known, err := store.PutClaimActivity(ctx, c.Token, c.Generation, same); err != nil || !known {
		t.Fatalf("PutClaimActivity of the repeated report = %t, %v", known, err)
	}
	if _, background, kinds, reminder = storedActivity(t, store, c.Token); background || kinds != "" || !reminder.IsZero() {
		t.Fatalf("the repeated report left background %t, kinds %q, reminder %s; want the quiet reading written",
			background, kinds, reminder)
	}

	newer := claim.SessionActivity{At: at(11)}
	if known, err := store.PutClaimActivity(ctx, c.Token, c.Generation, newer); err != nil || !known {
		t.Fatalf("PutClaimActivity of the newer report = %t, %v", known, err)
	}
	if gotAt, _, _, _ = storedActivity(t, store, c.Token); !gotAt.Equal(newer.At) {
		t.Fatalf("activity_at = %s after the newer report, want %s", gotAt, newer.At)
	}
}

func TestAnActivityReportDatedAheadOfTheDaemonIsBoundedToItsReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-210-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}

	before := time.Now().UTC()
	ahead := claim.SessionActivity{At: before.Add(2 * time.Hour),
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}}
	if known, err := store.PutClaimActivity(ctx, c.Token, c.Generation, ahead); err != nil || !known {
		t.Fatalf("PutClaimActivity of the report dated ahead = %t, %v", known, err)
	}
	after := time.Now().UTC()
	stored, _, _, _ := storedActivity(t, store, c.Token)
	if stored.Before(before.Truncate(time.Microsecond)) || stored.After(after) {
		t.Fatalf("a report dated %s was stored as %s, want the daemon's receipt time between %s and %s",
			ahead.At, stored, before, after)
	}

	honest := claim.SessionActivity{At: time.Now().UTC()}
	if known, err := store.PutClaimActivity(ctx, c.Token, c.Generation, honest); err != nil || !known {
		t.Fatalf("PutClaimActivity of the honest report = %t, %v", known, err)
	}
	if _, background, kinds, _ := storedActivity(t, store, c.Token); background || kinds != "" {
		t.Fatalf("after the honest report the row reads background %t, kinds %q; want the quiet reading written",
			background, kinds)
	}
}

func TestAnActivityReportOfAnUnknownClaimIsNotRecorded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	known, err := store.PutClaimActivity(ctx, "legion-LEGION-999-implementer", 1, claim.SessionActivity{At: at(1)})
	if err != nil {
		t.Fatalf("PutClaimActivity: %v", err)
	}
	if known {
		t.Fatal("a report for a claim the store does not hold was recorded")
	}
}

type activityReport struct {
	at         time.Time
	background bool
	kinds      []string
	reminder   time.Time
}

func TestAnActivityReportOfAnEarlierProcessIsNoReportToAnyReader(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	token := claim.Token("legion-legion-legion-208-implementer")
	worker := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, Generation: 4, ServingGeneration: 1,
		State: supervise.StateReady, Session: "ses_implementer", SessionFile: "/sessions/implementer.jsonl"}
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatalf("record the worker's claim: %v", err)
	}
	dead := activityReport{at: time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond), background: true,
		kinds: []string{"claude-background-task"}}
	dead.reminder = dead.at.Add(10 * time.Minute)
	if known, err := st.PutClaimActivity(ctx, token, worker.Generation, claim.SessionActivity{At: dead.at,
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: dead.kinds},
		Phase:          claim.PhaseActivity{NextReminderAt: &dead.reminder},
	}); err != nil || !known {
		t.Fatalf("report the worker's background work = %t, %v", known, err)
	}

	readers := []struct {
		name     string
		kinds    bool
		reminder bool
		read     func(*testing.T) activityReport
	}{
		{
			name: "the sweep's claim read", kinds: true, reminder: true,
			read: func(t *testing.T) activityReport {
				t.Helper()
				held, err := everyStoredClaim(ctx, st)
				if err != nil {
					t.Fatalf("read the claims: %v", err)
				}
				if len(held) != 1 || held[0].Token != token {
					t.Fatalf("the claims = %+v, want the one worker's", held)
				}
				return activityReport{at: held[0].ActivityAt, background: held[0].ActivityBackground,
					kinds: held[0].ActivityKinds, reminder: held[0].ActivityNextReminderAt}
			},
		},
		{
			name: "the pod pass's claim read", kinds: true,
			read: func(t *testing.T) activityReport {
				t.Helper()
				view := idleViewOf(t, st, rootIssue)
				if len(view.Claims) != 1 {
					t.Fatalf("the idle view's claims = %+v, want the one worker's", view.Claims)
				}
				got := view.Claims[0]
				return activityReport{at: got.ActivityAt, background: got.ActivityBackground, kinds: got.ActivityKinds}
			},
		},
	}
	whole := func(t *testing.T, want activityReport, when string) {
		t.Helper()
		for _, reader := range readers {
			got := reader.read(t)
			if !got.at.Equal(want.at) || got.background != want.background || (reader.reminder && !got.reminder.Equal(want.reminder)) {
				t.Errorf("%s reads %+v %s, want the whole report made at %s, background %t, with its reminder due at %s",
					reader.name, got, when, want.at, want.background, want.reminder)
			}
			if reader.kinds && !slices.Equal(got.kinds, want.kinds) {
				t.Errorf("%s reads the kinds %q %s, want the kinds %q the report named", reader.name, got.kinds, when, want.kinds)
			}
		}
	}
	none := func(t *testing.T, when string) {
		t.Helper()
		for _, reader := range readers {
			got := reader.read(t)
			if !got.at.IsZero() || got.background || len(got.kinds) != 0 || !got.reminder.IsZero() {
				t.Errorf("%s reads %+v %s, want no report at all: the four are one report and are cleared together",
					reader.name, got, when)
			}
		}
	}

	whole(t, dead, "while the process that made it is the one running")

	worker.State = supervise.StateIdle
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatalf("record the worker gone idle: %v", err)
	}
	whole(t, dead, "after a write that kept the generation")

	worker.Generation++
	worker.State = supervise.StateLaunching
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatalf("record the launch that replaced the worker's process: %v", err)
	}
	none(t, "after the launch that replaced the process that made it")

	first := activityReport{at: dead.at.Add(-time.Minute), background: true, kinds: []string{"async-job", "subagent"}}
	first.reminder = first.at.Add(5 * time.Minute)
	if known, err := st.PutClaimActivity(ctx, token, worker.Generation, claim.SessionActivity{At: first.at,
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: first.kinds},
		Phase:          claim.PhaseActivity{NextReminderAt: &first.reminder},
	}); err != nil || !known {
		t.Fatalf("report the replacement's background work = %t, %v", known, err)
	}
	whole(t, first, "after the replacement's first report")
}

func TestAnActivityReportOfALaunchThatIsGoneIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-212-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	old := c.Generation
	c.Generation++
	c.State = supervise.StateLaunching
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("record the launch that replaced the process: %v", err)
	}

	dead := claim.SessionActivity{At: time.Now().UTC().Add(-time.Minute),
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"claude-background-task"}}}
	known, err := store.PutClaimActivity(ctx, c.Token, old, dead)
	if err != nil {
		t.Fatalf("PutClaimActivity of the old launch's report: %v", err)
	}
	if known {
		t.Error("the report of a launch that is gone was answered as one the store holds")
	}
	if at, background, kinds, reminder := storedActivity(t, store, c.Token); !at.IsZero() || background || kinds != "" || !reminder.IsZero() {
		t.Fatalf("after the old launch's report the row reads %s, background %t, kinds %q, reminder %s; want the launch's clear standing",
			at, background, kinds, reminder)
	}

	current := claim.SessionActivity{At: time.Now().UTC().Add(-time.Second)}
	if known, err := store.PutClaimActivity(ctx, c.Token, c.Generation, current); err != nil || !known {
		t.Fatalf("PutClaimActivity of the current launch's report = %t, %v", known, err)
	}
	if at, _, _, _ := storedActivity(t, store, c.Token); at.IsZero() {
		t.Fatal("the current launch's report was not written")
	}
}

func TestAnActivityReportKeepsOnlyTheKnownKinds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-211-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}

	named := claim.SessionActivity{At: at(10), BackgroundWork: claim.BackgroundWork{Running: true,
		Kinds: []string{"subagent", "<b>urgent</b>", "async-job", "", "claude-background-task", "async-job,evil"}}}
	if known, err := store.PutClaimActivity(ctx, c.Token, c.Generation, named); err != nil || !known {
		t.Fatalf("PutClaimActivity of the report naming unknown kinds = %t, %v", known, err)
	}
	if _, background, kinds, _ := storedActivity(t, store, c.Token); !background || kinds != "subagent,async-job,claude-background-task" {
		t.Fatalf("the row reads background %t, kinds %q; want the work running and the three known kinds alone, in order",
			background, kinds)
	}

	unknown := claim.SessionActivity{At: at(11), BackgroundWork: claim.BackgroundWork{Running: true,
		Kinds: []string{"shell"}}}
	if known, err := store.PutClaimActivity(ctx, c.Token, c.Generation, unknown); err != nil || !known {
		t.Fatalf("PutClaimActivity of the report naming only an unknown kind = %t, %v", known, err)
	}
	if _, background, kinds, _ := storedActivity(t, store, c.Token); !background || kinds != "" {
		t.Fatalf("the row reads background %t, kinds %q; want the work running and no kind", background, kinds)
	}
}

func storedStep(t *testing.T, store *Store, token claim.Token) supervise.StepRecord {
	t.Helper()
	var step supervise.StepRecord
	var stepAt, turn, started, ended *time.Time
	if err := store.Pool().QueryRow(context.Background(),
		`select step_at, turn_started_at, step_tool, step_call_id, step_args_bytes, step_args_hash,
			step_started_at, step_ended_at from claims where token = $1`, string(token)).
		Scan(&stepAt, &turn, &step.Tool, &step.CallID, &step.ArgsBytes, &step.ArgsHash, &started, &ended); err != nil {
		t.Fatalf("read the step record of %s: %v", token, err)
	}
	step.At, step.TurnStartedAt = orZero(stepAt), orZero(turn)
	step.StartedAt, step.EndedAt = orZero(started), orZero(ended)
	return step
}

func sameStep(t *testing.T, got, want supervise.StepRecord, what string) {
	t.Helper()
	if got.Tool != want.Tool || got.CallID != want.CallID ||
		got.ArgsBytes != want.ArgsBytes || got.ArgsHash != want.ArgsHash {
		t.Errorf("%s names the call %q/%q of %d bytes, hash %q; want %q/%q of %d bytes, hash %q",
			what, got.Tool, got.CallID, got.ArgsBytes, got.ArgsHash,
			want.Tool, want.CallID, want.ArgsBytes, want.ArgsHash)
	}
	for _, field := range []struct {
		name      string
		got, want time.Time
	}{
		{"At", got.At, want.At},
		{"TurnStartedAt", got.TurnStartedAt, want.TurnStartedAt},
		{"StartedAt", got.StartedAt, want.StartedAt},
		{"EndedAt", got.EndedAt, want.EndedAt},
	} {
		if !field.got.Equal(field.want) {
			t.Errorf("%s %s = %v, want %v", what, field.name, field.got, field.want)
		}
	}
}

func aBashStep() supervise.StepRecord {
	return supervise.StepRecord{
		At:        at(3),
		Tool:      "bash",
		CallID:    "toolu_turn1_0",
		ArgsBytes: 142,
		ArgsHash:  "9f2b7c1d4e5a6b8c",
		StartedAt: at(2),
		EndedAt:   at(3),
	}
}

func TestAStepRecordRoundTripsThroughAReopenedStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}

	if known, err := store.PutClaimStep(ctx, c.Token, supervise.StepRecord{TurnStartedAt: at(1)}); err != nil || !known {
		t.Fatalf("PutClaimStep of the turn's start = %t, %v", known, err)
	}
	step := aBashStep()
	if known, err := store.PutClaimStep(ctx, c.Token, step); err != nil || !known {
		t.Fatalf("PutClaimStep of the call = %t, %v", known, err)
	}

	want := step
	want.TurnStartedAt = at(1)
	sameStep(t, storedStep(t, store, c.Token), want, "the row's step record")

	reopened := reopenStore(t, store)
	claims, err := everyStoredClaim(ctx, reopened)
	if err != nil {
		t.Fatalf("claims of the reopened store: %v", err)
	}
	if len(claims) != 1 {
		t.Fatalf("claims = %d rows, want 1: %+v", len(claims), claims)
	}
	sameStep(t, claims[0].Step, want, "the step record a reopened store reads back")
}

func TestPutClaimLeavesTheStepRecordAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-210-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	step := aBashStep()
	step.TurnStartedAt = at(1)
	if known, err := store.PutClaimStep(ctx, c.Token, step); err != nil || !known {
		t.Fatalf("PutClaimStep = %t, %v", known, err)
	}

	c.State = supervise.StateWorking
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the claim again: %v", err)
	}

	sameStep(t, storedStep(t, store, c.Token), step, "the step record after the machine's write")
	sameStep(t, onlyClaim(t, store).Step, step, "the step record a claim read carries")
}

func TestAStepOlderThanTheRecordedStepDoesNotMoveItBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-211-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	newest := aBashStep()
	newest.At = at(10)
	if known, err := store.PutClaimStep(ctx, c.Token, newest); err != nil || !known {
		t.Fatalf("PutClaimStep of the newest step = %t, %v", known, err)
	}

	older := supervise.StepRecord{At: at(9), Tool: "eval", CallID: "toolu_turn0_3",
		ArgsBytes: 31, ArgsHash: "0011223344556677", StartedAt: at(8), EndedAt: at(9)}
	if known, err := store.PutClaimStep(ctx, c.Token, older); err != nil || !known {
		t.Fatalf("PutClaimStep of the older step = %t, %v", known, err)
	}
	sameStep(t, storedStep(t, store, c.Token), newest, "the step record after the older step")

	same := supervise.StepRecord{At: at(10), Tool: "read", CallID: "toolu_turn1_1",
		ArgsBytes: 64, ArgsHash: "aabbccddeeff0011", StartedAt: at(10)}
	if known, err := store.PutClaimStep(ctx, c.Token, same); err != nil || !known {
		t.Fatalf("PutClaimStep of the repeated step = %t, %v", known, err)
	}
	sameStep(t, storedStep(t, store, c.Token), same, "the step record after the repeated step")

	newer := supervise.StepRecord{At: at(11), Tool: "write", CallID: "toolu_turn1_2",
		ArgsBytes: 900, ArgsHash: "2233445566778899", StartedAt: at(11)}
	if known, err := store.PutClaimStep(ctx, c.Token, newer); err != nil || !known {
		t.Fatalf("PutClaimStep of the newer step = %t, %v", known, err)
	}
	sameStep(t, storedStep(t, store, c.Token), newer, "the step record after the newer step")
}

func TestAStepWithNoTimeOfItsOwnRecordsItsCallAndLeavesTheLastStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-212-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	live := aBashStep()
	live.At, live.TurnStartedAt = at(10), at(1)
	if known, err := store.PutClaimStep(ctx, c.Token, live); err != nil || !known {
		t.Fatalf("PutClaimStep of the live step = %t, %v", known, err)
	}

	stale := supervise.StepRecord{Tool: "eval", CallID: "toolu_turn0_7",
		ArgsBytes: 2048, ArgsHash: "cafebabecafebabe", StartedAt: at(4)}
	if known, err := store.PutClaimStep(ctx, c.Token, stale); err != nil || !known {
		t.Fatalf("PutClaimStep of the stale step = %t, %v", known, err)
	}

	want := stale
	want.At, want.TurnStartedAt = at(10), at(1)
	sameStep(t, storedStep(t, store, c.Token), want, "the step record after the stale frame")
}

func TestATurnsStartMovesTheTurnAndKeepsTheCallTheRecordNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-213-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	hung := aBashStep()
	hung.At, hung.TurnStartedAt = at(10), at(1)
	if known, err := store.PutClaimStep(ctx, c.Token, hung); err != nil || !known {
		t.Fatalf("PutClaimStep of the call that hung = %t, %v", known, err)
	}

	if known, err := store.PutClaimStep(ctx, c.Token, supervise.StepRecord{TurnStartedAt: at(20)}); err != nil || !known {
		t.Fatalf("PutClaimStep of the recovered turn's start = %t, %v", known, err)
	}

	want := hung
	want.TurnStartedAt = at(20)
	sameStep(t, storedStep(t, store, c.Token), want, "the step record after the recovered turn's start")
	sameStep(t, onlyClaim(t, store).Step, want, "the step record a claim read carries after the recovery")
}

func TestALaterCallOverwritesEveryFieldOfTheStepRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-214-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	first := aBashStep()
	first.At, first.TurnStartedAt = at(10), at(1)
	if known, err := store.PutClaimStep(ctx, c.Token, first); err != nil || !known {
		t.Fatalf("PutClaimStep of the first call = %t, %v", known, err)
	}

	next := supervise.StepRecord{At: at(12), Tool: "eval", CallID: "toolu_turn2_5",
		ArgsBytes: 7, ArgsHash: "1314151617181920", StartedAt: at(12)}
	if known, err := store.PutClaimStep(ctx, c.Token, next); err != nil || !known {
		t.Fatalf("PutClaimStep of the next call = %t, %v", known, err)
	}

	want := next
	want.TurnStartedAt = at(1)
	sameStep(t, storedStep(t, store, c.Token), want, "the step record after the next call")
}

func TestAStepOfAnUnknownClaimIsNotRecorded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	known, err := store.PutClaimStep(ctx, "legion-LEGION-999-implementer", aBashStep())
	if err != nil {
		t.Fatalf("PutClaimStep: %v", err)
	}
	if known {
		t.Fatal("a step of a claim the store does not hold was recorded")
	}
}

func TestAClaimWriteWithAProcessRecordsItsLaunchOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	locator := c.Locator
	launches := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select row(claim, generation)::text from claim_launches order by claim, generation`)
	}
	put := func(what string, generation uint64, state supervise.ClaimState, withLocator bool, want ...string) {
		t.Helper()
		c.Generation, c.State, c.Locator = generation, state, nil
		if withLocator {
			c.Locator = locator
		}
		if _, err := store.PutClaim(ctx, c); err != nil {
			t.Fatalf("%s: put the claim: %v", what, err)
		}
		if got := launches(); !slices.Equal(got, want) {
			t.Fatalf("after %s the launches are %v, want %v", what, got, want)
		}
	}
	put("a write at generation 0 that carries a locator", 0, supervise.StateIdle, true)
	put("the write of a launch that has no process yet", 3, supervise.StateLaunching, false)
	put("the write that records the launch's process", 3, supervise.StateLaunching, true, "(legion-LEGION-209-implementer,3)")
	put("a later write of the same launch", 3, supervise.StateIdle, true, "(legion-LEGION-209-implementer,3)")
	put("the write of the next launch's process", 4, supervise.StateLaunching, true,
		"(legion-LEGION-209-implementer,3)", "(legion-LEGION-209-implementer,4)")
}

func TestAMessageMarkOutlivesMachineWritesButStandsOnlyUntilTheNextTurn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	mark := func(at, stands time.Time) {
		t.Helper()
		got, err := MarkClaimMessage(ctx, st.Pool(), c.Token, at)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Equal(stands) {
			t.Fatalf("a mark at %s answers %s, want the standing mark %s", at, got, stands)
		}
	}
	read := func(want time.Time, standing bool) {
		t.Helper()
		claims, err := everyStoredClaim(ctx, st)
		if err != nil {
			t.Fatal(err)
		}
		if got := claims[0]; !got.MessageMarkAt.Equal(want) || got.MessageMarked() != standing {
			t.Fatalf("mark = %s, stands %t; want %s, %t", got.MessageMarkAt, got.MessageMarked(), want, standing)
		}
	}
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	mark(at.Add(time.Minute), at.Add(time.Minute))
	mark(at, at)
	mark(at.Add(time.Hour), at)
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	read(at, true)
	c.LastTurnStart = at
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	read(at, false)
	next := at.Add(time.Minute)
	mark(next, next)
	mark(at.Add(-time.Minute), next)
	read(next, true)

	c.State, c.Locator = supervise.StateQueued, nil
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	read(time.Time{}, false)
	woken := next.Add(time.Minute)
	mark(woken, woken)
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	read(woken, true)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-209', 'LEGION-209', 'LEGION', 'a closed issue', 'done', 1, 'done', 'A', 1)`)
	read(time.Time{}, false)
	retro := next.Add(time.Hour)
	mark(retro, retro)
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	read(retro, true)
}

func TestAClaimsStartIsStampedWhenItBegins(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	recordSlotsReadingHolder(t, st, time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC))
	var start time.Time
	for i, step := range []struct {
		state supervise.ClaimState
		want  string
	}{
		{supervise.StateIdle, "none"},
		{supervise.StateQueued, "none"},
		{supervise.StateLaunching, "this write"},
		{supervise.StateLaunching, "the first start"},
		{supervise.StateShimConnected, "the first start"},
		{supervise.StateRegistered, "the first start"},
		{supervise.StateReady, "none"},
		{supervise.StateWorking, "none"},
		{supervise.StateQueued, "none"},
		{supervise.StateLaunching, "this write"},
		{supervise.StateQueued, "none"},
		{supervise.StateFailed, "none"},
		{supervise.StateShimConnected, "this write"},
		{supervise.StateQueued, "none"},
	} {
		read, written := putSlotsReadingClaim(t, st, claim.RoleArchitect, step.state, nil)
		var want time.Time
		switch step.want {
		case "this write":
			want, start = written, written
		case "the first start":
			want = start
		}
		if !read.StartingSince.Equal(want) {
			t.Errorf("at step %d a claim written %s reads its start at %v, want %v (%s)", i+1, step.state, read.StartingSince, want, step.want)
		}
	}

	since := func(read record.HolderClaim) *time.Time {
		facts := record.HolderFacts{Issue: record.Issue{Key: "ACME-1"}}
		record.HolderClaimFacts(&facts, []record.HolderClaim{read})
		_, at := record.HolderStateOf(facts)
		return at
	}
	_, start = putSlotsReadingClaim(t, st, claim.RoleArchitect, supervise.StateShimConnected, nil)
	handshake := start.Add(-time.Minute)
	read, _ := putSlotsReadingClaim(t, st, claim.RoleArchitect, supervise.StateShimConnected, func(c *supervise.Claim) {
		c.Handshake = supervise.EntryHandshake{Entry: 1, Generation: 1, QueuedAt: handshake}
	})
	if at := since(read); !read.QueuedAt.IsZero() || !read.StartingSince.Equal(start) || at == nil || !at.Equal(start) {
		t.Errorf("a claim starting since %v with an older handshake queued at %v reads its task at %v and its start at %v and is dated %v, want none, its start's and its start's",
			start, handshake, read.QueuedAt, read.StartingSince, at)
	}
	if _, err := st.Pool().Exec(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', 'ACME-1', '{"op":"start","tree":"ACME-1","role":"architect","generation":1}', 0, now(), '')`); err != nil {
		t.Fatalf("queue a start of the architect: %v", err)
	}
	read, _ = putSlotsReadingClaim(t, st, claim.RoleArchitect, supervise.StateShimConnected, nil)
	if at := since(read); !read.QueuedAt.IsZero() || !read.StartingSince.Equal(start) || read.StartQueuedAt.IsZero() || at == nil || !at.Equal(start) {
		t.Errorf("a claim starting since %v with a newer start row at %v reads its task at %v, its start at %v and its role's start at %v and is dated %v, want none, its start's, the start row's and its start's",
			start, read.StartQueuedAt, read.QueuedAt, read.StartingSince, read.StartQueuedAt, at)
	}
	earlier := start.Add(-time.Minute)
	if _, err := st.Pool().Exec(t.Context(), `update outbox set created_at = $1 where issue = 'ACME-1'`, earlier); err != nil {
		t.Fatalf("backdate the architect's start row: %v", err)
	}
	read, _ = putSlotsReadingClaim(t, st, claim.RoleArchitect, supervise.StateShimConnected, nil)
	if at := since(read); !read.QueuedAt.IsZero() || !read.StartingSince.Equal(start) || !read.StartQueuedAt.Equal(earlier) || at == nil || !at.Equal(earlier) {
		t.Errorf("a claim starting since %v with an older start row at %v reads its task at %v, its start at %v and its role's start at %v and is dated %v, want none, its start's, the start row's and the start row's",
			start, earlier, read.QueuedAt, read.StartingSince, read.StartQueuedAt, at)
	}
}
