//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// chainPass is a pass record whose line for catchuptest.CopyProject read it with outcome and names
// visibility.
func chainPass(outcome listenerwire.CatchupPassOutcome, visibility native.ProjectVisibility) listenerwire.CatchupPassRecord {
	return listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		{Project: catchuptest.CopyProject, Outcome: outcome, Visibility: visibility},
	}}
}

// leadingCopy stores rec as fan-out stores a pass, its leading copy in ENVOY_CONTROL first, then its
// pass record (catchuptest.Writer.PassRecord), and returns the copy's sequence.
func leadingCopy(r *rig, rec listenerwire.CatchupPassRecord) uint64 {
	r.t.Helper()
	r.writer.PassRecord(rec)
	return r.writer.LastCopy()
}

// lastCopyAt is when ENVOY_CONTROL stored the newest copy on its pass subject
// (catchuptest.Writer.LastCopy): when the copy landed, which decides nothing.
func lastCopyAt(r *rig) time.Time {
	r.t.Helper()
	msg, _ := passAt(r, native.ControlStream, r.writer.LastCopy())
	return msg.Time
}

// lastCoveredAt is the covered stored time of the newest copy on ENVOY_CONTROL's pass subject
// (catchuptest.Writer.LastCopy): the time by which a replica judges the copy fresh.
func lastCoveredAt(r *rig) time.Time {
	r.t.Helper()
	_, record := passAt(r, native.ControlStream, r.writer.LastCopy())
	return record.CoveredAt
}

// passCoveredAt is the covered stored time of the pass record at seq of ENVOY_NOTIFICATIONS, which
// its copy names too.
func passCoveredAt(r *rig, seq uint64) time.Time {
	r.t.Helper()
	_, record := passAt(r, bus.Stream, seq)
	return record.CoveredAt
}

// passAt is the message at seq of stream, a pass record or a copy, and the record it holds.
func passAt(r *rig, stream string, seq uint64) (*jetstream.RawStreamMsg, listenerwire.CatchupPassRecord) {
	r.t.Helper()
	s, err := r.js.Stream(testnats.Context(r.t), stream)
	if err != nil {
		r.t.Fatalf("read %s: %v", stream, err)
	}
	msg, err := s.GetMsg(testnats.Context(r.t), seq)
	if err != nil {
		r.t.Fatalf("read the pass record at %d of %s: %v", seq, stream, err)
	}
	link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](msg.Sequence, msg.Header[listenerwire.CatchupAuthorityValidationHeader], msg.Data)
	if err != nil || link.Validation {
		r.t.Fatalf("the message at %d of %s reads as a validation record %t (%v), want a pass record", seq, stream, link.Validation, err)
	}
	return msg, link.Record
}

// controlValidation stores on ENVOY_CONTROL's pass subject a validation record that names q, with
// no expectation of its own: it stands for a write expecting q that the stream's leader let land,
// whatever the subject held. It answers the record's sequence.
func controlValidation(r *rig, q uint64) uint64 {
	r.t.Helper()
	header := natsgo.Header{}
	header.Set(listenerwire.CatchupAuthorityValidationHeader, native.FormatSequence(q))
	header.Set(jetstream.ExpectedStreamHeader, native.ControlStream)
	ack, err := r.js.PublishMsg(testnats.Context(r.t), &natsgo.Msg{Subject: native.ControlPassSubject, Header: header})
	if err != nil {
		r.t.Fatalf("store a validation record on %s naming %d: %v", native.ControlPassSubject, q, err)
	}
	return ack.Sequence
}

// requireNewestPass fails t unless the replica's read of the newest copy found the message at newest
// and resolved it to the copy at seq, 0 for none.
func requireNewestPass(t *testing.T, a *replica, newest, seq uint64) {
	t.Helper()
	gotNewest, gotSeq, err := catchup.NewestPassForTest(testwait.Context(t), a.service)
	if err != nil || gotNewest != newest || gotSeq != seq {
		t.Fatalf("the newest copy read found the message %d resolving to the copy %d (%v), want %d resolving to %d", gotNewest, gotSeq, err, newest, seq)
	}
}

// requireVisibility fails t unless the replica reads catchuptest.CopyProject's visibility as want.
func requireVisibility(t *testing.T, a *replica, want native.ProjectVisibility) {
	t.Helper()
	got, err := catchup.OriginVisibilityForTest(testwait.Context(t), a.service, catchuptest.CopyProject)
	if err != nil || got != want {
		t.Fatalf("the replica reads the visibility of %s as %q (%v), want %q", catchuptest.CopyProject, got, err, want)
	}
}

