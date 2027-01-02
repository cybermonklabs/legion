package projectaccess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

const (
	MemberFull       = "full"
	MemberRestricted = "restricted"
	MemberNone       = "none"
)

const CacheTTL = 30 * time.Second

const KeptAnswerTTL = time.Hour

const RelayedReadBound = 2 * time.Second

func ReadContext(ctx context.Context, limit, reserve time.Duration) (context.Context, context.CancelFunc) {
	deadline, ok := ReadDeadline(ctx, limit, reserve)
	if !ok {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, deadline)
}

func ReadDeadline(ctx context.Context, limit, reserve time.Duration) (time.Time, bool) {
	var deadline time.Time
	if limit > 0 {
		deadline = time.Now().Add(limit)
	}
	if bound, ok := ctx.Deadline(); ok {
		if last := bound.Add(-reserve); deadline.IsZero() || last.Before(deadline) {
			deadline = last
		}
	}
	return deadline, !deadline.IsZero()
}

const requestTimeout = 10 * time.Second

const maxAnswerBytes = 64 << 10

const maxCached = 4096

const (
	personPath          = "/api/v2/access/person"
	projectNotFoundCode = "PROJECT_NOT_FOUND"
)

const program = "envoy-broker-project-access"

var (
	ErrProjectNotFound   = errors.New("projectaccess: dispatch holds no such project")
	ErrNotVisible        = errors.New("projectaccess: names a project its person cannot see")
	ErrListRequired      = errors.New("projectaccess: a restricted member's credential names its projects")
	ErrUnknownMemberKind = errors.New("projectaccess: dispatch answered a member kind this broker does not know")
	ErrUnknownVisibility = errors.New("projectaccess: dispatch answered a project visibility this broker does not know")
	ErrUnchecked         = errors.New("projectaccess: dispatch could not be asked, so the empty list is allowed unchecked")
	ErrKeptLimited       = errors.New("projectaccess: dispatch gave no usable answer, and last answered that the person is a restricted member")
	// ErrKeptUnread is no ErrUnchecked: the person can be a restricted member.
	ErrKeptUnread  = errors.New("projectaccess: the member kind kept for the person cannot be read")
	ErrNoHeldField = errors.New("projectaccess: dispatch's answer for a person names no held")
	errUnavailable = errors.New("projectaccess: dispatch is unavailable")
	errStillAsking = errors.New("projectaccess: dispatch has not answered a call already in flight")
)

var outageCodes = []string{"DATABASE_UNAVAILABLE", "DATABASE_BUSY", "OIDC_ISSUER_UNAVAILABLE"}

const internalCode = "INTERNAL"

func Unanswered(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, dispatchread.ErrNoAnswer) || errors.Is(err, errUnavailable) || errors.Is(err, errStillAsking)
}

func NoApprover(refusal error, of string) error {
	return &restrictedRefusal{why: "a person Dispatch calls a restricted member is no approver of " + of, refusal: refusal}
}

type restrictedRefusal struct {
	why     string
	refusal error
}

func (e *restrictedRefusal) Error() string { return e.why }

func (e *restrictedRefusal) Unwrap() error { return e.refusal }

type NotVisibleError struct{ Project string }

func (e *NotVisibleError) Error() string { return ErrNotVisible.Error() + ": " + e.Project }

func (e *NotVisibleError) Unwrap() error { return ErrNotVisible }

type NotPublicError struct{ Project string }

func (e *NotPublicError) Error() string {
	return "projectaccess: names a project that is not public: " + e.Project
}

const UncheckableCode = "MEMBER_KIND_UNCHECKABLE"

type MemberKindUncheckable struct {
	Person string
	Err    error
}

func (e *MemberKindUncheckable) Error() string {
	return "whether Dispatch calls " + e.Person + " a restricted member cannot be read: " + uncheckableReason(e.Err)
}

func (e *MemberKindUncheckable) Unwrap() error { return e.Err }

func (e *MemberKindUncheckable) CallerEnded() bool { return errors.Is(e.Err, context.Canceled) }

