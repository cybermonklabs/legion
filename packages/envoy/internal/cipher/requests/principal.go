package requests

import (
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/proof"
)

// SessionPrincipal is an enrolled session as the broker acts on it, normalized from its
// enrollment's row and the settings the broker booted with: the enrollment the session's proof
// names, the Envoy session it recorded ("" for none, never the enrollment's id), the person it acts
// for and the service it asks as, both as the policy reads them (operatorOf, serviceOf), and the
// projects it named. The API's session routes normalize a session's verified proof into one from
// the row that proof's verification read (Machine.ProvedSession), and Create decides a request
// under the one it normalizes from the enrollment row it read before its transaction, whose row it
// then holds locked for share (lockLiveEnrollment): the policy's requester and the
// request.created audit row are made from that one value (requesterFor, Actor), so the person and
// service the audit row names are the ones the policy decided under.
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
}

// Actor is the stored actor of a row the session itself writes: the request.created and grant.used
// audit rows, a cancel's request row and a revoke's grants.revoked_by. Its spelling,
// session:<enrollment id>, is the stored form those rows have always held (sessionActor).
func (p SessionPrincipal) Actor() string { return sessionActor(p.Enrollment) }

// sessionActor is the one spelling of a session's stored actor: session: and its enrollment's id.
// The audit record's redesign is INFRA-7123's; until then this form stays as it is stored.
func sessionActor(enrollmentID string) string { return "session:" + enrollmentID }

// principalOf is e normalized as the policy reads it: the one place a session's person, service,
// session and projects are read off its enrollment row. Its Projects are e's own, which no
// caller writes; ProvedSession, whose value leaves the package, hands out a copy.
func (m *Machine) principalOf(e enrollmentRow) SessionPrincipal {
	return SessionPrincipal{
		Enrollment: e.ID, Session: e.SessionID, Person: deref(m.operatorOf(e)), Service: m.serviceOf(e),
		Projects: e.Projects,
	}
}

// ProvedSession is the session a verified session proof authenticates, normalized as the policy
// reads it (principalOf) from the enrollment row that proof's own verification read
// (proof.Subject.Enrollment, enroll.Service.Lookup), with a copy of its projects. It reads nothing
// itself: the person and the service come from the settings the broker booted with, applied at
// each call (operatorOf, serviceOf), so a broker started again with another BROKER_POD_OPERATORS
// or service setting applies it to the session's next request.
func (m *Machine) ProvedSession(subject proof.Subject) SessionPrincipal {
	row := subject.Enrollment
	return m.principalOf(enrollmentRow{ID: subject.EnrollmentID, Kind: row.Kind, Operator: row.Operator, Service: row.Service,
		Subject: row.Subject, SessionID: row.Session, Projects: slices.Clone(row.Projects)})
}