// A validation record V that is the newest message of ENVOY_CONTROL's pass subject, naming the copy A
// before it, resolves to A: the read's newest message is V, its copy A, and the project's visibility
// A's.
func TestTheNewestPassReadFollowsAValidationRecordToTheRecordItNames(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	pass := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	validation := r.writer.ValidationRecord(native.ControlPassSubject, pass)
	requireNewestPass(t, a, validation, pass)
	requireVisibility(t, a, native.ProjectVisibilityPublic)
}

// A validation record that names 0, alone on ENVOY_CONTROL's pass subject, resolves to no copy: the
// project's visibility is unknown.
func TestAValidationRecordNamingZeroResolvesToNoPassRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	validation := r.writer.ValidationRecord(native.ControlPassSubject, 0)
	requireNewestPass(t, a, validation, 0)
	requireVisibility(t, a, native.ProjectVisibilityUnknown)
}

// A validation record V on ENVOY_CONTROL's pass subject that names 0 while the copies A and B lie
// before it, as one whose writer's read of the subject's tip found no message, is a race write: the
// claim's scan finds B, and the read resolves to B, never to no copy.
func TestARaceValidationRecordResolvesToTheRecordItsScanRead(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	between := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	validation := controlValidation(r, 0)
	requireNewestPass(t, a, validation, between)
	requireVisibility(t, a, native.ProjectVisibilityPublic)
}

// A copy C that names 0 while the copies A and B lie before it is a race write, as a validation
// record that does is: the claim's scan finds B, so the read resolves C to B, never to C, and the
// next copy, which names C, follows B and is applied.
func TestARacePassRecordResolvesToTheRecordItsScanRead(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	between := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	raced := r.writer.RaceCopy(chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate), 0)
	requireNewestPass(t, a, raced, between)
	requireVisibility(t, a, native.ProjectVisibilityPublic)
	next := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	requireNewestPass(t, a, next, next)
	requireVisibility(t, a, native.ProjectVisibilityPrivate)
}

// A pass record whose failed line names a validation record's sequence as its last_succeeded_seq
// names no read: a validation record is no pass, so the project has no last successful read.
func TestAReadOfLastSucceededSeqTakesNoValidationRecordAsARead(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	earlier := r.writer.PassRecord(succeeded(catchuptest.CopyProject))
	validation := r.writer.ValidationRecord(native.AuthorityPassSubject, earlier)
	r.writer.PassRecord(failed(catchuptest.CopyProject, validation))
	if at, read, err := catchup.LastReadForTest(testwait.Context(t), a.service, catchuptest.CopyProject); err != nil || read {
		t.Fatalf("a last_succeeded_seq naming the validation record %d answered a read at %s (%t, %v), want no read", validation, at, read, err)
	}
}

// A pass record whose failed line names, as its last_succeeded_seq, a pass record whose claim does
// not hold names no read: that record names an earlier pass record while another pass record lies
// between them, so its claim's scan finds it a race write, which decides nothing, and its covered
// stored time is no last successful read.
func TestAReadOfLastSucceededSeqSettlesTheRecordsClaim(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	earlier := r.writer.PassRecord(succeeded(catchuptest.CopyProject))
	between := r.writer.PassRecord(succeeded(catchuptest.CopyProject))
	race := succeeded(catchuptest.CopyProject)
	race.PredecessorSeq = earlier
	raced := r.writer.PassRecord(race)
	if _, record := passAt(r, bus.Stream, raced); record.PredecessorSeq != earlier || between <= earlier || raced <= between {
		t.Fatalf("the pass record at %d names %d, want %d with %d between them", raced, record.PredecessorSeq, earlier, between)
	}
	r.writer.PassRecord(failed(catchuptest.CopyProject, raced))
	if at, read, err := catchup.LastReadForTest(testwait.Context(t), a.service, catchuptest.CopyProject); err != nil || read {
		t.Fatalf("a last_succeeded_seq naming the race write %d answered a read at %s (%t, %v), want no read", raced, at, read, err)
	}
}