// UnreadKindError says in fixed words why a person's member kind could not be read. The text of Err, an
// error of Client.MemberKind or ClassifyMember, can hold the person's address, so a log line or an answer
// that must not name the person takes this error in its place.
type UnreadKindError struct{ Err error }

func (e *UnreadKindError) Error() string { return uncheckableReason(e.Err) }

func (e *UnreadKindError) Unwrap() error { return e.Err }

func uncheckableReason(err error) string {
	switch {
	case errors.Is(err, dispatchread.ErrBrokerRefused):
		return "Dispatch refused the broker's own account"
	case errors.Is(err, ErrUnknownMemberKind):
		return "Dispatch answered a member kind this broker does not know"
	case Unanswered(err) || errors.Is(err, context.Canceled):
		return "the broker could not ask Dispatch"
	}
	return "Dispatch answered what the broker cannot read"
}

func Restricted(ctx context.Context, a Access, person string) (bool, error) {
	kind, err := a.MemberKind(ctx, person)
	if err != nil {
		return false, &MemberKindUncheckable{Person: person, Err: err}
	}
	restricted, err := restrictedKind(kind, person)
	if err != nil {
		return false, &MemberKindUncheckable{Person: person, Err: err}
	}
	return restricted, nil
}

func restrictedKind(kind, person string) (bool, error) {
	switch kind {
	case MemberFull, MemberNone:
		return false, nil
	case MemberRestricted:
		return true, nil
	}
	return false, fmt.Errorf("%w: %q for %s", ErrUnknownMemberKind, kind, person)
}

type ProjectNotFoundError struct {
	Project string
	AskedAt time.Time
}

func (e *ProjectNotFoundError) Error() string { return ErrProjectNotFound.Error() + ": " + e.Project }

func (e *ProjectNotFoundError) Unwrap() error { return ErrProjectNotFound }

// Answer is Dispatch's answer for one project and one person.
type Answer struct {
	// Project is the project's key.
	Project string `json:"project"`
	// Visibility is VisibilityPublic or VisibilityPrivate: *Client answers ErrUnknownVisibility
	// for any other, and never an Answer.
	Visibility string `json:"visibility"`
	// Owner is the owner's login.
	Owner string `json:"owner"`
	// Person is the person asked about, empty for a question that named none.
	Person string `json:"person"`
	// MemberKind is the person's MemberFull, MemberRestricted or MemberNone.
	MemberKind string `json:"member_kind"`
	// Visible is whether the person may see the project, or, for a question naming no person,
	// whether it is public.
	Visible              bool      `json:"visible"`
	SlackChannels        []string  `json:"-"`
	SlackChannelsPresent bool      `json:"-"`
	AskedAt              time.Time `json:"-"`
	Missing              bool      `json:"-"`
}

const (
	VisibilityPublic  = "public"
	VisibilityPrivate = "private"
)

func (a Answer) Private() bool { return a.Visibility == VisibilityPrivate }

func (a Answer) Public() bool { return a.Visibility == VisibilityPublic }

type Access interface {
	Access(ctx context.Context, project, person string) (Answer, error)
	MemberKind(ctx context.Context, person string) (string, error)
	States(ctx context.Context, projects []string) (map[string]Answer, error)
}

type Client struct {
	Commit string

	FailureTTL time.Duration

	// RequireDeadline is whether an answer that a person is not held counts only where it names a deadline.
	RequireDeadline bool

	read dispatchread.Reader
	now  func() time.Time

	mu       sync.Mutex
	answers  map[accessKey]cachedAnswer
	people   map[string]cachedPerson
	failures map[string]failedRead
	flights  map[string]*personFlight
	joined   func()

	kept *keeping
}

type accessKey struct{ project, person string }

type cachedAnswer struct {
	answer          Answer
	projectNotFound bool
	at              time.Time
	counts          accesscount.Counts
}

// refuses is whether the answer keeps its person out. That there is no such project gives no token, but
// it hides no request that names one, so outside a trade it lets people in.
func (cached cachedAnswer) refuses(basis basis) bool {
	return !cached.answer.Visible && (basis.decision != nil || !cached.projectNotFound)
}

