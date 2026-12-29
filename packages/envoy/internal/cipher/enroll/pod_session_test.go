package enroll

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/podperson"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	recordedSession = "019a0000-0000-7000-8000-0000000000aa"
	otherSession    = "019a0000-0000-7000-8000-0000000000bb"
	adaSandbox      = "ada-session"
	adaSandboxUID   = "019a0000-0000-7000-8000-00000000cafe"
)

var sandboxCutoff = time.Date(2026, 12, 23, 21, 23, 23, 0, time.UTC)

func (r podPersonRig) attesting() {
	r.svc.Persons.SandboxAttestedAfter = map[string]time.Time{"engineering": sandboxCutoff}
}

type sandboxPod struct {
	owner, name, uid, session string
	created                   time.Time
}

func (r podPersonRig) inSandbox(t *testing.T, p sandboxPod) string {
	t.Helper()
	token := r.pod(t, p.name, p.uid, ownerLocal(p.owner))
	created := p.created
	if created.IsZero() {
		created = sandboxCutoff.Add(time.Hour)
	}
	r.cluster.ControlledBy("engineering", p.name, adaSandbox, adaSandboxUID, created)
	if p.session != "" {
		r.cluster.RecordSession("engineering", adaSandbox, p.session)
	}
	return token
}

func (r podPersonRig) startInSandbox(t *testing.T, p sandboxPod) running {
	t.Helper()
	token := r.inSandbox(t, p)
	cred := r.login(t, p.owner, p.name, p.uid)
	enr, err := r.enroll(cred, token, p.uid, nil)
	if err != nil {
		t.Fatalf("Create(%s's pod %s in the Sandbox %s) = %v, want it enrolled", p.owner, p.name, adaSandbox, err)
	}
	return running{token: token, cred: cred, enr: enr}
}

func (r podPersonRig) boxSession(t *testing.T, person, session string) Enrollment {
	t.Helper()
	box := mintCredential(t, r.svc, str(person), nil, "devbox")
	enr, err := r.svc.Create(testwait.Context(t), box, Enrollment{Kind: "session", RuntimeID: "box-" + session, Thumbprint: "tp-box-" + session, SessionID: str(session)})
	if err != nil {
		t.Fatalf("Create(%s's box session %s) = %v, want it enrolled", person, session, err)
	}
	return enr
}

func (r podPersonRig) endLapsed(t *testing.T, id uuid.UUID) {
	t.Helper()
	lapseLease(t, r.svc, id)
	if _, err := r.svc.EndLapsed(testwait.Context(t)); err != nil {
		t.Fatalf("EndLapsed: %v", err)
	}
}

func (r podPersonRig) requestHolder(t *testing.T, grant uuid.UUID) uuid.UUID {
	t.Helper()
	var holder uuid.UUID
	if err := r.svc.Store.Pool.QueryRow(testwait.Context(t), `select r.enrollment_id from grants g join requests r on r.id=g.request_id where g.id=$1`, grant).Scan(&holder); err != nil {
		t.Fatalf("read the enrollment of grant %s's request: %v", grant, err)
	}
	return holder
}

func (r podPersonRig) heldBy(t *testing.T, grant, want uuid.UUID, why string) {
	t.Helper()
	if holder := grantHolder(t, r.svc, grant); holder != want {
		t.Fatalf("grant %s hangs off %s, want %s: %s", grant, holder, want, why)
	}
	if holder := r.requestHolder(t, grant); holder != want {
		t.Fatalf("the request of grant %s hangs off %s, want %s, beside its grant: %s", grant, holder, want, why)
	}
}

func TestAPodTheWatchRecordedUnderASessionTakesThatSessionsGrantsFromTheBox(t *testing.T) {
	t.Parallel()
	r := newPodPersonRig(t)
	r.attesting()
	box := r.boxSession(t, adaPerson, recordedSession)
	grant := insertLiveGrant(t, r.svc, box.ID)
	withholdSecret(t, r.svc, box.ID, "GH_TOKEN")

	pod := r.startInSandbox(t, sandboxPod{owner: adaPerson, name: "agent-0", uid: "pod-uid-one", session: recordedSession})
	if got := r.sessionOf(t, pod.enr.ID); got != recordedSession {
		t.Fatalf("ada's pod, whose Sandbox the watch recorded under %s, enrolled under %q; want the session it runs", recordedSession, got)
	}
	if got, want := carryPrincipalOf(t, r.svc, pod.enr.ID), "person:"+adaPerson; got != want {
		t.Fatalf("ada's pod's grants follow %q, want %q, the principal her box session's grants follow", got, want)
	}
	r.heldBy(t, grant, pod.enr.ID, "the session moved from ada's box into the pod")
	if got := withheldNames(t, r.svc, pod.enr.ID); !slices.Equal(got, []string{"GH_TOKEN"}) {
		t.Fatalf("ada's pod is withheld %v, want [GH_TOKEN], the name her box session was withheld", got)
	}
}

