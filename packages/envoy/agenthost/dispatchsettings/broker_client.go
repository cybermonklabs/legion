package dispatchsettings

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchhttp"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	retryFirstWaitMs   = 15_000
	retryMaxWaitMs     = 60_000
	liveRetryLeastMs   = 1_000
	pathAskEveryMs     = 30_000
	pendingFirstWaitMs = 2_000
	pendingMaxWaitMs   = 30_000
	unregisteredLogMs  = 30 * 60_000
)

var (
	tradeAttemptOnce  sync.Once
	tradeAttemptValue int64
	tradeAttemptForm  = regexp.MustCompile(`^[1-9]\d*$`)
)

func tradeAttemptMs() int64 {
	tradeAttemptOnce.Do(func() {
		tradeAttemptValue = defaultTradeAttemptMs
		text := os.Getenv(tradeAttemptVar)
		if tradeAttemptForm.MatchString(text) {
			if ms, err := strconv.ParseFloat(text, 64); err == nil && ms <= defaultTradeAttemptMs {
				tradeAttemptValue = int64(ms)
			}
		}
	})
	return tradeAttemptValue
}

type brokerToken struct {
	accessToken string
	expiresAt   time.Time
	scope       string
	pathProblem string
}

type heldToken struct {
	token    brokerToken
	renewsAt time.Time
}

type retried struct {
	kind    string
	said    string
	refusal *brokerRefusedError
}

type outageGate struct {
	until time.Time
	err   *brokerTradeFailedError
}

type tokenAnswer struct {
	token brokerToken
	err   error
}

type tokenWaiter struct {
	waitForReady bool
	done         chan tokenAnswer
}

type tokenClientOptions struct {
	brokerURL        string
	key              *dpopKey
	holderKey        *dpopKey
	subject          subjectSource
	actor            subjectSource
	session          string
	projects         []string
	launcherDeclined bool
	scope            string
	asOf             string
	held             *hookkit.Held
	log              func(string)
	random           func() float64
}

type brokerTokenClient struct {
	mu          sync.Mutex
	options     tokenClientOptions
	brokerURL   string
	nonce       dpopNonce
	held        *heldToken
	running     bool
	waiters     map[*tokenWaiter]bool
	last        *retried
	since       *time.Time
	failed      int
	pendingSaid *time.Time
	refused     error
	nextAt      time.Time
	pendingWait float64
	retryWait   float64
	outage      *outageGate
	progress    *tradeProgress
	closed      context.Context
	close       context.CancelFunc
	attemptMs   int64
}

func newBrokerTokenClient(options tokenClientOptions) (*brokerTokenClient, error) {
	brokerURL := hookkit.WithoutTrailingSlashes(hookkit.TrimJS(options.brokerURL))
	if brokerURL == "" {
		return nil, errors.New("broker client: no broker URL")
	}
	if _, ok := hookkit.HTTPURL(brokerURL); !ok {
		return nil, errors.New("broker client: the broker URL is not an http or https URL")
	}
	dispatchhttp.HoldURLUserinfo(brokerURL, options.held)
	if options.log == nil {
		options.log = func(string) {}
	}
	if options.random == nil {
		options.random = rand.Float64
	}
	closed, closeFn := context.WithCancel(context.Background())
	return &brokerTokenClient{
		options:     options,
		brokerURL:   brokerURL,
		waiters:     map[*tokenWaiter]bool{},
		pendingWait: pendingFirstWaitMs,
		retryWait:   retryFirstWaitMs,
		closed:      closed,
		close:       closeFn,
		attemptMs:   tradeAttemptMs(),
	}, nil
}

func (c *brokerTokenClient) key() *dpopKey {
	if c.options.holderKey != nil {
		return c.options.holderKey
	}
	return c.options.key
}

func (c *brokerTokenClient) describe() string { return c.options.subject.describe() }

