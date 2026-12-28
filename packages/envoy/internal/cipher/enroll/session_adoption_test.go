package enroll

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

func movedTo(t *testing.T, svc *Service, issuer *oidctest.Issuer, key *oidctest.Key, kind, session, runtime string) (Credential, Enrollment) {
	t.Helper()
	in := Enrollment{Kind: kind, RuntimeID: runtime, Thumbprint: "tp-" + runtime, SessionID: str(session)}
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox-"+runtime)
	if kind == "pod" {
		cred = daemonLogin(t, svc)
		in.PodToken = mintPodToken(t, issuer, key, carryPodAccount, runtime)
	}
	enr, err := svc.Create(context.Background(), cred, in)
	if err != nil {
		t.Fatalf("enrol %s again as %s runtime %s: %v", session, kind, runtime, err)
	}
	if enr.ID == uuid.Nil || enr.Existing {
		t.Fatalf("the move was answered %+v, want an enrollment of its own: the new box enrols rather than taking the old row", enr)
	}
	return cred, enr
}

type endOfTheBox struct {
	name string
	end  func(t *testing.T, svc *Service, cred Credential, enr Enrollment)
}

func endsOfTheBox() []endOfTheBox {
	return []endOfTheBox{
		{name: "its lease lapsed", end: func(t *testing.T, svc *Service, _ Credential, enr Enrollment) {
			t.Helper()
			lapseLease(t, svc, enr.ID)
			if _, err := svc.EndLapsed(context.Background()); err != nil {
				t.Fatalf("EndLapsed: %v", err)
			}
		}},
		{name: "its launcher revoked it", end: func(t *testing.T, svc *Service, cred Credential, enr Enrollment) {
			t.Helper()
			if err := svc.Revoke(context.Background(), cred, enr.ID.String(), "launcher"); err != nil {
				t.Fatalf("Revoke: %v", err)
			}
		}},
	}
}

func grantHolder(t *testing.T, svc *Service, grant uuid.UUID) uuid.UUID {
	t.Helper()
	var holder uuid.UUID
	if err := svc.Store.Pool.QueryRow(context.Background(), `select enrollment_id from grants where id=$1`, grant).Scan(&holder); err != nil {
		t.Fatalf("read the enrollment of grant %s: %v", grant, err)
	}
	return holder
}

func heldBySession(t *testing.T, svc *Service, session string) (requests, grants int) {
	t.Helper()
	if err := svc.Store.Pool.QueryRow(context.Background(), `select
		(select count(*) from requests r join enrollments e on e.id=r.enrollment_id where e.session_id=$1),
		(select count(*) from grants g join enrollments e on e.id=g.enrollment_id where e.session_id=$1)`, session).
		Scan(&requests, &grants); err != nil {
		t.Fatalf("read what the broker holds for session %s: %v", session, err)
	}
	return requests, grants
}

func carryPrincipalOf(t *testing.T, svc *Service, id uuid.UUID) string {
	t.Helper()
	var principal *string
	if err := svc.Store.Pool.QueryRow(context.Background(), `select carry_principal from enrollments where id=$1`, id).Scan(&principal); err != nil {
		t.Fatalf("read the principal of %s: %v", id, err)
	}
	if principal == nil {
		return ""
	}
	return *principal
}

func withholdSecret(t *testing.T, svc *Service, id uuid.UUID, name string) {
	t.Helper()
	if _, err := svc.Store.Pool.Exec(context.Background(), `insert into withheld_secrets (enrollment_id, name) values ($1,$2)`, id, name); err != nil {
		t.Fatalf("withhold %s from %s: %v", name, id, err)
	}
}

func withheldNames(t *testing.T, svc *Service, id uuid.UUID) []string {
	t.Helper()
	rows, err := svc.Store.Pool.Query(context.Background(), `select name from withheld_secrets where enrollment_id=$1 order by name`, id)
	if err != nil {
		t.Fatalf("read the withheld names of %s: %v", id, err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan a withheld name: %v", err)
		}
		names = append(names, name)
	}
	if rows.Err() != nil {
		t.Fatalf("read the withheld names of %s: %v", id, rows.Err())
	}
	return names
}

