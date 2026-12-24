package enroll

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

const carriedWindow = 12 * time.Hour

func carriedDaemons(t *testing.T) (*Service, func(cred Credential, session, podUID string) Enrollment, Credential, Credential) {
	t.Helper()
	svc, enrol, _, acme, globex := carriedDaemonsEnrollingAs(t)
	return svc, enrol, acme, globex
}

func carriedDaemonsEnrollingAs(t *testing.T) (*Service, func(cred Credential, session, podUID string) Enrollment,
	func(cred Credential, account, session, podUID string) Enrollment, Credential, Credential) {
	t.Helper()
	svc, issuer, key, acme, globex := twoDaemons(t)
	svc.Carry = carriedWindow
	enrol := func(cred Credential, session, podUID string) Enrollment {
		t.Helper()
		return enrolPod(t, svc, issuer, key, cred, session, podUID)
	}
	pods := podRig{svc: svc, issuer: issuer, key: key}
	enrolAs := func(cred Credential, account, session, podUID string) Enrollment {
		t.Helper()
		enr, err := pods.enrollSession(t, cred, account, podUID, session)
		if err != nil {
			t.Fatalf("enrol pod %s of %s under %s: %v", podUID, account, session, err)
		}
		return enr
	}
	return svc, enrol, enrolAs, acme, globex
}

func askCarried(t *testing.T, svc *Service, cred Credential, sessions ...string) []CarriedEnrollment {
	t.Helper()
	got, err := svc.Carried(context.Background(), cred, sessions)
	if err != nil {
		t.Fatalf("Carried(%v): %v", sessions, err)
	}
	if got == nil {
		t.Fatalf("Carried(%v) answered nil, want a list, empty when nothing carries", sessions)
	}
	return got
}

func leaseEnd(t *testing.T, svc *Service, id uuid.UUID) time.Time {
	t.Helper()
	var at time.Time
	if err := svc.Store.Pool.QueryRow(context.Background(), `select lease_expires_at from enrollments where id=$1`, id).Scan(&at); err != nil {
		t.Fatalf("read the lease of %s: %v", id, err)
	}
	return at
}

func carryWindowEnd(t *testing.T, svc *Service, id uuid.UUID) time.Time {
	t.Helper()
	var since *time.Time
	if err := svc.Store.Pool.QueryRow(context.Background(), `select dormant_since from enrollments where id=$1`, id).Scan(&since); err != nil {
		t.Fatalf("read the dormancy of %s: %v", id, err)
	}
	if since == nil {
		t.Fatalf("enrollment %s is not dormant", id)
	}
	return since.Add(carriedWindow)
}