func (c *brokerTokenClient) token(ctx context.Context, waitForReady bool) (brokerToken, error) {
	c.mu.Lock()
	now := time.Now()
	if held := c.held; held != nil && now.Before(held.renewsAt) {
		c.mu.Unlock()
		return held.token, nil
	}
	if held := c.held; held != nil && now.Before(held.token.expiresAt) && c.last != nil {
		c.mu.Unlock()
		return held.token, nil
	}
	if c.closed.Err() != nil {
		c.mu.Unlock()
		return brokerToken{}, tokenClientClosedError{}
	}
	if last := c.last; !waitForReady && c.running && last != nil && last.kind != "pending" {
		c.mu.Unlock()
		return brokerToken{}, newTradeRetryingError(last.said)
	}
	if !c.running {
		if c.refused != nil && now.Before(c.nextAt) {
			refused := c.refused
			c.mu.Unlock()
			return brokerToken{}, refused
		}
		c.refused = nil
		c.start()
	}
	waiter := &tokenWaiter{waitForReady: waitForReady, done: make(chan tokenAnswer, 1)}
	c.waiters[waiter] = true
	c.mu.Unlock()
	select {
	case answer := <-waiter.done:
		return answer.token, answer.err
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.waiters[waiter] {
		answer := <-waiter.done
		return answer.token, answer.err
	}
	delete(c.waiters, waiter)
	if held := c.held; held != nil && time.Now().Before(held.token.expiresAt) {
		return held.token, nil
	}
	return brokerToken{}, c.stopped(ctxAbort(ctx))
}

func (c *brokerTokenClient) tell(answer tokenAnswer, which func(*tokenWaiter) bool) {
	for waiter := range c.waiters {
		if which == nil || which(waiter) {
			delete(c.waiters, waiter)
			waiter.done <- answer
		}
	}
}

func (c *brokerTokenClient) stopped(reason error) error {
	last := c.last
	if last == nil {
		if !c.running {
			return reason
		}
		return newTradeUnansweredError(c.outstanding())
	}
	if last.kind == "pending" {
		return newRegistrationPendingError(c.options.session, last.refusal)
	}
	return newTradeRetryingError(last.said)
}

func (c *brokerTokenClient) outstanding() string {
	who := c.describe()
	if c.progress == nil {
		return "the trade of " + who + " has not reached the secrets broker yet"
	}
	stage, _, sentAt := c.progress.read()
	switch stage {
	case "identity":
		return "the trade of " + who + " has not reached the secrets broker yet: this machine is still reading the identity to trade"
	case "unsent":
		return "the trade of " + who + " has not got its request's body out yet: this machine is still signing its request to the secrets broker, resolving the broker's name, connecting or writing the request's headers"
	case "sent":
		return "the trade of " + who + " has had no answer yet: this machine has received no response headers since its runtime began reading the body of its request to the secrets broker " + secondsToFixed1(time.Since(sentAt).Milliseconds()) + " s ago"
	}
	return "the secrets broker has begun answering the trade of " + who + "; this machine is still reading its answer"
}

func secondsToFixed1(ms int64) string {
	if ms >= 0 && ms%500 == 250 {
		ms += 50
	}
	return strconv.FormatFloat(float64(ms)/1000, 'f', 1, 64)
}

func (c *brokerTokenClient) start() {
	c.running = true
	var first *tradeProgress
	if c.closed.Err() == nil && !time.Now().Before(c.nextAt) {
		first = &tradeProgress{stage: "identity", startedAt: time.Now()}
		c.progress = first
	}
	go func() {
		token, err := c.run(first)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.running = false
		c.tell(tokenAnswer{token: token, err: err}, nil)
	}()
}

func (c *brokerTokenClient) drop(accessToken string, named bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if named && (c.held == nil || c.held.token.accessToken != accessToken) {
		return
	}
	c.held = nil
}

func (c *brokerTokenClient) jittered(ms float64) float64 {
	return math.Round(ms/2 + c.options.random()*(ms/2))
}

func (c *brokerTokenClient) outageLeft(now time.Time) float64 {
	if gate := c.outage; gate != nil && now.Before(gate.until) {
		return float64(gate.until.Sub(now).Milliseconds())
	}
	return 0
}

func (c *brokerTokenClient) gated() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.outage != nil && c.outageLeft(time.Now()) > 0 {
		return c.outage.err
	}
	return nil
}

