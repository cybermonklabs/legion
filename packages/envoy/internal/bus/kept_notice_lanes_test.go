package bus

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The stored notices to each project's daemon (KeptDaemonSubject) and to sessions
// (KeptSessionSubject) lie under the listener's whole kept prefix, which stays reserved. Each such
// subject is one the stream stores; one of the listener's own lanes (ListenerOwnLaneOf), which the
// publish route refuses; a private stream subject no session may register an interest reaching,
// the session a notice names included (ReachesPrivateStreamSubject); and outside every filter the
// general consumer-filter computation gives (consumerFilterSubjects over the stream's subjects,
// StreamSubjects and a session consumer's reduction of them), so neither a session's consumer nor
// a migrated one takes it. Only the durable a project's daemon creates for itself, filtered to
// KeptDaemonSubjectPrefix + <P> + ".>", takes these notices: its own project's daemon notices, and
// no other project's, no session notice and no kept role copy.
//
// It fails if the kept lane of listenerOwnStreamLanes is narrowed below KeptTopicPrefix (to
// KeptRoleSubjectPrefix + ">", say): every subject of both families is then no lane of the
// listener's, and the stream no longer stores it.
func TestOnlyTheDaemonsDurableTakesTheKeptDaemonLane(t *testing.T) {
	t.Parallel()
	const project, other = "INFRA", "PRIV"
	daemon := []string{
		KeptDaemonSubject(project, "legion-infra-infra-12-architect"),
		KeptDaemonSubject(project, "legion-infra-controller"),
		KeptDaemonSubject(other, "legion-priv-priv-3-architect"),
		KeptDaemonSubject(other, "legion-infra-controller"),
		KeptDaemonSubject(contracts.NoProject, "legion-infra-infra-12-architect"),
	}
	session := []string{
		keptSession(t, project, "ses_a"),
		keptSession(t, other, "ses_b"),
		keptSession(t, contracts.NoProject, "ses_c"),
	}
	filters := slices.Concat(consumerFilterSubjects(StreamCarriedSubjects()), StreamSubjects(), SessionConsumerFilters(StreamSubjects()))
	if len(filters) < 2*len(StreamSubjects()) {
		t.Fatalf("the general consumer-filter computation gave %d filters, want at least %d: a check over a handful covers nothing", len(filters), 2*len(StreamSubjects()))
	}
	for _, subject := range slices.Concat(daemon, session) {
		if !StreamCaptures(subject) {
			t.Errorf("the stream does not store %q", subject)
		}
		if lane := ListenerOwnLaneOf(subject); lane != KeptTopicPrefix {
			t.Errorf("ListenerOwnLaneOf(%q) = %q, want the whole kept lane %q", subject, lane, KeptTopicPrefix)
		}
		named := subject[strings.LastIndexByte(subject, '.')+1:]
		if !ReachesPrivateStreamSubject(named, subject, nil) {
			t.Errorf("session %s may register %q, a private stream subject", named, subject)
		}
		for _, filter := range filters {
			if subjectsOverlap(filter, subject) {
				t.Errorf("the general consumer filter %q takes %q", filter, subject)
			}
		}
	}
	for _, wide := range []string{KeptDaemonSubjectPrefix + ">", KeptDaemonSubjectPrefix + project + ".>", KeptSessionSubjectPrefix + ">"} {
		if !ReachesPrivateStreamSubject("ses_a", wide, nil) {
			t.Errorf("session ses_a may register %q, which reaches the kept notices", wide)
		}
	}

	durable := KeptDaemonSubjectPrefix + project + ".>"
	taken := 0
	for _, subject := range daemon {
		own := strings.HasPrefix(subject, KeptDaemonSubjectPrefix+project+".")
		if got := SubjectContains(durable, subject); got != own {
			t.Errorf("the daemon durable of %s, %q, takes %q: %v; want %v", project, durable, subject, got, own)
		}
		if own {
			taken++
		}
	}
	if taken < 2 {
		t.Fatalf("the daemon durable of %s took %d of its own project's notices, want at least 2", project, taken)
	}
	for _, foreign := range []string{KeptDaemonSubjectPrefix + other + ".>", KeptSessionSubjectPrefix + ">", KeptRoleSubjectPrefix + ">", KeptExpiredSubjectPrefix + ">"} {
		if subjectsOverlap(durable, foreign) {
			t.Errorf("the daemon durable of %s, %q, overlaps %q", project, durable, foreign)
		}
	}
	for _, subject := range session {
		if SubjectContains(durable, subject) {
			t.Errorf("the daemon durable of %s, %q, takes the session notice %q", project, durable, subject)
		}
	}
}

// keptSession is KeptSessionSubject of an id a session can hold, so the builder builds it.
func keptSession(t testing.TB, project, sid string) string {
	t.Helper()
	subject, err := KeptSessionSubject(project, sid)
	if err != nil {
		t.Fatalf("KeptSessionSubject(%q, %q): %v", project, sid, err)
	}
	return subject
}
