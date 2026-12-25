//go:build natslive

package catchup_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// registrationOf is the registration the head of c holds in force sent again under its own change
// id, as a library retries it: the context's own scope and the registration's accepted set, none.
func registrationOf(t *testing.T, r *rig, c *contextClient) listenerwire.CatchupRegisterRequest {
	t.Helper()
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil {
		t.Fatalf("the head of %s holds no registration: %+v", c.ctx, h)
	}
	return listenerwire.CatchupRegisterRequest{RequestID: newRequestID(), Change: h.Value.Registration.ID, Scope: c.scope, Projects: c.projects, Topics: []string{}}
}

// recordsAfter is every record of c's head subject stored after seq.
func recordsAfter(r *rig, c *contextClient, seq uint64) []catchuptest.HeadRecord {
	var after []catchuptest.HeadRecord
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Seq > seq {
			after = append(after, record)
		}
	}
	return after
}

// sameIdentity reports whether two accepted identities name one logical commit: one origin, and one
// revision or both null.
func sameIdentity(a, b listenerwire.CatchupHeadIdentity) bool {
	return a.Origin == b.Origin && (a.Revision == nil) == (b.Revision == nil) && (a.Revision == nil || *a.Revision == *b.Revision)
}

// sameWitness reports whether two witnesses are both absent, or are for one identity at one pair.
func sameWitness(a, b *listenerwire.CatchupHeadWitness) bool {
	return (a == nil) == (b == nil) && (a == nil || sameIdentity(a.Identity, b.Identity) && a.Seq == b.Seq && a.Stream == b.Stream)
}

// witnessedBefore fails t unless the records of c's head subject after the re-landed new40 hold a
// witness record of the registration in force, with pair as its witness and nothing else changed,
// before the record of change, which keeps that witness. It returns the witness record.
func witnessedBefore(t *testing.T, r *rig, c *contextClient, registration string, pair native.ContextRetirementPair, change string) catchuptest.HeadRecord {
	t.Helper()
	var witness *catchuptest.HeadRecord
	for _, record := range recordsAfter(r, c, 40) {
		v := record.Value
		switch {
		case v == nil:
		case v.Change.ID == registration && v.Registration.Witness != nil && v.Registration.Witness.Seq == pair.Seq && v.Registration.Witness.Stream == pair.Stream:
			witness = &record
		case v.Change.ID == change:
			if witness == nil {
				t.Fatalf("the record of %s at %d comes before any witness record of %+v", change, record.Seq, pair)
			}
			if w := v.Registration.Witness; !sameWitness(w, witness.Value.Registration.Witness) {
				t.Errorf("the record of %s keeps the witness %+v, want the witness record's %+v", change, w, witness.Value.Registration.Witness)
			}
			return *witness
		}
	}
	t.Fatalf("the head subject of %s holds no record of %s after a witness record of %+v", c.ctx, change, pair)
	return catchuptest.HeadRecord{}
}

// answersPair fails t unless result answers change under pair, with seq that pair's sequence.
func answersPair(t *testing.T, what string, result listenerwire.CatchupRegisterResult, change string, pair native.ContextRetirementPair) {
	t.Helper()
	if result.Commit.Change != change || result.Commit.RegistrationSeq != pair.Seq || result.Commit.RegistrationStream != pair.Stream || result.Commit.Seq != pair.Seq {
		t.Errorf("%s answered %+v, want change %s at the pair %+v with seq %d", what, result.Commit, change, pair, pair.Seq)
	}
}

