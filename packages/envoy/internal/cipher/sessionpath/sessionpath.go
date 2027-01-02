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
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Path is the way a session takes its mail.
type Path string

// The paths this release knows. Ended stands where a session had Legacy and may not go back to it: the
// operator ended the session (Store.EndSession), or the stack's old path ended while the session was long
// away (Store.EndOldPath). No token names it, and no change leads to it.
const (
	Legacy Path = "legacy"
	Native Path = "native"
	Ended  Path = "ended"
)

// Known reports whether p is a path by which this release gives a session its mail.
func (p Path) Known() bool { return p == Legacy || p == Native }

func (p Path) isStored() bool { return p.Known() || p == Ended }

// Problem is why a session's program does not take its mail with the token it was given.
type Problem string

// The problems a token answer names.
const (
	ProgramTooOld Problem = "program_too_old"
	NotMoved      Problem = "not_moved"
	TryAgain      Problem = "try_again"
	// OldPathEnded is told, without a path, to a session whose old path has ended and that gets no new one.
	OldPathEnded Problem = "old_path_ended"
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

// Offers reports whether the stack offers Native to session. It never does to a session whose id no
// subject of Native can name: the hub could give it no rights there.
func (r Rules) Offers(session string) bool {
	return r.Offer == Offered && native.ValidNativeSessionID(session) && (len(r.OfferedTo) == 0 || slices.Contains(r.OfferedTo, session))
}

// Told is what a token names of its session's path: neither where the request gets no field, and no
// Path with TryAgain. Place is that of the session's newest change (Change), read with the path, and 0
// where the session never moved. It is nil where no path is told and with NotMoved, whose Path is not
// the stored one: the hub takes that token after the next change too.
type Told struct {
	Path    Path
	Place   *int64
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

func takesThePlaceOf(holder, stored string) bool {
	return holder != "" && (stored == "" || strings.HasPrefix(stored, "service:") && strings.HasPrefix(holder, "person:"))
}

// ReplacesLimit is how many names of replaced sessions count, the newest ones.
const ReplacesLimit = 16

// TokenRequest is one token request of a session: what its program can run, nil where the request
// says nothing, and the sessions that it replaces, the newest first. AwayFromHub is one whose token the
// hub will not take, since its entry in BROKER_EXCHANGE_INTROSPECTORS names other readers alone. A
// session without a path then starts on Legacy, as if its program could not run Native, or nobody would
// give it mail. It changes nothing for an actor.
type TokenRequest struct {
	Session, Holder string
	Programs        []Path
	Replaces        []string
	Actor           bool
	AwayFromHub     bool
}

// Login is one sign-in of a session at the hub, by what its token says. Refused is one that the hub turns
// away before it asks for the path, so that a listener's word stores no first path for it (Store.Serves).
type Login struct {
	Session, Holder string
	Told            Told
	Programs        []Path
	Actor           bool
	Refused         bool
}

// LoginOf is the login by a token that is introspected as answer.
func LoginOf(answer oauthwire.Introspection) Login {
	login := Login{
		Session: answer.Session,
		Holder:  HolderOf(answer.Person, answer.Service),
		Told:    Told{Path: Path(answer.Path.Path), Problem: Problem(answer.Path.Problem)},
	}
	for _, program := range answer.Path.Programs {
		login.Programs = append(login.Programs, Path(program))
	}
	return login
}

func (l Login) programs() []Path {
	saysSomething := l.Told.Path != "" || l.Told.Problem == OldPathEnded
	if known := knownOf(l.Programs); l.Actor || saysSomething && known != nil {
		return known
	}
	return []Path{Legacy}
}

func (l Login) firstPath() Path {
	if l.Told.Path == "" {
		return Legacy
	}
	return l.Told.Path
}

func canRun(actor bool, programs []Path) []Path {
	if actor {
		return []Path{Legacy, Native}
	}
	return programs
}

func (r Rules) problem(session string, path Path, actor bool, programs []Path) Problem {
	switch {
	case path == Native && !slices.Contains(canRun(actor, programs), Native):
		return ProgramTooOld
	case path == Legacy && actor && r.Offers(session):
		return NotMoved
	}
	return ""
}

type judgement struct {
	refused string
	problem Problem
	first   Path
}

func (r Rules) judge(l Login, h held) judgement {
	if h.isOver() {
		return r.judgeWithoutTheOldPath(l, h)
	}
	stored := h.path
	if stored == "" && h.movedBack {
		stored = Legacy
	}
	told, offers := l.Told.Path, r.Offers(l.Session)
	programs := l.programs()
	problem := r.problem(l.Session, stored, l.Actor, programs)
	switch {
	case told == "" && l.Told.Problem != "":
		return judgement{refused: RefusedGetNewToken, problem: l.Told.staysAfterANewToken()}
	case problem == NotMoved && told == Native:
		return judgement{refused: RefusedNotMoved, problem: problem}
	case told != "" && !told.Known(),
		l.Actor && told == "" && (offers || stored == Native),
		l.Actor && offers && told == Legacy && stored != Native,
		told != "" && stored != "" && told != stored,
		told == Native && stored == "" && !slices.Contains(canRun(l.Actor, programs), Native):
		return judgement{refused: RefusedGetNewToken}
	}
	if stored == "" {
		stored = l.firstPath()
	}
	return judgement{problem: problem, first: stored}
}

func (r Rules) standing(l Login, h held, place *int64) Standing {
	judged := r.judge(l, h)
	if h.isOver() && judged.twoSubscribes() {
		h.path = Ended
	}
	return Standing{Path: word(h.path), Place: place, Problem: judged.problem, Refused: judged.refused != ""}
}

// Admission is an admitted login's stored path and the id of that path, 64 lower-case hex
// characters. TwoSubscribes is a program that gets no mail: it cannot run the session's path, or the old
// path has ended and the session gets no new one. Link is then "" where no path is stored.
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

// The words of a ChangeRequest's From that name no path: no stored path, and any, which is for the time
// after a restore and for a new id of the stored path.
const (
	FromNone = "none"
	FromAny  = "any"
)

// ChangeRequest is one request to change a session's path. After is the id of the stored path as the
// caller read it (State.Link), and a request that names another one than the stored is late. A request
// from a Path must name it. With FromAny it asks for a new id of the path To and for nothing else.
// Place counts only with FromAny. Empty is a request that names its transfer, its place or its after
// and gives it no value, which no ChangeRequest without it can say. By is the caller's account, and
// Operator is false for the move tool's own kind.
type ChangeRequest struct {
	Session, Transfer, From, To, After string
	Place                              int64
	Empty                              bool
	By                                 string
	Operator                           bool
}

// LoginLasts is the longest life of a session's login at the hub, from the hub's request on.
const LoginLasts = 10 * time.Minute

// ReserveAfterALogin is how much longer than a login can last what was decided for it is kept.
const ReserveAfterALogin = 2 * time.Minute

var fromPathLastsBuild string

var fromPathLasts = spanAfterAChange(fromPathLastsBuild)

func spanAfterAChange(build string) time.Duration {
	if build == "" {
		return LoginLasts + ReserveAfterALogin
	}
	span, err := time.ParseDuration(build)
	if err != nil || span <= 0 {
		panic("sessionpath.fromPathLastsBuild is " + strconv.Quote(build) + ", which is no positive duration")
	}
	return span
}

// Change is one recorded change of a session's path. Place counts the session's changes, and Link is
// the id of the path that it stored. No login that was judged by From lives at FromPathEnds, also where
// nothing cuts it: it is LoginLasts and a reserve after At, and At itself for FromAny, since a restore
// leaves no login. From
// and To read StoredUnknown for a word that this release does not know.
type Change struct {
	Place          int64
	Link, Transfer string
	From, To       Path
	At             time.Time
	FromPathEnds   time.Time
}

// Changed is the answer to a ChangeRequest: the session's path now, as State has it, the change
// that the request made or repeats, and whether no login from before that change is left: FromPathEnds
// is over by the database's clock, or each server of the hub has answered that it holds none. Link is
// the path's new id where the request asked for one, and "" for every other: the answer to a repeat
// shows its Change's own Link and never the one that is stored now, else a run that was given up would
// learn it.
type Changed struct {
	Path          string
	Link          string
	Change        *Change
	FromPathEnded bool
}

// ChangeRefused is a refused ChangeRequest with the session's state as it stands: its newest change
// and its path now. RefusedInvalid, RefusedNotOperator and RefusedTryAgain tell no state. Why says what
// makes a request invalid, and for RefusedOtherPath whether the path differs or its id. Before is a
// request whose Transfer was refused before, by this Code: only another Transfer can succeed, and Why is
// "".
type ChangeRefused struct {
	Code, Why string
	Before    bool
	Changed
}

// The codes of ChangeRefused, in the order in which they are judged. While a restore is not finished,
// RefusedTryAgain comes before each one after RefusedInvalid, and it also answers the move tool's
// FromAny, which is RefusedNotOperator at every other time.
const (
	RefusedNotOperator   = "not_operator"
	RefusedInvalid       = "invalid"
	RefusedNoPath        = "no_path"
	RefusedOtherPath     = "other_path"
	RefusedChangeOpen    = "change_open"
	RefusedTransferUsed  = "transfer_used"
	RefusedOldPathEnded  = "old_path_ended"
	RefusedProgramTooOld = "program_too_old"
	RefusedNotOffered    = "not_offered"
)

// State is a session's stored path, StoredNone without one and StoredUnknown for a word that this
// release does not know, the id of that path, "" without one, what its program can run, nil where it
// has not said so and every path for an actor, and each of its changes in the order of their places.
type State struct {
	Path     string
	Link     string
	Programs []Path
	Changes  []RecordedChange
}

// RecordedChange is a Change as it reads now: whether no login from before it is left, as in Changed.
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
// cures it. A session without a path to which the hub gives no mail because the old path has ended reads
// Ended, so that no listener serves it. Refused says that the hub refuses a login with that token whatever else the session holds.
// Place is that of the session's newest change (Change), read with the path: 0 where the session never
// moved, and nil with StoredUnknown.
type Standing struct {
	Path    string
	Place   *int64
	Problem Problem
	Refused bool
}

// The answers for a session's stored path besides a Path: none, and one that cannot be told.
const (
	StoredNone    = "none"
	StoredUnknown = "unknown"
)