func (c *brokerTokenClient) run(first *tradeProgress) (brokerToken, error) {
	for {
		progress := first
		first = nil
		if progress == nil {
			c.mu.Lock()
			delay := time.Until(c.nextAt)
			c.mu.Unlock()
			if c.closed.Err() != nil {
				return brokerToken{}, tokenClientClosedError{}
			}
			if delay > 0 {
				select {
				case <-time.After(delay):
				case <-c.closed.Done():
				}
			}
			if c.closed.Err() != nil {
				return brokerToken{}, tokenClientClosedError{}
			}
			progress = &tradeProgress{stage: "identity", startedAt: time.Now()}
			c.mu.Lock()
			c.progress = progress
			c.mu.Unlock()
		}
		attempt, cancel := context.WithTimeout(c.closed, time.Duration(c.attemptMs)*time.Millisecond)
		token, err := c.trade(attempt, progress)
		timedOut := errors.Is(attempt.Err(), context.DeadlineExceeded)
		cancel()
		c.mu.Lock()
		c.progress = nil
		if err != nil {
			if c.closed.Err() != nil {
				c.mu.Unlock()
				return brokerToken{}, tokenClientClosedError{}
			}
			var stage *tradeProgress
			if timedOut {
				stage = progress
			}
			again := c.retried(err, stage)
			c.mu.Unlock()
			if again {
				continue
			}
			return brokerToken{}, err
		}
		if c.pendingSaid != nil && c.since != nil {
			c.options.log("the secrets broker answered this pod's session " + c.options.session + " once it was registered, " + strconv.FormatFloat(math.Round(float64(time.Since(*c.since).Milliseconds())/1000), 'f', -1, 64) + " s and " + strconv.Itoa(c.failed) + " failed trades after the first")
		}
		landed := time.Now()
		renewsAt := renewalAt(token.expiresAt, landed)
		if token.pathProblem == pathTryAgain && landed.Add(pathAskEveryMs*time.Millisecond).Before(renewsAt) {
			renewsAt = landed.Add(pathAskEveryMs * time.Millisecond)
		}
		c.held = &heldToken{token: token, renewsAt: renewsAt}
		c.last, c.since, c.failed, c.pendingSaid = nil, nil, 0, nil
		c.nextAt = time.Time{}
		c.pendingWait, c.retryWait = pendingFirstWaitMs, retryFirstWaitMs
		c.mu.Unlock()
		return token, nil
	}
}

func renewalAt(expiresAt, now time.Time) time.Time {
	left := expiresAt.Sub(now)
	if left <= 0 {
		return now
	}
	return now.Add(left / 2)
}

func (c *brokerTokenClient) retried(err error, timedOut *tradeProgress) bool {
	now := time.Now()
	failure := c.failure(err, timedOut)
	if failure == nil {
		if c.pendingSaid != nil {
			c.options.log("the wait for this pod's session " + c.options.session + " to be registered ended in a refusal no trade cures: " + scrubbed(c.options.held, err.Error()))
		}
		c.held, c.last, c.since, c.pendingSaid = nil, nil, nil, nil
		c.refused = err
		c.nextAt = now.Add(time.Duration(c.jittered(c.retryWait)) * time.Millisecond)
		c.retryWait = math.Min(c.retryWait*2, retryMaxWaitMs)
		return false
	}
	var wait float64
	if failure.kind == "pending" {
		wait = c.jittered(c.pendingWait)
		c.pendingWait = math.Min(c.pendingWait*2, pendingMaxWaitMs)
	} else {
		wait = c.jittered(c.retryWait)
		c.retryWait = math.Min(c.retryWait*2, retryMaxWaitMs)
	}
	held := c.held
	live := held != nil && now.Before(held.token.expiresAt)
	if live {
		half := math.Ceil(float64(held.token.expiresAt.Sub(now).Milliseconds()) / 2)
		if held.token.pathProblem == pathTryAgain {
			wait = pathAskEveryMs
		} else {
			wait = math.Min(wait, math.Max(liveRetryLeastMs, half))
		}
	}
	wait = math.Max(wait, c.outageLeft(now))
	c.nextAt = now.Add(time.Duration(wait) * time.Millisecond)
	c.last = failure
	if c.since == nil {
		c.since = &now
	}
	c.failed++
	if live {
		c.tell(tokenAnswer{token: held.token}, nil)
	} else {
		c.held = nil
		if failure.kind != "pending" {
			told := newTradeRetryingError(failure.said)
			c.tell(tokenAnswer{err: told}, func(waiter *tokenWaiter) bool { return !waiter.waitForReady })
		}
	}
	if failure.kind == "pending" {
		if c.pendingSaid != nil && now.Sub(*c.pendingSaid) < unregisteredLogMs*time.Millisecond {
			return true
		}
		c.pendingSaid = &now
	}
	c.options.log(failure.said + "; trading again in " + strconv.FormatFloat(math.Ceil(wait/1000), 'f', -1, 64) + " s (" + strconv.Itoa(c.failed) + " failed, the first " + strconv.FormatFloat(math.Round(float64(now.Sub(*c.since).Milliseconds())/1000), 'f', -1, 64) + " s ago)")
	return true
}

