package oauth_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEveryLiveIntrospectionStatesItsValidity(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{
		project: {Visibility: "private", Owner: person},
	}, person, servedBob)
	f := newExchangeFixture(t, d.configure)
	key := newKey(t)
	f.registers(t, account, "pod-validity", "validity-session")
	named := f.exchanged(t, exchangeForm(f.podToken(t, "pod-validity", nil), oauthwire.SubjectTokenTypeKubernetes, "validity-session"), key)
	machine := f.devBoxToken(t, key, person)
	read := f.exchanged(t, f.readPodForm(t), key)
	unknownExpiry := f.devBoxToken(t, newKey(t), servedBob)
	for _, row := range []struct {
		name, token string
	}{
		{"named pod", named},
		{"machine login without a projects claim", machine},
		{"personless read entry", read},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := f.introspected(t, row.token)
			if !answer.Active || answer.ValidFor == nil || *answer.ValidFor != 6 {
				t.Fatalf("a newly minted %s token = %+v, want active with valid_for 6", row.name, answer)
			}
		})
	}

	_, signature, _ := strings.Cut(unknownExpiry, ".")
	if tag, err := f.pool.Exec(t.Context(), `update oauth_access_tokens
		set request = request #- '{session,expires_at,access_token}' where signature = $1`, signature); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("remove the token's stored expiry: %v, want its one row updated", err)
	}
	answer := f.introspected(t, unknownExpiry)
	if !answer.Active || answer.ExpiresAt != 0 || answer.ValidFor == nil || *answer.ValidFor != 0 {
		t.Fatalf("a live token with no stored expiry = %+v, want active, no exp and explicit valid_for 0", answer)
	}

	f.expire(t, named)
	if answer := f.introspected(t, named); !reflect.DeepEqual(answer, oauthwire.Introspection{}) {
		t.Fatalf("an expired token = %+v, want the empty inactive answer", answer)
	}

	d.hold(person)
	answer = f.introspected(t, machine)
	if !answer.Active || !answer.Held || answer.Thumbprint != thumbprint(t, key) || answer.ValidFor == nil || *answer.ValidFor != 6 {
		t.Fatalf("a held machine token = %+v, want active, held, its original key and valid_for 6: a hold revokes nothing", answer)
	}
	d.refuseAccount()
	answer, err := f.provider.IntrospectAs(context.Background(), machine, testReader)
	var uncheckable *oauth.HoldUncheckableError
	if !errors.As(err, &uncheckable) || !reflect.DeepEqual(answer, oauthwire.Introspection{}) {
		t.Fatalf("an uncheckable hold = %+v, %v, want an empty answer and HoldUncheckableError", answer, err)
	}
	answer = f.introspected(t, read)
	if !answer.Active || answer.Person != "" || answer.Service != readService || answer.ValidFor == nil || *answer.ValidFor != 6 {
		t.Fatalf("the personless control while Dispatch refuses the broker = %+v, want its live service identity and valid_for 6", answer)
	}
}

// If this test fails because it is brittle, delete it.
func TestIntrospectionBoundsValidityByStoredExpiry(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	token := f.exchanged(t, f.readPodForm(t), newKey(t))
	_, signature, _ := strings.Cut(token, ".")
	expires := time.Now().Add(7 * time.Second)
	if tag, err := f.pool.Exec(t.Context(), `update oauth_access_tokens set expires_at = $2,
		request = jsonb_set(request, '{session,expires_at,access_token}', to_jsonb($2::timestamptz))
		where signature = $1`, signature, expires); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("shorten the token's stored expiry: %v, want its one row updated", err)
	}
	answer := f.introspected(t, token)
	if !answer.Active || answer.ExpiresAt != expires.Unix() || answer.ValidFor == nil || *answer.ValidFor > 5 {
		t.Fatalf("the token expiring in seven seconds = %+v, want active, its stored exp and valid_for at most 5", answer)
	}
}

