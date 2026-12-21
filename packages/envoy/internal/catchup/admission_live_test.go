//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	// admissionSoftLimit is S of ENVOY_NOTIFICATIONS in the soft-limit runs, far above what their
	// setup stores, so a fill alone brings the stream to it.
	admissionSoftLimit = 1 << 20
	// fillSubject carries the notifications a soft-limit run fills ENVOY_NOTIFICATIONS with.
	fillSubject = "notifications.github.acme.admission.fill"
	// fillChunk is the body of each fill notification but the last.
	fillChunk = 1 << 18
	// roleLeasesBucket is the role service's bucket of role leases, which the rig makes and which
	// catch-up never writes.
	roleLeasesBucket = "envoy_role_leases"
	// fitSlack is the room an exact fit leaves above a twin's stored sizes: a registration's own
	// commit and confirmation differ from its twin's by the digits of its capture time and its
	// revisions and sequences, a few bytes each.
	fitSlack = 64
)

// softLimitEnv is a replica's environment for the soft-limit runs: S at admissionSoftLimit, a
// reading at most 250 ms old, and B_w past every write a run makes.
func softLimitEnv() []string {
	return []string{
		catchup.NotificationsSoftLimitSetting + "=" + strconv.Itoa(admissionSoftLimit),
		catchup.ReadingAgeSetting + "=250ms",
		catchup.WriterBytesSetting + "=" + strconv.Itoa(admissionSoftLimit),
	}
}

// fillTo stores notifications in ENVOY_NOTIFICATIONS until its stored bytes reach target, the last
// sized so that they end at target, and answers the stored bytes then.
func fillTo(t *testing.T, r *rig, target uint64) uint64 {
	t.Helper()
	overhead := softlimit.StoredSize(fillSubject, nil, nil)
	for {
		bytes := r.streamInfo(bus.Stream).State.Bytes
		if bytes >= target {
			return bytes
		}
		size := target - bytes
		switch {
		case size > fillChunk+2*overhead:
			size = fillChunk
		case size > overhead:
			size -= overhead
		default:
			size = 0
		}
		r.writer.Notification(fillSubject, []byte(strings.Repeat("x", int(size))))
	}
}

// fillWithRoom fills ENVOY_NOTIFICATIONS to room bytes below the soft limit and gives a's admission
// a reading of it, so the next ordinary write is weighed against that room.
func fillWithRoom(t *testing.T, r *rig, a *replica, room uint64) {
	t.Helper()
	if bytes := fillTo(t, r, admissionSoftLimit-room); bytes != admissionSoftLimit-room {
		t.Fatalf("ENVOY_NOTIFICATIONS holds %d bytes, want %d below the soft limit %d", bytes, room, admissionSoftLimit)
	}
	admissionRead(t, a.service)
}

// reflected waits until a reading of a's admission leaves none of its ordinary writes counted.
func reflected(t *testing.T, a *replica) {
	t.Helper()
	testwait.Until(t, "the replica's ordinary writes to leave its count", func() (uint64, bool) {
		unreflected := admissionRead(t, a.service)
		return unreflected, unreflected == 0
	})
}

// roleLeases makes the role leases bucket on r with one lease in it, and returns a reading of its
// stream's last sequence.
func roleLeases(t *testing.T, r *rig) func() uint64 {
	t.Helper()
	catchuptest.Create(t, r.cluster, topology.Store{
		Bucket: &natsgo.KeyValueConfig{Bucket: roleLeasesBucket, History: 1, Storage: natsgo.FileStorage, Replicas: 3},
		Owner:  "test fixture",
		Source: "the role service's bucket of role leases, which catch-up holds no grant on",
	})
	if _, err := r.js.Publish(testnats.Context(t), "$KV."+roleLeasesBucket+".role.lease", []byte("held")); err != nil {
		t.Fatalf("store a role lease: %v", err)
	}
	return func() uint64 { return r.streamInfo("KV_" + roleLeasesBucket).State.LastSeq }
}

