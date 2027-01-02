package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// PathSettings is how the provider asks for the stored mail paths of sessions
// (internal/cipher/sessionpath). The zero value asks for none: no token names a path, and an
// introspection that asks for one is answered that it is unknown.
type PathSettings struct {
	// Tell is asked for each token that the exchange gives a session, once the token is stored: it
	// stores what the session's program can run and who stands behind the session. Its error never
	// fails the token request.
	Tell func(context.Context, sessionpath.TokenRequest) (sessionpath.Told, error)
	// Stored answers the path of a login's session as it is stored now, and why the hub gives the
	// session's program no mail with the login's token now.
	Stored func(context.Context, sessionpath.Login) (sessionpath.Standing, error)
	// Serves is Stored for a listener that is about to serve the login's session on
	// sessionpath.Legacy: it first stores or renews that path (sessionpath.Store.Serves).
	Serves func(context.Context, sessionpath.Login) (sessionpath.Standing, error)
	// Hub is the reader as which the hub's auth service introspects a token. A session whose entry binds
	// its tokens to other readers alone does not start on sessionpath.Native
	// (sessionpath.TokenRequest.AwayFromHub).
	Hub identity.Account
	// ListDiffers answers the parts in which a token's list of projects differs from the one that the
	// session's connections on sessionpath.Native hold now (sessionlist.Store.Differs).
	ListDiffers func(ctx context.Context, session string, list sessionlist.List) ([]string, error)
	// Install is one line with the versions of the programs that can run sessionpath.Native.
	Install string
	// OwnSends has the answer to a token that lets its session in on sessionpath.Native say that the session may
	// store its own messages (oauthwire.ExtraSends).
	OwnSends bool
}

const pathReadLimit = time.Second

func (p *Provider) tellPath(ctx context.Context, request oauth2.AccessRequester, response oauth2.AccessResponder) error {
	if p.paths.Tell == nil {
		return nil
	}
	session := request.GetSession().(*oauthstore.ExchangeSession)
	claims, err := session.Claims()
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	form := request.GetRequestForm()
	answered := form.Has(oauthwire.FormPaths)
	asked := sessionpath.TokenRequest{
		Session: claims.Session, Holder: sessionpath.HolderOf(claims.Person, claims.Service),
		Programs: programPaths(form), Replaces: replacedSessions(form),
		AwayFromHub: claims.Introspectors != nil && !slices.Contains(claims.Introspectors, introspectorName(p.paths.Hub)),
	}
	read, cancel := projectaccess.ReadContext(ctx, pathReadLimit, exchangeReadReserve)
	told, err := p.paths.Tell(read, asked)
	var differs []string
	if err == nil && answered && told.Path == sessionpath.Native && told.Problem == "" {
		list := sessionlist.List{Access: claims.ProjectScope, Projects: claims.Projects, Identity: asked.Holder}
		told.Problem, differs, err = p.listProblem(read, claims.Session, list)
	}
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("broker: a token request could not be told its session's mail path", append([]any{"session", claims.Session, "error", err, "pod_cluster_ms", answer.FromContext(ctx).PodClusterTime().Milliseconds()}, unreadFields(ctx, err)...)...)
		}
		told = sessionpath.Told{Problem: sessionpath.TryAgain}
	}
	if !answered {
		return nil
	}
	claims.Path, claims.PathProblem = string(told.Path), string(told.Problem)
	for _, path := range asked.Programs {
		claims.Programs = append(claims.Programs, string(path))
	}
	session.SetClaims(claims)
	if err := p.store.SetAccessTokenClaims(ctx, p.strategy.AccessTokenSignature(ctx, response.GetAccessToken()), request); err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if told.Path != "" {
		response.SetExtra(oauthwire.ExtraPath, string(told.Path))
	}
	if p.paths.OwnSends && told.Path == sessionpath.Native && told.Problem == "" && storesOwnSends(claims, request.GetGrantedScopes()) {
		response.SetExtra(oauthwire.ExtraSends, oauthwire.SendsOwn)
	}
	if told.Place != nil {
		response.SetExtra(oauthwire.ExtraPathPlace, *told.Place)
	}
	if told.Problem != "" {
		response.SetExtra(oauthwire.ExtraPathProblem, string(told.Problem))
	}
	if differs != nil {
		response.SetExtra(oauthwire.ExtraListDiffers, strings.Join(differs, " "))
	}
	return nil
}

