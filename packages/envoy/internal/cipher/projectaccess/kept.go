package projectaccess

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	keepTimeout     = time.Second
	keptReadTimeout = time.Second
)

const keptLogEvery = time.Minute

const KeptFullMessage = "broker: Dispatch could not be asked what kind of member a person is; serving them as the full member Dispatch last answered"

const KeptStaleProjectMessage = "broker: the project answer Dispatch last gave is older than the broker's serving bound; refusing while Dispatch cannot be asked"

const keepFailedMessage = "broker: Dispatch's answer for a person could not be kept; while Dispatch cannot be asked they are answered from the answer kept before it, and refused where this one is not full or holds them"

var errKeepsNothing = errors.New("projectaccess: this client keeps no answer of Dispatch's (Keep)")

var errNotKeptYet = errors.New("projectaccess: no write has kept Dispatch's answer that holds the person yet")

type Keeper interface {
	AccessCounts(ctx context.Context, names []accesscount.Name) (accesscount.Counts, error)
	KeepPersonAnswer(ctx context.Context, person, memberKind string, held *bool, asOf time.Time, notHeldUntil *time.Time, count int64) error
	KeptMemberKind(ctx context.Context, person string) (member store.MemberKind, found bool, err error)
	PersonStanding(ctx context.Context, person string) (standing store.Standing, found bool, err error)
	KeepProjectStanding(ctx context.Context, person, project string, standing store.ProjectStanding, counts accesscount.Counts) error
	KeptProjectStanding(ctx context.Context, person, project string) (standing store.ProjectStanding, found bool, err error)
}

type keeping struct {
	keeper           Keeper
	unstored         *semaphore.Weighted
	turns            *semaphore.Weighted
	log              *slog.Logger
	kindUnchecked    *metrics.Counter
	projectUnchecked *metrics.Counter
	unkept           map[string]unkeptKind
	unkeptHeld       map[string]cachedPerson
	unkeptProjects   map[accessKey]time.Time
	unkeptMissing    map[string]time.Time
	unkeptExists     map[string]time.Time
	unkeptPrivate    map[string]time.Time
	kindNoted        map[string]keptNote
	projectNoted     map[accessKey]keptNote
}

type unkeptKind struct {
	kind string
	asOf time.Time
}

type keptNote struct {
	kept string
	at   time.Time
}

func (c *Client) Keep(keeper Keeper, log *slog.Logger, registry *metrics.Registry) {
	if log == nil {
		log = slog.Default()
	}
	kept := newKeeping(keeper, log)
	if registry != nil {
		kept.kindUnchecked = registry.NewCounter("broker_member_kind_unchecked_total",
			"Member-kind fallbacks when Dispatch could not be asked, counted at most once a minute per person unless the result changes. Full serves. Restricted, none and unreadable refuse.")
		kept.projectUnchecked = registry.NewCounter("broker_project_visibility_unchecked_total",
			"Project reads of the request machine's person rule the broker answered from the answer it kept for the person and project because Dispatch could not be asked, at most one a minute per person and project, by that answer: public, visible or missing, served; not_visible, none, unreadable or stale (older than the serving bound), refused.")
	}
	c.kept = kept
}

// KeepAs has c keep its answers where first does and count them in first's counters: a registry
// renders a counter as often as it was made, and a scrape refuses one it finds twice.
func (c *Client) KeepAs(first *Client) {
	kept := newKeeping(first.kept.keeper, first.kept.log)
	kept.kindUnchecked, kept.projectUnchecked = first.kept.kindUnchecked, first.kept.projectUnchecked
	c.kept = kept
}

func newKeeping(keeper Keeper, log *slog.Logger) *keeping {
	return &keeping{
		keeper:         keeper,
		unstored:       semaphore.NewWeighted(maxCached),
		turns:          semaphore.NewWeighted(writesAtOnce),
		log:            log,
		unkept:         map[string]unkeptKind{},
		unkeptHeld:     map[string]cachedPerson{},
		unkeptProjects: map[accessKey]time.Time{},
		unkeptMissing:  map[string]time.Time{},
		unkeptExists:   map[string]time.Time{},
		unkeptPrivate:  map[string]time.Time{},
		kindNoted:      map[string]keptNote{},
		projectNoted:   map[accessKey]keptNote{},
	}
}

