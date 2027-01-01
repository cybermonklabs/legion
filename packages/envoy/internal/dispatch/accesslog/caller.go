package accesslog

import (
	"context"
	"strings"
)

type callerFacts struct {
	kind          string
	id            string
	credential    string
	tokenID       string
	actingSession string
	namedSession  string
	provedSession string
}

func (c callerFacts) lineFields() (kind, id, credential string) {
	if c.actingSession != "" {
		return KindSession, c.actingSession, c.kind + ":" + c.id
	}
	return c.kind, c.id, c.credential
}

func Note(ctx context.Context, kind, id string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	caller := &rec.caller
	switch {
	case kind == KindSession && caller.kind == KindSharedToken:
		caller.credential = KindSharedToken
	case kind == KindSession && (caller.kind == KindToken || caller.kind == KindService || caller.kind == KindBrokerToken):
		caller.credential = caller.kind + ":" + caller.id
	case kind != KindSession:
		caller.credential = ""
	}
	caller.kind, caller.id = kind, id
	caller.tokenID, caller.actingSession = "", ""
	rec.mu.Unlock()
}

// NoteToken is Note for a token credential whose own id keys the request's database-time charge
// (Shares) while the access line keeps kind and id: a personal token (KindToken, owner,
// agent_tokens.id or agent_read_tokens.id) or a Kubernetes service-account token (KindService,
// subject, verified jti else bound pod uid). An empty tokenID leaves the charge to the line's
// address. A later session note (Note with KindSession) promotes this credential to the line's
// credential field and charges the session, as after Note, and so does NoteActingSession, which
// leaves Caller's answer as it is.
func NoteToken(ctx context.Context, kind, id, tokenID string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.caller = callerFacts{kind: kind, id: id, tokenID: tokenID}
	rec.mu.Unlock()
}

// NoteBrokerToken is Note for a secrets-broker access token naming writer (person, service or
// results run), proved, the session the token proves (ciphertoken.Caller.Session), and session,
// the session its requests are charged to: proved, or for a delegated token the session that acts
// for that one (ciphertoken.Caller.ActingSession, core.BrokerTokenActor). When session is non-empty,
// the access line writes caller_kind=session caller=<session> credential=broker-token:<writer> and
// Shares charges the session, while Caller keeps returning (KindBrokerToken, writer) until a later
// Note replaces the caller (as core.Server.BearerSessionActor does on writes, and core.BrokerTokenActor
// for a Legion daemon's own token), so search_records keeps holding a broker token's search to the
// person it acts for, and a daemon's to its session. When session is empty, the line keeps
// caller_kind=broker-token caller=<writer> and Shares charges the line's address.
func NoteBrokerToken(ctx context.Context, writer, proved, session string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.caller = callerFacts{kind: KindBrokerToken, id: writer, actingSession: session, provedSession: proved}
	rec.mu.Unlock()
}

// NoteActingSession notes the session that a request names, in its session parameter or as its
// body's actor, where the server accepts that session for the request, or, for a repeat that a
// request's key answers, the session that the keyed layer stored with the key (ActingSession).
// It charges the request to that session in place of a personal token, a service-account token
// or the shared token.
// For a token that NoteToken noted, the access line writes caller_kind=session caller=<session>
// credential=<kind>:<id> (token:<owner> or service:<subject>) and Shares charges the session, while
// Caller keeps returning the token's kind and id, so a search record and a command run's origin
// keep the token's person. For the shared token it notes the session as Note(KindSession, session)
// does. A later Note replaces the caller, as it replaces any. On a request whose caller is no such
// credential (a person, a session, a broker token or no credential) it changes neither the line nor
// the charge; ActingSession reads from it whether a broker token's request names the session that
// the token proved.
func NoteActingSession(ctx context.Context, session string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.caller.namedSession = session
	switch rec.caller.kind {
	case KindToken, KindService:
		rec.caller.actingSession = session
	case KindSharedToken:
		rec.caller.credential = KindSharedToken
		rec.caller.kind, rec.caller.id = KindSession, session
		rec.caller.tokenID, rec.caller.actingSession = "", ""
	}
	rec.mu.Unlock()
}