// Each reader of catch-up of an authority subject or of ENVOY_CONTROL's pass subject follows a
// validation record to the record that it names: the read of the newest copy (the project's
// visibility) and the read of a project's last successful pass through the newest copy's failed line
// (lastRead), which gives that pass's covered stored time, each where the validation record is its
// subject's newest message, and the read of a repository key's set in force (visibleRepositories)
// where the applied copy's authority index lists the validation record for the key.
func TestEveryAuthorityAndPassReaderFollowsAValidationRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	for _, row := range []struct {
		name string
		test func(t *testing.T, r *rig)
	}{
		{"newestPass", func(t *testing.T, r *rig) {
			r.writer.ValidationRecord(native.ControlPassSubject, leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate)))
			requireVisibility(t, a, native.ProjectVisibilityPrivate)
		}},
		{"readLastRead", func(t *testing.T, r *rig) {
			earlier := r.writer.PassRecord(succeeded(catchuptest.CopyProject))
			r.writer.ValidationRecord(native.ControlPassSubject, leadingCopy(r, failed(catchuptest.CopyProject, earlier)))
			want := passCoveredAt(r, earlier)
			if at, read, err := catchup.LastReadForTest(testwait.Context(t), a.service, catchuptest.CopyProject); err != nil || !read || !at.Equal(want) {
				t.Fatalf("the last read of %s through a validation record naming its failed copy is at %s (%t, %v), want the earlier pass %d's covered stored time %s", catchuptest.CopyProject, at, read, err, earlier, want)
			}
		}},
		{"visibleRepositories", func(t *testing.T, r *rig) {
			set := r.writer.AuthorityRecord(githubOwner, githubRepo, authority(catchuptest.CopyProject))
			subject, err := native.RepositoryAuthoritySubject(githubOwner, githubRepo)
			if err != nil {
				t.Fatal(err)
			}
			validation := r.writer.ValidationRecord(subject, set)
			index := r.writer.AuthorityIndex(listenerwire.CatchupAuthorityIndex{Keys: []listenerwire.CatchupAuthorityIndexKey{
				{Key: strings.TrimPrefix(subject, native.AuthorityRecordPrefix), Seq: validation},
			}})
			pass := succeeded(catchuptest.CopyProject)
			pass.AuthorityIndexSeq = index
			r.writer.PassRecord(pass)
			got, err := catchup.VisibleRepositoriesForTest(testwait.Context(t), a.service, native.ProjectScopeNamed, []string{catchuptest.CopyProject}, githubSubject)
			if want := []string{githubOwner + "/" + githubRepo}; err != nil || !slices.Equal(got, want) {
				t.Fatalf("a context of %s sees the repositories %v (%v) of %s's key through a validation record naming its set, want %v", catchuptest.CopyProject, got, err, githubSubject, want)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) { row.test(t, r.on(t)) })
	}
}

// claimSubjects records the stream and the subject of each reading a replica's claim checks take
// (catchup.Hooks.ClaimReading), each answered by the stream's leader.
type claimSubjects struct{ log recorder[[2]string] }

func (c *claimSubjects) reading(_ context.Context, stream, subject string, read func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
	c.log.add([2]string{stream, subject})
	return read()
}

// walkCase is a replica whose follower of the copies is held off its reads (parkFollower), so each
// read of ENVOY_CONTROL's pass subject is one of the test's own, and whose claim checks' readings
// claims records; ENVOY_CONTROL holds copy k-1, which names 0, and copy k, which names it, before
// the replica starts, so its first read finds a copy that names a sequence other than 0.
type walkCase struct {
	t        *testing.T
	r        *rig
	a        *replica
	passes   *passesApplied
	claims   *claimSubjects
	identity string
	k        uint64
}

func newWalkCase(t *testing.T) *walkCase {
	t.Helper()
	r := newRig(t, rigConfig{})
	wc := &walkCase{t: t, r: r, passes: &passesApplied{}, claims: &claimSubjects{}, identity: r.writer.ControlIdentity()}
	r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 10)}})
	wc.k = r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
	config := wc.passes.config("a", &logLines{})
	config.hooks.ClaimReading = wc.claims.reading
	parked := parkFollower(t, &config.hooks)
	wc.a = r.start("a", 0, config)
	parked()
	return wc
}

// copyNaming stores a copy alone that names predecessor and names closingP private at revision.
func (wc *walkCase) copyNaming(predecessor, revision uint64) uint64 {
	wc.t.Helper()
	return wc.r.writer.PassCopy(listenerwire.CatchupPassRecord{PredecessorSeq: predecessor, Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, revision)}})
}

