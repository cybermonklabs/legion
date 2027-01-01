package requests

import (
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proof"
)

// SessionPrincipal is an enrolled session normalized at authentication from the enrollment row
// its proof verified and the serving broker's settings. Create decides a request on it and records
// it on the request.created audit row, beside the checks that read the live enrollment row, which
// Create's doc names. What of it a policy decides, Create reads again under the set it captures:
// its service always, and its person where that set is of another policy than authentication's
// (under). Each new request authenticates again, and independent approval and release
// decisions resolve their own current authority.
type SessionPrincipal struct {
	// Enrollment is the enrollment the session's proof names.
	Enrollment string
	// Session is the Envoy session the enrollment recorded, "" for one that names none.
	Session string
	// Person is the person the session acts for now (operatorOf), "" for none.
	Person string
	// Service is the service the session asks as now (serviceOf), "" for none.
	Service string
	// Projects are the Dispatch projects the enrollment named, sorted; empty for none.
	Projects []string
	// Kind, Issuer and Subject come from the enrollment whose key the session proved.
	Kind, Issuer, Subject string
	// under is the policy set Person and Service were read under, nil where nobody read them.
	under *policy.Set
}

// Actor is the stored actor of a row the session itself writes: the request.created and grant.used
// audit rows, a cancel's request row and a revoke's grants.revoked_by. Its spelling,
// session:<enrollment id>, is the stored form those rows have always held (sessionActor).
func (p SessionPrincipal) Actor() string { return sessionActor(p.Enrollment) }

// sessionActor is the one spelling of a session's stored actor: session: and its enrollment's id.
func sessionActor(enrollmentID string) string { return "session:" + enrollmentID }

// principalOf is e normalized as the policy reads it under set: the one place a session's person,
// service, session and projects are read off its enrollment row. Its Projects are e's own, which no
// caller writes; ProvedSession, whose value leaves the package, hands out a copy.
func (m *Machine) principalOf(set *policy.Set, e enrollmentRow) SessionPrincipal {
	principal := m.actingAs(set, e)
	principal.Service = m.serviceOf(set, e)
	return principal
}

// actingAs is principalOf without the session's service, for a reader of whom the session acts for
// under set and what it names alone.
func (m *Machine) actingAs(set *policy.Set, e enrollmentRow) SessionPrincipal {
	return SessionPrincipal{
		Enrollment: e.ID, Session: e.SessionID, Person: deref(m.operatorOf(set, e)), Projects: e.Projects,
		Kind: e.Kind, Issuer: deref(e.Issuer), Subject: deref(e.Subject), under: set,
	}
}

// ProvedSession is the session a verified session proof authenticates, normalized as the policy
// reads it (principalOf) from the enrollment row that proof's own verification read
// (proof.Subject.Enrollment, enroll.Service.Lookup), with a copy of its projects. It reads no row
// itself: the person comes from the settings the broker booted with, those the live policy applies
// (operatorOf, enroll.Service.PodOperator), and for a person's pod of a role namespace from a
// reading of its roster group (rosterOf); and the service from those settings and the live policy's
// service enrollers (serviceOf). So a broker started again with another BROKER_POD_OPERATORS or
// service setting, and one that switched to a policy with others, applies it to the session's next
// request. It asks no head: what decides on the principal reads it again under its own set (under).
func (m *Machine) ProvedSession(subject proof.Subject) SessionPrincipal {
	row := subject.Enrollment
	return m.principalOf(m.live(), enrollmentRow{ID: subject.EnrollmentID, Kind: row.Kind, Operator: row.Operator, Service: row.Service,
		Subject: row.Subject, Issuer: row.Issuer, SessionID: row.Session, Projects: slices.Clone(row.Projects)})
}