func unreadFields(ctx context.Context, err error) []any {
	var unread *sessionpath.Unread
	if !errors.As(err, &unread) {
		return nil
	}
	return unread.Fields(answer.FromContext(ctx).Arrived(clock.Real()))
}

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
// now (oauthwire.Introspection.StoredPath, StoredPathPlace, PathProblem, PathInstall and ListDiffers).
func (p *Provider) IntrospectStoredPathAs(ctx context.Context, token string, reader identity.Account) (oauthwire.Introspection, error) {
	return p.introspectAs(ctx, token, reader, func(error) {}, storedPath)
}

// IntrospectServedPathAs is IntrospectStoredPathAs for a listener that is about to serve the token's
// session on sessionpath.Legacy. It first stores that path for a session without one, or keeps it
// from lapsing (PathSettings.Serves). It stores no first path for a token that ciphertoken.HubRefusal
// refuses, and nothing for one that the hub takes for no
// session's. A session without a path is then answered sessionpath.TryAgain too. A token whose entry
// names this listener and leaves the hub out is judged like any other, although the hub refuses it:
// the listener alone serves its session, which then keeps its path if the entry names the hub later.
func (p *Provider) IntrospectServedPathAs(ctx context.Context, token string, reader identity.Account) (oauthwire.Introspection, error) {
	return p.introspectAs(ctx, token, reader, func(error) {}, servedPath)
}

type pathAsked int

const (
	noPath pathAsked = iota
	storedPath
	servedPath
	// hubSignIn asks for no path either, and not for who holds the session's name.
	hubSignIn
)

func (p *Provider) withStoredPath(ctx context.Context, answer oauthwire.Introspection, asks pathAsked, asked time.Time) oauthwire.Introspection {
	if answer.Session == "" {
		return answer
	}
	_, notASession := ciphertoken.SessionCaller(answer)
	read, login := p.paths.Stored, sessionpath.LoginOf(answer)
	if asks == servedPath && notASession == nil {
		now := p.validityNow()
		read, login.Refused = p.paths.Serves, ciphertoken.HubRefusal(withValidity(answer, now), now.Sub(asked)) != nil
	}
	stored, differs := p.storedPath(ctx, answer, login, read)
	answer.StoredPath, answer.StoredPathPlace = stored.Path, stored.Place
	if notASession != nil {
		if stored.Path == sessionpath.StoredUnknown || asks == servedPath && stored.Path == sessionpath.StoredNone {
			answer.PathProblem = string(sessionpath.TryAgain)
		}
		return answer
	}
	answer.PathProblem, answer.ListDiffers = string(stored.Problem), strings.Join(differs, " ")
	if stored.Problem == sessionpath.ProgramTooOld {
		answer.PathInstall = p.paths.Install
	}
	return answer
}

func (p *Provider) storedPath(ctx context.Context, answer oauthwire.Introspection, login sessionpath.Login, ask func(context.Context, sessionpath.Login) (sessionpath.Standing, error)) (stored sessionpath.Standing, differs []string) {
	unknown := sessionpath.Standing{Path: sessionpath.StoredUnknown, Problem: sessionpath.TryAgain}
	if ask == nil {
		return unknown, nil
	}
	read, cancel := projectaccess.ReadContext(ctx, pathReadLimit, exchangeReadReserve)
	defer cancel()
	stored, err := ask(read, login)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("broker: an introspection could not read its session's mail path", append([]any{"session", answer.Session, "error", err}, unreadFields(ctx, err)...)...)
		}
		return unknown, nil
	}
	if stored.Path != string(sessionpath.Native) || stored.Problem != "" || stored.Refused {
		return stored, nil
	}
	stored.Problem, differs, err = p.listProblem(read, answer.Session, sessionlist.Of(answer))
	if err != nil && ctx.Err() == nil {
		slog.Error("broker: an introspection could not read the list of projects that its session holds", append([]any{"session", answer.Session, "error", err}, unreadFields(ctx, err)...)...)
	}
	return stored, differs
}

func (p *Provider) listProblem(ctx context.Context, session string, list sessionlist.List) (sessionpath.Problem, []string, error) {
	differs, err := p.paths.ListDiffers(ctx, session, list)
	switch {
	case err != nil:
		return sessionpath.TryAgain, nil, err
	case len(differs) > 0:
		return sessionpath.AnotherList, differs, nil
	}
	return "", nil, nil
}

func storesOwnSends(claims oauthwire.Claims, scopes []string) bool {
	rights, err := oauthwire.StatedRights(claims, scopes)
	return err == nil && rights.StoresOwnSends()
}

func registrationRecord(kind, holder, session string) string {
	record, _ := json.Marshal([]string{kind, holder, session})
	return string(record)
}
