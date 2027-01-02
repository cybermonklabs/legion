//go:build testhooks

package cievents

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func needsLane(t *testing.T) (client *envoybustest.Client, js natsgo.JetStreamContext, copiesEpoch int64) {
	t.Helper()
	_, url := testnats.Start(t)
	client = envoybustest.TestClient(t, url, envoybustest.Answered(t, envoybustest.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	cfg := envoybustest.StreamConfig()
	cfg.Replicas, cfg.MaxBytes = 1, 64<<20
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	copies, err := client.CIStreamInfo(t.Context(), cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	return client, js, copies.Epoch
}

func addAnswersDurable(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	owner, repo, _ := strings.Cut(testRepo, "/")
	if _, err := js.AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{Durable: cievidence.NotificationsDurable,
		FilterSubject: contracts.GithubCIRepairSubject(owner, repo), AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
}

func ackAnswers(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	ackPending(t, js, testnatsstream.NotificationsStream, cievidence.NotificationsDurable)
}

func fetchOpen(t *testing.T, js natsgo.JetStreamContext, stream, durable string) []*natsgo.Msg {
	t.Helper()
	info, err := js.ConsumerInfo(stream, durable)
	if err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe(info.Config.FilterSubject, "", natsgo.Bind(stream, durable))
	if err != nil {
		t.Fatal(err)
	}
	var open []*natsgo.Msg
	for want := int(info.NumPending) + info.NumAckPending; len(open) < want; {
		more, err := sub.Fetch(want-len(open), natsgo.Context(t.Context()))
		if err != nil {
			t.Fatalf("fetch %d messages of %s: %v after %d", want, durable, err, len(open))
		}
		open = append(open, more...)
	}
	if len(open) == 0 {
		t.Fatalf("%s holds no open message", durable)
	}
	return open
}

func settle(t *testing.T, open []*natsgo.Msg, answer func(*natsgo.Msg, ...natsgo.AckOpt) error) {
	t.Helper()
	for _, msg := range open {
		if err := answer(msg, natsgo.Context(t.Context())); err != nil {
			t.Fatal(err)
		}
	}
}

func applyAnswers(t *testing.T, js natsgo.JetStreamContext, pool *store.Pool, after uint64) (last uint64, answers []contracts.CIRepair) {
	t.Helper()
	last, msgs := answersAfter(t, js, after)
	for _, msg := range msgs {
		if msg.Repair.Need == receiptNeed {
			continue
		}
		applyEach(t, pool, msg)
		answers = append(answers, *msg.Repair)
	}
	return last, answers
}

// The count of what an installation owes counts an object once, however many receipts it has. A status
// is another object at each head, and a run at each attempt. The count is that of the form before it,
// a count of distinct rows that PostgreSQL could answer only by a sort.
func TestTheOwedCountCountsEachObjectOnce(t *testing.T) {
	t.Parallel()
	const countedBySort = `select split_part(u.repo, '/', 1), min(u.repo),
	count(distinct (u.repo, u.kind, u.object_id, u.context, u.attempt, case when u.kind = 'status' then u.head_sha else '' end))
	from ci_loss_recovery l join ci_receipt_uncovered u
		on u.stream_epoch = l.stream_epoch and u.raw_seq between l.first_seq and l.last_seq
	where l.phase in ('waiting', 'ready') and u.raw_stream = $1
		and ` + unclaimedReceipt + `
	group by 1 order by 1`
	type owed struct {
		account, repo string
		objects       int
	}
	receipts := []struct {
		repo, sha, kind string
		id              int64
		context         string
		attempt         int
		claimed         bool
	}{
		{repo: "widgets/app", sha: headSHA(1), kind: contracts.GithubCheckRun, id: 1},
		{repo: "widgets/app", sha: headSHA(1), kind: contracts.GithubCheckRun, id: 2, claimed: true},
		{repo: "acme/tools", sha: headSHA(1), kind: contracts.GithubCheckRun, id: 1},
		{repo: "acme/app", sha: headSHA(1), kind: contracts.GithubCheckRun, id: 1},
		{repo: "acme/app", sha: headSHA(1), kind: contracts.GithubCheckRun, id: 1},
		{repo: "acme/app", sha: headSHA(2), kind: contracts.GithubCheckRun, id: 1},
		{repo: "acme/app", sha: headSHA(1), kind: contracts.GithubCheckSuite, id: 1},
		{repo: "acme/app", sha: headSHA(1), kind: contracts.GithubStatusKind, context: "ci/a"},
		{repo: "acme/app", sha: headSHA(1), kind: contracts.GithubStatusKind, context: "ci/a"},
		{repo: "acme/app", sha: headSHA(2), kind: contracts.GithubStatusKind, context: "ci/a"},
		{repo: "acme/app", sha: headSHA(1), kind: contracts.GithubWorkflowRun, id: 5, attempt: 1},
		{repo: "acme/app", sha: headSHA(1), kind: contracts.GithubWorkflowRun, id: 5, attempt: 2},
	}
	rig := newNeedsRig(t)
	rig.loseCopies(len(receipts))
	for i, r := range receipts {
		claimedThrough := 0
		if r.claimed {
			claimedThrough = i + 1
		}
		rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch,
				raw_seq, received_at, receipt_seq, raw_stream, claimed_through)
			values ($1, 1, $2, $3, $4, $5, $6, 'owed-' || $7::bigint, $8, $7::bigint, $9, $7::bigint, $10, $11)`,
			r.repo, r.sha, r.kind, r.id, r.context, r.attempt, i+1, rig.epoch, mins(15), cievidence.CopiesStream, claimedThrough)
	}
	want := []owed{{"acme", "acme/app", 7}, {"widgets", "widgets/app", 1}}
	for name, query := range map[string]string{"the count": owedObjects, "the count by a sort": countedBySort} {
		got, err := collect(t.Context(), rig.pool, query, func(o *owed) []any { return []any{&o.account, &o.repo, &o.objects} }, cievidence.CopiesStream)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s answers %v, want %v", name, got, want)
		}
	}
}

// A process that stops after the broker stored a read's answer costs no second read of the object,
// however long the answer waits to be applied: the fourth crash run of proof 2 in the CI lane's
// runbook (docs/site/src/content/docs/dispatch/server/ci-lane.md) asks one GitHub read in all. acme's one
// object is read, its answer stored, and the process stops there. The answer is not applied before
// a pass runs with the claim 31 minutes old; then the CI intake applies it, and a last pass runs.
// Neither pass sends GitHub anything, the answer settles the receipt, and the object was read once.
// The control: a step that clears the claim's time only after the publish releases the claim once
// the lease lapses and reads the object again.
func TestAStoredAnswerWhoseProcessStoppedIsNotReadAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	stopped := 0
	rig.step.stopAfterStore = func() bool {
		stopped++
		return stopped == 1
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	first := requests(rig.github.taken()[acme.name])
	if reads := rig.github.reads()["70000"]; reads != 1 || stopped != 1 || rig.owed(acme.name, 0) != 0 {
		t.Fatalf("the first pass read the object %d times, stopped %d reads after the store and left %d receipts owed;"+
			" want one read, stopped after its answer was stored, and none owed", reads, stopped, rig.owed(acme.name, 0))
	}
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts
		set claimed_at = claimed_at - $1::bigint * interval '1 microsecond' where claimed_at is not null`,
		(CIRepairClaimLease + time.Minute).Microseconds()); err != nil {
		t.Fatalf("age the claim: %v", err)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got, reads := requests(rig.github.taken()[acme.name]), rig.github.reads()["70000"]; got != first || reads != 1 {
		t.Fatalf("with the stored answer not yet applied and the claim 31 minutes old the pass sent %d more requests"+
			" and the object was read %d times in all, want none more and one read", got-first, reads)
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
		t.Errorf("the stored answer, applied, settled %d receipts, want acme's one", settled)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got, reads := requests(rig.github.taken()[acme.name]), rig.github.reads()["70000"]; got != first || reads != 1 {
		t.Errorf("after the stored answer was applied the pass sent %d more requests and the object was read %d times"+
			" in all, want none more and one read", got-first, reads)
	}
}

// A read whose process stopped after GitHub answered and before the broker stored the answer costs
// no second GitHub read. acme's one object is read and the process stops before the publish, so the
// broker holds no answer. The claim then ages past its lease (CIRepairClaimLease) and the next pass
// runs: it sends GitHub nothing, the broker then holds the answer, and the CI intake applies it,
// which settles the receipt. The control: a read that keeps its answer only by publishing it leaves
// its claim on the lease, so the next pass releases the claim and reads the object a second time.
func TestAnAnswerWhoseProcessStoppedBeforeItsPublishIsNotReadAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	stopped := 0
	rig.step.stopBeforePublish = func() bool {
		stopped++
		return stopped == 1
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	first := requests(rig.github.taken()[acme.name])
	if reads := rig.github.reads()["70000"]; reads != 1 || stopped != 1 || rig.storedAnswers(acme.name) != 0 {
		t.Fatalf("the first pass read the object %d times, stopped %d reads before the publish and left %d answers in the"+
			" broker; want one read stopped before its publish and none in the broker", reads, stopped, rig.storedAnswers(acme.name))
	}
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got, reads := requests(rig.github.taken()[acme.name]), rig.github.reads()["70000"]; got != first || reads != 1 ||
		rig.storedAnswers(acme.name) != 1 {
		t.Fatalf("with the claim 31 minutes old the next pass sent %d more requests, the object was read %d times in all"+
			" and the broker holds %d answers; want none sent, one read and the answer in the broker",
			got-first, reads, rig.storedAnswers(acme.name))
	}
	var rows int
	if err := rig.pool.QueryRow(ctx, `select count(*) from ci_repair_outbox`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("after the publish %d answers stay in ci_repair_outbox, want none", rows)
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
		t.Errorf("the published answer, applied, settled %d receipts, want acme's one", settled)
	}
}

// A stored answer keeps its claim while the broker refuses its publish. acme's one object is read
// and the process stops before the publish. The claim then ages past its lease (CIRepairClaimLease),
// and the next pass's publish of the stored answer is refused: that pass sends GitHub nothing and the
// answer stays stored. Once the broker takes it, the next pass publishes it and the CI intake applies
// it, which settles the receipt. The control: a store that leaves the claim on its lease lets the
// refused pass release the claim, since the broker holds no answer, and read the object again.
func TestAStoredAnswerKeepsItsClaimWhileTheBrokerRefusesItsPublish(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	stopped := 0
	rig.step.stopBeforePublish = func() bool {
		stopped++
		return stopped == 1
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	first := requests(rig.github.taken()[acme.name])
	if reads := rig.github.reads()["70000"]; reads != 1 || stopped != 1 {
		t.Fatalf("the first pass read the object %d times and stopped %d reads before the publish, want one of each",
			reads, stopped)
	}
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	refused := 0
	rig.step.publishRefused = func() error {
		refused++
		return errors.New("the broker refuses the publish")
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got, reads := requests(rig.github.taken()[acme.name]), rig.github.reads()["70000"]; got != first || reads != 1 ||
		refused == 0 || rig.storedAnswers(acme.name) != 0 {
		t.Fatalf("with the claim 31 minutes old and %d publishes refused, the next pass sent %d more requests, the object"+
			" was read %d times in all and the broker holds %d answers; want a refused publish, none sent, one read and"+
			" none in the broker", refused, got-first, reads, rig.storedAnswers(acme.name))
	}
	rig.step.publishRefused = nil
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got, reads := requests(rig.github.taken()[acme.name]), rig.github.reads()["70000"]; got != first || reads != 1 ||
		rig.storedAnswers(acme.name) != 1 {
		t.Fatalf("once the broker takes the publish the next pass sent %d more requests, the object was read %d times in"+
			" all and the broker holds %d answers; want none sent, one read and the answer in the broker",
			got-first, reads, rig.storedAnswers(acme.name))
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
		t.Errorf("the published answer, applied, settled %d receipts, want acme's one", settled)
	}
}

// A stored answer settles its receipt after the claim it answered was released, as when a release
// did not see the answer: the answer's boundary covers the receipt's copy whatever the claim says
// now. acme's one object is read, its answer stored, and the process stops there; the claim is then
// released as a pass that missed the answer would. The CI intake applies the stored answer, and it
// settles the receipt. The control: an intake that settles a dedicated receipt only while the claim
// it answered stands settles nothing.
func TestAStoredAnswerSettlesItsReceiptAfterItsClaimWasReleased(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.stopAfterStore = func() bool { return true }
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.storedAnswers(acme.name) != 1 {
		t.Fatalf("the first pass read the object %d times and stored %d answers, want one of each",
			reads, rig.storedAnswers(acme.name))
	}
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 0, claimed_at = null`); err != nil {
		t.Fatalf("release the claim: %v", err)
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
		t.Errorf("the stored answer, applied after its claim was released, settled %d receipts, want acme's one", settled)
	}
}

// A hold another caller records while a read of the repair waits its turn refuses that read: the
// read checks the recorded holds again once its turn comes, after the pace, so a request that passed
// the client's check before the hold existed does not go out into it. acme's first read goes at once;
// the second passes the client's check, then waits its turn in the repair's permit, and there, after
// its turn came and before the permit's own check, a hold of acme's installation is recorded, as another
// caller's refusal would record it (turnTaken). No read after the first reaches GitHub and their
// receipts stay owed. The control: a permit that does not check the holds after the turn sends the
// second read and every one after it into the hold.
func TestAHoldRecordedWhileAReadWaitsItsTurnRefusesIt(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 12, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	holds := &budgetHolds{}
	rig := newBudgetRig(t, budgetSetup{limits: holds}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	var record sync.Once
	rig.step.turnTaken = func() {
		record.Do(func() {
			if _, err := holds.Record(t.Context(), githubapp.InstallationScope(acme.id), time.Minute, githubrate.CauseSecondaryLimit); err != nil {
				t.Error(err)
			}
		})
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	sent := rig.github.taken()[acme.name]
	if requests(sent) != CIRepairReadsAtOnce || rig.owed(acme.name, 0) != acme.objects-CIRepairReadsAtOnce {
		t.Errorf("with a hold recorded while a read waited its turn the pass sent %d requests (%+v) and left %d receipts owed,"+
			" want the %d sent before the hold and %d owed", requests(sent), sent, rig.owed(acme.name, 0), CIRepairReadsAtOnce,
			acme.objects-CIRepairReadsAtOnce)
	}
}