func describeCarried(rows []CarriedEnrollment) string {
	parts := make([]string, len(rows))
	for i, r := range rows {
		parts[i] = fmt.Sprintf("{%s %s %s ends %s}", r.SessionID, r.EnrollmentID, r.State, r.EndsAt.UTC().Format(time.RFC3339Nano))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func wantCarried(t *testing.T, what string, got []CarriedEnrollment, want ...CarriedEnrollment) {
	t.Helper()
	same := len(got) == len(want)
	for i := 0; same && i < len(got); i++ {
		g, w := got[i], want[i]
		same = g.SessionID == w.SessionID && g.EnrollmentID == w.EnrollmentID && g.State == w.State && g.EndsAt.Equal(w.EndsAt)
	}
	if !same {
		t.Fatalf("%s: Carried answered %s, want %s", what, describeCarried(got), describeCarried(want))
	}
}

func TestCarriedAnswersADaemonsOwnPodEnrollments(t *testing.T) {
	t.Parallel()
	const session = "ses_acme"
	t.Run("a live row holding a grant is answered live with its lease end", func(t *testing.T) {
		t.Parallel()
		svc, enrol, acme, _ := carriedDaemons(t)
		row := enrol(acme, session, "acme-pod-1")
		insertLiveGrant(t, svc, row.ID)
		wantCarried(t, "a live row holding a grant", askCarried(t, svc, acme, session),
			CarriedEnrollment{SessionID: session, EnrollmentID: row.ID, State: "live", EndsAt: leaseEnd(t, svc, row.ID)})
	})
	t.Run("a live row holding nothing is answered live", func(t *testing.T) {
		t.Parallel()
		svc, enrol, acme, _ := carriedDaemons(t)
		row := enrol(acme, session, "acme-pod-1")
		if held := readCarryState(t, svc, row.ID); held.LiveGrants != 0 || held.Pending != 0 {
			t.Fatalf("the fresh row holds %+v, want nothing", held)
		}
		wantCarried(t, "a live row holding nothing", askCarried(t, svc, acme, session),
			CarriedEnrollment{SessionID: session, EnrollmentID: row.ID, State: "live", EndsAt: leaseEnd(t, svc, row.ID)})
	})
	t.Run("a dormant row holding a live grant is answered dormant with its carry window end", func(t *testing.T) {
		t.Parallel()
		svc, enrol, acme, _ := carriedDaemons(t)
		row := enrol(acme, session, "acme-pod-1")
		insertLiveGrant(t, svc, row.ID)
		endLeavingDormant(t, svc, acme, row)
		wantCarried(t, "a dormant row holding a grant", askCarried(t, svc, acme, session),
			CarriedEnrollment{SessionID: session, EnrollmentID: row.ID, State: "dormant", EndsAt: carryWindowEnd(t, svc, row.ID)})
	})
	t.Run("a dormant row holding only a pending request is answered dormant", func(t *testing.T) {
		t.Parallel()
		svc, enrol, acme, _ := carriedDaemons(t)
		row := enrol(acme, session, "acme-pod-1")
		insertPendingRequest(t, svc, row.ID)
		if err := svc.Revoke(context.Background(), acme, row.ID.String(), "launcher"); err != nil {
			t.Fatalf("revoke %s: %v", row.ID, err)
		}
		if left := readCarryState(t, svc, row.ID); !left.Dormant || left.LiveGrants != 0 || left.Pending != 1 {
			t.Fatalf("the end left %+v, want it dormant, holding its one pending request and no grant", left)
		}
		wantCarried(t, "a dormant row holding only a pending request", askCarried(t, svc, acme, session),
			CarriedEnrollment{SessionID: session, EnrollmentID: row.ID, State: "dormant", EndsAt: carryWindowEnd(t, svc, row.ID)})
	})
	t.Run("a row an older broker replica wrote under the account alone is answered", func(t *testing.T) {
		t.Parallel()
		svc, enrol, acme, _ := carriedDaemons(t)
		row := enrol(acme, session, "acme-pod-1")
		spellAccountAlone(t, svc, row.ID)
		wantCarried(t, "a legacy row of the daemon's own login", askCarried(t, svc, acme, session),
			CarriedEnrollment{SessionID: session, EnrollmentID: row.ID, State: "live", EndsAt: leaseEnd(t, svc, row.ID)})
	})
}

func TestCarriedLeavesOutARowThatCanHandNothingOn(t *testing.T) {
	t.Parallel()
	const session = "ses_acme"
	t.Run("a row ended for good", func(t *testing.T) {
		t.Parallel()
		svc, enrol, acme, _ := carriedDaemons(t)
		row := enrol(acme, session, "acme-pod-1")
		if err := svc.Revoke(context.Background(), acme, row.ID.String(), "launcher"); err != nil {
			t.Fatalf("revoke %s: %v", row.ID, err)
		}
		if left := readCarryState(t, svc, row.ID); !left.Ended || left.Dormant {
			t.Fatalf("the end left %+v, want it ended for good", left)
		}
		wantCarried(t, "a row ended for good", askCarried(t, svc, acme, session))
	})
	t.Run("a dormant row whose grant was revoked since", func(t *testing.T) {
		t.Parallel()
		svc, enrol, acme, _ := carriedDaemons(t)
		row := enrol(acme, session, "acme-pod-1")
		grant := insertLiveGrant(t, svc, row.ID)
		endLeavingDormant(t, svc, acme, row)
		if _, err := svc.Store.Pool.Exec(context.Background(), `update grants set revoked_at=now(), revoked_by='human:ada@example.com' where id=$1`, grant); err != nil {
			t.Fatalf("revoke grant %s: %v", grant, err)
		}
		if left := readCarryState(t, svc, row.ID); !left.Dormant || left.LiveGrants != 0 {
			t.Fatalf("the row is %+v, want it dormant and holding no live grant", left)
		}
		wantCarried(t, "a dormant row holding nothing", askCarried(t, svc, acme, session))
	})
	t.Run("a dormant row the carry sweep ended", func(t *testing.T) {
		t.Parallel()
		svc, enrol, acme, _ := carriedDaemons(t)
		row := enrol(acme, session, "acme-pod-1")
		insertLiveGrant(t, svc, row.ID)
		endLeavingDormant(t, svc, acme, row)
		backdateDormancy(t, svc, row.ID, carriedWindow+time.Minute)
		if ended, err := svc.EndCarried(context.Background()); err != nil || len(ended) != 1 {
			t.Fatalf("EndCarried = %+v, %v, want the one dormant row ended", ended, err)
		}
		wantCarried(t, "a row the carry sweep ended", askCarried(t, svc, acme, session))
	})
}

func TestCarriedAnswersNoOtherDaemonsEnrollment(t *testing.T) {
	t.Parallel()
	for _, spelling := range []struct {
		name   string
		legacy bool
	}{
		{"rows of this broker", false},
		{"rows an older broker replica wrote under the account alone", true},
	} {
		t.Run(spelling.name, func(t *testing.T) {
			t.Parallel()
			svc, enrol, acme, globex := carriedDaemons(t)
			const session = "ses_shared"
			globexRow := enrol(globex, session, "globex-pod-1")
			insertLiveGrant(t, svc, globexRow.ID)
			if spelling.legacy {
				spellAccountAlone(t, svc, globexRow.ID)
			}
			wantCarried(t, "ACME asking while only GLOBEX's pod names the session", askCarried(t, svc, acme, session))

			acmeRow := enrol(acme, session, "acme-pod-1")
			if spelling.legacy {
				spellAccountAlone(t, svc, acmeRow.ID)
			}
			wantCarried(t, "ACME asking once both daemons' pods name the session", askCarried(t, svc, acme, session),
				CarriedEnrollment{SessionID: session, EnrollmentID: acmeRow.ID, State: "live", EndsAt: leaseEnd(t, svc, acmeRow.ID)})
			wantCarried(t, "GLOBEX asking once both daemons' pods name the session", askCarried(t, svc, globex, session),
				CarriedEnrollment{SessionID: session, EnrollmentID: globexRow.ID, State: "live", EndsAt: leaseEnd(t, svc, globexRow.ID)})
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestCarriedAnswersNoPersonsSessionOfTheSameID(t *testing.T) {
	svc, _, acme, _ := carriedDaemons(t)
	const session = "ses_person"
	person := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")
	row, err := svc.Create(context.Background(), person, Enrollment{Kind: "session", RuntimeID: "box-1", Thumbprint: "tp-box-1", SessionID: str(session)})
	if err != nil {
		t.Fatalf("enrol the person's session: %v", err)
	}
	insertLiveGrant(t, svc, row.ID)
	wantCarried(t, "a person's session of the same id", askCarried(t, svc, acme, session))
}

func TestCarriedSortsItsAnswerAndAnswersAnIDOnce(t *testing.T) {
	svc, enrol, acme, _ := carriedDaemons(t)
	a1, a2 := enrol(acme, "a-session", "acme-pod-a1"), enrol(acme, "a-session", "acme-pod-a2")
	z := enrol(acme, "Z-session", "acme-pod-z")
	if a2.ID.String() < a1.ID.String() {
		a1, a2 = a2, a1
	}
	live := func(session string, row Enrollment) CarriedEnrollment {
		return CarriedEnrollment{SessionID: session, EnrollmentID: row.ID, State: "live", EndsAt: leaseEnd(t, svc, row.ID)}
	}
	wantCarried(t, "three rows of two sessions, one named twice", askCarried(t, svc, acme, "a-session", "nobody", "Z-session", "a-session"),
		live("Z-session", z), live("a-session", a1), live("a-session", a2))
}

func TestCarriedAnswersAReplacedDaemonPodItsPredecessorsRows(t *testing.T) {
	svc, enrol, _, _ := carriedDaemons(t)
	rig := podRig{svc: svc}
	first, second := rig.login(t, acmeDaemonAccount, "daemon-pod-1"), rig.login(t, acmeDaemonAccount, "daemon-pod-2")
	if first.ID == second.ID {
		t.Fatalf("both daemon pods hold credential %s, want one each", first.ID)
	}
	const session = "ses_acme"
	row := enrol(first, session, "acme-pod-1")
	insertLiveGrant(t, svc, row.ID)
	endLeavingDormant(t, svc, first, row)
	wantCarried(t, "the replacing daemon pod asking", askCarried(t, svc, second, session),
		CarriedEnrollment{SessionID: session, EnrollmentID: row.ID, State: "dormant", EndsAt: carryWindowEnd(t, svc, row.ID)})
}

func TestCarriedRefusesALoginThatProvedNoAccount(t *testing.T) {
	svc, _, _, _ := carriedDaemons(t)
	for _, cred := range []Credential{
		mintCredential(t, svc, str("ada@example.com"), nil, "devbox"),
		mintCredential(t, svc, nil, str("legion-daemon"), "cluster.example"),
	} {
		if _, err := svc.Carried(context.Background(), cred, []string{"ses_acme"}); !errors.Is(err, ErrServiceLoginRequired) {
			t.Fatalf("Carried under credential %s (operator %v, service %v) = %v, want ErrServiceLoginRequired", cred.ID, cred.Operator, cred.Service, err)
		}
	}
}

func TestCarriedRefusesSessionIDsOutsideItsBounds(t *testing.T) {
	svc, _, acme, _ := carriedDaemons(t)
	many := func(n, size int) []string {
		ids := make([]string, n)
		for i := range ids {
			id := fmt.Sprintf("s%d-", i)
			ids[i] = id + strings.Repeat("x", size-len(id))
		}
		return ids
	}
	for _, c := range []struct {
		name string
		ids  []string
	}{
		{"no id", nil},
		{"4097 ids", many(4097, 10)},
		{"an empty id", []string{"ses_acme", ""}},
		{"an id of 256 bytes", []string{strings.Repeat("x", 256)}},
		{"an id holding a NUL", []string{"ses\x00acme"}},
		{"an id that is not UTF-8", []string{"ses\xffacme"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := svc.Carried(context.Background(), acme, c.ids); !errors.Is(err, ErrInvalidSessionIDs) {
				t.Fatalf("Carried(%s) = %v, want ErrInvalidSessionIDs", c.name, err)
			}
		})
	}
	t.Run("4096 ids of 255 bytes", func(t *testing.T) {
		wantCarried(t, "the largest question", askCarried(t, svc, acme, many(4096, 255)...))
	})
}

// If this test fails because it is brittle, delete it.
func TestAnEmptyCarriedAnswerHandsTheNextEnrolmentNothing(t *testing.T) {
	t.Parallel()
	const session = "ses_next"
	type rig struct {
		svc          *Service
		enrol        func(cred Credential, session, podUID string) Enrollment
		enrolAs      func(cred Credential, account, session, podUID string) Enrollment
		acme, globex Credential
	}
	pairedRow := func(t *testing.T, r rig, cred Credential, podUID string) Enrollment {
		t.Helper()
		r.svc.ServicesByAccount[pairedWorkerPodAccount] = "legion-daemon"
		row := r.enrolAs(cred, pairedWorkerPodAccount, session, podUID)
		insertLiveGrant(t, r.svc, row.ID)
		pairAccounts(t, r.svc, carryPodAccount, pairedWorkerPodAccount)
		return row
	}
	for _, c := range []struct {
		name  string
		row   func(t *testing.T, r rig) uuid.UUID
		moves bool
	}{
		{"ACME's live row holding a grant", func(t *testing.T, r rig) uuid.UUID {
			row := r.enrol(r.acme, session, "acme-pod-1")
			insertLiveGrant(t, r.svc, row.ID)
			return row.ID
		}, true},
		{"ACME's live row holding nothing", func(t *testing.T, r rig) uuid.UUID {
			return r.enrol(r.acme, session, "acme-pod-1").ID
		}, false},
		{"ACME's dormant row holding a live grant", func(t *testing.T, r rig) uuid.UUID {
			row := r.enrol(r.acme, session, "acme-pod-1")
			insertLiveGrant(t, r.svc, row.ID)
			endLeavingDormant(t, r.svc, r.acme, row)
			return row.ID
		}, true},
		{"ACME's dormant row holding only a pending request", func(t *testing.T, r rig) uuid.UUID {
			row := r.enrol(r.acme, session, "acme-pod-1")
			insertPendingRequest(t, r.svc, row.ID)
			if err := r.svc.Revoke(context.Background(), r.acme, row.ID.String(), "launcher"); err != nil {
				t.Fatalf("revoke %s: %v", row.ID, err)
			}
			return row.ID
		}, true},
		{"ACME's legacy row holding a grant", func(t *testing.T, r rig) uuid.UUID {
			row := r.enrol(r.acme, session, "acme-pod-1")
			insertLiveGrant(t, r.svc, row.ID)
			spellAccountAlone(t, r.svc, row.ID)
			return row.ID
		}, true},
		{"ACME's row ended for good", func(t *testing.T, r rig) uuid.UUID {
			row := r.enrol(r.acme, session, "acme-pod-1")
			if err := r.svc.Revoke(context.Background(), r.acme, row.ID.String(), "launcher"); err != nil {
				t.Fatalf("revoke %s: %v", row.ID, err)
			}
			return row.ID
		}, false},
		{"ACME's dormant row whose grant was revoked since", func(t *testing.T, r rig) uuid.UUID {
			row := r.enrol(r.acme, session, "acme-pod-1")
			grant := insertLiveGrant(t, r.svc, row.ID)
			endLeavingDormant(t, r.svc, r.acme, row)
			if _, err := r.svc.Store.Pool.Exec(context.Background(), `update grants set revoked_at=now(), revoked_by='human:ada@example.com' where id=$1`, grant); err != nil {
				t.Fatalf("revoke grant %s: %v", grant, err)
			}
			return row.ID
		}, false},
		{"ACME's dormant row the carry sweep ended", func(t *testing.T, r rig) uuid.UUID {
			row := r.enrol(r.acme, session, "acme-pod-1")
			insertLiveGrant(t, r.svc, row.ID)
			endLeavingDormant(t, r.svc, r.acme, row)
			backdateDormancy(t, r.svc, row.ID, carriedWindow+time.Minute)
			if _, err := r.svc.EndCarried(context.Background()); err != nil {
				t.Fatalf("EndCarried: %v", err)
			}
			return row.ID
		}, false},
		{"GLOBEX's live row holding a grant", func(t *testing.T, r rig) uuid.UUID {
			row := r.enrol(r.globex, session, "globex-pod-1")
			insertLiveGrant(t, r.svc, row.ID)
			return row.ID
		}, false},
		{"GLOBEX's legacy row holding a grant", func(t *testing.T, r rig) uuid.UUID {
			row := r.enrol(r.globex, session, "globex-pod-1")
			insertLiveGrant(t, r.svc, row.ID)
			spellAccountAlone(t, r.svc, row.ID)
			return row.ID
		}, false},
		{"ACME's dormant row of the paired account holding a live grant", func(t *testing.T, r rig) uuid.UUID {
			row := pairedRow(t, r, r.acme, "acme-pod-1")
			endLeavingDormant(t, r.svc, r.acme, row)
			return row.ID
		}, true},
		{"ACME's legacy row of the paired account holding a grant", func(t *testing.T, r rig) uuid.UUID {
			row := pairedRow(t, r, r.acme, "acme-pod-1")
			spellAccountAlone(t, r.svc, row.ID)
			return row.ID
		}, true},
		{"GLOBEX's live row of the paired account holding a grant", func(t *testing.T, r rig) uuid.UUID {
			return pairedRow(t, r, r.globex, "globex-pod-1").ID
		}, false},
		{"GLOBEX's legacy row of the paired account holding a grant", func(t *testing.T, r rig) uuid.UUID {
			row := pairedRow(t, r, r.globex, "globex-pod-1")
			spellAccountAlone(t, r.svc, row.ID)
			return row.ID
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			svc, enrol, enrolAs, acme, globex := carriedDaemonsEnrollingAs(t)
			id := c.row(t, rig{svc: svc, enrol: enrol, enrolAs: enrolAs, acme: acme, globex: globex})
			wantNextEnrolmentBound(t, svc, acme, session, id, func() Enrollment { return enrol(acme, session, "acme-pod-next") }, c.moves)
		})
	}
}

func TestAReplacedDaemonPodsNextEnrolmentTakesOnlyWhatCarriedAnswered(t *testing.T) {
	const session = "ses_next"
	svc, enrol, _, _ := carriedDaemons(t)
	rig := podRig{svc: svc}
	first, second := rig.login(t, acmeDaemonAccount, "daemon-pod-1"), rig.login(t, acmeDaemonAccount, "daemon-pod-2")
	if first.ID == second.ID {
		t.Fatalf("both daemon pods hold credential %s, want one each", first.ID)
	}
	row := enrol(first, session, "acme-pod-1")
	insertLiveGrant(t, svc, row.ID)
	endLeavingDormant(t, svc, first, row)
	wantNextEnrolmentBound(t, svc, second, session, row.ID, func() Enrollment { return enrol(second, session, "acme-pod-next") }, true)
}

func wantNextEnrolmentBound(t *testing.T, svc *Service, asker Credential, session string, row uuid.UUID, enrolNext func() Enrollment, moves bool) {
	t.Helper()
	answered := false
	for _, a := range askCarried(t, svc, asker, session) {
		answered = answered || a.EnrollmentID == row
	}
	before := readCarryState(t, svc, row)
	next := enrolNext()
	after, took := readCarryState(t, svc, row), readCarryState(t, svc, next.ID)
	moved := took.LiveGrants > 0 || took.Pending > 0 || after.LiveGrants < before.LiveGrants || after.Pending < before.Pending
	if moved && !answered {
		t.Fatalf("ACME's next enrolment of %s took %+v from %s (left %+v of %+v), which Carried did not answer: a daemon would have freed the id", session, took, row, after, before)
	}
	if moved != moves {
		t.Fatalf("ACME's next enrolment of %s took %+v from the row (left %+v of %+v); want a move %v", session, took, after, before, moves)
	}
}
