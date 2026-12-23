//go:build natslive

package catchup_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// chainPass is a pass record whose line for catchuptest.CopyProject read it with outcome and names
// visibility.
func chainPass(outcome listenerwire.CatchupPassOutcome, visibility native.ProjectVisibility) listenerwire.CatchupPassRecord {
	return listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		{Project: catchuptest.CopyProject, Outcome: outcome, Visibility: visibility},
	}}
}

// requireNewestPass fails t unless the replica's read of the newest pass record found the message
// at newest and resolved it to the pass record at seq, 0 for none.
func requireNewestPass(t *testing.T, a *replica, newest, seq uint64) {
	t.Helper()
	gotNewest, gotSeq, err := catchup.NewestPassForTest(testwait.Context(t), a.service)
	if err != nil || gotNewest != newest || gotSeq != seq {
		t.Fatalf("the newest pass read found the message %d resolving to the pass record %d (%v), want %d resolving to %d", gotNewest, gotSeq, err, newest, seq)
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

// A validation record V that is the newest message of the pass subject, naming the pass record A
// before it, resolves to A: the read's newest message is V, its record A, and the project's
// visibility A's.
func TestTheNewestPassReadFollowsAValidationRecordToTheRecordItNames(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	pass := r.writer.PassRecord(chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	validation := r.writer.ValidationRecord(native.AuthorityPassSubject, pass)
	requireNewestPass(t, a, validation, pass)
	requireVisibility(t, a, native.ProjectVisibilityPublic)
}

// A validation record that names 0, alone on the pass subject, resolves to no pass record: the
// project's visibility is unknown.
func TestAValidationRecordNamingZeroResolvesToNoPassRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	validation := r.writer.ValidationRecord(native.AuthorityPassSubject, 0)
	requireNewestPass(t, a, validation, 0)
	requireVisibility(t, a, native.ProjectVisibilityUnknown)
}

// A validation record V that names the pass record A while the pass record B lies between them is a
// race write: the claim's scan finds B, and the read resolves to B, never to A.
func TestARaceValidationRecordResolvesToTheRecordItsScanRead(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	named := r.writer.PassRecord(chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	between := r.writer.PassRecord(chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	validation := passedValidation(r, native.AuthorityPassSubject, named)
	requireNewestPass(t, a, validation, between)
	requireVisibility(t, a, native.ProjectVisibilityPublic)
}

// A pass record C that names the pass record A while the pass record B lies between them is a race
// write, as a validation record that does is: the claim's scan finds B, so the read resolves C to B,
// never to C, and the next pass record, which names C, follows B and is applied.
func TestARacePassRecordResolvesToTheRecordItsScanRead(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	named := r.writer.PassRecord(chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	between := r.writer.PassRecord(chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	race := chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate)
	race.PredecessorSeq = named
	raced := r.writer.PassRecord(race)
	requireNewestPass(t, a, raced, between)
	requireVisibility(t, a, native.ProjectVisibilityPublic)
	next := r.writer.PassRecord(chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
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

// Each reader of catch-up of an authority subject or of the pass subject follows a validation record
// to the record that it names: the read of the newest pass record (the project's visibility) and the
// read of a project's last successful pass through the newest pass record's failed line (lastRead),
// each where the validation record is its subject's newest message, and the read of a repository
// key's set in force (visibleRepositories) where the applied pass record's authority index lists the
// validation record for the key.
func TestEveryAuthorityAndPassReaderFollowsAValidationRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	for _, row := range []struct {
		name string
		test func(t *testing.T, r *rig)
	}{
		{"newestPass", func(t *testing.T, r *rig) {
			pass := r.writer.PassRecord(chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
			r.writer.ValidationRecord(native.AuthorityPassSubject, pass)
			requireVisibility(t, a, native.ProjectVisibilityPrivate)
		}},
		{"readLastRead", func(t *testing.T, r *rig) {
			earlier := r.writer.PassRecord(succeeded(catchuptest.CopyProject))
			r.writer.ValidationRecord(native.AuthorityPassSubject, r.writer.PassRecord(failed(catchuptest.CopyProject, earlier)))
			stored, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, earlier)
			if err != nil {
				t.Fatal(err)
			}
			want := stored.Time
			if at, read, err := catchup.LastReadForTest(testwait.Context(t), a.service, catchuptest.CopyProject); err != nil || !read || !at.Equal(want) {
				t.Fatalf("the last read of %s through a validation record naming its failed pass is at %s (%t, %v), want the earlier pass %d at %s", catchuptest.CopyProject, at, read, err, earlier, want)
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
