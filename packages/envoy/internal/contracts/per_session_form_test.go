package contracts

import (
	"strings"
	"testing"
)

func TestPerSessionFormOfReadsEachSubjectAsTheSharedFixtureDoes(t *testing.T) {
	t.Parallel()
	fixture := readSubjectProjectFixture(t)
	for _, row := range fixture.PerSessionForm {
		if got := UnderPerSessionFormPrefix(row.Subject); got != row.Prefix {
			t.Errorf("UnderPerSessionFormPrefix(%q) = %t, want %t", row.Subject, got, row.Prefix)
		}
		want := PerSessionForm{Kind: row.Kind, Session: row.Session}
		if got, ok := PerSessionFormOf(row.Subject); ok != (row.Kind != "") || got != want {
			t.Errorf("PerSessionFormOf(%q) = %+v, %t; want %+v, %t", row.Subject, got, ok, want, row.Kind != "")
		}
		if got, want := DispatchFormFor(row.Subject, row.Session), row.Kind == PerSessionFormDispatch; got != want {
			t.Errorf("DispatchFormFor(%q, %q) = %t, want %t", row.Subject, row.Session, got, want)
		}
		if DispatchFormFor(row.Subject, "ses_another") {
			t.Errorf("DispatchFormFor(%q, ses_another) = true, want false", row.Subject)
		}
	}
	for _, row := range fixture.PerSessionFormBound {
		subject := "notifications.github._._.merge_state.ses_a.acme." + strings.Repeat(row.Fill, row.Repeat) + ".7"
		if len(subject) != row.Bytes {
			t.Fatalf("merge-state vector: %d bytes, want %d", len(subject), row.Bytes)
		}
		if !UnderPerSessionFormPrefix(subject) {
			t.Errorf("merge-state subject at %d bytes is outside its prefix", row.Bytes)
		}
		want := PerSessionForm{Kind: row.Kind, Session: row.Session}
		if got, ok := PerSessionFormOf(subject); ok != (row.Kind != "") || got != want {
			t.Errorf("PerSessionFormOf at %d bytes = %+v, %t; want %+v, %t", row.Bytes, got, ok, want, row.Kind != "")
		}
		if project, repo, ok := SubjectProject(subject); project != "" || repo != "acme/"+strings.Repeat(row.Fill, row.Repeat) || !ok {
			t.Errorf("SubjectProject at %d bytes = %q, %q, %t; want the repository scope", row.Bytes, project, repo, ok)
		}
	}
}

func TestPerSessionFormOfNamesASessionIDUpToTheNativeBoundAndNonePastIt(t *testing.T) {
	t.Parallel()
	for _, row := range readSubjectProjectFixture(t).PerSessionFormSessionBound {
		session := strings.Repeat(row.Fill, row.Repeat)
		subject := strings.ReplaceAll(row.Subject, "{sid}", session)
		if !UnderPerSessionFormPrefix(subject) {
			t.Errorf("%s with a %d-byte session id is outside its prefix", row.Subject, row.Repeat)
		}
		want := PerSessionForm{}
		if row.Kind != "" {
			want = PerSessionForm{Kind: row.Kind, Session: session}
		}
		if got, ok := PerSessionFormOf(subject); ok != (row.Kind != "") || got != want {
			t.Errorf("PerSessionFormOf(%s with a %d-byte session id) = %q naming %d bytes, %t; want %q naming %d bytes, %t",
				row.Subject, row.Repeat, got.Kind, len(got.Session), ok, want.Kind, len(want.Session), row.Kind != "")
		}
	}
}

func TestDispatchSessionCopyNamesPlacesACopyByItsProject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		project, session string
		subject, topic   string
		unnamed          bool
	}{
		{name: "empty project", session: "s1", subject: "notifications.agent.s1", topic: "notifications.agent.s1"},
		{name: "empty project, session the form cannot name", session: "ses~x", subject: "notifications.agent.ses~x", topic: "notifications.agent.ses~x"},
		{name: "project key", project: "TT", session: "s1", subject: "notifications.dispatch.agent.TT.s1", topic: "notifications.agent.TT.s1"},
		{name: "no project", project: NoProject, session: "s1", subject: "notifications.dispatch.agent._.s1", topic: "notifications.agent._.s1"},
		{name: "session the form cannot name", project: "TT", session: "ses~x", subject: "notifications.agent.ses~x", topic: "notifications.agent.ses~x", unnamed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subject, topic, err := DispatchSessionCopyNames(tc.project, tc.session)
			if subject != tc.subject || topic != tc.topic || (err != nil) != tc.unnamed {
				t.Errorf("DispatchSessionCopyNames(%q, %q) = (%q, %q, %v), want (%q, %q, error %t)",
					tc.project, tc.session, subject, topic, err, tc.subject, tc.topic, tc.unnamed)
			}
		})
	}
}
