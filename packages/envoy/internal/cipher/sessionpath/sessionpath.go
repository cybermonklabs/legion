// Package sessionpath holds each session's stored mail path, the rule that gives a new session its
// path, and an operator's change of it. The auth service alone writes it, and nothing guesses a
// path: a read that fails and a stored word that this release does not know are each an error.
package sessionpath

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// Path is the way a session takes its mail.
type Path string

// The paths this release knows.
const (
	Legacy Path = "legacy"
	Native Path = "native"
)

// Known reports whether p is a path that this release knows.
func (p Path) Known() bool { return p == Legacy || p == Native }

// Problem is why a session's program does not take its mail with the token it was given.
type Problem string

// The problems a token answer names.
const (
	ProgramTooOld Problem = "program_too_old"
	NotMoved      Problem = "not_moved"
	TryAgain      Problem = "try_again"
	// AnotherList is told where the session's connections hold another list of projects than the
	// token's (internal/cipher/sessionlist). The token is admitted once that list is free.
	AnotherList Problem = "another_list"
)

// Offer is whether the stack offers Native.
type Offer int

// The offers. Restoring, for the time after a restore of the database, admits no session at the hub
// and names no path in a token.
const (
	NotOffered Offer = iota
	Offered
	Restoring
)

// Rules are a stack's settings: whether it offers Native, the sessions that the offer names, none
// for every session, and the path of a new session, "" for Legacy.
type Rules struct {
	Offer       Offer
	OfferedTo   []string
	NewSessions Path
}

// Offers reports whether the stack offers Native to session.
func (r Rules) Offers(session string) bool {
	return r.Offer == Offered && (len(r.OfferedTo) == 0 || slices.Contains(r.OfferedTo, session))
}

// Told is what a token names of its session's path: neither where the request gets no field, and no
// Path with TryAgain.
type Told struct {
	Path    Path
	Problem Problem
}

// HolderOf is the one value for the person or the service behind a session, from the token's own
// claims, "" for neither. A person is one person whatever the capitals of the address that a sign-in
// gives.
func HolderOf(person, service string) string {
	switch {
	case person != "":
		return "person:" + record.CanonicalLogin(person)
	case service != "":
		return "service:" + service
	}
	return ""
}

// takesThePlaceOf reports whether holder goes into the row of a session that stored stands behind. A
// session whose first token was its machine's is its person's once the person has signed in, and a
// later token of the machine leaves it so.
func takesThePlaceOf(holder, stored string) bool {
	return holder != "" && (stored == "" || strings.HasPrefix(stored, "service:") && strings.HasPrefix(holder, "person:"))
}

// ReplacesLimit is how many names of replaced sessions count, the newest ones.
const ReplacesLimit = 16

// TokenRequest is one token request of a session: what its program can run, nil where the request
// says nothing, and the sessions that it replaces, the newest first.
type TokenRequest struct {
	Session, Holder string
	Programs        []Path
	Replaces        []string
	Actor           bool
}

// Login is one sign-in of a session at the hub, by what its token says.
type Login struct {
	Session, Holder string
	Told            Told
	Programs        []Path
	Actor           bool
}

// LoginOf is the login by a token that is introspected as answer.
func LoginOf(answer oauthwire.Introspection) Login {
	login := Login{
		Session: answer.Session,
		Holder:  HolderOf(answer.Person, answer.Service),
		Told:    Told{Path: Path(answer.Path.Path), Problem: Problem(answer.Path.Problem)},
		Actor:   answer.ActorUID != "",
	}
	for _, program := range answer.Path.Programs {
		login.Programs = append(login.Programs, Path(program))
	}
	return login
}

// programs is what l's program can run. A token that says nothing of it, or that was told no path, is
// one of a program that knows Legacy alone.
func (l Login) programs() []Path {
	if known := knownOf(l.Programs); l.Actor || l.Told.Path != "" && known != nil {
		return known
	}
	return []Path{Legacy}
}

// judgement is what the hub does with a login: it refuses it with the code refused, or lets it in.
// problem is why the session's program then gets no mail with this token, "" where it gets its mail
// and where a new token alone cures the refusal. A login that is let in with ProgramTooOld has the two
// subscribes alone.
type judgement struct {
	refused string
	problem Problem
}

// judge is the one judgement of a login on the stored path of its session, "" for none, while no
// restore stands: Admit does what it says, and Stored tells it.
func (r Rules) judge(l Login, stored Path) judgement {
	told, offers := l.Told.Path, r.Offers(l.Session)
	able := l.Actor || slices.Contains(l.programs(), Native)
	switch {
	case told == "" && l.Told.Problem != "":
		return judgement{refused: RefusedGetNewToken, problem: l.Told.Problem}
	case l.Actor && offers && stored == Legacy && told == Native:
		return judgement{refused: RefusedNotMoved, problem: NotMoved}
	case told != "" && !told.Known(),
		l.Actor && told == "" && (offers || stored == Native),
		l.Actor && offers && told == Legacy && stored != Native,
		told != "" && stored != "" && told != stored,
		told == Native && stored == "" && !able:
		return judgement{refused: RefusedGetNewToken}
	case stored == Native && !able:
		return judgement{problem: ProgramTooOld}
	}
	return judgement{}
}