func (c *brokerTokenClient) failure(err error, timedOut *tradeProgress) *retried {
	if isFinalRefusal(err) {
		return nil
	}
	if refused, ok := err.(*brokerRefusedError); ok {
		if refused.podSessionUnregistered {
			said := "the secrets broker has no registration for this pod's session " + c.options.session + " yet"
			if refused.said != "" {
				said += " (" + refused.said + ")"
			}
			return &retried{kind: "pending", refusal: refused, said: said}
		}
		return &retried{kind: "busy", said: refused.message}
	}
	if locked, ok := err.(*lockHeldError); ok {
		return &retried{kind: "unsent", said: "the trade of " + c.describe() + " could not be made: " + scrubbed(c.options.held, locked.message)}
	}
	if timedOut != nil {
		who := c.describe()
		within := "within " + hookkit.FormatJSNumber(float64(c.attemptMs)/1000) + " s"
		stage, startedAt, sentAt := timedOut.read()
		switch stage {
		case "identity":
			return &retried{kind: "unsent", said: "the trade of " + who + " did not reach the secrets broker " + within + ": this machine was still reading the identity to trade"}
		case "unsent":
			return &retried{kind: "unsent", said: "the trade of " + who + " did not get its request's body out " + within + ": this machine was still signing its request to the secrets broker, resolving the broker's name, connecting or writing the request's headers"}
		case "sent":
			return &retried{kind: "unanswered", said: "the trade of " + who + " had no answer " + within + ": this machine received no response headers after its runtime began reading the body of its request to the secrets broker " + secondsToFixed1(sentAt.Sub(startedAt).Milliseconds()) + " s into that time"}
		case "answered":
			return &retried{kind: "unanswered", said: "the secrets broker began answering the trade of " + who + ", but this machine had not read its answer " + within}
		}
	}
	if failed, ok := err.(*brokerTradeFailedError); ok {
		return &retried{kind: "unanswered", said: failed.message}
	}
	return &retried{kind: "unsent", said: "the trade of " + c.describe() + " could not be made: " + scrubbed(c.options.held, err.Error())}
}

func (c *brokerTokenClient) trade(ctx context.Context, progress *tradeProgress) (brokerToken, error) {
	if err := c.gated(); err != nil {
		return brokerToken{}, err
	}
	if spending, ok := c.options.subject.(spendingSource); ok {
		var leastLife time.Duration
		if c.options.scope == scopeRead {
			leastLife = readLeastLifeMs * time.Millisecond
		}
		var token brokerToken
		err := spending.spend(ctx, leastLife, func(subject subjectToken) error {
			var err error
			token, err = c.exchange(ctx, subject, progress)
			return err
		})
		return token, err
	}
	subject, err := c.options.subject.read(ctx)
	if err != nil {
		return brokerToken{}, err
	}
	return c.exchange(ctx, subject, progress)
}

func (c *brokerTokenClient) exchange(ctx context.Context, subject subjectToken, progress *tradeProgress) (brokerToken, error) {
	endpoint, object, answer, err := c.grant(ctx, subject, progress)
	if err != nil {
		return brokerToken{}, err
	}
	return c.read(endpoint, object, answer)
}