func noted[K comparable](c *Client, notes map[K]keptNote, key K, kept string) bool {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if last, ok := notes[key]; ok && last.kept == kept && now.Sub(last.at) < keptLogEvery {
		return false
	}
	if len(notes) >= maxCached {
		for other, note := range notes {
			if now.Sub(note.at) >= keptLogEvery {
				delete(notes, other)
			}
		}
	}
	notes[key] = keptNote{kept: kept, at: now}
	return true
}

const (
	keptFull       = MemberFull
	keptRestricted = MemberRestricted
	keptNone       = "none"
	keptUnreadable = "unreadable"
	keptStale      = "stale"
)

func (c *Client) keptAnswerExpired(at time.Time) bool {
	return at.IsZero() || c.now().Sub(at) >= KeptAnswerTTL
}

type keptWithinKey struct{}

type keptWithin struct {
	whole context.Context
	clock clock.Timeouts
}

// KeptWithin is ctx for a caller that has no more time than whole, which ends on clk: its questions to
// Dispatch end with ctx, and where one is not answered the kept answers are read until whole ends, each
// project's for a second of clk at most (keptProject). Without it each such read takes up to a second of
// real time of its own from the question's end, which can be ctx's, and its caller keeps it free (ReadContext).
func KeptWithin(clk clock.Timeouts, ctx, whole context.Context) context.Context {
	return context.WithValue(ctx, keptWithinKey{}, keptWithin{whole: whole, clock: clk})
}

// KeptUntil is the context whose end ends the reads of the kept answers on ctx: KeptWithin's whole, and ctx
// where its caller named none.
func KeptUntil(ctx context.Context) context.Context {
	if within, ok := ctx.Value(keptWithinKey{}).(keptWithin); ok {
		return within.whole
	}
	return ctx
}

// keptCallerContext is the context of a read of a kept answer on its caller's time: the whole time of
// the caller that gave ctx KeptWithin, else a second of real time of its own. keptKind reads a person's
// kept member kind within it, and keptReadContext gives it where ctx has no KeptWithin.
func keptCallerContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if within, ok := ctx.Value(keptWithinKey{}).(keptWithin); ok {
		return within.whole, func() {}
	}
	return context.WithTimeout(context.WithoutCancel(ctx), keptReadTimeout)
}

// keptReadContext is the context of a read of one project's kept answer (keptProject): a second of the
// clock of the caller that gave ctx KeptWithin, within that caller's whole time, else keptCallerContext's
// second of real time.
func keptReadContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if within, ok := ctx.Value(keptWithinKey{}).(keptWithin); ok {
		return within.clock.WithTimeout(within.whole, keptReadTimeout)
	}
	return keptCallerContext(ctx)
}

// keptKind answers a failed read. A kept restricted refuses after each cause. A kept full is served only
// where Dispatch did not answer (Unanswered): any other cause can be an answer that takes it back.
func (c *Client) keptKind(ctx context.Context, person string, cause error) (string, error) {
	readCtx, cancel := keptCallerContext(ctx)
	member, found, readErr := c.kept.keeper.KeptMemberKind(readCtx, person)
	cancel()
	c.mu.Lock()
	unkept, remembered := c.kept.unkept[person]
	c.mu.Unlock()
	var kept string
	switch {
	case remembered && member.Kind != MemberRestricted && (readErr != nil || !found || !unkept.asOf.Before(member.AsOf)):
		member, kept = store.MemberKind{Kind: unkept.kind, AsOf: unkept.asOf}, keptLabel(unkept.kind)
	case readErr != nil:
		kept = keptUnreadable
	case !found:
		kept = keptNone
	default:
		kept = keptLabel(member.Kind)
	}
	if kept == keptUnreadable {
		cause = fmt.Errorf("%w: %w", ErrKeptUnread, cause)
	}
	if kept != keptRestricted && !Unanswered(cause) {
		return "", cause
	}
	if kept == keptFull && member.AsOf.IsZero() {
		kept = keptUnreadable
	}
	if noted(c, c.kept.kindNoted, person, kept) {
		c.kept.kindUnchecked.Inc([2]string{"kept", kept})
		if kept == keptFull {
			c.kept.log.Warn(KeptFullMessage, "person", person, "as_of", member.AsOf.UTC().Format(time.RFC3339Nano), "error", cause)
		}
	}
	switch {
	case kept == keptFull:
		return MemberFull, nil
	case readErr != nil && kept == keptUnreadable:
		return "", fmt.Errorf("%w; the member kind kept for %s could not be read either: %v", cause, person, readErr)
	case kept == keptRestricted:
		return "", fmt.Errorf("%w: %s: %w", ErrKeptLimited, person, cause)
	}
	return "", fmt.Errorf("%w; the member kind kept for %s is %s, and only a kept full is served while Dispatch cannot be asked", cause, person, kept)
}