// unavailableAtTheLimit fails t unless refusal is unavailable with the one-second retry.
func unavailableAtTheLimit(t *testing.T, what string, refusal *native.ContextRefusal) {
	t.Helper()
	if refusal == nil || refusal.Refused != native.ContextRefusalUnavailable || refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(refusal)
		t.Errorf("%s answered %s, want unavailable with its one-second retry", what, raw)
	}
}

// storedSize is the bytes ENVOY_NOTIFICATIONS takes for msg (softlimit.StoredSize): its subject,
// its headers, its body and the record's 34 bytes.
func storedSize(msg bus.SubjectMessage) uint64 {
	return softlimit.StoredSize(msg.Subject, msg.Header, msg.Data)
}

// headMessages is every message of c's head subject in ENVOY_NOTIFICATIONS, in order, as stored.
func headMessages(t *testing.T, r *rig, c *contextClient) []bus.SubjectMessage {
	t.Helper()
	var messages []bus.SubjectMessage
	for from := uint64(1); ; {
		msg, err := (&bus.Client{Conn: r.operator}).NextBySubject(testnats.Context(t), bus.Stream, c.contextSubject(), from)
		if errors.Is(err, bus.ErrNoMessage) {
			return messages
		}
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, msg)
		from = msg.Sequence + 1
	}
}

// registrationSizes is the stored size of the newest registration's commit on c's head subject and
// of its confirmation, the record after it that fills its position.
func registrationSizes(t *testing.T, r *rig, c *contextClient) (commit, confirmation uint64) {
	t.Helper()
	messages := headMessages(t, r, c)
	for i := len(messages) - 1; i > 0; i-- {
		before, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](messages[i-1].Data)
		if err != nil || before.Change.Kind != listenerwire.CatchupChangeRegistration || before.Registration.ContextRetirementPair != nil {
			continue
		}
		after, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](messages[i].Data)
		if err == nil && after.Registration.ID == before.Registration.ID && after.Registration.ContextRetirementPair != nil {
			return storedSize(messages[i-1]), storedSize(messages[i])
		}
	}
	t.Fatalf("the head subject of %s holds no registration's commit followed by its confirmation", c.ctx)
	return 0, 0
}

