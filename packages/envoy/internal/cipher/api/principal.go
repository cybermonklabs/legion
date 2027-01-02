package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"

// Principal is who an authenticated request comes from, normalized once from the credential its
// route's adapter proved (caller.principal): its kind, the answer record's caller class
// (answer.Caller*), the subject the credential verified, the enrollment a session's proof names,
// the service and person it acts as, the actual session it recorded, and its projects. A public
// route's is the public kind, explicitly, and a route of the approval page reached with no live
// sign-in is unauthenticated.
//
// The answer recorder consumes this value (record). A session route's handler is handed the
// session principal this is normalized from (caller.session, requests.Machine.ProvedSession), on
// which the request machine decides a request and writes its request.created audit row without
// normalizing the enrollment again; the machine still reads and locks the live enrollment and
// credential before writing a request. Independent approval and release decisions authorize
// afresh.
type Principal struct {
	// Kind is the caller class the answer's record names (answer.Caller*).
	Kind string
	// Subject is the identity the credential verified: the launcher credential's id, the
	// enrollment's id, the verified account of a listed caller or of a service's, the
	// operator's or a hold reader's token, the edge listener's account, or the signed-in
	// person's login.
	Subject string
	// Enrollment is the enrollment a session's proof names, "" for every other kind.
	Enrollment string
	// Service is the service the caller acts as: a launcher credential's, a session's (as the
	// policy reads it), a listed caller's name, a service login's, "operator", "session-move" or
	// "hold-reader".
	Service string
	// Person is the person the caller acts for: a launcher credential's operator, a session's
	// person as the policy reads it, or the signed-in person.
	Person string
	// Session is the Envoy session a session's enrollment recorded, never the enrollment's id;
	// "" for one that names none and for every other kind.
	Session string
	// Projects are the projects a session named, or an edge listener's entry may ask about.
	Projects []string
	// recorded is the identity the answer's record has always named this kind by.
	recorded string
}

// record is the caller class and identity the answer's record names for p
// (answer.Recorder.NoteCaller), each kind's identity as the record has always spelled it.
func (p Principal) record() (class, id string) { return p.Kind, p.recorded }

// principal is c normalized as an adapter of auth proves it: the one place each adapter's caller
// becomes a Principal. A session's is the session its proof's verification read
// (sessionCaller, requests.Machine.ProvedSession), and its Session is that read's session, never
// the enrollment's id.
func (c caller) principal(auth routeAuth) Principal {
	switch auth {
	case authLauncher:
		id := c.launcher.ID.String()
		return Principal{Kind: answer.CallerLauncher, Subject: id, Person: derefOr(c.launcher.Operator, ""),
			Service: derefOr(c.launcher.Service, ""), recorded: id}
	case authProof, authRenewProof:
		return Principal{Kind: answer.CallerSession, Subject: c.enrollment, Enrollment: c.enrollment,
			Service: c.session.Service, Person: c.session.Person, Session: c.session.Session,
			Projects: c.session.Projects, recorded: c.enrollment}
	case authAccount:
		return Principal{Kind: answer.CallerAccount, Subject: c.proved.Address, Service: c.account.Name, recorded: c.account.Name}
	case authService:
		return Principal{Kind: answer.CallerService, Subject: c.service.Subject, Service: c.service.Service, Person: c.service.Person,
			recorded: serviceIdentity(c.service)}
	case authOperator:
		return Principal{Kind: answer.CallerService, Subject: c.operator, Service: "operator", recorded: "operator@" + c.operator}
	case authSessionMove:
		service := "session-move"
		if c.path.operator {
			service = "operator"
		}
		return Principal{Kind: answer.CallerService, Subject: c.path.account, Service: service, recorded: service + "@" + c.path.account}
	case authHoldRead:
		if c.holdReader != "" {
			return Principal{Kind: answer.CallerService, Subject: c.holdReader, Service: "hold-reader",
				recorded: "hold-reader@" + c.holdReader}
		}
		return Principal{Kind: answer.CallerService, Subject: c.operator, Service: "operator", recorded: "operator@" + c.operator}
	case authAccountOrOperator:
		if c.operator != "" {
			return c.principal(authOperator)
		}
		return c.principal(authAccount)
	case authEdgeListener:
		return Principal{Kind: answer.CallerEdgeListener, Subject: c.edge.Account.Address, Projects: c.edge.Projects,
			recorded: c.edge.Account.Address}
	case authSignIn:
		if c.signIn.Login == "" {
			return Principal{Kind: answer.CallerUnauthenticated}
		}
		return Principal{Kind: answer.CallerSignIn, Subject: c.signIn.Login, Person: c.signIn.Login, recorded: c.signIn.Login}
	}
	return Principal{Kind: answer.CallerPublic}
}