// The first reader after a restore writes the witness of the fourth row ((24d) first run): on
// (24d)'s state, whose registration accepts and follows betaTopic and whose record landed at old35,
// ENVOY_NOTIFICATIONS was restored through 33 and the new epoch landed the head again at new40, a
// follow of betaTopic's step 2 resolves new40 and writes it as the witness record before its
// commit, which keeps it. After every record above 33 has expired, fresh replicas resolve new40 from
// the witness: the registration's retry answers it and commits nothing, and the registration again
// with the same accepted set commits nothing and answers new40 with the change id in force. The
// follow names a topic the registration accepts, so the head still follows exactly the accepted set
// and the registration again equals the registration in force (R7); after a follow of any other
// topic it would commit and reset the follows. With the head retired, and with the head lost, the
// follow is refused and the registration challenged, and no reader writes a confirmation or a
// witness record.
func TestTheFirstReaderAfterARestoreWritesTheWitnessOfTheFourthRow(t *testing.T) {
	for _, row := range []struct {
		name   string
		state  func(v *listenerwire.CatchupContextHead)
		refuse string
	}{
		{name: "registered"},
		{name: "retired", refuse: native.ContextRefusalRetired, state: func(v *listenerwire.CatchupContextHead) {
			v.Status, v.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
			v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: v.Registration.Identity.Origin}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
		}},
		{name: "lost", refuse: native.ContextRefusalUnknown, state: func(v *listenerwire.CatchupContextHead) {
			v.Lost = listenerwire.CatchupLostKept
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			state := testWrittenResolution(t, r, "24d", betaTopic)
			c := state.c
			registration := state.registration
			new40 := native.ContextRetirementPair{Seq: 40, Stream: r.writer.RegistrationStream()}
			if row.state != nil {
				h := r.writer.Head(c.sid, c.ctx)
				v := *h.Value
				row.state(&v)
				r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, h.Revision))
			}
			a := r.start("a", 0, replicaConfig{})
			if row.state != nil {
				revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
				fences := publishesOn(t, r, fenceSubject(t, c.sid))
				result, refusal := c.followAs(newChangeID(), betaTopic)
				contextRefusedAs(t, "the follow of the "+row.name+" head", row.refuse, result, refusal)
				challenge := challenged(t, "the registration again of the "+row.name+" head", c.registerWith(c.registerRequest(registration.Topics...)))
				if challenge.Challenge.Reason != row.refuse {
					t.Errorf("the registration again of the %s head was challenged %+v, want reason %s", row.name, challenge.Challenge, row.refuse)
				}
				want := 0
				if row.refuse == native.ContextRefusalUnknown {
					want = 2
				}
				fencedNothing(t, r, c, "the readers of the "+row.name+" head", revision, before, fences, want)
				return
			}
			follow, refusal := c.followAs(newChangeID(), betaTopic)
			seq := stored(t, "the follow after the restore", follow, refusal)
			if follow.RegistrationSeq != new40.Seq || follow.RegistrationStream != new40.Stream {
				t.Errorf("the follow answered the registration %d/%s, want new40 %+v", follow.RegistrationSeq, follow.RegistrationStream, new40)
			}
			witnessedBefore(t, r, c, registration.Change, new40, follow.Change)
			state.expireThrough = seq
			state.expireRecords(t, r)
			if err := a.service.Stop(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			b := r.start("b", 1, replicaConfig{})
			revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			answersPair(t, "the registration's retry on a fresh replica", admitted(t, "the registration's retry", c.registerWith(retryOf(registration))), registration.Change, new40)
			committedNothing(t, r, c, "the registration's retry on a fresh replica", revision, before)
			if err := b.service.Stop(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			r.start("c", 2, replicaConfig{})
			revision, before = r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			again := admitted(t, "the registration again", c.registerWith(c.registerRequest(registration.Topics...)))
			answersPair(t, "the registration again", again, registration.Change, new40)
			committedNothing(t, r, c, "the registration again", revision, before)
		})
	}
}