func TestAPodRecordedUnderNoneOrAnotherSessionTakesNoneOfTheBoxSessionsGrants(t *testing.T) {
	t.Parallel()
	const uid = "pod-uid-one"
	for _, row := range []struct {
		name, session, want string
		created             time.Time
		noCutoff            bool
	}{
		{name: "recorded under another session", session: otherSession, want: otherSession},
		{name: "recorded under nothing yet", want: "pod/" + uid},
		{name: "recorded under a fan's id and key", session: recordedSession + " fan-key", want: "pod/" + uid},
		{name: "recorded under an id that is no canonical UUID", session: "019A0000-0000-7000-8000-0000000000AA", want: "pod/" + uid},
		{name: "created at the cutoff", session: recordedSession, created: sandboxCutoff, want: "pod/" + uid},
		{name: "in a namespace with no cutoff", session: recordedSession, noCutoff: true, want: "pod/" + uid},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPodPersonRig(t)
			if !row.noCutoff {
				r.attesting()
			}
			box := r.boxSession(t, adaPerson, recordedSession)
			grant := insertLiveGrant(t, r.svc, box.ID)

			pod := r.startInSandbox(t, sandboxPod{owner: adaPerson, name: "agent-0", uid: uid, session: row.session, created: row.created})
			if got := r.sessionOf(t, pod.enr.ID); got != row.want {
				t.Fatalf("ada's pod enrolled under %q, want %q", got, row.want)
			}
			r.heldBy(t, grant, box.ID, "the pod proves no run of ada's box session")
		})
	}
}

func TestAPodRecordedUnderAnotherSessionCannotStateTheBoxSession(t *testing.T) {
	t.Parallel()
	r := newPodPersonRig(t)
	r.attesting()
	box := r.boxSession(t, adaPerson, recordedSession)
	grant := insertLiveGrant(t, r.svc, box.ID)

	token := r.inSandbox(t, sandboxPod{owner: adaPerson, name: "agent-0", uid: "pod-uid-one", session: otherSession})
	cred := r.login(t, adaPerson, "agent-0", "pod-uid-one")
	if enr, err := r.enroll(cred, token, "pod-uid-one", str(recordedSession)); !errors.Is(err, ErrPodSelfEnrollNoSession) || enr.ID != uuid.Nil {
		t.Fatalf("Create(ada's pod recorded under %s, stating %s) = enrollment %s, %v; want ErrPodSelfEnrollNoSession and nothing enrolled", otherSession, recordedSession, enr.ID, err)
	}
	r.heldBy(t, grant, box.ID, "a pod states no session of its own")
}

func TestARestartedPodOfARecordedSessionKeepsItsGrants(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ended bool
	}{
		{name: "while the first pod's enrollment is still live"},
		{name: "once the first pod's enrollment has lapsed", ended: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPodPersonRig(t)
			r.attesting()
			first := r.startInSandbox(t, sandboxPod{owner: adaPerson, name: "agent-0", uid: "pod-uid-one", session: recordedSession})
			grant := insertLiveGrant(t, r.svc, first.enr.ID)
			if row.ended {
				r.endLapsed(t, first.enr.ID)
			}
			r.cluster.DeletePod("engineering", "agent-0")

			replacement := r.startInSandbox(t, sandboxPod{owner: adaPerson, name: "agent-0", uid: "pod-uid-two"})
			if got := r.sessionOf(t, replacement.enr.ID); got != recordedSession {
				t.Fatalf("the replacement pod enrolled under %q, want %s, the session its Sandbox still records", got, recordedSession)
			}
			r.heldBy(t, grant, replacement.enr.ID, "a pod of a new UID in the same Sandbox runs the same session")
		})
	}
}