func (key accessKey) names() []accesscount.Name { return accesscount.Question(key.project, key.person) }

func New(baseURL string, account ciphertoken.Account, httpClient *http.Client) *Client {
	return NewOn(nil, baseURL, account, httpClient)
}

func NewOn(clk clock.Timeouts, baseURL string, account ciphertoken.Account, httpClient *http.Client) *Client {
	return &Client{
		read:     dispatchread.NewOn(clk, program, baseURL, account, httpClient, requestTimeout, maxAnswerBytes),
		now:      time.Now,
		answers:  map[accessKey]cachedAnswer{},
		people:   map[string]cachedPerson{},
		failures: map[string]failedRead{},
		flights:  map[string]*personFlight{},
	}
}

type freshKey struct{}

func Fresh(ctx context.Context) context.Context {
	return context.WithValue(ctx, freshKey{}, true)
}

func fresh(ctx context.Context) bool {
	marked, _ := ctx.Value(freshKey{}).(bool)
	return marked
}

type askedNowKey struct{}

func AskedNow(ctx context.Context) context.Context {
	return context.WithValue(ctx, askedNowKey{}, true)
}

func isAskedNow(ctx context.Context) bool {
	marked, _ := ctx.Value(askedNowKey{}).(bool)
	return marked || fresh(ctx)
}

type membershipSinceKey struct{}

// MembershipPath is the path of the broker's read of a project's membership.
func MembershipPath(project string) string {
	return "/api/v2/projects/" + url.PathEscape(project) + "/membership"
}

func (c *Client) Access(ctx context.Context, project, person string) (Answer, error) {
	key := accessKey{project: project, person: record.CanonicalLogin(person)}
	ctx = Expect(ctx, key.person, project)
	basis := c.basisOf(ctx, key.names()...)
	since, _ := ctx.Value(membershipSinceKey{}).(time.Time)
	if cached, ok := c.cachedAnswer(key); ok && !fresh(ctx) && !cached.at.Before(since) && basis.takes(cached.counts, cached.refuses(basis)) {
		if cached.projectNotFound {
			return Answer{}, &ProjectNotFoundError{Project: project, AskedAt: cached.at}
		}
		return cached.answer, nil
	}
	query := url.Values{}
	if key.person != "" {
		query.Set("person", key.person)
	}
	counts := c.counts(ctx, key.names()...)
	asked := c.now()
	var wire struct {
		Answer
		SlackChannels *[]string `json:"slack_channels"`
	}
	// arch: sends id=broker-dispatch-check in="Secrets broker" to="Dispatch server" via="HTTP or HTTPS" crosses="Project membership, repository lists, and the issue, specification and ask used to decide access" direction="two-way" when="BROKER_PROJECT_ACCESS_URL or BROKER_JUDGE_DISPATCH_URL"
	status, err := c.get(ctx, MembershipPath(project), query, &wire)
	whole, marked := orKeptPublic(ctx)
	switch {
	case err != nil && c.kept != nil && orKept(ctx) && Unanswered(err):
		return c.keptProject(ctx, key, err)
	case err != nil && c.kept != nil && marked && !fresh(ctx) && Unanswered(err):
		return c.keptPublicForFull(whole, key, err)
	case err != nil:
		return Answer{}, err
	case status == http.StatusNotFound:
		c.keepProject(ctx, key, Answer{}, true, asked, counts)
		c.keepAnswer(key, cachedAnswer{projectNotFound: true, at: asked, counts: counts})
		return Answer{}, &ProjectNotFoundError{Project: project, AskedAt: asked}
	}
	answer := wire.Answer
	if !answer.Public() && !answer.Private() {
		return Answer{}, fmt.Errorf("%w: %q for %s", ErrUnknownVisibility, answer.Visibility, project)
	}
	if wire.SlackChannels != nil {
		answer.SlackChannels, answer.SlackChannelsPresent = *wire.SlackChannels, true
	}
	answer.AskedAt = asked
	c.keepProject(ctx, key, answer, false, asked, counts)
	c.keepAnswer(key, cachedAnswer{answer: answer, at: asked, counts: counts})
	return answer, nil
}