// read fails the test unless the replica's own read of ENVOY_CONTROL's pass subject found the message
// at newest, resolved it to the copy at seq, and left the copy at applied as the replica's applied
// copy, under ENVOY_CONTROL's identity, deciding closingP private at revision.
func (wc *walkCase) read(what string, newest, seq, applied, revision uint64) {
	wc.t.Helper()
	requireNewestPass(wc.t, wc.a, newest, seq)
	got := catchup.AppliedForTest(wc.a.service)
	visibility, verdict := got.Visibility(closingP)
	at := slices.IndexFunc(got.Record.Projects, func(line listenerwire.CatchupPassProject) bool { return line.Project == closingP })
	if got.Identity != wc.identity || got.Seq != applied || visibility != native.ProjectVisibilityPrivate || verdict != catchup.PassDecided ||
		at < 0 || got.Record.Projects[at].VisibilityRevision == nil || *got.Record.Projects[at].VisibilityRevision != revision {
		wc.t.Fatalf("%s: the replica's applied copy is %d of %s, deciding %s %q (%s), want the copy %d of %s deciding it private at revision %d", what, got.Seq, got.Identity, closingP, visibility, verdict, applied, wc.identity, revision)
	}
}

// done fails the test unless the replica applied the copies of want, in order and each once, under
// ENVOY_CONTROL's identity, and no claim check of the replica took a reading of ENVOY_CONTROL's pass
// subject.
func (wc *walkCase) done(want ...uint64) {
	wc.t.Helper()
	var applied []appliedPass
	for _, seq := range want {
		applied = append(applied, appliedPass{"a", wc.identity, seq})
	}
	if got := wc.passes.log.all(); !slices.Equal(got, applied) {
		wc.t.Errorf("the replica applied %+v, want %+v", got, applied)
	}
	for _, reading := range wc.claims.log.all() {
		if reading == [2]string{native.ControlStream, native.ControlPassSubject} {
			wc.t.Errorf("a claim check of the replica took a reading of %s in %s, which denies deletes, purges and message TTLs, so no claim there is settled by a scan", reading[1], reading[0])
		}
	}
}

// Case (r), the walk of the copies, in both orders in which a race write lands on ENVOY_CONTROL's
// pass subject. In the first run the owner stores copy k+1, a deposed contender then stores its
// validation record naming copy k+1 as the tip it expected, and the owner stores copy k+2, which
// names copy k+1 and so passes over the validation record; the replica reads the subject once before
// and once after the validation record lands, and once more after copy k+2. The second run forks
// before the owner's first copy of a term: the owner's term validation record names copy k, a
// deposed contender's names the owner's, and the owner's first copy of the term names the owner's
// validation record; the replica reads after each of the three. In each run the replica applies the
// owner's copy from the fork point, its applied visibility never moves back, and no claim check of
// it takes a reading of the subject: each record it reads names a sequence other than 0 on a stream
// whose reading denies deletes, purges and message TTLs.
func TestTheWalkOfTheCopiesPassesOverARaceWrite(t *testing.T) {
	t.Run("a deposed contender's validation record between two copies", func(t *testing.T) {
		wc := newWalkCase(t)
		next := wc.copyNaming(wc.k, 30)
		wc.read("the read before the validation record lands", next, next, next, 30)
		validation := wc.r.writer.ValidationRecord(native.ControlPassSubject, next)
		wc.read("the read after the validation record lands", validation, next, next, 30)
		after := wc.copyNaming(next, 40)
		wc.read("the read after copy k+2", after, after, after, 40)
		wc.done(wc.k, next, after)
	})
	t.Run("a fork before the owner's first copy of a term", func(t *testing.T) {
		wc := newWalkCase(t)
		wc.read("the read before the term", wc.k, wc.k, wc.k, 20)
		term := wc.r.writer.ValidationRecord(native.ControlPassSubject, wc.k)
		wc.read("the read after the owner's validation record", term, wc.k, wc.k, 20)
		deposed := wc.r.writer.ValidationRecord(native.ControlPassSubject, term)
		wc.read("the read after the deposed contender's validation record", deposed, wc.k, wc.k, 20)
		first := wc.copyNaming(term, 30)
		wc.read("the read after the owner's first copy of the term", first, first, first, 30)
		wc.done(wc.k, first)
	})
}

// undecodable reports whether the replica logged the message at seq of subject as one that does
// not decode.
func (l *logLines) undecodable(subject string, seq uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for line := range strings.Lines(l.buf.String()) {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) == nil && fields["subject"] == subject && fields["seq"] == float64(seq) &&
			fields["msg"] == "catch-up read a message of a chained subject that does not decode, and takes it as naming no record" {
			return true
		}
	}
	return false
}