func (c *brokerTokenClient) grant(ctx context.Context, subject subjectToken, progress *tradeProgress) (string, hookkit.Object, grantAnswer, error) {
	if err := c.gated(); err != nil {
		return "", nil, grantAnswer{}, err
	}
	holding(c.options.held, subject.token)
	form := []formField{{"subject_token", subject.token}, {"subject_token_type", subject.tokenType}}
	if c.options.session != "" {
		form = append(form, formField{formSession, c.options.session})
	}
	if len(c.options.projects) > 0 {
		form = append(form, formField{formProjects, strings.Join(c.options.projects, " ")})
	}
	if c.options.scope != "" {
		form = append(form, formField{formScope, c.options.scope})
	}
	if c.options.asOf != "" {
		form = append(form, formField{formAsOf, c.options.asOf})
	}
	if c.options.launcherDeclined {
		form = append(form, formField{formLauncherCredential, formLauncherDeclined})
	}
	if c.options.actor != nil {
		actor, err := c.options.actor.read(ctx)
		if err != nil {
			return "", nil, grantAnswer{}, &namedError{message: "read the machine this person signed in on: " + err.Error(), name: "Error", cause: err}
		}
		tokenType := actor.tokenType
		if tokenType == subjectTokenTypeGoogle {
			tokenType = actorTokenTypeMachine
		}
		form = append(form, formField{"actor_token", holding(c.options.held, actor.token)}, formField{"actor_token_type", tokenType})
	}
	endpoint := c.brokerURL + tokenPath
	answer, err := grantRequest(ctx, grantCall{
		endpoint:      endpoint,
		grantType:     grantTypeTokenExchange,
		clientID:      exchangeClientID,
		form:          form,
		key:           c.options.key,
		holderKey:     c.options.holderKey,
		nonce:         &c.nonce,
		progress:      progress,
		tokenExchange: true,
		insecure:      true,
	})
	if err != nil {
		var context refusalContext
		if person, ok := c.options.subject.(personSource); ok {
			named := person.person()
			context.person = &named
		}
		if c.options.session != "" {
			session := c.options.session
			context.session = &session
		}
		failed := brokerRefusal("trade", c.describe(), endpoint, err, context, answer.body, c.options.held)
		if tradeFailed, ok := failed.(*brokerTradeFailedError); ok && tradeFailed.retryAfterMs > 0 {
			c.mu.Lock()
			c.outage = &outageGate{until: time.Now().Add(time.Duration(tradeFailed.retryAfterMs) * time.Millisecond), err: tradeFailed}
			c.mu.Unlock()
		}
		return "", nil, answer, failed
	}
	return hookkit.URLForText(endpoint, brokerURLSetting), answer.object, answer, nil
}

func (c *brokerTokenClient) read(endpoint string, answered hookkit.Object, raw grantAnswer) (brokerToken, error) {
	failed := func(what string) (brokerToken, error) {
		return brokerToken{}, &brokerTradeFailedError{message: "the broker at " + endpoint + " answered " + what}
	}
	tokenType := ""
	if body, ok := raw.body.(hookkit.Object); ok {
		if written, present := body.Get("token_type"); present {
			tokenType, _ = written.(string)
		}
	}
	if strings.ToLower(tokenType) != strings.ToLower(tokenTypeDPoP) {
		return failed("a token_type that is not DPoP, and this grant mints DPoP-bound tokens alone")
	}
	if refresh, present := answered.Get("refresh_token"); present && refresh != "" {
		return failed("a refresh token, which this grant never issues; a renewal trades a fresh identity token instead")
	}
	if required, _ := answered.Get(answerProjectsRequired); required == true {
		return brokerToken{}, newProjectsRequiredError(c.describe())
	}
	seconds := 0.0
	if given, present := answered.Get("expires_in"); present {
		seconds, _ = given.(float64)
	}
	if !(seconds > 0) {
		return failed("no usable expires_in (a positive number of seconds)")
	}
	if text, isText := valueOf(answered, "credential_expires_at").(string); isText && text != "" {
		if _, ok := jsDate(text); !ok {
			return failed("a credential_expires_at that is no RFC 3339 time")
		}
	}
	if place, present := answered.Get("envoy_path_place"); present && place != nil && place != hookkit.Undefined && !isPathPlace(place) {
		return failed("an envoy_path_place that is no count")
	}
	accessToken, _ := valueOf(answered, "access_token").(string)
	holding(c.options.held, accessToken)
	told := func(name string) (string, bool) {
		value, present := answered.Get(name)
		if !present || value == nil || value == hookkit.Undefined {
			return "", true
		}
		text, ok := value.(string)
		return text, ok
	}
	if _, ok := told("envoy_path"); !ok {
		return failed("a envoy_path that is no text")
	}
	problem, ok := told("envoy_path_problem")
	if !ok {
		return failed("a envoy_path_problem that is no text")
	}
	if _, ok := told("envoy_list_differs"); !ok {
		return failed("a envoy_list_differs that is no text")
	}
	scope, _ := valueOf(answered, "scope").(string)
	return brokerToken{
		accessToken: accessToken,
		expiresAt:   time.Now().Add(time.Duration(seconds * float64(time.Second))),
		scope:       scope,
		pathProblem: problem,
	}, nil
}

func isPathPlace(value any) bool {
	number, ok := jsNumberValue(value)
	return ok && number >= 0 && number <= 9007199254740991 && number == math.Trunc(number)
}

func jsDate(text string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02T15:04", "2006-01-02", time.RFC1123, time.RFC1123Z} {
		if at, err := time.Parse(layout, text); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}