func (c *Client) UseClock(now func() time.Time) { c.now = now }

func (c *Client) States(ctx context.Context, projects []string) (map[string]Answer, error) {
	states := make(map[string]Answer, len(projects))
	ctx = Expect(ctx, "", projects...)
	pending := projects
	for pass := 0; len(pending) > 0; pass++ {
		if pass == maxRecheckPasses {
			return nil, fmt.Errorf("projectaccess: the states of %d projects aged past %s while they were read", len(projects), CacheTTL)
		}
		for _, project := range pending {
			answer, err := c.Access(ctx, project, "")
			var missing *ProjectNotFoundError
			switch {
			case errors.As(err, &missing):
				answer = Answer{Project: project, Missing: true, AskedAt: missing.AskedAt}
			case err != nil:
				return nil, err
			}
			states[project] = answer
		}
		pending = nil
		for _, project := range projects {
			if Stale(c, states[project].AskedAt) {
				pending = append(pending, project)
			}
		}
	}
	return states, nil
}

func (c *Client) cachedAnswer(key accessKey) (cachedAnswer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cached, ok := c.answers[key]
	if !ok || c.now().Sub(cached.at) >= CacheTTL {
		return cachedAnswer{}, false
	}
	return cached, true
}

func (c *Client) keepAnswer(key accessKey, answer cachedAnswer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if held, ok := c.answers[key]; ok && !held.at.Before(answer.at) {
		return
	}
	if len(c.answers) >= maxCached {
		c.sweepLocked()
	}
	if len(c.answers) < maxCached {
		c.answers[key] = answer
	}
}

func (c *Client) sweepLocked() {
	now := c.now()
	for key, cached := range c.answers {
		if now.Sub(cached.at) >= CacheTTL {
			delete(c.answers, key)
		}
	}
	for person, cached := range c.people {
		if now.Sub(cached.at) >= CacheTTL {
			delete(c.people, person)
		}
	}
	ttl := c.failureTTL()
	for person, failed := range c.failures {
		if now.Sub(failed.at) >= ttl {
			delete(c.failures, person)
		}
	}
}

func (c *Client) get(ctx context.Context, path string, query url.Values, into any) (int, error) {
	answer, err := c.read.Get(ctx, c.Commit, path, query)
	if err != nil {
		return 0, err
	}
	if answer.Status != http.StatusOK {
		code := dispatchread.RefusalCode(answer.Body)
		var unanswered bool
		switch answer.Status {
		case http.StatusNotFound:
			if code == projectNotFoundCode {
				return http.StatusNotFound, nil
			}
			return 0, fmt.Errorf("projectaccess: dispatch answered %s 404 with the code %q, which is no answer about a project", path, code)
		case http.StatusRequestTimeout, http.StatusTooManyRequests:
			unanswered = true
		case http.StatusInternalServerError:
			unanswered = code == "" || code == internalCode
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			unanswered = code == "" || slices.Contains(outageCodes, code)
		}
		if unanswered {
			return 0, fmt.Errorf("%w: dispatch answered %s %d with the code %q", errUnavailable, path, answer.Status, code)
		}
		return 0, fmt.Errorf("projectaccess: dispatch answered %s %d with the code %q", path, answer.Status, code)
	}
	if err := json.Unmarshal(answer.Body, into); err != nil {
		return 0, fmt.Errorf("projectaccess: decode dispatch's answer to %s: %w", path, err)
	}
	return http.StatusOK, nil
}

func Visible(ctx context.Context, a Access, person string, projects []string) error {
	_, err := VisibleAsOf(ctx, a, person, projects)
	return err
}

// VisiblePublic is Visible, and answers a NotPublicError for a project that the person sees and that is
// not public.
func VisiblePublic(ctx context.Context, a Access, person string, projects []string) error {
	_, err := visibleAsOf(ctx, a, person, projects, func(project string, answer Answer) error {
		if answer.Visible && !answer.Public() {
			return &NotPublicError{Project: project}
		}
		return unseen(project, answer)
	})
	return err
}