// Each write of envoy_context_records takes its admission class at the soft limit of
// ENVOY_NOTIFICATIONS (the first soft-limit run): with the stream filled to within one head's stored
// size of S, a follow, an unfollow, the acknowledged first registration of a new context, which
// needs a creation record, and a follow whose landing needs a sync are ordinary writes, so each
// answers unavailable with its retry and the bucket stores nothing; then a session's own retirement
// commits from the reserve and lands, and a follow's step 2 on a context in (24d)'s state after its
// restore writes the witness record from the reserve, which lands, while its ordinary commit is
// refused. The role leases' stream stores nothing.
func TestEachContextRecordWriteTakesItsAdmissionClassAtTheSoftLimit(t *testing.T) {
	const newSession, syncSession = "ses_admission_new", "ses_admission_sync"
	r := newRig(t, rigConfig{sessions: []string{newSession, syncSession}})
	witnessing := testWrittenResolution(t, r, "24d").c
	registration := registrationOf(t, r, witnessing)
	leases := roleLeases(t, r)
	leased := leases()
	a := r.start("a", 0, replicaConfig{env: softLimitEnv()})
	following := r.contextOf(1, rigSession, 1)
	following.registered(alphaTopic)
	retiring := r.contextOf(1, rigSession, 2)
	retiring.registered(alphaTopic)
	syncing := r.contextOf(1, syncSession, 0)
	syncing.registered(alphaTopic)
	fresh := r.contextOf(1, newSession, 0)
	request := fresh.registerRequest(alphaTopic)
	challenge := challenged(t, "the first registration of a new context", fresh.registerWith(request))
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range r.writer.Records(syncing.sid, syncing.ctx) {
		if err := stream.DeleteMsg(testnats.Context(t), record.Seq); err != nil {
			t.Fatal(err)
		}
	}
	fillWithRoom(t, r, a, 64)

	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	_, refusal := following.followAs(newChangeID(), alphaTopic)
	unavailableAtTheLimit(t, "the follow", refusal)
	_, refusal = following.unfollowAs(newChangeID(), alphaTopic)
	unavailableAtTheLimit(t, "the unfollow", refusal)
	unavailableAtTheLimit(t, "the acknowledged first registration", fresh.registerWith(acknowledging(request, challenge.Challenge)).Refusal)
	_, refusal = syncing.followAs(newChangeID(), alphaTopic)
	unavailableAtTheLimit(t, "the follow whose landing needs a sync", refusal)
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
		t.Errorf("the ordinary writes at the soft limit moved the bucket's last sequence from %d to %d", before, after)
	}

	change := newChangeID()
	result, refusal := retiring.retireAs(change)
	for try := 1; result == nil && refusal != nil && refusal.Refused == native.ContextRefusalUnavailable && try < 3; try++ {
		result, refusal = retiring.retireAs(change)
	}
	stored(t, "the retirement at the soft limit", result, refusal)
	if h := r.writer.Head(retiring.sid, retiring.ctx); h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRetired {
		t.Errorf("the retirement at the soft limit left the head %+v, want its commit", h)
	} else {
		r.writer.Landed(retiring.sid, retiring.ctx, h.Revision)
	}

	_, refusal = witnessing.followAs(newChangeID(), betaTopic)
	unavailableAtTheLimit(t, "the follow whose step 2 writes the witness record", refusal)
	h := r.writer.Head(witnessing.sid, witnessing.ctx)
	if w := h.Value.Registration.Witness; w == nil || w.Seq != 40 || h.Value.Change.ID != registration.Change {
		t.Errorf("the follow's step 2 at the soft limit left the head %+v, want the witness record of new40 and no commit", h)
	} else {
		r.writer.Landed(witnessing.sid, witnessing.ctx, h.Revision)
	}
	if got := leases(); got != leased {
		t.Errorf("the role leases' last sequence moved from %d to %d", leased, got)
	}
}

// landingGate holds a replica's first landing read of its armed head subject for a revision above
// its armed one, once that revision's record has landed, until the test releases it: a
// registration's commit has landed, and its confirmation is not yet admitted or written. The hook
// runs on the replica's goroutine, so it only tells the test.
type landingGate struct {
	writer  *catchuptest.Writer
	armed   atomic.Pointer[landingArm]
	reached chan uint64
	release chan struct{}
	ended   sync.Once
}

type landingArm struct {
	sid, cid, subject string
	above             uint64
}

func newLandingGate(writer *catchuptest.Writer) *landingGate {
	return &landingGate{writer: writer, reached: make(chan uint64, 1), release: make(chan struct{})}
}

// arm holds the first landing read of c's head subject for a revision above above.
func (g *landingGate) arm(c *contextClient, above uint64) {
	g.armed.Store(&landingArm{sid: c.sid, cid: c.ctx, subject: c.contextSubject(), above: above})
}

func (g *landingGate) reading(ctx context.Context, subject string, revision uint64) {
	arm := g.armed.Load()
	if arm == nil || arm.subject != subject || revision <= arm.above || !g.armed.CompareAndSwap(arm, nil) {
		return
	}
	if err := g.writer.AwaitLanded(ctx, arm.sid, arm.cid, revision); err != nil {
		return
	}
	g.reached <- revision
	select {
	case <-g.release:
	case <-ctx.Done():
	}
}

func (g *landingGate) end() { g.ended.Do(func() { close(g.release) }) }

// sizedRun is one replica at the soft limit's settings and a context registered with alpha and
// beta, whose registration again with alpha alone a run sends; its commit and its confirmation are
// as large as those of a twin context, registered the same way and then again with alpha alone.
type sizedRun struct {
	r                    *rig
	a                    *replica
	c                    *contextClient
	gate                 *landingGate
	hold                 *bucketHold
	leases               func() uint64
	leased               uint64
	commit, confirmation uint64
}