// A follow's step 2 writes the witness before its commit ((24d) fourth run): no reader resolves the
// context after the restore until a follow commits 30 hours after it; that follow's step 2 resolves
// new40, answers it and writes its witness record before the commit, which keeps the witness, and
// once every record above 33 has expired a fresh replica's registration retry and tail check each
// answer new40 from the witness and commit nothing.
func TestAFollowsStep2WritesTheWitnessBeforeItsCommit(t *testing.T) {
	r := newRig(t, rigConfig{})
	state := testWrittenResolution(t, r, "24d")
	c := state.c
	registration := registrationOf(t, r, c)
	inForce := r.writer.Head(c.sid, c.ctx).Value.Registration
	new40 := native.ContextRetirementPair{Seq: 40, Stream: r.writer.RegistrationStream()}
	a := r.start("a", 0, replicaConfig{now: func() time.Time { return time.Now().Add(30 * time.Hour) }})
	follow, refusal := c.followAs(newChangeID(), betaTopic)
	seq := stored(t, "the follow 30 hours after the restore", follow, refusal)
	if follow.RegistrationSeq != new40.Seq || follow.RegistrationStream != new40.Stream {
		t.Errorf("the follow 30 hours after the restore answered the registration %d/%s, want new40 %+v", follow.RegistrationSeq, follow.RegistrationStream, new40)
	}
	witnessedBefore(t, r, c, registration.Change, new40, follow.Change)
	state.expireThrough = seq
	state.expireRecords(t, r)
	if err := a.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.start("b", 1, replicaConfig{})
	revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	answersPair(t, "the registration's retry after new40 expired", admitted(t, "the registration's retry", c.registerWith(retryOf(registration))), registration.Change, new40)
	committedNothing(t, r, c, "the registration's retry after new40 expired", revision, before)
	const what = "the tail check after new40 expired"
	revision, before = r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	answer := c.tailCheck()
	// A tail check whose landing wait passes landing_wait answers unavailable, which a loaded machine
	// reaches; a library asks again.
	for range tailRetries {
		if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable {
			break
		}
		answer = c.tailCheck()
	}
	answersRegistration(t, what, registeredTail(t, what, answer).Registration, inForce, new40, inForce.Watermark.Seq, inForce.Watermark.At)
	committedNothing(t, r, c, what, revision, before)
}

