package oauth

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// PathSettings is how the provider asks for the stored mail paths of sessions
// (internal/cipher/sessionpath). The zero value asks for none: no token names a path, and an
// introspection that asks for one is answered that it is unknown.
type PathSettings struct {
	// Tell is asked for each token that the exchange gives a session and that an actor's binding
	// renews, once the token is stored: it stores what the session's program can run and who stands
	// behind the session. Its error never fails the token request.
	Tell func(context.Context, sessionpath.TokenRequest) (sessionpath.Told, error)
	// Stored answers a session's path as it is stored now: a sessionpath.Path,
	// sessionpath.StoredNone or sessionpath.StoredUnknown.
	Stored func(ctx context.Context, session string) (string, error)
	// Offers reports whether the stack offers sessionpath.Native to a session; nil offers it to none.
	Offers func(session string) bool
	// Install is one line with the versions of the programs that can run sessionpath.Native.
	Install string
}

// pathReadLimit is how long a token request or an introspection waits for a path before it goes on
// without one.
const pathReadLimit = time.Second

// tellPath asks for the path of the session that response's token was given to and writes the answer
// onto the token and, for an actor and a program that knows the fields, onto response.
//
// It runs once the token's transaction has committed. The question stores what the program can run
// and who stands behind the session, so a request that is refused, as one for a name that another
// identity holds, must not reach it; and a table of paths that does not answer must hold none of the
// provider's connections, which every introspection needs.
//
// It fails the token request in one case: the claims of a token whose program knows the fields, or is
// an actor's, cannot be written. The hub takes a token that names no path for one of a program that can
// run sessionpath.Legacy alone, and stores that path for a new session, so such a token would guess it.
func (p *Provider) tellPath(ctx context.Context, request oauth2.AccessRequester, response oauth2.AccessResponder, actor bool) error {
	if p.paths.Tell == nil {
		return nil
	}
	session := request.GetSession().(*oauthstore.ExchangeSession)
	claims, err := session.Claims()
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	form := request.GetRequestForm()
	answered := actor || form.Has(oauthwire.FormPaths)
	asked := sessionpath.TokenRequest{
		Session: claims.Session, Holder: sessionpath.HolderOf(claims.Person, claims.Service),
		Programs: programPaths(form), Replaces: replacedSessions(form), Actor: actor,
	}
	read, cancel := projectaccess.ReadContext(ctx, pathReadLimit, exchangeReadReserve)
	told, err := p.paths.Tell(read, asked)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("broker: a token request could not be told its session's mail path", "session", claims.Session, "error", err)
		}
		told = sessionpath.Told{Problem: sessionpath.TryAgain}
	}
	if told.Problem == sessionpath.TryAgain && !answered {
		told = sessionpath.Told{}
	}
	if told == (sessionpath.Told{}) && asked.Programs == nil {
		return nil
	}
	claims.Path, claims.PathProblem = string(told.Path), string(told.Problem)
	for _, path := range asked.Programs {
		claims.Programs = append(claims.Programs, string(path))
	}
	session.SetClaims(claims)
	err = p.store.SetAccessTokenClaims(ctx, p.strategy.AccessTokenSignature(ctx, response.GetAccessToken()), request)
	if err != nil && answered {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if err != nil {
		slog.Error("broker: a token could not be given its session's mail path", "session", claims.Session, "error", err)
	}
	if answered && told.Path != "" {
		response.SetExtra(oauthwire.ExtraPath, string(told.Path))
	}
	if answered && told.Problem != "" {
		response.SetExtra(oauthwire.ExtraPathProblem, string(told.Problem))
	}
	return nil
}

// programPaths is what a token request says that its session's program can run: nil where it does
// not say, and sessionpath.Legacy alone where it names no path that this release knows.
func programPaths(form url.Values) []sessionpath.Path {
	if !form.Has(oauthwire.FormPaths) {
		return nil
	}
	words := strings.Fields(form.Get(oauthwire.FormPaths))
	var known []sessionpath.Path
	for _, path := range []sessionpath.Path{sessionpath.Legacy, sessionpath.Native} {
		if slices.Contains(words, string(path)) {
			known = append(known, path)
		}
	}
	if known == nil {
		return []sessionpath.Path{sessionpath.Legacy}
	}
	return known
}

// replacedSessions is the newest sessions that a token request says its session replaces, no more
// than sessionpath.ReplacesLimit of them. A name that no session can have is passed over.
func replacedSessions(form url.Values) []string {
	var names []string
	for name := range strings.FieldsSeq(form.Get(oauthwire.FormReplaces)) {
		if len(names) == sessionpath.ReplacesLimit {
			break
		}
		if exchange.ValidStoredSession(name) {
			names = append(names, name)
		}
	}
	return names
}

// IntrospectStoredPathAs is IntrospectAs with the path of the token's session as it is stored now,
// whatever the token was told, and why the hub gives the session's program no mail with this token
// now (oauthwire.Introspection.StoredPath, PathProblem and PathInstall).
func (p *Provider) IntrospectStoredPathAs(ctx context.Context, token string, reader identity.Account) (oauthwire.Introspection, error) {
	return p.introspectAs(ctx, token, reader, true)
}

func (p *Provider) withStoredPath(ctx context.Context, answer oauthwire.Introspection) oauthwire.Introspection {
	if answer.Session == "" {
		return answer
	}
	answer.StoredPath = p.storedPath(ctx, answer.Session)
	answer.PathProblem = string(p.pathProblem(answer))
	if answer.PathProblem == string(sessionpath.ProgramTooOld) {
		answer.PathInstall = p.paths.Install
	}
	return answer
}

func (p *Provider) storedPath(ctx context.Context, session string) string {
	if p.paths.Stored == nil {
		return sessionpath.StoredUnknown
	}
	read, cancel := projectaccess.ReadContext(ctx, pathReadLimit, exchangeReadReserve)
	defer cancel()
	stored, err := p.paths.Stored(read, session)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("broker: an introspection could not read its session's mail path", "session", session, "error", err)
		}
		return sessionpath.StoredUnknown
	}
	return stored
}

// pathProblem is why the hub gives the program of answer's session no mail with its token, judged as
// the sign-in judges it (sessionpath.Store.Admit) by the path answer.StoredPath. It is "" where the hub
// gives it its mail, where the hub takes the token for no session's credential
// (ciphertoken.SessionCaller), and where the token names the path as it was before a change, which a
// new token cures.
func (p *Provider) pathProblem(answer oauthwire.Introspection) sessionpath.Problem {
	if _, err := ciphertoken.SessionCaller(answer); err != nil {
		return ""
	}
	const legacy, native = string(sessionpath.Legacy), string(sessionpath.Native)
	told, actor := answer.Path, answer.ActorUID != ""
	switch {
	case answer.StoredPath == sessionpath.StoredUnknown || told.Problem == string(sessionpath.TryAgain):
		return sessionpath.TryAgain
	case answer.StoredPath == native && !actor && (told.Path == "" || told.Path == native && !slices.Contains(told.Programs, native)):
		return sessionpath.ProgramTooOld
	case answer.StoredPath == legacy && actor && told.Path == native && p.paths.Offers != nil && p.paths.Offers(answer.Session):
		return sessionpath.NotMoved
	}
	return ""
}

// registrationRecord spells the id of session's registration for the pod or the pane's machine that
// holder names: the primary key of its row, as a JSON list, so no two registrations are spelled alike.
func registrationRecord(kind, holder, session string) string {
	record, _ := json.Marshal([]string{kind, holder, session})
	return string(record)
}