// Admission is an admitted login's stored path and the id of that path, 64 lower-case hex
// characters. TwoSubscribes is a program that cannot run the session's path: it gets no mail.
type Admission struct {
	Path          Path
	Link          string
	TwoSubscribes bool
}

// Refused is a login that the stored path refuses.
type Refused struct{ Code string }

// The codes of Refused.
const (
	RefusedGetNewToken = "get_new_token"
	RefusedNotMoved    = "not_moved"
	RefusedTryAgain    = "try_again"
)

// The words of a ChangeRequest's From that name no path: no stored path, and, after a restore, any.
const (
	FromNone = "none"
	FromAny  = "any"
)

// ChangeRequest is one request to change a session's path. Place counts only with FromAny. By is the
// caller's account, and Operator is false for the move tool's own kind.
type ChangeRequest struct {
	Session, Transfer, From, To string
	Place                       int64
	By                          string
	Operator                    bool
}

// LoginLasts is the longest life of a session's login at the hub, from the hub's request on.
const LoginLasts = 10 * time.Minute

const reserveAfterALogin = 2 * time.Minute

// The linker sets fromPathLastsBuild in a test build, so that a test need not wait that long. It
// is the whole span, a login's life included, and so not shorter than the login's life of that build.
var fromPathLastsBuild string

var fromPathLasts = spanAfterAChange(fromPathLastsBuild)

func spanAfterAChange(build string) time.Duration {
	if build == "" {
		return LoginLasts + reserveAfterALogin
	}
	span, err := time.ParseDuration(build)
	if err != nil || span <= 0 {
		panic("sessionpath.fromPathLastsBuild is " + strconv.Quote(build) + ", which is no positive duration")
	}
	return span
}

// Change is one recorded change of a session's path. Place counts the session's changes, and Link is
// the id of the path that it stored. FromPathEnds is LoginLasts and a reserve after At: no login that
// was judged by From still lives then.
type Change struct {
	Place          int64
	Link, Transfer string
	From, To       Path
	At             time.Time
	FromPathEnds   time.Time
}

// Changed is the answer to a ChangeRequest: the session's path now, "none" without one, the change
// that the request made or repeats, and whether, by the database's clock, no login from before that
// change can still live.
type Changed struct {
	Path          string
	Change        *Change
	FromPathEnded bool
}

// ChangeRefused is a refused ChangeRequest with the session's state as it stands: its newest change
// and its path now. RefusedInvalid, RefusedNotOperator and RefusedTryAgain tell no state, and Why says
// what makes a request invalid. Before is a request whose Transfer was refused before, by this Code:
// only another Transfer can succeed.
type ChangeRefused struct {
	Code, Why string
	Before    bool
	Changed
}

// The codes of ChangeRefused, in the order in which they are judged. While a restore is not finished,
// RefusedTryAgain comes before each one after RefusedInvalid.
const (
	RefusedNotOperator   = "not_operator"
	RefusedInvalid       = "invalid"
	RefusedNoPath        = "no_path"
	RefusedOtherPath     = "other_path"
	RefusedChangeOpen    = "change_open"
	RefusedTransferUsed  = "transfer_used"
	RefusedProgramTooOld = "program_too_old"
	RefusedNotOffered    = "not_offered"
)

// State is a session's stored path, "none" without one, what its program can run, nil where unknown,
// and each of its changes in the order of their places.
type State struct {
	Path     string
	Programs []Path
	Changes  []RecordedChange
}

// RecordedChange is a Change as it reads now: whether no login from before it can still live.
type RecordedChange struct {
	Change
	FromPathEnded bool
}

// SessionChange is a session's newest change and its path now.
type SessionChange struct {
	Session string
	Changed
}

func (s State) now() Changed {
	if len(s.Changes) == 0 {
		return Changed{Path: s.Path}
	}
	newest := s.Changes[len(s.Changes)-1]
	return Changed{Path: s.Path, Change: &newest.Change, FromPathEnded: newest.FromPathEnded}
}

// Standing is a session's stored path, a Path's word, StoredNone or StoredUnknown, and why the hub
// gives the session's program no mail with its token now: "" where it does, and where a new token alone
// cures it.
type Standing struct {
	Path    string
	Problem Problem
}

// The answers for a session's stored path besides a Path: none, and one that cannot be told.
const (
	StoredNone    = "none"
	StoredUnknown = "unknown"
)