func TestAnEnrollmentRecordsThePrincipalItsCallerProved(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	issuer, key := withPodVerifier(t, svc)
	machineSubject := google.MachineSubject(google.Identity{Account: machineAccountEmail}, "tp-machine")
	machine := machineCredentialFor(t, svc, machineSubject, "tp-machine")

	for _, c := range []struct {
		name string
		cred Credential
		in   Enrollment
		want string
	}{
		{
			name: "a pod's grants follow its token's service account and its daemon's login",
			cred: daemonLogin(t, svc),
			in: Enrollment{Kind: "pod", RuntimeID: "pod-uid-1", Thumbprint: "tp-pod", SessionID: str("implementer-g1"),
				PodToken: mintPodToken(t, issuer, key, carryPodAccount, "pod-uid-1")},
			want: "account:system:serviceaccount:legion:worker launched-by account:system:serviceaccount:legion:legion-daemon",
		},
		{
			name: "a pod enrolled under a login that proved no account belongs to nobody",
			cred: mintCredential(t, svc, nil, str("legion-daemon"), "cluster"),
			in: Enrollment{Kind: "pod", RuntimeID: "pod-uid-2", Thumbprint: "tp-pod-2", SessionID: str("implementer-g2"),
				PodToken: mintPodToken(t, issuer, key, carryPodAccount, "pod-uid-2")},
			want: "",
		},
		{
			name: "a session under a credential carrying an operator belongs to that person",
			cred: mintCredential(t, svc, str("ada@example.com"), nil, "devbox"),
			in:   Enrollment{Kind: "session", RuntimeID: "box-1", Thumbprint: "tp-box", SessionID: str("ada-devbox")},
			want: "person:ada@example.com",
		},
		{
			name: "a machine's own session belongs to its fleet's Google account",
			cred: machine,
			in:   Enrollment{Kind: "session", RuntimeID: "machine-1", Thumbprint: "tp-machine-session", SessionID: str("machine-session")},
			want: "google:" + machineAccountEmail,
		},
		{
			name: "an enrollment that names no session belongs to nobody",
			cred: mintCredential(t, svc, str("ada@example.com"), nil, "devbox"),
			in:   Enrollment{Kind: "session", RuntimeID: "box-2", Thumbprint: "tp-box-2"},
			want: "",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			enr, err := svc.Create(ctx, c.cred, c.in)
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if got := carryPrincipalOf(t, svc, enr.ID); got != c.want {
				t.Fatalf("the enrollment's principal = %q, want %q", got, c.want)
			}
		})
	}
}

func TestTheNextEnrollmentOfASessionHoldsTheGrantTheEndedBoxHeld(t *testing.T) {
	for _, kind := range carryKinds {
		for _, end := range endsOfTheBox() {
			t.Run(kind+", "+end.name, func(t *testing.T) {
				svc := newService(t)
				issuer, key := withPodVerifier(t, svc)
				session := kind + "-moves"
				cred, old := carryEnrollment(t, svc, issuer, key, kind, session)
				grant := insertLiveGrant(t, svc, old.ID)

				end.end(t, svc, cred, old)
				if left := readCarryState(t, svc, old.ID); !left.Ended || !left.Dormant || left.LiveGrants != 1 {
					t.Fatalf("the end left %+v, want it ended, dormant and still holding its grant: this test measures what the next enrollment takes", left)
				}

				_, moved := movedTo(t, svc, issuer, key, kind, session, session+"-2")
				if holder := grantHolder(t, svc, grant); holder != moved.ID {
					t.Fatalf("grant %s hangs off enrollment %s, want the moved session's %s: a grant follows its session name to the box it enrols on next", grant, holder, moved.ID)
				}
				if took := readCarryState(t, svc, moved.ID); took.LiveGrants != 1 {
					t.Fatalf("the moved session's enrollment holds %+v, want its one live grant", took)
				}
				if requests, grants := heldBySession(t, svc, session); requests != 1 || grants != 1 {
					t.Fatalf("the broker holds %d requests and %d grants for session %s, want one each: the session took what it had rather than asking again", requests, grants, session)
				}
				if left := readCarryState(t, svc, old.ID); !left.Ended || left.Dormant || left.LiveGrants != 0 {
					t.Fatalf("the box the session left is %+v, want it ended, no longer dormant and holding nothing", left)
				}
			})
		}
	}
}