func newSizedRun(t *testing.T) *sizedRun {
	t.Helper()
	r := newRig(t, rigConfig{})
	run := &sizedRun{r: r, gate: newLandingGate(r.writer), hold: newBucketHold()}
	t.Cleanup(run.gate.end)
	t.Cleanup(run.hold.end)
	run.leases = roleLeases(t, r)
	run.leased = run.leases()
	run.a = r.start("a", 0, replicaConfig{env: softLimitEnv(), hooks: catchup.Hooks{LandingReading: run.gate.reading, BucketWriting: run.hold.writing}})
	twin := r.contextOf(1, rigSession, 1)
	twin.registered(alphaTopic, betaTopic)
	twin.registered(alphaTopic)
	run.commit, run.confirmation = registrationSizes(t, r, twin)
	t.Logf("the twin's registration again stored a commit of %d bytes and a confirmation of %d", run.commit, run.confirmation)
	run.c = r.contextOf(1, rigSession, 0)
	run.c.registered(alphaTopic, betaTopic)
	reflected(t, run.a)
	return run
}

// leasesUnmoved fails t unless the role leases' stream stored nothing since the run began.
func (run *sizedRun) leasesUnmoved(t *testing.T) {
	t.Helper()
	if got := run.leases(); got != run.leased {
		t.Errorf("the role leases' last sequence moved from %d to %d", run.leased, got)
	}
}