// Every rewrite of a head keeps the registration's identity and its witness, each null revision
// written as the revision it names ((24f)): over (24d)'s state, a test-written follow F leaves a
// head whose newest change's revision is null; a service follow's step 2 writes the witness record
// over it, naming F's revision, so F keeps its identity; that follow, a collection pass's collection
// record over it, naming the follow's revision, and a retirement keep the registration's identity and
// the witness. A new logical registration writes a new descriptor with no witness, whose
// confirmation names its commit's revision; a follow whose records aged out commits again under its
// change id with a new identity, following its topic again.
func TestEveryRewriteOfAHeadKeepsTheRegistrationIdentityAndTheWitness(t *testing.T) {
	r := newRig(t, rigConfig{})
	state := testWrittenResolution(t, r, "24d")
	c := state.c
	h := r.writer.Head(c.sid, c.ctx)
	registrationIdentity := h.Value.Registration.Identity
	origin := r.writer.ContextRecordsIdentity()
	new40 := native.ContextRetirementPair{Seq: 40, Stream: r.writer.RegistrationStream()}
	f := *h.Value
	f.StatusBefore = f.Status
	f.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: origin}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
	fRevision := r.writer.WriteHead(c.sid, c.ctx, f, h.Revision)
	fSeq := r.writer.Landed(c.sid, c.ctx, fRevision)
	a := r.start("a", 0, replicaConfig{})

	follow, refusal := c.followAs(newChangeID(), betaTopic)
	followSeq := stored(t, "the follow after the restore", follow, refusal)
	orphan := orphanText(t, r, c.ctx, "notifications.test.witness.collected")
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{Refresh: time.Nanosecond, Delete: time.Nanosecond}))
	collectionDeleted(t, r, orphan, "72h")
	retirement, refusal := c.retireAs(newChangeID())
	retirementSeq := stored(t, "the retirement", retirement, refusal)
	witness := listenerwire.CatchupHeadWitness{Identity: registrationIdentity, ContextRetirementPair: native.ContextRetirementPair{Seq: new40.Seq, Stream: new40.Stream}}
	sawWitnessRecord, sawCollectionRecord := false, false
	var followRevision uint64
	for _, record := range recordsAfter(r, c, fSeq) {
		v := record.Value
		if v == nil || record.Seq > retirementSeq {
			continue
		}
		if !sameIdentity(v.Registration.Identity, registrationIdentity) || !sameWitness(v.Registration.Witness, &witness) {
			t.Errorf("the rewrite at %d holds the registration identity %+v and witness %+v, want %+v and %+v", record.Seq, v.Registration.Identity, v.Registration.Witness, registrationIdentity, witness)
		}
		switch {
		case v.Change.ID == f.Change.ID:
			sawWitnessRecord = true
			if v.Change.Identity.Revision == nil || *v.Change.Identity.Revision != fRevision {
				t.Errorf("the witness record over F names F's identity %+v, want F's revision %d written in place of its null", v.Change.Identity, fRevision)
			}
		case v.Collect != nil:
			sawCollectionRecord = true
			if v.Change.ID != follow.Change || v.Change.Identity.Revision == nil || *v.Change.Identity.Revision != followRevision {
				t.Errorf("the collection record at %d names the change %s and identity %+v, want the follow's revision %d written in place of its null", record.Seq, v.Change.ID, v.Change.Identity, followRevision)
			}
		case v.Change.ID == follow.Change || v.Change.ID == retirement.Change:
			if record.Seq == followSeq {
				followRevision = record.Revision
			}
			if v.Change.Identity.Revision != nil {
				t.Errorf("the commit of %s at %d names its own identity %+v, want a null revision", v.Change.ID, record.Seq, v.Change.Identity)
			}
		}
	}
	if !sawWitnessRecord || !sawCollectionRecord || followSeq >= retirementSeq {
		t.Errorf("found the witness record over F %v and the collection record %v before the follow at %d and the retirement at %d", sawWitnessRecord, sawCollectionRecord, followSeq, retirementSeq)
	}

	request := c.registerRequest(alphaTopic)
	challenge := challenged(t, "the registration again of the retired context", c.registerWith(request))
	acknowledged := acknowledging(request, challenge.Challenge)
	again := admitted(t, "the new logical registration", c.registerWith(acknowledged))
	var commitRevision uint64
	for _, record := range recordsAfter(r, c, retirementSeq) {
		v := record.Value
		if v == nil || v.Registration.ID != acknowledged.Change {
			continue
		}
		if v.Registration.ContextRetirementPair == nil {
			commitRevision = record.Revision
			if v.Registration.Identity.Revision != nil || v.Registration.Witness != nil || v.Change.Identity.Revision != nil || record.Seq != again.Commit.Seq {
				t.Errorf("the new registration's commit at %d holds %+v, want a new descriptor of null revisions and no witness at %d", record.Seq, v.Registration, again.Commit.Seq)
			}
			continue
		}
		named := listenerwire.CatchupHeadIdentity{Origin: origin, Revision: &commitRevision}
		if commitRevision == 0 || !sameIdentity(v.Registration.Identity, named) || !sameIdentity(v.Change.Identity, named) ||
			!sameWitness(v.Registration.Witness, &listenerwire.CatchupHeadWitness{Identity: named, ContextRetirementPair: native.ContextRetirementPair{Seq: again.Commit.Seq, Stream: again.Commit.RegistrationStream}}) {
			t.Errorf("the new registration's confirmation at %d holds %+v and change %+v, want the identity %+v and its own record's witness", record.Seq, v.Registration, v.Change.Identity, named)
		}
	}

	followed, refusal := c.followAs(newChangeID(), gammaTopic)
	firstSeq := stored(t, "a follow", followed, refusal)
	var firstRevision uint64
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Seq == firstSeq {
			firstRevision = record.Revision
		}
	}
	state.expireThrough = firstSeq
	state.expireRecords(t, r)
	c.unfollowed(gammaTopic)
	retried, refusal := c.followAs(followed.Change, gammaTopic)
	retriedSeq := stored(t, "the follow sent again after its records aged out", retried, refusal)
	gamma, err := native.TopicDigest(gammaTopic)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Seq != retriedSeq {
			continue
		}
		if record.Value.Change.ID != followed.Change || record.Value.Change.Identity.Revision != nil || record.Revision == firstRevision {
			t.Errorf("the follow committed again at %d holds %+v at revision %d, want a new logical commit of %s, not revision %d's", record.Seq, record.Value.Change, record.Revision, followed.Change, firstRevision)
		}
		if !slices.Contains(record.Value.Follows, gamma) {
			t.Errorf("the follow committed again at %d follows %v, want %s among them again", record.Seq, record.Value.Follows, gammaTopic)
		}
	}
}