func TestABatchCountsValidityAsIntrospectDoesAtTheSameMoment(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, nil, person, servedBob)
	moment := time.Now().Add(time.Hour).Truncate(time.Second).Add(500 * time.Millisecond)
	f := newExchangeFixture(t, func(c *oauth.Config) {
		d.configure(c)
		c.IntrospectionNow = func() time.Time { return moment }
	})
	d.standIn.SetNotHeldUntil(person, moment.Add(2800*time.Millisecond))
	ada := f.devBoxToken(t, newKey(t), person)
	expiring := f.devBoxToken(t, newKey(t), servedBob)
	capped := f.devBoxToken(t, newKey(t), servedBob)
	for token, expires := range map[string]time.Time{
		ada: moment.Add(time.Hour), expiring: moment.Add(5600 * time.Millisecond), capped: moment.Add(time.Hour),
	} {
		_, signature, _ := strings.Cut(token, ".")
		if tag, err := f.pool.Exec(t.Context(), `update oauth_access_tokens set expires_at = $2,
			request = jsonb_set(request, '{session,expires_at,access_token}', to_jsonb($2::timestamptz))
			where signature = $1`, signature, expires); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set the token's stored expiry: %v, want its one row updated", err)
		}
	}
	rows := []struct {
		name, token, validFor string
	}{
		{"ada, served until 2.8 s on", ada, "2"},
		{"bob's token expiring 5.6 s on", expiring, "4"},
		{"bob's token expiring an hour on", capped, "6"},
		{"ada again", ada, "2"},
		{"a token the broker never issued", "not-issued", "none"},
	}
	tokens := make([]string, len(rows))
	for i, row := range rows {
		tokens[i] = row.token
	}
	results, err := f.provider.IntrospectBatch(t.Context(), tokens, batchReader)
	if err != nil || len(results) != len(rows) {
		t.Fatalf("IntrospectBatch = %d results, %v; want %d", len(results), err, len(rows))
	}
	count := func(answer oauthwire.Introspection) string {
		if answer.ValidFor == nil {
			return "none"
		}
		return strconv.FormatInt(*answer.ValidFor, 10)
	}
	for i, row := range rows {
		single, err := f.provider.IntrospectAs(t.Context(), row.token, batchReader)
		if err != nil || results[i].Err != nil {
			t.Fatalf("%s: Introspect failed with %v and the batch with %v, want both to answer", row.name, err, results[i].Err)
		}
		got := results[i].Answer
		if !reflect.DeepEqual(got, single) {
			t.Errorf("%s: the batch answers valid_for %s at position %d and Introspect %s at the same moment (batch %+v, Introspect %+v)",
				row.name, count(got), i, count(single), got, single)
		}
		if count(got) != row.validFor {
			t.Errorf("%s: the batch answers valid_for %s, want %s", row.name, count(got), row.validFor)
		}
	}
}