// A registration is admitted only when its commit and one confirmation fit below the soft limit
// (the second and third soft-limit runs). In the second run the stream holds room for the commit
// and one confirmation, each at a twin's stored size, and fitSlack bytes more; the
// registration is admitted, and once its commit has landed, and before any confirmation, the stream
// is filled to the soft limit: the partition owner's confirmation, written by a test identity of its
// form, lands first; in a repeat no owner confirms and a catch-up reader's confirmation lands from
// the reserve; in another the owner's confirmation and the reader's race, exactly one is stored and
// the losing reader reads the head again. Each time the registration answers its pair. In the third
// run the commit fits and its commit with one confirmation does not: the registration answers
// unavailable and stores nothing. The role leases' stream stores nothing.
func TestARegistrationIsAdmittedOnlyWhenItsCommitAndOneConfirmationFit(t *testing.T) {
	for _, confirmer := range []string{"the partition owner", "a catch-up reader", "the partition owner racing a catch-up reader"} {
		t.Run("exact fit, "+confirmer+" confirms", func(t *testing.T) {
			run := newSizedRun(t)
			r, c := run.r, run.c
			before := r.writer.Head(c.sid, c.ctx).Revision
			fillWithRoom(t, r, run.a, run.commit+run.confirmation+fitSlack)
			run.gate.arm(c, before)
			request := c.registerRequest(alphaTopic)
			answer := askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, request))
			var committed uint64
			select {
			case committed = <-run.gate.reached:
			case got := <-answer:
				t.Fatalf("the registration answered %+v, %v before its commit landed", got.answer, got.err)
			case <-testnats.Context(t).Done():
				t.Fatal("the registration's commit did not land")
			}
			cut := r.writer.Landed(c.sid, c.ctx, committed)
			commit := *r.writer.Head(c.sid, c.ctx).Value
			fillTo(t, r, admissionSoftLimit)
			admissionRead(t, run.a.service)
			switch confirmer {
			case "the partition owner":
				r.writer.Confirm(c.sid, c.ctx, commit, committed, cut)
				run.gate.end()
			case "a catch-up reader":
				run.gate.end()
			default:
				run.hold.arm(catchuptest.HeadKey(t, c.sid, c.ctx))
				run.gate.end()
				select {
				case <-run.hold.reached:
				case got := <-answer:
					t.Fatalf("the registration answered %+v, %v before its confirmation's write", got.answer, got.err)
				case <-testnats.Context(t).Done():
					t.Fatal("the catch-up reader's confirmation did not reach its write")
				}
				r.writer.Confirm(c.sid, c.ctx, commit, committed, cut)
				run.hold.end()
			}
			got := testwait.Receive(t, "the registration's answer", answer)
			if got.err != nil {
				t.Fatal(got.err)
			}
			reply := got.answer
			for try := 1; reply.Result == nil && reply.Refusal != nil && reply.Refusal.Refused == native.ContextRefusalUnavailable && try < 3; try++ {
				reply = c.registerWith(retryOf(request))
			}
			answersPair(t, "the registration at the soft limit", admitted(t, "the registration at the soft limit", reply), request.Change, native.ContextRetirementPair{Seq: cut, Stream: r.writer.RegistrationStream()})
			r.writer.Landed(c.sid, c.ctx, committed+1)
			h := r.writer.Head(c.sid, c.ctx)
			if h.Value == nil || h.Value.Registration.ID != request.Change || h.Value.Registration.ContextRetirementPair == nil || h.Value.Registration.Seq != cut || h.Value.Lost != "" {
				t.Fatalf("the registration at the soft limit left the head %+v, want it confirmed at %d", h, cut)
			}
			confirmations := 0
			unconfirmed := false
			for _, record := range r.writer.Records(c.sid, c.ctx) {
				v := record.Value
				if v == nil || v.Registration.ID != request.Change {
					continue
				}
				if v.Registration.ContextRetirementPair == nil {
					unconfirmed = true
				} else if unconfirmed {
					confirmations++
					unconfirmed = false
					if record.Revision != committed+1 {
						t.Errorf("the confirmation landed at revision %d, want the commit's next write %d", record.Revision, committed+1)
					}
				}
			}
			if confirmations != 1 {
				t.Errorf("the head subject holds %d confirmations of the registration, want exactly one", confirmations)
			}
			run.leasesUnmoved(t)
		})
	}
	t.Run("the commit fits, its confirmation does not", func(t *testing.T) {
		run := newSizedRun(t)
		r, c := run.r, run.c
		fillWithRoom(t, r, run.a, run.commit+run.confirmation/2)
		revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		unavailableAtTheLimit(t, "the registration whose confirmation does not fit", c.register(alphaTopic).Refusal)
		if h := r.writer.Head(c.sid, c.ctx); h.Revision != revision || r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq != before {
			t.Errorf("the registration whose confirmation does not fit left the head %+v at %d and moved the bucket from %d", h, revision, before)
		}
		run.leasesUnmoved(t)
	})
}

// A head write is charged its full stored size (the fourth soft-limit run): the stream is filled so
// that a follow's head body plus its headers fits below the soft limit and the head's full stored
// size, with its subject and the record's 34 bytes, does not, the sizes those of an equal follow
// just before. The follow answers unavailable and no ordinary head write is stored.
func TestAHeadWriteIsChargedItsFullStoredSize(t *testing.T) {
	r := newRig(t, rigConfig{})
	leases := roleLeases(t, r)
	leased := leases()
	a := r.start("a", 0, replicaConfig{env: softLimitEnv()})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.followed(alphaTopic)
	messages := headMessages(t, r, c)
	full := storedSize(messages[len(messages)-1])
	beside := uint64(len(c.contextSubject())) + 34
	reflected(t, a)
	fillWithRoom(t, r, a, full-beside/2)
	revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	_, refusal := c.followAs(newChangeID(), alphaTopic)
	unavailableAtTheLimit(t, "the follow whose full stored size does not fit", refusal)
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != revision || r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq != before {
		t.Errorf("the follow whose full stored size does not fit left the head %+v at %d and moved the bucket from %d", h, revision, before)
	}
	if got := leases(); got != leased {
		t.Errorf("the role leases' last sequence moved from %d to %d", leased, got)
	}
}