func keptLabel(kind string) string {
	switch kind {
	case MemberFull, MemberRestricted:
		return kind
	case MemberNone:
		return keptNone
	}
	return keptUnreadable
}

const writesAtOnce = 2

func (c *Client) keepPerson(ctx context.Context, person string, answer cachedPerson) {
	if c.kept == nil || answer.asOf.IsZero() {
		return
	}
	if !c.takesNothingAway(answer) || !c.kept.unstored.TryAcquire(1) {
		c.storePerson(ctx, person, answer, c.kept.keeper.KeepPersonAnswer)
		return
	}
	go func() {
		defer c.kept.unstored.Release(1)
		c.storePerson(oauthstore.WithSharedPool(ctx), person, answer, c.kept.keepInTurn)
	}()
}

func (c *Client) takesNothingAway(answer cachedPerson) bool {
	if answer.kind != MemberFull || answer.held == nil || *answer.held {
		return false
	}
	return c.NotHeldDeadline(answer.until, answer.asOf) == DeadlineStands
}

// DeadlineState is what NotHeldDeadline says of an answer's deadline.
type DeadlineState int

// The states of a deadline: DeadlineStands allows the answer's use, the others refuse it.
const (
	DeadlineStands DeadlineState = iota
	DeadlineMissing
	DeadlinePassed
)

// NotHeldDeadline says whether the deadline of an answer that a person is not held allows its use.
// The hold gate refuses a person by it, and this client stores an answer that it refuses before handing it out:
// an answer that takes a person's access away must reach the other copies of the broker first.
func (c *Client) NotHeldDeadline(until, asOf time.Time) DeadlineState {
	switch {
	case until.IsZero() && c.RequireDeadline:
		return DeadlineMissing
	case !until.IsZero() && (until.Equal(asOf) || !until.After(c.now())):
		return DeadlinePassed
	}
	return DeadlineStands
}

type personWrite func(ctx context.Context, person, memberKind string, held *bool, asOf time.Time, notHeldUntil *time.Time, count int64) error

func (k *keeping) keepInTurn(ctx context.Context, person, memberKind string, held *bool, asOf time.Time, notHeldUntil *time.Time, count int64) error {
	if err := k.turns.Acquire(ctx, 1); err != nil {
		return err
	}
	defer k.turns.Release(1)
	return k.keeper.KeepPersonAnswer(ctx, person, memberKind, held, asOf, notHeldUntil, count)
}

// AwaitKept returns when each answer that was handed out before its write is stored or its write has failed.
// The process's stop needs it before the store closes: a write that still waits for its turn would be lost.
func (c *Client) AwaitKept(ctx context.Context) error {
	if c == nil || c.kept == nil {
		return nil
	}
	if c.kept.unstored.TryAcquire(maxCached) {
		c.kept.unstored.Release(maxCached)
		return nil
	}
	if err := c.kept.unstored.Acquire(ctx, maxCached); err != nil {
		return err
	}
	c.kept.unstored.Release(maxCached)
	return nil
}

func (c *Client) storePerson(ctx context.Context, person string, answer cachedPerson, write personWrite) {
	if err := unstored(c.writePerson(ctx, person, answer, write), answer.counts); err != nil && !errors.Is(err, accesscount.ErrMoved) {
		c.kept.log.Warn(keepFailedMessage, "person", person, "member_kind", answer.kind, "as_of", answer.asOf.UTC().Format(time.RFC3339Nano), "error", err)
	}
}