func TestAPendingRequestFiledBeforeTheMoveIsStillPendingUnderTheNewEnrollment(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	issuer, key := withPodVerifier(t, svc)
	cred, old := carryEnrollment(t, svc, issuer, key, "session", "asked-before-the-move")
	request := insertPendingRequest(t, svc, old.ID)

	if err := svc.Revoke(ctx, cred, old.ID.String(), "launcher"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	_, moved := movedTo(t, svc, issuer, key, "session", "asked-before-the-move", "asked-before-the-move-2")

	state, decidedBy, cancellations, event := requestState(t, svc, request)
	if state != "pending" || decidedBy != "" || cancellations != 0 || event != "" {
		t.Fatalf("the request is %s, decided by %q, with %d cancellations and the record event %q; want it still pending and undecided",
			state, decidedBy, cancellations, event)
	}
	var holder uuid.UUID
	if err := svc.Store.Pool.QueryRow(ctx, `select enrollment_id from requests where id=$1`, request).Scan(&holder); err != nil {
		t.Fatalf("read the request's enrollment: %v", err)
	}
	if holder != moved.ID {
		t.Fatalf("the pending request hangs off enrollment %s, want the moved session's %s", holder, moved.ID)
	}
}

func TestTheWithheldNamesMoveAndANameBothRowsHoldIsKeptOnce(t *testing.T) {
	svc := newService(t)
	issuer, key := withPodVerifier(t, svc)
	session := "withholds-move"
	_, firstEnrollment := carryEnrollment(t, svc, issuer, key, "session", session)
	_, secondEnrollment := movedTo(t, svc, issuer, key, "session", session, session+"-2")
	withholdSecret(t, svc, firstEnrollment.ID, "SHARED_KEY")
	withholdSecret(t, svc, firstEnrollment.ID, "FIRST_KEY")
	withholdSecret(t, svc, secondEnrollment.ID, "SHARED_KEY")
	withholdSecret(t, svc, secondEnrollment.ID, "SECOND_KEY")

	_, third := movedTo(t, svc, issuer, key, "session", session, session+"-3")
	want := []string{"FIRST_KEY", "SECOND_KEY", "SHARED_KEY"}
	if got := withheldNames(t, svc, third.ID); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("the moved session's withheld names = %v, want %v: every name follows the session and the one both boxes held is kept once", got, want)
	}
	for _, left := range []Enrollment{firstEnrollment, secondEnrollment} {
		if got := withheldNames(t, svc, left.ID); len(got) != 0 {
			t.Fatalf("enrollment %s still withholds %v, want nothing: every row it held moved", left.ID, got)
		}
	}
}

func TestAWithholdMadeBeforeTheMoveSurvivesABoxThatEndedHoldingNothingElse(t *testing.T) {
	svc := newService(t)
	issuer, key := withPodVerifier(t, svc)
	for _, kind := range carryKinds {
		for _, end := range endsOfTheBox() {
			t.Run(kind+", "+end.name, func(t *testing.T) {
				session := "withhold-alone-" + kind + "-" + uuid.NewString()[:8]
				cred, old := carryEnrollment(t, svc, issuer, key, kind, session)
				withholdSecret(t, svc, old.ID, "AUTO_TOKEN")

				end.end(t, svc, cred, old)
				if left := readCarryState(t, svc, old.ID); !left.Ended || left.Dormant {
					t.Fatalf("after %s the %s enrollment is %+v, want it ended and not dormant: it holds no grant and no pending request, so its end is terminal — which is the state the withhold has to survive",
						end.name, kind, left)
				}

				_, moved := movedTo(t, svc, issuer, key, kind, session, session+"-2")
				if got := withheldNames(t, svc, moved.ID); len(got) != 1 || got[0] != "AUTO_TOKEN" {
					t.Fatalf("after %s the %s enrollment the session moved to withholds %v, want [AUTO_TOKEN]: the operator took that name back from the session, and a new box does not give it back",
						end.name, kind, got)
				}
				if got := withheldNames(t, svc, old.ID); len(got) != 0 {
					t.Fatalf("after %s the ended %s enrollment still withholds %v, want nothing: every withheld row moves to the enrollment the session proves now",
						end.name, kind, got)
				}
			})
		}
	}
}