// PublicNow answers those of projects that are public and that the person sees, by what Dispatch says in
// answer to this call and never by what it said before. The error joins the questions that Dispatch gave
// no usable answer to, whose projects are left out too. All are asked at once, so that one question
// without an answer takes no other project's time.
func PublicNow(ctx context.Context, a Access, person string, projects []string) ([]string, error) {
	ctx = Fresh(Expect(ctx, person, projects...))
	answers, failures := make([]Answer, len(projects)), make([]error, len(projects))
	var asking sync.WaitGroup
	for i, project := range projects {
		asking.Go(func() { answers[i], failures[i] = a.Access(ctx, project, person) })
	}
	asking.Wait()
	public := []string{}
	for i, project := range projects {
		switch {
		case errors.Is(failures[i], ErrProjectNotFound):
			failures[i] = nil
		case failures[i] == nil && answers[i].Visible && answers[i].Public():
			public = append(public, project)
		}
	}
	return public, errors.Join(failures...)
}

func VisibleAsOf(ctx context.Context, a Access, person string, projects []string) (time.Time, error) {
	return visibleAsOf(ctx, a, person, projects, unseen)
}

func unseen(project string, answer Answer) error {
	if !answer.Visible {
		return &NotVisibleError{Project: project}
	}
	return nil
}

// SecretMembershipAsOf checks membership as of the project status read and refuses restricted members.
func SecretMembershipAsOf(ctx context.Context, a Access, person, project string, statusAskedAt time.Time) (time.Time, error) {
	return visibleAsOf(context.WithValue(ctx, membershipSinceKey{}, statusAskedAt), a, person, []string{project}, func(project string, answer Answer) error {
		if answer.MemberKind == MemberRestricted {
			return &NotVisibleError{Project: project}
		}
		return unseen(project, answer)
	})
}

func visibleAsOf(ctx context.Context, a Access, person string, projects []string, refusal func(project string, answer Answer) error) (time.Time, error) {
	asked := make(map[string]time.Time, len(projects))
	ctx = Expect(ctx, person, projects...)
	pending := projects
	for pass := 0; len(pending) > 0; pass++ {
		if pass == maxRecheckPasses {
			return time.Time{}, fmt.Errorf("projectaccess: the answers aged past %s while %d projects were checked", CacheTTL, len(projects))
		}
		for _, project := range pending {
			answer, err := a.Access(ctx, project, person)
			if errors.Is(err, ErrProjectNotFound) {
				return time.Time{}, &NotVisibleError{Project: project}
			}
			if err != nil {
				return time.Time{}, err
			}
			if err := refusal(project, answer); err != nil {
				return time.Time{}, err
			}
			asked[project] = answer.AskedAt
		}
		pending = nil
		for _, project := range projects {
			if Stale(a, asked[project]) {
				pending = append(pending, project)
			}
		}
	}
	var oldest time.Time
	for _, at := range asked {
		oldest = Oldest(oldest, at)
	}
	return oldest, nil
}

const maxRecheckPasses = 3

func Stale(a Access, asked time.Time) bool {
	if asked.IsZero() {
		return false
	}
	now := time.Now()
	if clocked, ok := a.(interface{ clock() time.Time }); ok {
		now = clocked.clock()
	}
	return now.Sub(asked) >= CacheTTL
}

func Oldest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

func (c *Client) clock() time.Time { return c.now() }

func ListAllowed(ctx context.Context, a Access, person string, projects []string) error {
	if len(projects) > 0 {
		return Visible(ctx, a, person, projects)
	}
	kind, err := a.MemberKind(AskedNow(ctx), person)
	switch {
	case errors.Is(err, dispatchread.ErrBrokerRefused), errors.Is(err, ErrUnknownMemberKind), errors.Is(err, ErrKeptLimited), errors.Is(err, ErrKeptUnread):
		return err
	case err != nil:
		return fmt.Errorf("%w: %w", ErrUnchecked, err)
	}
	restricted, err := restrictedKind(kind, person)
	switch {
	case err != nil:
		return err
	case restricted:
		return fmt.Errorf("%w: %s", ErrListRequired, person)
	}
	return nil
}