func (c *Client) writePerson(ctx context.Context, person string, answer cachedPerson, write personWrite) error {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keepTimeout)
	err := write(writeCtx, person, answer.kind, answer.held, answer.asOf, deadline(answer), answer.counts[accesscount.Person(person)])
	cancel()
	c.mu.Lock()
	c.kept.settleLocked(person, answer, err)
	c.mu.Unlock()
	return err
}

func deadline(answer cachedPerson) *time.Time {
	if answer.held == nil || *answer.held || answer.until.IsZero() {
		return nil
	}
	until := answer.until
	return &until
}

// settleLocked remembers what an answer refuses where err says that it is not stored. An err of
// accesscount.ErrMoved says that only what it allows was left out, which is remembered no more. An
// answer without a known kind leaves a remembered restricted, as store.KeepPersonAnswer does.
func (k *keeping) settleLocked(person string, answer cachedPerson, err error) {
	overtaken := errors.Is(err, accesscount.ErrMoved)
	switch remembered, ok := k.unkept[person]; {
	case ok && remembered.kind == MemberRestricted && !knownKind(answer.kind):
		if answer.asOf.After(remembered.asOf) {
			k.unkept[person] = unkeptKind{kind: MemberRestricted, asOf: answer.asOf}
		}
	case err == nil && ok && !remembered.asOf.After(answer.asOf):
		delete(k.unkept, person)
	case err != nil && answer.kind != MemberFull && (!ok || answer.asOf.After(remembered.asOf)):
		k.unkept[person] = unkeptKind{kind: answer.kind, asOf: answer.asOf}
	}
	if answer.held == nil || overtaken && !*answer.held {
		return
	}
	if overtaken {
		err = nil
	}
	switch remembered, ok := k.unkeptHeld[person]; {
	case err != nil && *answer.held && (!ok || answer.asOf.After(remembered.asOf)):
		k.unkeptHeld[person] = answer
	case ok && (answer.asOf.After(remembered.asOf) || err == nil && answer.asOf.Equal(remembered.asOf)):
		delete(k.unkeptHeld, person)
	}
}

func (c *Client) keepHeldAgain(ctx context.Context, person string) error {
	if c.kept == nil {
		return errKeepsNothing
	}
	c.mu.Lock()
	answer, remembered := c.kept.unkeptHeld[person]
	c.mu.Unlock()
	if !remembered {
		return nil
	}
	err := c.writePerson(ctx, person, answer, c.kept.keeper.KeepPersonAnswer)
	if errors.Is(err, accesscount.ErrMoved) {
		return nil
	}
	return err
}

type KeptStanding struct {
	store.Standing
	Unkept error
}

func (c *Client) KeptHold(ctx context.Context, person string) (standing KeptStanding, found bool, err error) {
	if c.kept == nil {
		return KeptStanding{}, false, errKeepsNothing
	}
	person = record.CanonicalLogin(person)
	writeErr := c.keepHeldAgain(ctx, person)
	row, found, readErr := c.kept.keeper.PersonStanding(ctx, person)
	c.mu.Lock()
	unkept, remembered := c.kept.unkeptHeld[person]
	c.mu.Unlock()
	switch {
	case remembered && (readErr != nil || !found || !unkept.asOf.Before(row.AsOf)):
		if writeErr == nil {
			writeErr = errNotKeptYet
		}
		return KeptStanding{Standing: store.Standing{Held: true, AsOf: unkept.asOf}, Unkept: writeErr}, true, nil
	case readErr != nil:
		return KeptStanding{}, false, readErr
	}
	return KeptStanding{Standing: row}, found, nil
}

const KeptProjectMessage = "broker: Dispatch could not be asked whether a person may see a project; serving on the answer it last gave"

const keepProjectFailedMessage = "broker: Dispatch's answer of whether a person may see a project could not be kept; while Dispatch cannot be asked it is answered from the answer kept before it, and refused where this one hides the project"

const (
	keptPublic     = VisibilityPublic
	keptVisible    = "visible"
	keptMissing    = "missing"
	keptNotVisible = "not_visible"
)

type orKeptKey struct{}

func OrKept(ctx context.Context) context.Context {
	return context.WithValue(ctx, orKeptKey{}, true)
}

func orKept(ctx context.Context) bool {
	marked, _ := ctx.Value(orKeptKey{}).(bool)
	return marked
}

type orKeptPublicKey struct{}