// A confirmation sets the birth pair and the witness to its record's pair (case 2): a registration
// again replaces 256 topics with 256 others, each head within CatchupContextHeadMaxBytes; its
// commit carries null for its own registration_seq and registration_stream and a new identity with
// no witness, its confirmation carries its sourced record's sequence and stream identity as its
// birth pair and as its witness, each null revision written as the commit's revision, and the
// answer names that pair with seq equal to registration_seq.
func TestAConfirmationSetsTheBirthPairAndTheWitnessToItsRecordsPair(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	topics := func(prefix string) []string {
		out := make([]string, listenerwire.CatchupTopicsMax)
		for i := range out {
			out[i] = fmt.Sprintf("notifications.team.%s%03d", prefix, i)
		}
		return out
	}
	first := c.registered(topics("first")...)
	again := c.registered(topics("other")...)
	if again.Commit.Seq != again.Commit.RegistrationSeq {
		t.Errorf("the registration again answered seq %d and registration_seq %d, want them equal", again.Commit.Seq, again.Commit.RegistrationSeq)
	}
	origin := r.writer.ContextRecordsIdentity()
	var commit, confirmation *catchuptest.HeadRecord
	for _, record := range recordsAfter(r, c, first.Commit.Seq) {
		if record.Value == nil || record.Value.Registration.ID != again.Commit.Change {
			continue
		}
		if record.Value.Registration.ContextRetirementPair == nil && commit == nil {
			commit = &record
		} else if record.Value.Registration.ContextRetirementPair != nil && confirmation == nil {
			confirmation = &record
		}
	}
	if commit == nil || confirmation == nil {
		t.Fatalf("the registration again left no commit and confirmation on its head subject")
	}
	for _, record := range []*catchuptest.HeadRecord{commit, confirmation} {
		if raw, err := listenerwire.EncodeCatchup(*record.Value); err != nil || len(raw) > listenerwire.CatchupContextHeadMaxBytes {
			t.Errorf("the head at %d encodes to %d bytes, %v; want at most %d", record.Seq, len(raw), err, listenerwire.CatchupContextHeadMaxBytes)
		}
	}
	v := commit.Value
	if commit.Seq != again.Commit.RegistrationSeq || v.Registration.ContextRetirementPair != nil || v.Registration.Witness != nil ||
		!sameIdentity(v.Registration.Identity, listenerwire.CatchupHeadIdentity{Origin: origin}) || !sameIdentity(v.Change.Identity, v.Registration.Identity) ||
		len(v.Registration.Accepted) != listenerwire.CatchupTopicsMax || len(v.Follows) != listenerwire.CatchupTopicsMax || len(v.Change.Topics) != 2*listenerwire.CatchupTopicsMax {
		t.Errorf("the commit at %d holds %+v, want the answered %d with null registration_seq and registration_stream, a new identity, no witness and 256 accepted, 256 followed and 512 touched topics",
			commit.Seq, v.Registration, again.Commit.RegistrationSeq)
	}
	pair := native.ContextRetirementPair{Seq: commit.Seq, Stream: r.writer.RegistrationStream()}
	named := listenerwire.CatchupHeadIdentity{Origin: origin, Revision: &commit.Revision}
	w := confirmation.Value
	if w.Registration.Seq != pair.Seq || w.Registration.Stream != pair.Stream || !sameIdentity(w.Registration.Identity, named) || !sameIdentity(w.Change.Identity, named) ||
		!sameWitness(w.Registration.Witness, &listenerwire.CatchupHeadWitness{Identity: named, ContextRetirementPair: native.ContextRetirementPair{Seq: pair.Seq, Stream: pair.Stream}}) {
		t.Errorf("the confirmation at %d holds %+v and change %+v, want the birth pair and witness %+v under the identity %+v", confirmation.Seq, w.Registration, w.Change.Identity, pair, named)
	}
	answersPair(t, "the registration again", again, again.Commit.Change, pair)
}