func TestARecordedPodWhoseSandboxIsUnreadEnrollsOnceTheClusterAnswers(t *testing.T) {
	t.Parallel()
	r := newPodPersonRig(t)
	r.attesting()
	box := r.boxSession(t, adaPerson, recordedSession)
	grant := insertLiveGrant(t, r.svc, box.ID)
	token := r.inSandbox(t, sandboxPod{owner: adaPerson, name: "agent-0", uid: "pod-uid-one", session: recordedSession})
	cred := r.login(t, adaPerson, "agent-0", "pod-uid-one")

	r.cluster.SandboxesDown(errors.New("the API server timed out"))
	if enr, err := r.enroll(cred, token, "pod-uid-one", nil); !errors.Is(err, podperson.ErrClusterUnavailable) || enr.ID != uuid.Nil {
		t.Fatalf("Create(ada's pod, its Sandbox unread) = enrollment %s, %v; want ErrClusterUnavailable and nothing enrolled, never a pod/<UID> enrollment that would keep its name", enr.ID, err)
	}
	r.heldBy(t, grant, box.ID, "nothing was enrolled")

	r.cluster.SandboxesDown(nil)
	enr, err := r.enroll(cred, token, "pod-uid-one", nil)
	if err != nil {
		t.Fatalf("Create(ada's pod, its Sandbox read again) = %v, want it enrolled", err)
	}
	if got := r.sessionOf(t, enr.ID); got != recordedSession {
		t.Fatalf("ada's pod enrolled under %q once its Sandbox was read, want %s", got, recordedSession)
	}
	r.heldBy(t, grant, enr.ID, "the pod runs the session its Sandbox records")
}

func TestABoxSessionTakesNothingFromALiveRecordedPodOfItsSession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		podEnded   bool
		wantOnPod  bool
		wantReason string
	}{
		{name: "while the pod's enrollment is live", wantOnPod: true, wantReason: "a box naming the session takes nothing from the live pod running it"},
		{name: "once the pod's enrollment has ended", podEnded: true, wantReason: "the session moved back to a box after its pod ended"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPodPersonRig(t)
			r.attesting()
			pod := r.startInSandbox(t, sandboxPod{owner: adaPerson, name: "agent-0", uid: "pod-uid-one", session: recordedSession})
			grant := insertLiveGrant(t, r.svc, pod.enr.ID)
			withholdSecret(t, r.svc, pod.enr.ID, "GH_TOKEN")
			if row.podEnded {
				r.endLapsed(t, pod.enr.ID)
			}

			box := r.boxSession(t, adaPerson, recordedSession)
			want, withheldOn := box.ID, box.ID
			if row.wantOnPod {
				want, withheldOn = pod.enr.ID, pod.enr.ID
			}
			r.heldBy(t, grant, want, row.wantReason)
			if got := withheldNames(t, r.svc, withheldOn); !slices.Equal(got, []string{"GH_TOKEN"}) {
				t.Fatalf("enrollment %s is withheld %v, want [GH_TOKEN]: %s", withheldOn, got, row.wantReason)
			}
		})
	}
}

func TestAnotherPersonsPodRecordedUnderASessionTakesNothingOfIt(t *testing.T) {
	t.Parallel()
	grace := sandboxPod{owner: gracePerson, name: "agent-0", uid: "pod-uid-grace", session: recordedSession}
	start := func(t *testing.T) (podPersonRig, uuid.UUID, uuid.UUID, func() (Enrollment, error)) {
		t.Helper()
		r := newPodPersonRig(t)
		r.attesting()
		box := r.boxSession(t, adaPerson, recordedSession)
		grant := insertLiveGrant(t, r.svc, box.ID)
		token := r.inSandbox(t, grace)
		cred := r.login(t, grace.owner, grace.name, grace.uid)
		return r, box.ID, grant, func() (Enrollment, error) { return r.enroll(cred, token, grace.uid, nil) }
	}
	t.Run("while ada holds the session's name", func(t *testing.T) {
		r, box, grant, enrol := start(t)
		if enr, err := enrol(); !errors.Is(err, ErrSessionHeld) || enr.ID != uuid.Nil {
			t.Fatalf("Create(grace's pod recorded under ada's session %s) = enrollment %s, %v; want ErrSessionHeld and nothing enrolled", recordedSession, enr.ID, err)
		}
		r.heldBy(t, grant, box, "grace's pod enrolled nothing")
	})
	t.Run("once ada's hold of the session's name has lapsed", func(t *testing.T) {
		r, box, grant, enrol := start(t)
		if _, err := r.svc.Store.Pool.Exec(testwait.Context(t), `update oauth_session_bindings set expires_at = now() - interval '1 second' where session=$1`, recordedSession); err != nil {
			t.Fatalf("lapse ada's hold of %s: %v", recordedSession, err)
		}
		enr, err := enrol()
		if err != nil {
			t.Fatalf("Create(grace's pod recorded under %s, its name free) = %v, want it enrolled", recordedSession, err)
		}
		if got, want := carryPrincipalOf(t, r.svc, enr.ID), "person:"+gracePerson; got != want {
			t.Fatalf("grace's pod's grants follow %q, want %q", got, want)
		}
		r.heldBy(t, grant, box, "grace's pod carries under grace")
	})
}
