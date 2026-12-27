//go:build natslive

package catchup_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (v *viewCase) registerPublic(topics ...string) {
	v.t.Helper()
	v.n = must(native.ContextID(rigSession, native.ProjectScopePublic, false, []string{catchuptest.CopyProject}))
	record := v.registration(v.n, topics...)
	record.Scope = native.ProjectScopePublic
	v.cut = v.r.writer.ContextRecord(record)
	v.c = v.r.client(1, v.n)
}

func (v *viewCase) authority(repo, project string) {
	v.t.Helper()
	v.r.writer.AuthorityRecord("acme", repo, listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: repo, Projects: []string{project}}}})
}

func (v *viewCase) pass(lines ...listenerwire.CatchupPassProject) {
	v.t.Helper()
	v.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: lines})
	requireApplied(v.t, v.a, v.r.writer.ControlIdentity(), v.r.writer.LastCopy())
}

func TestAnotherSessionsMergeStateCopyIsInNoMergedViewByItsTopic(t *testing.T) {
	const other = "ses_catchup_other"
	v := newSiblingCase(t, replicaConfig{})
	push := contracts.GithubSubject("acme", "shared", "push.branch.main")
	ownMerge := must(native.MergeStateSubject("acme", "shared", "7", rigSession))
	otherMerge := must(native.MergeStateSubject("acme", "shared", "7", other))
	source := map[string]uint64{}
	for _, subject := range []string{push, ownMerge, otherMerge} {
		source[subject] = v.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/shared"))
	}
	v.registerPublic(contracts.GithubTopicPrefix + ">")
	v.authority("shared", catchuptest.CopyProject)
	v.pass(line(catchuptest.CopyProject, native.ProjectVisibilityPublic, 1))
	stored := map[string]uint64{}
	for _, subject := range []string{otherMerge, push, ownMerge} {
		if source[subject] >= v.cut {
			t.Fatalf("the source %d of %s is not before N's cut %d", source[subject], subject, v.cut)
		}
		stored[subject] = v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: subject, SourceSeq: source[subject], SessionContexts: []string{v.x}, Data: repositoryEvent(t, subject, "acme/shared")})
	}
	if got, want := v.catchUp(0).handled, []uint64{stored[push], stored[ownMerge]}; !slices.Equal(got, want) {
		t.Errorf("N's merged view handled %v, want the push %d that its topic matches and its own session's merge state %d, not the merge state %d of another session, which the same topic matches",
			got, stored[push], stored[ownMerge], stored[otherMerge])
	}
}

func TestAnotherSessionsDispatchCopyIsInNoMergedViewByItsTopic(t *testing.T) {
	const other = "ses_catchup_other"
	v := newSiblingCase(t, replicaConfig{})
	event := contracts.DispatchIssueSubject(catchuptest.CopyProject, catchuptest.CopyProject+"-1", "comment.created")
	own := must(native.DispatchAgentSubject(catchuptest.CopyProject, rigSession))
	others := must(native.DispatchAgentSubject(catchuptest.CopyProject, other))
	malformed := own + ".x"
	source := map[string]uint64{}
	for _, subject := range []string{event, own, others, malformed} {
		source[subject] = v.r.writer.Notification(subject, []byte("a Dispatch copy"))
	}
	v.registerPublic("notifications.dispatch.>")
	v.pass(line(catchuptest.CopyProject, native.ProjectVisibilityPublic, 1))
	stored := map[string]uint64{}
	for _, subject := range []string{others, malformed, event, own} {
		stored[subject] = v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: subject, SourceSeq: source[subject], SessionContexts: []string{v.x}})
	}
	if got, want := v.catchUp(0).handled, []uint64{stored[event], stored[own]}; !slices.Equal(got, want) {
		t.Errorf("N's merged view handled %v, want the event %d that its topic matches and its own session's copy %d, not the copy %d of another session or the copy %d that names none, which the same topic matches",
			got, stored[event], stored[own], stored[others], stored[malformed])
	}
}

func TestOldestOwedLeavesOutASiblingGitHubCopyOfAPrivateProject(t *testing.T) {
	clock := &fixedClock{}
	v := newSiblingCase(t, replicaConfig{now: clock.now})
	subject := contracts.GithubSubject("acme", "closed", "push.branch.main")
	data := repositoryEvent(t, subject, "acme/closed")
	source := v.r.writer.Notification(subject, data)
	v.registerPublic(subject)
	v.authority("closed", closingP)
	v.pass(line(closingP, native.ProjectVisibilityPrivate, 1))
	older := v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: subject, SourceSeq: source, SessionContexts: []string{v.x}, Data: data})
	v.r.apart(older)
	newer := v.own()
	v.r.writer.Position(rigSession, v.n, native.NativePosition{MailboxStreamID: v.identity, RegistrationSeq: v.cut, RegistrationStream: v.r.writer.RegistrationStream()})
	at := v.r.storedAt(newer).Add(time.Hour)
	clock.set(at)
	for _, row := range []struct {
		what  string
		owed  uint64
		lines []listenerwire.CatchupPassProject
	}{
		{"with the sibling's GitHub copy of a private project", newer, nil},
		{"once that project is public", older, []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 2)}},
	} {
		if row.lines != nil {
			v.pass(row.lines...)
		}
		v.c.tail()
		if got, want := owedAge(t, v.a.service), ageAt(at, v.r.storedAt(row.owed)); got != want {
			t.Errorf("%s the oldest-owed age is %d s, want %d s, that of %d; the sibling's copy is %d and N's own %d", row.what, got, want, row.owed, older, newer)
		}
	}
}

func TestAContextThatListsTheProjectStillGetsItsCopiesUnderALowerPublicRevision(t *testing.T) {
	for _, path := range closingPaths {
		t.Run(path.name, func(t *testing.T) {
			c := newClosingSendCase(t, path, nil)
			c.requireOpen(path.start(c, c.n))
			c.pass(native.ProjectVisibilityPrivate, 11)
			c.pass(native.ProjectVisibilityPublic, 10)
			if path.name != "stored_read" {
				c.requireWait(path.start(c, c.n))
			}
			c.requireOpen(path.start(c, c.m))
		})
	}
}