// ActingSession is the session the request's line is charged to where the request itself names it:
// the one a personal or service-account token, or the shared token, acts for, as NoteActingSession
// or a Note of KindSession put it there, and the one a broker token proved, where NoteActingSession
// noted that the request names it as well. It is "" for a broker token's request that names no
// session, and for any other caller. It is cut as Shares cuts it (ClipID), since a
// request may name an id as long as its body. The keyed layer stores it with a request's key when
// the request commits a write and when its answer is stored. From then on, each answer of the key
// to a repeat whose content it has matched, sent with a personal token, a service-account token or
// the shared token, is charged to that session. Where the key holds none, or the repeat's body was
// not read, the repeat is charged as its own sender's request.
func ActingSession(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	kind, id, credential := rec.caller.lineFields()
	if kind != KindSession {
		return ""
	}
	switch credentialKind, _, _ := strings.Cut(credential, ":"); credentialKind {
	case KindToken, KindService, KindSharedToken:
		return ClipID(id)
	case KindBrokerToken:
		if rec.caller.namedSession == id {
			return ClipID(id)
		}
	}
	return ""
}

// ChargedSession is the session the request's line is charged to, cut as Shares cuts it (ClipID):
// the session a broker token proved, whether or not the request names it, or for a delegated token
// the session that acts for it, the one a token acts for (NoteActingSession), or the one a Note of
// KindSession named. It is "" for a line charged to no session, and for a context no request made.
// A search's record stores it beside its caller, which for a broker token is the person or the
// service that many sessions share (Caller), except for a delegated token, whose search the
// record holds to the session the token proved (ProvedSession).
func ChargedSession(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	kind, id, _ := rec.caller.lineFields()
	if kind != KindSession {
		return ""
	}
	return ClipID(id)
}

// ProvedSession is the session a broker token proved (ciphertoken.Caller.Session), cut as Shares
// cuts it (ClipID). For a delegated token it is the session the token acts for, where ChargedSession
// is the session that sends the request. It is "" for any other caller, also once a later Note
// replaces the broker token.
func ProvedSession(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.caller.kind != KindBrokerToken {
		return ""
	}
	return ClipID(rec.caller.provedSession)
}

// WithCaller is ctx for a request the server makes itself for a caller it already resolved, such
// as an agent's read of a route for its run's person (core's AgentListener.serveRead): that
// request's line names kind and id, and its database time is charged to them, as after Note,
// where a request no client sent would name no one and be charged to an empty address. A Note on
// the request replaces that caller, as the last resolution wins on any request.
func WithCaller(ctx context.Context, kind, id string) context.Context {
	return context.WithValue(ctx, startCallerKey{}, callerFacts{kind: kind, id: id})
}

// Caller is whom the authentication layer noted on ctx's request (Note, NoteToken,
// NoteBrokerToken): the kind and the id of the last noting, the id as it was noted, before the
// line masks and cuts it (shownID). A search's record reads it, so a broker token whose proved
// session was noted through NoteBrokerToken still reports (KindBrokerToken, writer) here, and a
// token whose acting session NoteActingSession noted still reports its own kind and id, until a
// later Note replaces the caller, keeping search_records' person-visibility rule intact while the
// access line and Shares name the session. For a Legion daemon's own token such a Note follows at
// once, so its search's record is its session's. A request nothing was noted on, a context no request
// made and one Detached masks answer KindAnonymous and "", which is what the line of a request
// nothing was noted on names.
func Caller(ctx context.Context) (kind, id string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return KindAnonymous, ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.caller.kind, rec.caller.id
}

// KeepCaller returns a function that puts back the caller ctx's request names now, with the session
// it is charged to. A check that resolves the request's credential again on the request's own line
// (core.CallerStillResolves) calls it after that resolution, which notes the credential alone and
// so drops the session the request named. Unlike Detached, it leaves the check's statements
// counted on the line. A write that runs again calls it before each run, so a session that only an
// earlier run accepted is neither charged nor stored with the request's key.
func KeepCaller(ctx context.Context) (restore func()) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return func() {}
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	kept := rec.caller
	return func() {
		rec.mu.Lock()
		rec.caller = kept
		rec.mu.Unlock()
	}
}