func TestExchangeAccessExpiryAndBatchValidationUseTheSelectedClock(t *testing.T) {
	t.Parallel()
	selected := clocktest.New(time.Now().UTC().Truncate(time.Second).Add(2 * time.Hour))
	f := newExchangeFixture(t, func(c *oauth.Config) {
		c.AccessLifetime = 20 * time.Second
		c.AccessTokenNow, c.IntrospectionNow = selected.Now, selected.Now
		c.Exchange.Clock = clocktest.WithNow(clock.Real(), selected.Now)
	})
	f.registers(t, account, "selected-clock-pod", "selected-clock-session")
	status, body := f.exchange(t, exchangeForm(f.podToken(t, "selected-clock-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "selected-clock-session"), newKey(t))
	token := accessTokenOf(t, status, body)
	expiry := selected.Now().Add(20 * time.Second)
	f.requireAccessExpiry(t, token, body, expiry, 20)
	random, signature, found := strings.Cut(token, ".")
	if !found || strings.Contains(signature, ".") {
		t.Fatal("the provider did not issue an unprefixed two-part access token")
	}
	tokens := []string{token, random + ".AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", random, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA." + signature, token}
	for _, row := range []struct {
		name     string
		at       time.Time
		active   bool
		validFor int64
	}{
		{"remaining validity", expiry.Add(-6 * time.Second), true, 5},
		{"strictly before", expiry.Add(-time.Nanosecond), true, 0},
		{"equal", expiry, true, 0},
		{"strictly after", expiry.Add(time.Nanosecond), false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			selected.Set(row.at)
			batch, err := f.provider.IntrospectBatch(t.Context(), tokens, batchReader)
			if err != nil || len(batch) != len(tokens) {
				t.Fatalf("IntrospectBatch = %d results, %v, want %d", len(batch), err, len(tokens))
			}
			for i, presented := range tokens {
				single, err := f.provider.IntrospectAs(t.Context(), presented, batchReader)
				if err != nil || batch[i].Err != nil || !reflect.DeepEqual(single, batch[i].Answer) {
					t.Fatalf("position %d: scalar=%+v, %v; batch=%+v, %v", i, single, err, batch[i].Answer, batch[i].Err)
				}
				live := row.active && presented == token
				if single.Active != live {
					t.Fatalf("position %d active=%t, want %t at %s", i, single.Active, live, row.at)
				}
				if live && (single.ExpiresAt != expiry.Unix() || single.ValidFor == nil || *single.ValidFor != row.validFor) {
					t.Fatalf("position %d = %+v, want exp %d and valid_for %d", i, single, expiry.Unix(), row.validFor)
				}
				if !live && !reflect.DeepEqual(single, oauthwire.Introspection{}) {
					t.Fatalf("position %d inactive answer = %+v, want empty", i, single)
				}
			}
		})
	}
}

func TestTheBrokerRigUsesItsAccessClockForIssuedAndIntrospectedExpiry(t *testing.T) {
	t.Parallel()
	selected := clocktest.New(time.Now().UTC().Truncate(time.Second).Add(2 * time.Hour))
	rig := ciphertest.NewRig(t, ciphertest.WithAccessLifetime(20*time.Second), ciphertest.WithAccessClock(selected))
	form := exchangeForm(rig.MintSubjectToken(t, ciphertest.ExchangeAccount, "access-clock-pod"), oauthwire.SubjectTokenTypeKubernetes, ciphertest.ExchangeSession)
	result := postToken(rig.URL+"/v1/oauth/token", form, dpopProof(t, newKey(t), rig.URL+"/v1/oauth/token"))
	if result.err != nil {
		t.Fatal(result.err)
	}
	body := result.body
	token := accessTokenOf(t, result.status, body)
	want := selected.Now().Add(20 * time.Second)
	if body["expires_in"] != float64(20) {
		t.Fatalf("expires_in = %v, want 20", body["expires_in"])
	}
	answer := rig.Introspect(t, token)
	if !answer.Active || answer.ExpiresAt != want.Unix() || answer.ValidFor == nil || *answer.ValidFor != 6 {
		t.Fatalf("introspection = %+v, want active with exp %d and valid_for 6", answer, want.Unix())
	}
	selected.Advance(14 * time.Second)
	answer = rig.Introspect(t, token)
	if !answer.Active || answer.ExpiresAt != want.Unix() || answer.ValidFor == nil || *answer.ValidFor != 5 {
		t.Fatalf("introspection after fourteen selected seconds = %+v, want active with exp %d and valid_for 5", answer, want.Unix())
	}
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		ciphertest.ExchangeProject: {Visibility: "private", Owner: ciphertest.ExchangePerson},
	}, map[string]string{ciphertest.ExchangePerson: projectaccess.MemberFull})
	deadline := selected.Now().Add(5 * time.Second)
	dispatch.SetNotHeldUntil(ciphertest.ExchangePerson, deadline)
	heldRig := ciphertest.NewRig(t, ciphertest.WithAccessLifetime(20*time.Second),
		ciphertest.WithDispatchAccess(dispatch.URL, dispatch.Account, nil), ciphertest.WithAccessClock(selected))
	heldForm := exchangeForm(heldRig.MintSubjectToken(t, ciphertest.ExchangeAccount, "access-clock-held-pod"), oauthwire.SubjectTokenTypeKubernetes, ciphertest.ExchangeSession)
	heldResult := postToken(heldRig.URL+"/v1/oauth/token", heldForm, dpopProof(t, newKey(t), heldRig.URL+"/v1/oauth/token"))
	if heldResult.err != nil {
		t.Fatal(heldResult.err)
	}
	heldToken := accessTokenOf(t, heldResult.status, heldResult.body)
	if answer := heldRig.Introspect(t, heldToken); !answer.Active || answer.ValidFor == nil || *answer.ValidFor != 5 {
		t.Fatalf("held-rig introspection before deadline = %+v, want active with valid_for 5", answer)
	}
	selected.Set(deadline)
	if answer := heldRig.Introspect(t, heldToken); !answer.Active || answer.Held || answer.NotHeldUntil != oauthwire.NotHeldUntilPassed || answer.ValidFor == nil || *answer.ValidFor != 0 {
		t.Fatalf("held-rig introspection at deadline = %+v, want active with not_held_until %d and valid_for 0", answer, oauthwire.NotHeldUntilPassed)
	}
}

type releaseAnswerTransport struct {
	pauseNext atomic.Bool
	asked     chan struct{}
	reply     chan struct{}
}

func (r *releaseAnswerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if r.pauseNext.Swap(false) {
		close(r.asked)
		select {
		case <-r.reply:
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	}
	return http.DefaultTransport.RoundTrip(req)
}

type releaseSavePause struct {
	projectaccess.Keeper
	started chan time.Time
	resume  chan struct{}
	done    chan struct{}
}

func (s *releaseSavePause) KeepPersonAnswer(ctx context.Context, person, kind string, kindAt time.Time, held *bool, at time.Time, until *time.Time, count int64) (bool, error) {
	if held != nil && !*held {
		s.started <- at
		<-s.resume
		defer close(s.done)
		return false, errors.New("the keeper could not save this release")
	}
	return s.Keeper.KeepPersonAnswer(ctx, person, kind, kindAt, held, at, until, count)
}

func TestIntrospectionHonorsATimelyReleaseWhileItsSaveWaits(t *testing.T) {
	t.Parallel()
	// The gate bounds its ask by the context's deadline as read on clk, and this test moves clk a
	// minute past the real clock: a real deadline, such as testwait.Context's, would leave the gate
	// no time to ask Dispatch. The testwait waits below bound the test.
	ctx := t.Context()
	dispatch := newHoldDispatch(t, nil, person)
	clk := clocktest.New(time.Now())
	transport := &releaseAnswerTransport{asked: make(chan struct{}), reply: make(chan struct{})}
	reply := sync.OnceFunc(func() { close(transport.reply) })
	defer reply()
	access := projectaccess.NewOn(clk, dispatch.standIn.URL, dispatch.account, &http.Client{Transport: transport})
	access.UseClock(clk.Now)
	access.Keep(dispatch.store, nil, nil)
	gate := hold.New(hold.Config{Access: access, Clock: clk, Now: clk.Now})
	f := newExchangeFixture(t, func(cfg *oauth.Config) {
		cfg.Exchange.Projects, cfg.Exchange.Hold = access, gate
		cfg.IntrospectionNow = clk.Now
	})
	token := f.devBoxToken(t, newKey(t), person)
	dispatch.standIn.SetHeld(person, true)
	clk.Advance(projectaccess.CacheTTL)
	lastHeld := clk.Now()
	answer, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || !answer.Active || !answer.Held || answer.ValidFor == nil || *answer.ValidFor != 6 {
		t.Fatalf("the last held answer was active=%t held=%t valid_for=%v, %v; want active, held and valid for 6 seconds", answer.Active, answer.Held, answer.ValidFor, err)
	}
	prior, found, err := dispatch.store.PersonStanding(ctx, person)
	if err != nil || !found || !prior.Held {
		t.Fatalf("the last durable answer was %+v, found=%t, err=%v; want held", prior, found, err)
	}

	save := &releaseSavePause{Keeper: dispatch.store, started: make(chan time.Time, 1), resume: make(chan struct{}), done: make(chan struct{})}
	finish := sync.OnceFunc(func() { close(save.resume) })
	defer finish()
	access.Keep(save, nil, nil)
	clk.Advance(projectaccess.CacheTTL)
	dispatch.standIn.SetHeld(person, false)
	transport.pauseNext.Store(true)
	first := make(chan error, 1)
	go func() {
		_, err := f.provider.IntrospectAs(ctx, token, testReader)
		first <- err
	}()
	testwait.Receive(t, "the new shared Dispatch question", (<-chan struct{})(transport.asked))
	clk.Advance(hold.AskTimeout - 50*time.Millisecond)
	reply()
	released := testwait.Receive(t, "Dispatch's not-held reply to reach its blocked save", (<-chan time.Time)(save.started))
	if !released.After(prior.AsOf) {
		t.Fatalf("the release as of %v must follow the saved hold as of %v", released, prior.AsOf)
	}
	clk.Advance(850 * time.Millisecond)
	answer, err = f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || !answer.Active || answer.ValidFor == nil {
		t.Fatalf("the introspection during the blocked save was active=%t valid_for=%v, %v", answer.Active, answer.ValidFor, err)
	}
	if answer.Held {
		sent := clk.Now().Sub(lastHeld)
		cutoff := sent + time.Duration(*answer.ValidFor)*time.Second
		t.Errorf("introspection at %v served the old hold for %d seconds, until %v; want the timely not-held answer", sent, *answer.ValidFor, cutoff)
	}
	finish()
	testwait.Receive(t, "the failing save to finish", (<-chan struct{})(save.done))
	if err := testwait.Receive(t, "the introspection that started the question", (<-chan error)(first)); err != nil {
		t.Fatalf("the introspection that started the question: %v", err)
	}

	dispatch.standIn.SetDown(true)
	restarted := projectaccess.NewOn(clk, dispatch.standIn.URL, dispatch.account, nil)
	restarted.UseClock(clk.Now)
	restarted.Keep(dispatch.store, nil, nil)
	if got := hold.New(hold.Config{Access: restarted, Clock: clk, Now: clk.Now}).Decide(ctx, person); got.Kind != hold.Held {
		t.Fatalf("after restart with the release unwritten and Dispatch down: %v, want the durable hold", got)
	}
}

func TestLiveIntrospectionEmitsAtMostSixSeconds(t *testing.T) {
	t.Parallel()
	moment := time.Now().Add(time.Hour).Truncate(time.Second)
	d := newHoldDispatch(t, nil, person)
	f := newExchangeFixture(t, func(c *oauth.Config) {
		d.configure(c)
		c.IntrospectionNow = func() time.Time { return moment }
	})
	token := f.devBoxToken(t, newKey(t), person)
	_, signature, _ := strings.Cut(token, ".")
	for _, row := range []struct {
		name         string
		expires      time.Time
		holdDeadline time.Time
		want         int64
	}{
		{"unconstrained", moment.Add(time.Hour), time.Time{}, 6},
		{"expiry", moment.Add(5 * time.Second), time.Time{}, 4},
		{"hold", moment.Add(time.Hour), moment.Add(3 * time.Second), 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			if tag, err := f.pool.Exec(t.Context(), `update oauth_access_tokens set expires_at = $2,
				request = jsonb_set(request, '{session,expires_at,access_token}', to_jsonb($2::timestamptz))
				where signature = $1`, signature, row.expires); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("set the token's stored expiry: %v", err)
			}
			d.standIn.SetNotHeldUntil(person, row.holdDeadline)
			d.pastCache()
			answer, err := f.provider.IntrospectAs(t.Context(), token, testReader)
			if err != nil {
				t.Fatal(err)
			}
			if !answer.Active || answer.ValidFor == nil || *answer.ValidFor != row.want {
				t.Fatalf("live %s introspection = %+v, want valid_for %d", row.name, answer, row.want)
			}
		})
	}
}