// A found change answers the pair the resolver gives, never its registration's birth pair (R7): on
// (24d)'s state, whose registration's own record left with old35 and whose birth pair the restore
// through 33 excludes, a follow's step 2 resolves new40, the confirmation landed again, and writes
// it as the witness record. A change sent again under its own change id answers new40: the
// registration found in the head in force, the follow found in an earlier record, the follow found
// over a head that holds no registration once the context retired, which answers the follow's
// commit answer and writes nothing, and the retirement in force. The registration that a later one
// replaced is found nowhere, since new40 only repeats it and its own record is gone: its retry is
// applied against the state in force and answers its new record's pair.
func foundChangeAfterARestore(t *testing.T, part, parts int) {
	type found struct {
		r            *rig
		c            *contextClient
		registration listenerwire.CatchupRegisterRequest
		follow       string
		followAnswer native.ContextCommitAnswer
		new40        native.ContextRetirementPair
	}
	answers := func(t *testing.T, f found, what string, result *native.ContextCommitAnswer, refusal *native.ContextRefusal, seq uint64) {
		t.Helper()
		if got := stored(t, what, result, refusal); got != seq || result.RegistrationSeq != f.new40.Seq || result.RegistrationStream != f.new40.Stream {
			t.Errorf("%s answered %+v, want its own record at %d under new40 %+v", what, *result, seq, f.new40)
		}
	}
	for i, row := range []struct {
		name string
		run  func(t *testing.T, f found)
	}{
		{"the registration found in the head in force", func(t *testing.T, f found) {
			answersPair(t, "the registration's retry", admitted(t, "the registration's retry", f.c.registerWith(retryOf(f.registration))), f.registration.Change, f.new40)
		}},
		{"the replaced registration whose own record left", func(t *testing.T, f found) {
			later := admitted(t, "a later registration", f.c.registerWith(f.c.registerRequest(gammaTopic)))
			again := admitted(t, "the replaced registration's retry", f.c.registerWith(retryOf(f.registration)))
			if again.Commit.Seq <= later.Commit.Seq {
				t.Errorf("the replaced registration's retry answered %d, want a record of its own after the later registration's %d", again.Commit.Seq, later.Commit.Seq)
			}
			answersPair(t, "the replaced registration's retry", again, f.registration.Change, native.ContextRetirementPair{Seq: again.Commit.Seq, Stream: f.new40.Stream})
			if h := f.r.writer.Head(f.c.sid, f.c.ctx); h.Value.Registration.ID != f.registration.Change {
				t.Errorf("the registration in force after the replaced registration's retry is %s, want %s", h.Value.Registration.ID, f.registration.Change)
			}
		}},
		{"the follow found in an earlier record", func(t *testing.T, f found) {
			f.c.followed(gammaTopic)
			result, refusal := f.c.followAs(f.follow, betaTopic)
			answers(t, f, "the follow's retry after a later follow", result, refusal, f.followAnswer.Seq)
		}},
		{"the follow found over a head that holds no registration", func(t *testing.T, f found) {
			f.c.retired()
			before := f.r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			result, refusal := f.c.followAs(f.follow, betaTopic)
			answers(t, f, "the follow's retry over the retired head", result, refusal, f.followAnswer.Seq)
			if !sameCommit(*result, f.followAnswer) {
				t.Errorf("the follow's retry over the retired head answered %+v, want the follow's commit answer %+v", *result, f.followAnswer)
			}
			if after := f.r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
				t.Errorf("the follow's retry over the retired head moved the bucket's last sequence from %d to %d", before, after)
			}
		}},
		{"the retirement in force", func(t *testing.T, f found) {
			retirement := newChangeID()
			result, refusal := f.c.retireAs(retirement)
			seq := stored(t, "the retirement", result, refusal)
			result, refusal = f.c.retireAs(retirement)
			answers(t, f, "the retirement's retry", result, refusal, seq)
		}},
	} {
		if i%parts != part-1 {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			state := testWrittenResolution(t, r, "24d")
			f := found{r: r, c: state.c, registration: registrationOf(t, r, state.c), follow: newChangeID()}
			f.new40 = native.ContextRetirementPair{Seq: 40, Stream: r.writer.RegistrationStream()}
			r.start("a", 0, replicaConfig{})
			result, refusal := f.c.followAs(f.follow, betaTopic)
			stored(t, "the follow after the restore", result, refusal)
			f.followAnswer = *result
			if result.RegistrationSeq != f.new40.Seq || result.RegistrationStream != f.new40.Stream {
				t.Fatalf("the follow after the restore answered %+v, want new40 %+v", *result, f.new40)
			}
			row.run(t, f)
		})
	}
}