func TestTheAdoptionTrailNamesBothEnrollments(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	issuer, key := withPodVerifier(t, svc)
	session := "two-grants-move"
	cred, old := carryEnrollment(t, svc, issuer, key, "session", session)
	grants := []uuid.UUID{insertLiveGrant(t, svc, old.ID), insertLiveGrant(t, svc, old.ID)}
	if err := svc.Revoke(ctx, cred, old.ID.String(), "launcher"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	_, moved := movedTo(t, svc, issuer, key, "session", session, session+"-2")

	if rows := auditRows(t, svc, moved.ID, "enrollment.adopted"); rows != 1 {
		t.Fatalf("the moved session has %d enrollment.adopted rows, want one per predecessor it took from", rows)
	}
	var from, to string
	var moveCount int64
	if err := svc.Store.Pool.QueryRow(ctx, `select detail->>'from', detail->>'to', (detail->>'grants')::bigint
		from audit where kind='enrollment.adopted' and enrollment_id=$1`, moved.ID).Scan(&from, &to, &moveCount); err != nil {
		t.Fatalf("read the enrollment.adopted row: %v", err)
	}
	if from != old.ID.String() || to != moved.ID.String() || moveCount != int64(len(grants)) {
		t.Fatalf("the adoption is recorded from %s to %s over %d grants, want from %s to %s over %d",
			from, to, moveCount, old.ID, moved.ID, len(grants))
	}
	if rows := auditRows(t, svc, moved.ID, "grant.moved"); rows != len(grants) {
		t.Fatalf("the trail has %d grant.moved rows, want one per grant (%d)", rows, len(grants))
	}
	for _, grant := range grants {
		var named string
		if err := svc.Store.Pool.QueryRow(ctx, `select detail->>'from' from audit where kind='grant.moved' and grant_id=$1 and enrollment_id=$2`,
			grant, moved.ID).Scan(&named); err != nil {
			t.Fatalf("read the grant.moved row of %s: %v", grant, err)
		}
		if named != old.ID.String() {
			t.Fatalf("grant %s is recorded as moved from %s, want the box it was approved on, %s", grant, named, old.ID)
		}
	}
}

func TestNothingIsAdoptedForAnEmptySessionID(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")
	for _, name := range []*string{nil, str("")} {
		t.Run("session id "+sessionIDName(name), func(t *testing.T) {
			runtime := "box-" + sessionIDName(name)
			first, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: runtime + "-1", Thumbprint: "tp-" + runtime + "-1", SessionID: name})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			grant := insertLiveGrant(t, svc, first.ID)
			if err := svc.Revoke(ctx, cred, first.ID.String(), "launcher"); err != nil {
				t.Fatalf("Revoke: %v", err)
			}
			if left := readCarryState(t, svc, first.ID); left.Dormant || left.LiveGrants != 0 {
				t.Fatalf("ending an enrollment that names no session left %+v, want its grant revoked and no dormancy", left)
			}

			second, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: runtime + "-2", Thumbprint: "tp-" + runtime + "-2", SessionID: name})
			if err != nil {
				t.Fatalf("Create again: %v", err)
			}
			if got := carryPrincipalOf(t, svc, second.ID); got != "" {
				t.Fatalf("an enrollment naming no session records the principal %q, want none", got)
			}
			if holder := grantHolder(t, svc, grant); holder != first.ID {
				t.Fatalf("grant %s moved to %s, want it left on %s: an enrollment that names no session adopts nothing", grant, holder, first.ID)
			}
			if rows := auditRows(t, svc, second.ID, "enrollment.adopted"); rows != 0 {
				t.Fatalf("the second enrollment has %d enrollment.adopted rows, want none", rows)
			}
		})
	}
}

func TestAnAdoptedPredecessorIsNoLongerDormantSoTheCarrySweepTakesNothing(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	issuer, key := withPodVerifier(t, svc)
	session := "swept-after-the-move"
	cred, old := carryEnrollment(t, svc, issuer, key, "session", session)
	grant := insertLiveGrant(t, svc, old.ID)
	request := insertPendingRequest(t, svc, old.ID)
	if err := svc.Revoke(ctx, cred, old.ID.String(), "launcher"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	_, moved := movedTo(t, svc, issuer, key, "session", session, session+"-2")
	ended, err := svc.EndCarried(ctx)
	if err != nil {
		t.Fatalf("EndCarried: %v", err)
	}
	if len(ended) != 0 {
		t.Fatalf("the carry sweep ended %+v, want nothing: no enrollment is dormant once the session has taken what the box it left held", ended)
	}
	if took := readCarryState(t, svc, moved.ID); took.LiveGrants != 1 || took.Pending != 1 {
		t.Fatalf("the moved session holds %+v after the sweep, want its grant live and its request pending", took)
	}
	if holder := grantHolder(t, svc, grant); holder != moved.ID {
		t.Fatalf("grant %s hangs off %s after the sweep, want the moved session's %s", grant, holder, moved.ID)
	}
	if state, _, _, _ := requestState(t, svc, request); state != "pending" {
		t.Fatalf("the request is %s after the sweep, want it still pending", state)
	}
}

func sessionIDName(name *string) string {
	if name == nil {
		return "none"
	}
	return "empty"
}