// notificationsChainedCopy is case (j)'s shared vector of a copy whose chain fields name
// ENVOY_NOTIFICATIONS's sequences, a row of listenerwire's CatchupAuthorityChain.json: its body,
// and the predecessor_seq that body names.
func notificationsChainedCopy(t *testing.T) ([]byte, uint64) {
	t.Helper()
	const row = "a copy on ENVOY_CONTROL's pass subject whose predecessor_seq names its pass record's predecessor in ENVOY_NOTIFICATIONS"
	raw, err := os.ReadFile(filepath.Join("..", "..", "listenerwire", "testdata", "catchup", "CatchupAuthorityChain.json"))
	if err != nil {
		t.Fatalf("read the chained subjects' shared vectors: %v", err)
	}
	var file struct {
		Rows []struct {
			Name string `json:"name"`
			Body string `json:"body"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decode the chained subjects' shared vectors: %v", err)
	}
	for _, r := range file.Rows {
		if r.Name != row {
			continue
		}
		var fields struct {
			PredecessorSeq uint64 `json:"predecessor_seq"`
		}
		if err := json.Unmarshal([]byte(r.Body), &fields); err != nil {
			t.Fatalf("the body of the row %q: %v", row, err)
		}
		return []byte(r.Body), fields.PredecessorSeq
	}
	t.Fatalf("the chained subjects' shared vectors hold no row %q", row)
	return nil, 0
}

// Case (j)'s copy whose chain fields name ENVOY_NOTIFICATIONS's sequences, its shared vector stored
// on ENVOY_CONTROL's pass subject: its predecessor_seq names its pass record's predecessor in
// ENVOY_NOTIFICATIONS, a sequence at or above the copy's own, which the chained decoder refuses. The
// walk applies nothing of it and logs it: the replica's read of the subject resolves it to no copy,
// and its applied copy stays the one before it.
func TestTheWalkRefusesACopyWhoseChainNamesNotificationsSequences(t *testing.T) {
	r := newRig(t, rigConfig{})
	logs := &logLines{}
	a := r.start("a", 0, replicaConfig{logger: slog.New(slog.NewJSONHandler(logs, nil))})
	applied := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	requireNewestPass(t, a, applied, applied)
	body, named := notificationsChainedCopy(t)
	header := natsgo.Header{}
	header.Set(jetstream.ExpectedStreamHeader, native.ControlStream)
	ack, err := r.js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: native.ControlPassSubject, Header: header, Data: body})
	if err != nil {
		t.Fatalf("store the shared vector's copy on %s: %v", native.ControlPassSubject, err)
	}
	refused := ack.Sequence
	if named < refused {
		t.Fatalf("the copy landed at %d, above the predecessor_seq %d it names, which the decoder takes", refused, named)
	}
	requireNewestPass(t, a, refused, 0)
	if got := catchup.AppliedForTest(a.service); got.Seq != applied {
		t.Errorf("after the read of the copy %d that names %d, the replica's applied copy is %d, want %d", refused, named, got.Seq, applied)
	}
	if !logs.undecodable(native.ControlPassSubject, refused) {
		t.Errorf("the replica logged no line naming the copy %d on %s as one that does not decode", refused, native.ControlPassSubject)
	}
}

// A validation record left alone on its subject, whose named record the stream no longer holds,
// resolves to no record. On ENVOY_CONTROL's pass subject, a stream made with its first sequence
// above the copy the record names, as after that copy aged out, the read of the newest copy finds
// the validation record and answers no copy. On an authority subject of ENVOY_NOTIFICATIONS, whose
// record the validation record names is deleted, the stored read of a repository whose key the
// applied copy's index lists at that validation record answers unavailable, never no set.
func TestTheWalkAnswersNoCopyForAValidationRecordWhosePredecessorAgedOut(t *testing.T) {
	t.Run("the pass subject of ENVOY_CONTROL", func(t *testing.T) {
		const first = 100
		r := newRig(t, rigConfig{store: func(store *topology.Store) {
			if store.Stream != nil && store.Stream.Name == native.ControlStream {
				store.Stream.FirstSeq = first
			}
		}})
		a := r.start("a", 0, replicaConfig{})
		validation := controlValidation(r, first/2)
		requireNewestPass(t, a, validation, 0)
	})
	t.Run("an authority subject", func(t *testing.T) {
		ic := newIndexCase(t)
		record := ic.set(catchuptest.CopyProject)
		validation := ic.r.writer.ValidationRecord(ic.key, record)
		claimDelete(ic.r, bus.Stream, record)
		ic.pass(ic.index(listing(t, "acme", "site_io", validation)), publicCopy)
		c := ic.reader(catchuptest.CopyProject)
		readRefused(t, fmt.Sprintf("a read whose key's validation record %d names the deleted record %d", validation, record), ic.read(c).Refusal, unavailableRead())
	})
}