func TestAFoundChangeAfterARestoreThatExcludesItsBirthPairAnswersTheResolversPairPart1Of2(t *testing.T) {
	foundChangeAfterARestore(t, 1, 2)
}

func TestAFoundChangeAfterARestoreThatExcludesItsBirthPairAnswersTheResolversPairPart2Of2(t *testing.T) {
	foundChangeAfterARestore(t, 2, 2)
}

// A change found over a head that holds no registration answers what the resolver gives the
// registration its own record repeats, never that registration's birth pair: unknown is refused
// unknown with no position once the read fence over the head is acknowledged, and unavailable
// answers unavailable with its retry; neither writes anything else.
// Each row writes, test-written, a registration of c confirmed at its own record, a follow over it
// and a retirement. In the unknown row the confirmation names an identity of ENVOY_NOTIFICATIONS
// that the recorded restores do not reach, and every record before the follow's has expired. In the
// unavailable row the follow's record names the registration with a null revision under that later
// change.
func TestAFoundChangeOverAHeadWithNoRegistrationAnswersTheResolversClass(t *testing.T) {
	for _, row := range []struct {
		name string
		word string
	}{
		{"a registration the resolver gives unknown", native.ContextRefusalUnknown},
		{"a registration the resolver gives unavailable", native.ContextRefusalUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			c := r.contextOf(1, rigSession, 0)
			unknown := row.word == native.ContextRefusalUnknown
			_, revision, seq := unconfirmedRegistration(t, r, c)
			v := *r.writer.Head(c.sid, c.ctx).Value
			stream := r.writer.RegistrationStream()
			if unknown {
				stream = resolutionStream(t, "archive")
			}
			v.Registration.Identity.Revision, v.Change.Identity.Revision = new(revision), new(revision)
			v.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: seq, Stream: stream}
			revision = r.writer.WriteHead(c.sid, c.ctx, v, revision)
			confirmed := r.writer.Landed(c.sid, c.ctx, revision)
			if unknown {
				(resolutionState{c: c, expireThrough: confirmed}).expireRecords(t, r)
			}
			digest, err := native.TopicDigest(betaTopic)
			if err != nil {
				t.Fatal(err)
			}
			follow := newChangeID()
			origin := listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}
			v.StatusBefore, v.Follows = listenerwire.CatchupStatusRegistered, []string{digest}
			v.Change = listenerwire.CatchupHeadChange{ID: follow, Identity: origin, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: true}}}}
			if !unknown {
				v.Registration.Identity.Revision = nil
			}
			revision = r.writer.WriteHead(c.sid, c.ctx, v, revision)
			r.writer.Landed(c.sid, c.ctx, revision)
			v.Status = listenerwire.CatchupStatusRetired
			v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: origin, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
			revision = r.writer.WriteHead(c.sid, c.ctx, v, revision)
			r.writer.Landed(c.sid, c.ctx, revision)
			r.start("a", 0, replicaConfig{})
			before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			fences := publishesOn(t, r, fenceSubject(t, c.sid))
			result, refusal := c.followAs(follow, betaTopic)
			refused := contextRefusedAs(t, "the follow's retry over the retired head", row.word, result, refusal)
			if !unknown && refused.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
				t.Errorf("the unavailable answer carries retry_after_ms %d, want %d", refused.RetryAfterMs, listenerwire.CatchupUnavailableRetryAfterMs)
			}
			want := 0
			if unknown {
				want = 1
			}
			fencedNothing(t, r, c, "the follow's retry over the retired head", revision, before, fences, want)
		})
	}
}