// OrKeptPublic is ctx for a read of whether a person the hold serves may see a project. While Dispatch
// cannot be asked, Client.Access answers it visible, at any age, where the broker keeps Dispatch's answer
// that the project is public and visible to the person and keeps the person a full member. It reads both
// from the keeper within ctx itself, so a context derived from it that ends the question to Dispatch
// sooner (ReadContext) leaves those reads the rest of ctx.
func OrKeptPublic(ctx context.Context) context.Context {
	return context.WithValue(ctx, orKeptPublicKey{}, ctx)
}

func orKeptPublic(ctx context.Context) (context.Context, bool) {
	whole, marked := ctx.Value(orKeptPublicKey{}).(context.Context)
	return whole, marked
}

func (c *Client) keepProject(ctx context.Context, key accessKey, answer Answer, missing bool, asked time.Time, counts accesscount.Counts) {
	if c.kept == nil {
		return
	}
	standing := store.ProjectStanding{Visibility: answer.Visibility, Visible: answer.Visible, AskedAt: asked}
	if missing {
		standing.Visibility, standing.Visible = "", false
	}
	write := context.WithoutCancel(ctx)
	if mail, _ := ctx.Value(mailReadKey{}).(bool); mail {
		write = ctx
	}
	writeCtx, cancel := context.WithTimeout(write, keepTimeout)
	err := unstored(c.kept.keeper.KeepProjectStanding(writeCtx, key.person, key.project, standing, counts), counts)
	cancel()
	if errors.Is(err, accesscount.ErrMoved) {
		// The unkept notes are for an answer that still counts and could not be stored.
		return
	}
	c.mu.Lock()
	missingAt, missingUnkept := c.kept.unkeptMissing[key.project]
	switch remembered, ok := c.kept.unkeptProjects[key]; {
	case err == nil && ok && !remembered.After(asked):
		delete(c.kept.unkeptProjects, key)
	case err != nil && !missing && !standing.Visible && (!ok || asked.After(remembered)):
		c.kept.unkeptProjects[key] = asked
	}
	existsUnkept := !missing && (err != nil || missingUnkept && !asked.Before(missingAt))
	switch remembered, ok := c.kept.unkeptExists[key.project]; {
	case existsUnkept && (!ok || asked.After(remembered)):
		c.kept.unkeptExists[key.project] = asked
	case !existsUnkept && err == nil && ok && !remembered.After(asked):
		delete(c.kept.unkeptExists, key.project)
	}
	switch remembered, ok := c.kept.unkeptMissing[key.project]; {
	case missing && err == nil && ok && !remembered.After(asked):
		delete(c.kept.unkeptMissing, key.project)
	case missing && err != nil && (!ok || asked.After(remembered)):
		c.kept.unkeptMissing[key.project] = asked
	}
	switch remembered, ok := c.kept.unkeptPrivate[key.project]; {
	case err == nil && ok && !remembered.After(asked) && (missing || standing.Visibility == VisibilityPrivate):
		delete(c.kept.unkeptPrivate, key.project)
	case err != nil && !missing && standing.Visibility == VisibilityPrivate && (!ok || asked.After(remembered)):
		c.kept.unkeptPrivate[key.project] = asked
	}
	c.mu.Unlock()
	if err != nil {
		c.kept.log.Warn(keepProjectFailedMessage, "person", key.person, "project", key.project, "visible", standing.Visible && !missing,
			"asked_at", asked.UTC().Format(time.RFC3339Nano), "error", err)
	}
}

func (c *Client) keptProject(ctx context.Context, key accessKey, cause error) (Answer, error) {
	// One slow read is not to take the time of a list's other rows, whose whole time can be longer.
	readCtx, cancel := keptReadContext(ctx)
	standing, kept, readErr := c.keptProjectStanding(readCtx, key)
	cancel()
	if (kept == keptPublic || kept == keptVisible || kept == keptMissing) && c.keptAnswerExpired(standing.AskedAt) {
		kept = keptStale
	}
	c.noteKeptProject(key, kept, standing, cause)
	switch kept {
	case keptPublic, keptVisible:
		return Answer{Project: key.project, Visibility: standing.Visibility, Person: key.person, Visible: true}, nil
	case keptMissing:
		return Answer{}, &ProjectNotFoundError{Project: key.project}
	case keptStale:
		return Answer{}, fmt.Errorf("%w; the answer kept for %q and project %s is older than %s, the broker's serving bound while Dispatch cannot be asked", cause, key.person, key.project, KeptAnswerTTL)
	case keptUnreadable:
		if readErr != nil {
			return Answer{}, fmt.Errorf("%w; the answer kept for %s and project %s could not be read either: %v", cause, key.person, key.project, readErr)
		}
	}
	return Answer{}, fmt.Errorf("%w; the answer kept for %q and project %s is %s, and only one that shows the project is served while Dispatch cannot be asked", cause, key.person, key.project, kept)
}

func (c *Client) noteKeptProject(key accessKey, kept string, standing store.ProjectStanding, cause error) {
	if !noted(c, c.kept.projectNoted, key, kept) {
		return
	}
	c.kept.projectUnchecked.Inc([2]string{"kept", kept})
	switch kept {
	case keptPublic, keptVisible, keptMissing:
		c.kept.log.Warn(KeptProjectMessage, "person", key.person, "project", key.project, "kept", kept,
			"asked_at", standing.AskedAt.UTC().Format(time.RFC3339Nano), "error", cause)
	case keptStale:
		c.kept.log.Warn(KeptStaleProjectMessage, "person", key.person, "project", key.project,
			"asked_at", standing.AskedAt.UTC().Format(time.RFC3339Nano),
			"age", c.now().Sub(standing.AskedAt).Round(time.Second).String(), "error", cause)
	}
}

func (c *Client) keptPublicForFull(whole context.Context, key accessKey, cause error) (Answer, error) {
	readCtx, cancel := context.WithTimeout(whole, keptReadTimeout)
	defer cancel()
	standing, kept, readErr := c.keptProjectStanding(readCtx, key)
	if kept == keptPublic && standing.AskedAt.IsZero() {
		kept = keptUnreadable
	}
	switch {
	case kept == keptPublic:
	case readErr != nil && kept == keptUnreadable:
		return Answer{}, fmt.Errorf("%w; the answer kept for %s and project %s could not be read either: %v", cause, key.person, key.project, readErr)
	default:
		return Answer{}, fmt.Errorf("%w; the answer kept for %q and project %s is %s, and only a public one, to a kept full member, is served while Dispatch cannot be asked", cause, key.person, key.project, kept)
	}
	if _, err := c.keptKind(KeptWithin(clock.Real(), readCtx, readCtx), key.person, cause); err != nil {
		return Answer{}, err
	}
	c.noteKeptProject(key, kept, standing, cause)
	return Answer{Project: key.project, Visibility: VisibilityPublic, Person: key.person, Visible: true}, nil
}

func (c *Client) keptProjectStanding(ctx context.Context, key accessKey) (store.ProjectStanding, string, error) {
	standing, found, readErr := c.kept.keeper.KeptProjectStanding(ctx, key.person, key.project)
	c.mu.Lock()
	unkept, remembered := c.kept.unkeptProjects[key]
	missingAt, missingUnkept := c.kept.unkeptMissing[key.project]
	exists, existsUnkept := c.kept.unkeptExists[key.project]
	private, privateUnkept := c.kept.unkeptPrivate[key.project]
	c.mu.Unlock()
	var kept string
	switch {
	case remembered && (readErr != nil || !found || !unkept.Before(standing.AskedAt)):
		kept = keptNotVisible
	case readErr != nil:
		kept = keptUnreadable
	case !found:
		kept = keptNone
	case standing.Visible && missingUnkept && !missingAt.Before(standing.AskedAt):
		kept = keptNone
	case standing.Visibility == "" && existsUnkept && !exists.Before(standing.AskedAt):
		kept = keptNone
	case standing.Visibility == "":
		kept = keptMissing
	case standing.Visibility == VisibilityPublic && privateUnkept && !private.Before(standing.AskedAt):
		kept = keptNone
	case !standing.Visible:
		kept = keptNotVisible
	case standing.Visibility == VisibilityPublic:
		kept = keptPublic
	case standing.Visibility == VisibilityPrivate:
		kept = keptVisible
	default:
		kept = keptUnreadable
	}
	return standing, kept, readErr
}
