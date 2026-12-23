// deadline_test.go checks that a live answer admits a request only
// before its deadline, the moment the verifier sent the introspection that produced it plus the
// validity the answer names (Introspection.ValidFor), measured on the verifier's own monotonic
// clock. The deadline is checked for the request that opened the introspection, for each request
// that waited on it, for each request the cache serves and again once a proof's replay store has
// answered, where an answer that ran out meanwhile has the broker asked once more; one
// introspection is in flight for each token; the cache retains 44,000 answers; the
// verifier counts its peak of live tokens past what the cache retains; and an answer that names no
// validity, as an older broker's does, admits nobody.
package ciphertoken_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"authelia.com/provider/oauth2/handler/rfc9449"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// monotonic is a test's own clock for answers' deadlines (ciphertoken.SetElapsed): the time since
// the rig began, which only advance moves. A step of the wall clock the address buckets read
// (rig.clock) leaves it where it is, as a step of a machine's clock leaves the monotonic reading
// Go subtracts time.Now readings by. What the test cannot show is that guarantee of Go's own:
// that production's elapsed clock, two time.Now readings subtracted, is monotonic.
type monotonic struct {
	mu sync.Mutex
	at time.Duration
	// next runs once, after the next reading is taken (afterNextReading).
	next func()
	// hook runs after every reading while set (setHook).
	hook func()
}

func (m *monotonic) elapsed() time.Duration {
	m.mu.Lock()
	at, next, hook := m.at, m.next, m.hook
	m.next = nil
	m.mu.Unlock()
	if next != nil {
		next()
	}
	if hook != nil {
		hook()
	}
	return at
}

// afterNextReading has run run once the clock's next reading is taken, before that reading is
// returned: what happens between a reading and the code's next step.
func (m *monotonic) afterNextReading(run func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next = run
}

// setHook installs run to execute after each reading until cleared with nil.
func (m *monotonic) setHook(run func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hook = run
}

func (m *monotonic) advance(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.at += d
}

// deadlineRig is newRig whose verifier measures deadlines on a monotonic clock of the test's own
// (mono), and whose introspections reach the stub broker through a transport that runs what the
// test set (whileInFlight) once the broker has answered and before the answer reaches the
// verifier: what happens while an answer is on its way, such as the time it takes on mono.
type deadlineRig struct {
	*rig
	mono *monotonic

	mu       sync.Mutex
	inFlight func()
}

func newDeadlineRig(t *testing.T, options ...func(*ciphertoken.Options)) *deadlineRig {
	t.Helper()
	r := &deadlineRig{mono: &monotonic{}}
	options = append(options, func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: deadlineTransport{rig: r}}
	})
	r.rig = newRig(t, options...)
	ciphertoken.SetElapsed(r.verifier, r.mono.elapsed)
	return r
}

// whileInFlight sets what runs while each later answer is on its way.
func (r *deadlineRig) whileInFlight(run func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inFlight = run
}

// arriveAfter has each later answer reach the verifier d after its introspection was sent, on mono.
func (r *deadlineRig) arriveAfter(d time.Duration) {
	r.whileInFlight(func() { r.mono.advance(d) })
}

// deadlineTransport is a deadlineRig's transport: the broker's answer, and what the rig runs while
// it is on its way.
type deadlineTransport struct{ rig *deadlineRig }

func (d deadlineTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(request)
	d.rig.mu.Lock()
	run := d.rig.inFlight
	d.rig.mu.Unlock()
	if err == nil && run != nil {
		run()
	}
	return response, err
}

// answerFor is liveToken holding for seconds.
func answerFor(jkt string, seconds int64) ciphertoken.Introspection {
	answer := liveToken(jkt, time.Hour)
	answer.ValidFor = new(seconds)
	return answer
}

// presented is a request presenting token under the DPoP scheme with no proof: enough for
// LiveUntil, which checks none.
func presented(token string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, dispatchOrigin+resourcePath, nil)
	request.Header.Set("Authorization", "DPoP "+token)
	request.RemoteAddr = callerAddress
	return request
}

// unavailable reports whether err is the broker answered as unreachable, and neither a refusal of
// the token nor a passed not-held deadline.
func unavailable(err error) bool {
	return errors.Is(err, ciphertoken.ErrBrokerUnreachable) && !errors.Is(err, ciphertoken.ErrNotActive) &&
		!errors.Is(err, ciphertoken.ErrStandingLapsed)
}

// slowReplay is a replay store whose every record waits, on the rig's mono, for what wait spends
// before the store it wraps answers: a Postgres insert or a NATS create that waits out a reconnect.
type slowReplay struct {
	rfc9449.DPoPReplayStorage
	wait func()
}

func (s slowReplay) CheckAndSetDPoPProofUsed(ctx context.Context, jti, jkt, nonce, htm, htu string, exp time.Time) (bool, error) {
	s.wait()
	return s.DPoPReplayStorage.CheckAndSetDPoPProofUsed(ctx, jti, jkt, nonce, htm, htu, exp)
}

// goCaller runs call on a goroutine of its own and answers that goroutine's id, by which
// readFlights reads it.
func goCaller(t *testing.T, call func()) uint64 {
	t.Helper()
	id := make(chan uint64, 1)
	go func() {
		id <- goroutinetest.ID()
		call()
	}()
	return testwait.Receive(t, "a caller's goroutine to start", id)
}

// flightWait is what one goroutine dump shows of a row's callers of the verifier (readFlights).
type flightWait struct {
	// Unsettled are the callers that have neither returned nor reached the verifier's one select
	// on a flight's answer (Verifier.join), which a caller reaches only once the flight it opened
	// or joined counts it.
	Unsettled []uint64
	// Flights is how many flights the callers opened that have yet to end: each a goroutine that
	// singleflight's DoChan started in one of them.
	Flights int
}

// readFlights reads callers, goroutines goCaller started, from one goroutine dump. No state the
// test can read shows a caller's join of a flight: its last act the test sees, its read of mono,
// comes before its cache lookup and its join.
func readFlights(callers ...uint64) flightWait {
	var read flightWait
	waiting := map[uint64]bool{}
	for _, trace := range goroutinetest.Traces() {
		header, _, _ := strings.Cut(trace, "\n")
		var id uint64
		if _, err := fmt.Sscanf(header, "goroutine %d", &id); err != nil {
			continue
		}
		if slices.Contains(callers, id) {
			waiting[id] = strings.Contains(header, "[select") && strings.Contains(trace, "ciphertoken.(*Verifier).join(")
		}
		if _, created, ok := strings.Cut(trace, "\ncreated by "); ok && strings.Contains(trace, "singleflight.(*Group).doCall(") {
			_, creator, _ := strings.Cut(created, " in goroutine ")
			var parent uint64
			if _, err := fmt.Sscanf(creator, "%d", &parent); err == nil && slices.Contains(callers, parent) {
				read.Flights++
			}
		}
	}
	for _, caller := range callers {
		if waits, live := waiting[caller]; live && !waits {
			read.Unsettled = append(read.Unsettled, caller)
		}
	}
	return read
}

// callersWait has t wait until each of callers has returned or waits on a flight's answer.
func callersWait(t *testing.T, what string, callers ...uint64) {
	t.Helper()
	testwait.Until(t, what, func() (flightWait, bool) {
		read := readFlights(callers...)
		return read, len(read.Unsettled) == 0
	})
}

// TestAnAnswerIsKeptUntilItsSendTimePlusValidFor: a live answer admits a request only before
// the send of its introspection plus its validity, on the verifier's monotonic clock, and admits
// nobody, not even once, at or after it.
//
//   - The initial caller is admitted by an answer that arrived a second into its three, and a
//     cached caller a nanosecond before the send plus three seconds; at that moment the next request
//     introspects again, so the answer's arrival restarted nothing.
//   - A cached answer whose deadline passes while its request's lookup waits on the cache's lock,
//     after the request's first reading, is a miss: that request introspects once more and is
//     admitted, and is not refused as an answer that ran out.
//   - A waiter that joined the flight two seconds after its send is held to the opener's deadline:
//     an answer that arrives a nanosecond before it admits both, one that arrives after it admits
//     neither, and neither request introspects again; one introspection served both.
//   - An answer arriving a nanosecond before its deadline is admitted and kept; one arriving at it
//     or after it is ErrBrokerUnreachable, is not kept, and asked again only by the next request.
//   - No validity, as every answer of a broker before the member, a validity below zero, past
//     eight seconds or not a whole number is ErrBrokerUnreachable, and never kept; eight seconds is
//     admitted.
//   - Zero is expired: ErrExpiring before the token's expiry, ErrNotActive for an answer naming no
//     expiry, and ErrStandingLapsed where the person's not-held deadline bounded it, whether the
//     gate judged it passed or it falls before the expiry; a held answer of zero is the expiry's.
//   - An answer expired on arrival admits none of the requests of its flight, Verify's and
//     LiveUntil's alike, and is not kept.
//   - At the hold boundary, a not-held answer is kept for its validity after the wall clock has
//     passed its not_held_until, and the broker's next answer, the deadline passed and no
//     validity, is ErrStandingLapsed.
//   - Steps of the wall clock, a day forward and two back, with the monotonic clock standing still,
//     keep the answer; the monotonic clock reaching the deadline ends it.
//   - A proof whose replay store answers a nanosecond before the deadline is admitted on its one
//     introspection. One whose store answers at the deadline has the broker asked once more, and
//     the request is decided on that answer, its proof not checked again: admitted as the fresh
//     answer's caller; ErrNotActive where the token was revoked between the two answers;
//     ErrKeyMismatch where the fresh answer names another key; and ErrBrokerUnreachable where the
//     fresh answer also runs out on its way, after two introspections and not three.
//   - A holder's own step between VerifyHeld and Recheck is held to the answer its caller was
//     decided on, which VerifyHeld hands over, and not to what the cache holds. A step that ends a
//     nanosecond short of that answer's deadline admits the caller on the one introspection, the
//     token revoked meanwhile, a cache that retains no answer included, and Recheck answers that
//     deadline as the instant the caller's answer ends. One that reaches it has the broker asked
//     once more, the proof not checked again: the fresh answer's caller until the fresh deadline,
//     ErrNotActive, ErrKeyMismatch and ErrBrokerUnreachable as for the replay store. Where Verify
//     asked again already, a step that reaches the fresh answer's deadline is ErrBrokerUnreachable
//     after two introspections, not three.
//
// Controls, each failing its row: counting the validity from the answer's arrival keeps the answer
// past the send plus three seconds (the first row) and admits the late waiter; counting it from a
// waiter's own arrival admits the late waiter; live checking no deadline admits the answers that
// arrived at or after theirs, the zeros and the expired flight; Verify checking none after the
// proof admits the first answer's caller at the deadline on one introspection, and the revoked,
// the other key's and the slow fresh answer's rows; Verify answering an answer that ran out during
// the proof check ErrBrokerUnreachable with no second introspection fails every row that asks
// again; checking the proof again on the fresh answer refuses the fresh caller as a replay; not
// comparing the fresh answer's key admits the other key; asking a third time costs the slow fresh
// flight a third introspection; deriving the deadline from Options.Now in place of the elapsed
// clock ends the answer at the wall clock's step forward; serving a hit with the reading taken
// after its lookup, whatever its deadline, refuses the request whose lookup waited
// ErrBrokerUnreachable, its answer ran out, after one introspection; Recheck checking no deadline
// admits the first answer's caller on one introspection in every row whose step reaches it, the
// revoked one included; Recheck asking the cache in place of reading the answer it was handed
// costs the uncached row a second introspection; Recheck asking again where Verify did costs the
// step after it a third introspection.
func TestAnAnswerIsKeptUntilItsSendTimePlusValidFor(t *testing.T) {
	t.Run("the initial caller and a cached caller", func(t *testing.T) {
		r := newDeadlineRig(t)
		caller := newSigner(t)
		const token = "a-token-whose-answer-holds-three-seconds"
		r.broker.Says(token, answerFor(caller.jkt, 3))
		r.arriveAfter(time.Second)
		if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
			t.Fatalf("the initial caller, whose answer arrived a second into its three: %v", err)
		}
		r.mono.advance(2*time.Second - time.Nanosecond)
		if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil || r.broker.Count() != 1 {
			t.Fatalf("a cached caller a nanosecond before the send plus three seconds = %v after %d introspections, want the kept answer and 1", err, r.broker.Count())
		}
		r.mono.advance(time.Nanosecond)
		if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil || r.broker.Count() != 2 {
			t.Fatalf("a caller at the send plus three seconds = %v after %d introspections, want a fresh introspection's answer and 2: the answer's arrival starts no deadline", err, r.broker.Count())
		}
	})

	t.Run("a cached answer that runs out while its lookup waits on the cache's lock", func(t *testing.T) {
		r := newDeadlineRig(t)
		caller := newSigner(t)
		const token = "a-token-whose-cached-answer-runs-out-in-the-lookup"
		r.broker.Says(token, answerFor(caller.jkt, 3))
		if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
			t.Fatalf("the request that introspects: %v", err)
		}
		// The next request takes its first reading a nanosecond before the answer's deadline,
		// then waits on the cache's lock, which the test holds until that deadline has passed.
		r.mono.advance(3*time.Second - time.Nanosecond)
		unlock := ciphertoken.LockCache(r.verifier)
		read := make(chan struct{})
		r.mono.afterNextReading(func() { close(read) })
		request := caller.at(resourcePath, token)
		decided := make(chan error, 1)
		go func() {
			_, err := r.verifier.Verify(context.Background(), request)
			decided <- err
		}()
		<-read
		r.mono.advance(time.Nanosecond)
		unlock()
		if err := <-decided; err != nil || r.broker.Count() != 2 {
			t.Fatalf("a cached answer whose deadline passed while its lookup waited = %v after %d introspections, want a fresh introspection's answer and 2: a hit that ran out in its lookup is a miss", err, r.broker.Count())
		}
	})

	t.Run("a flight's own cache hit that runs out while its lookup waits on the cache's lock", func(t *testing.T) {
		assertFlightExpiredCacheHitIntrospects(t, newDeadlineRig(t))
	})

	for _, row := range []struct {
		name     string
		arrival  time.Duration
		admitted bool
	}{
		{"answered a nanosecond before its deadline", 3*time.Second - time.Nanosecond, true},
		{"answered after its deadline", 3500 * time.Millisecond, false},
	} {
		t.Run("a waiter that joins the flight late, "+row.name, func(t *testing.T) {
			r := newDeadlineRig(t)
			caller := newSigner(t)
			const token = "a-token-a-waiter-joins-the-flight-of"
			r.broker.Says(token, answerFor(caller.jkt, 3))
			answered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			r.whileInFlight(func() { once.Do(func() { close(answered); <-release }) })
			opener, waiter := caller.at(resourcePath+"/opener", token), caller.at(resourcePath+"/waiter", token)
			errs := make([]error, 2)
			var done sync.WaitGroup
			done.Add(2)
			go func() {
				defer done.Done()
				_, errs[0] = r.verifier.Verify(context.Background(), opener)
			}()
			<-answered
			// The waiter arrives two seconds after the send, while the answer is on its way, and
			// joins the flight before the answer reaches the verifier.
			r.mono.advance(2 * time.Second)
			late := goCaller(t, func() {
				defer done.Done()
				_, errs[1] = r.verifier.Verify(context.Background(), waiter)
			})
			callersWait(t, "the waiter to wait on the opener's flight", late)
			r.mono.advance(row.arrival - 2*time.Second)
			close(release)
			done.Wait()
			for i, who := range []string{"the opener", "the waiter"} {
				if row.admitted && errs[i] != nil {
					t.Errorf("%s, with the answer arriving %s after the send = %v, want admitted", who, row.arrival, errs[i])
				}
				if !row.admitted && !unavailable(errs[i]) {
					t.Errorf("%s, with the answer arriving %s after the send = %v, want ErrBrokerUnreachable: its deadline is the send plus three seconds", who, row.arrival, errs[i])
				}
			}
			if r.broker.Count() != 1 {
				t.Fatalf("the opener and the waiter cost %d introspections, want 1: the waiter joined the opener's flight and neither asked again", r.broker.Count())
			}
		})
	}

	t.Run("an answer arriving just before, at and after its deadline", func(t *testing.T) {
		for _, row := range []struct {
			name     string
			arrival  time.Duration
			admitted bool
		}{
			{"a nanosecond before", 3*time.Second - time.Nanosecond, true},
			{"at", 3 * time.Second, false},
			{"a second after", 4 * time.Second, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				r := newDeadlineRig(t)
				caller := newSigner(t)
				const token = "a-token-whose-answer-takes-its-time"
				r.broker.Says(token, answerFor(caller.jkt, 3))
				r.arriveAfter(row.arrival)
				_, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token))
				switch {
				case row.admitted && err != nil:
					t.Fatalf("Verify of an answer arriving %s its deadline = %v, want admitted", row.name, err)
				case !row.admitted && !unavailable(err):
					t.Fatalf("Verify of an answer arriving %s its deadline = %v, want ErrBrokerUnreachable", row.name, err)
				case r.broker.Count() != 1:
					t.Fatalf("Verify cost %d introspections, want 1: an answer that ran out is never asked for again within the request", r.broker.Count())
				}
				r.whileInFlight(nil)
				if _, _, err := r.verifier.LiveUntil(t.Context(), presented(token)); err != nil {
					t.Fatalf("LiveUntil after it = %v, want admitted", err)
				}
				want := int64(2)
				if row.admitted {
					want = 1
				}
				if r.broker.Count() != want {
					t.Fatalf("the request after an answer arriving %s its deadline cost %d introspections in all, want %d: an answer that admitted is kept, and one that ran out is not", row.name, r.broker.Count(), want)
				}
			})
		}
	})

	t.Run("a validity no reader can stand behind", func(t *testing.T) {
		with := func(validFor *int64) func(r *deadlineRig, token, jkt string) {
			return func(r *deadlineRig, token, jkt string) {
				answer := liveToken(jkt, time.Hour)
				answer.ValidFor = validFor
				r.broker.Says(token, answer)
			}
		}
		for _, row := range []struct {
			name     string
			say      func(r *deadlineRig, token, jkt string)
			admitted bool
		}{
			{name: "none, as a broker before the member answers", say: with(nil)},
			{name: "below zero", say: with(new(int64(-1)))},
			{name: "past eight seconds", say: with(new(int64(9)))},
			{name: "no whole number", say: func(r *deadlineRig, token, jkt string) {
				body, err := json.Marshal(liveToken(jkt, time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				r.broker.SaysRaw(token, strings.Replace(string(body), `"valid_for":8`, `"valid_for":1.5`, 1))
			}},
			{name: "eight seconds, the most", say: with(new(int64(8))), admitted: true},
		} {
			t.Run(row.name, func(t *testing.T) {
				r := newDeadlineRig(t)
				caller := newSigner(t)
				const token = "a-token-whose-answer-names-its-validity-badly"
				row.say(r, token, caller.jkt)
				_, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token))
				if row.admitted {
					if err != nil {
						t.Fatalf("Verify of a validity of %s = %v, want admitted", row.name, err)
					}
					return
				}
				if !unavailable(err) {
					t.Fatalf("Verify of a validity of %s = %v, want ErrBrokerUnreachable", row.name, err)
				}
				if _, _, err := r.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token)); !unavailable(err) || r.broker.Count() != 2 {
					t.Fatalf("LiveUntil after it = %v after %d introspections, want ErrBrokerUnreachable from an introspection of its own: such an answer is never kept", err, r.broker.Count())
				}
			})
		}
	})

	t.Run("zero is expired", func(t *testing.T) {
		zero := func(change func(*ciphertoken.Introspection)) func(jkt string) ciphertoken.Introspection {
			return func(jkt string) ciphertoken.Introspection {
				answer := answerFor(jkt, 0)
				change(&answer)
				return answer
			}
		}
		for _, row := range []struct {
			name    string
			answer  func(jkt string) ciphertoken.Introspection
			want    error
			notWant error
		}{
			{"before the token's expiry", zero(func(*ciphertoken.Introspection) {}), ciphertoken.ErrExpiring, ciphertoken.ErrStandingLapsed},
			{"naming no expiry", zero(func(answer *ciphertoken.Introspection) { answer.ExpiresAt = 0 }), ciphertoken.ErrNotActive, ciphertoken.ErrExpiring},
			{"the not-held deadline judged passed", zero(func(answer *ciphertoken.Introspection) {
				answer.NotHeldUntil = oauthwire.NotHeldUntilPassed
			}), ciphertoken.ErrStandingLapsed, ciphertoken.ErrNotActive},
			{"a not-held deadline before the token's expiry", zero(func(answer *ciphertoken.Introspection) {
				answer.NotHeldUntil = time.Now().Add(time.Second).Unix()
			}), ciphertoken.ErrStandingLapsed, ciphertoken.ErrNotActive},
			{"a held answer", zero(func(answer *ciphertoken.Introspection) {
				answer.Held, answer.NotHeldUntil = true, time.Now().Add(time.Second).Unix()
			}), ciphertoken.ErrExpiring, ciphertoken.ErrStandingLapsed},
		} {
			t.Run(row.name, func(t *testing.T) {
				r := newDeadlineRig(t)
				caller := newSigner(t)
				const token = "a-token-whose-answer-holds-for-no-time"
				r.broker.Says(token, row.answer(caller.jkt))
				if decided, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, row.want) || errors.Is(err, row.notWant) {
					t.Fatalf("Verify of a zero %s = %+v, %v; want %v and not %v", row.name, decided, err, row.want, row.notWant)
				}
				if _, _, err := r.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, row.want) || r.broker.Count() != 2 {
					t.Fatalf("LiveUntil after it = %v after %d introspections, want %v from an introspection of its own: an answer of no time is never kept", err, r.broker.Count(), row.want)
				}
			})
		}
	})

	t.Run("an answer expired on arrival admits none of its flight", func(t *testing.T) {
		r := newDeadlineRig(t)
		caller := newSigner(t)
		const token = "a-token-whose-answer-arrives-spent"
		r.broker.Says(token, answerFor(caller.jkt, 1))
		answered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		r.whileInFlight(func() { once.Do(func() { close(answered); <-release }) })
		verifyRequest := caller.at(resourcePath+"/verify", token)
		checks := []func() error{
			func() error {
				_, err := r.verifier.Verify(context.Background(), verifyRequest)
				return err
			},
			func() error {
				_, _, err := r.verifier.LiveUntil(context.Background(), presented(token))
				return err
			},
		}
		errs := make([]error, len(checks))
		callers := make([]uint64, len(checks))
		var done sync.WaitGroup
		done.Add(len(checks))
		for i, check := range checks {
			callers[i] = goCaller(t, func() {
				defer done.Done()
				errs[i] = check()
			})
		}
		testwait.Receive(t, "the flight's answer to be on its way", answered)
		callersWait(t, "Verify and LiveUntil to wait on the flight", callers...)
		r.mono.advance(time.Second)
		close(release)
		done.Wait()
		for i, name := range []string{"Verify", "LiveUntil"} {
			if !unavailable(errs[i]) {
				t.Errorf("%s of an answer that arrived at its deadline = %v, want ErrBrokerUnreachable", name, errs[i])
			}
		}
		if r.broker.Count() != 1 {
			t.Fatalf("the flight's two requests cost %d introspections, want 1", r.broker.Count())
		}
		if _, _, err := r.verifier.LiveUntil(t.Context(), presented(token)); err != nil || r.broker.Count() != 2 {
			t.Fatalf("the request after it = %v after %d introspections, want a fresh introspection's answer: an answer expired on arrival is never kept", err, r.broker.Count())
		}
	})

	t.Run("the hold boundary", func(t *testing.T) {
		r := newDeadlineRig(t)
		caller := newSigner(t)
		const token = "a-token-of-a-person-served-until-a-deadline"
		served := answerFor(caller.jkt, 2)
		served.NotHeldUntil = r.clock.now().Add(2 * time.Second).Unix()
		r.broker.Says(token, served)
		if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
			t.Fatalf("Verify of a not-held answer holding two seconds: %v", err)
		}
		// The wall clock passes the not_held_until by an hour while the monotonic clock stands
		// still: the deadline the answer names describes it and times nothing here.
		r.clock.advance(time.Hour)
		if decided, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil || r.broker.Count() != 1 {
			t.Fatalf("Verify with the wall clock past not_held_until, before the answer's deadline = %+v, %v after %d introspections; want the kept answer and 1", decided, err, r.broker.Count())
		}
		lapsed := served
		lapsed.NotHeldUntil, lapsed.ValidFor = oauthwire.NotHeldUntilPassed, new(int64(0))
		r.broker.Says(token, lapsed)
		r.mono.advance(2 * time.Second)
		if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, ciphertoken.ErrStandingLapsed) || r.broker.Count() != 2 {
			t.Fatalf("Verify at the answer's deadline = %v after %d introspections, want the broker asked again and ErrStandingLapsed", err, r.broker.Count())
		}
	})

	t.Run("steps of the wall clock with the monotonic clock standing still", func(t *testing.T) {
		r := newDeadlineRig(t)
		caller := newSigner(t)
		const token = "a-token-checked-across-a-step-of-the-wall-clock"
		r.broker.Says(token, answerFor(caller.jkt, 3))
		if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
			t.Fatalf("the first request: %v", err)
		}
		for _, step := range []time.Duration{24 * time.Hour, -48 * time.Hour} {
			r.clock.advance(step)
			if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil || r.broker.Count() != 1 {
				t.Fatalf("a request after a step of %s of the wall clock = %v after %d introspections, want the kept answer and 1", step, err, r.broker.Count())
			}
		}
		r.mono.advance(3 * time.Second)
		if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil || r.broker.Count() != 2 {
			t.Fatalf("a request with the monotonic clock at the deadline = %v after %d introspections, want a fresh introspection's answer and 2", err, r.broker.Count())
		}
	})

	// The rows of a replay store that waits: each first answer holds three seconds, and what the
	// broker says by the end of the wait (meanwhile) is its answer to a second introspection.
	thief := newSigner(t)
	fresh := func(jkt string) ciphertoken.Introspection {
		answer := answerFor(jkt, 3)
		answer.Session = "ses_fresh"
		return answer
	}
	for _, row := range []struct {
		name      string
		wait      time.Duration
		meanwhile func(r *deadlineRig, token, jkt string)
		// want is Verify's error, nil where it admits the caller of session.
		want           error
		session        string
		introspections int64
	}{
		{name: "a nanosecond short of the deadline", wait: 3*time.Second - time.Nanosecond,
			session: "ses_a1b2c3", introspections: 1},
		{name: "to the deadline, the broker asked again", wait: 3 * time.Second,
			meanwhile: func(r *deadlineRig, token, jkt string) { r.broker.Says(token, fresh(jkt)) },
			session:   "ses_fresh", introspections: 2},
		{name: "to the deadline, the token revoked meanwhile", wait: 3 * time.Second,
			meanwhile: func(r *deadlineRig, token, _ string) { r.broker.Says(token, ciphertoken.Introspection{}) },
			want:      ciphertoken.ErrNotActive, introspections: 2},
		{name: "to the deadline, the next answer bound to another key", wait: 3 * time.Second,
			meanwhile: func(r *deadlineRig, token, _ string) { r.broker.Says(token, fresh(thief.jkt)) },
			want:      ciphertoken.ErrKeyMismatch, introspections: 2},
		{name: "to the deadline, the next answer running out on its way", wait: 3 * time.Second,
			meanwhile: func(r *deadlineRig, token, jkt string) {
				r.broker.Says(token, fresh(jkt))
				r.arriveAfter(3 * time.Second)
			},
			want: ciphertoken.ErrBrokerUnreachable, introspections: 2},
	} {
		t.Run("a proof whose replay store waits "+row.name, func(t *testing.T) {
			var r *deadlineRig
			caller := newSigner(t)
			const token = "a-token-whose-proof-takes-its-time"
			r = newDeadlineRig(t, func(o *ciphertoken.Options) {
				o.Replay = slowReplay{DPoPReplayStorage: o.Replay, wait: func() {
					r.mono.advance(row.wait)
					if row.meanwhile != nil {
						row.meanwhile(r, token, caller.jkt)
					}
				}}
			})
			r.broker.Says(token, answerFor(caller.jkt, 3))
			decided, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token))
			switch {
			case row.want == nil && (err != nil || decided.Session != row.session):
				t.Fatalf("Verify with the replay store answering %s = %+v, %v; want the caller of %s admitted", row.name, decided, err, row.session)
			case row.want != nil && !errors.Is(err, row.want):
				t.Fatalf("Verify with the replay store answering %s = %+v, %v; want %v", row.name, decided, err, row.want)
			case r.broker.Count() != row.introspections:
				t.Fatalf("Verify with the replay store answering %s cost %d introspections, want %d: an answer that ran out while its proof was checked is asked for once more, and only once", row.name, r.broker.Count(), row.introspections)
			}
		})
	}

	// The rows of a holder's own step between VerifyHeld and Recheck, such as Dispatch's tie of the
	// session the caller names: the first answer holds three seconds, and what the broker says by
	// the end of the step (meanwhile) is its answer to a second introspection.
	revoke := func(r *deadlineRig, token, _ string) { r.broker.Says(token, ciphertoken.Introspection{}) }
	for _, row := range []struct {
		name      string
		step      time.Duration
		meanwhile func(r *deadlineRig, token, jkt string)
		// want is Recheck's error, nil where it admits the caller of session.
		want    error
		session string
		// until is the reading on mono at which the answer that admitted the caller ends, which
		// Recheck answers as an instant on the verifier's clock.
		until          time.Duration
		introspections int64
		// uncached leaves the verifier a cache that retains no answer, so only the answer
		// VerifyHeld handed over can admit the caller without a second introspection.
		uncached bool
	}{
		{name: "a nanosecond short of the deadline, the token revoked meanwhile", step: 3*time.Second - time.Nanosecond,
			meanwhile: revoke, session: "ses_a1b2c3", until: 3 * time.Second, introspections: 1},
		{name: "a nanosecond short of the deadline, no answer cached", step: 3*time.Second - time.Nanosecond,
			meanwhile: revoke, session: "ses_a1b2c3", until: 3 * time.Second, introspections: 1, uncached: true},
		{name: "to the deadline, the broker asked again", step: 3 * time.Second,
			meanwhile: func(r *deadlineRig, token, jkt string) { r.broker.Says(token, fresh(jkt)) },
			session:   "ses_fresh", until: 6 * time.Second, introspections: 2},
		{name: "to the deadline, the token revoked meanwhile", step: 3 * time.Second,
			meanwhile: revoke, want: ciphertoken.ErrNotActive, introspections: 2},
		{name: "to the deadline, the next answer bound to another key", step: 3 * time.Second,
			meanwhile: func(r *deadlineRig, token, _ string) { r.broker.Says(token, fresh(thief.jkt)) },
			want:      ciphertoken.ErrKeyMismatch, introspections: 2},
		{name: "to the deadline, the next answer running out on its way", step: 3 * time.Second,
			meanwhile: func(r *deadlineRig, token, jkt string) {
				r.broker.Says(token, fresh(jkt))
				r.arriveAfter(3 * time.Second)
			},
			want: ciphertoken.ErrBrokerUnreachable, introspections: 2},
	} {
		t.Run("a holder step after the proof running "+row.name, func(t *testing.T) {
			r := newDeadlineRig(t)
			if row.uncached {
				ciphertoken.SetCacheCapacity(r.verifier, 0)
			}
			caller := newSigner(t)
			const token = "a-token-whose-holder-takes-a-step"
			began := r.clock.now()
			r.broker.Says(token, answerFor(caller.jkt, 3))
			request := caller.at(resourcePath, token)
			verified, err := r.verifier.VerifyHeld(t.Context(), request)
			if err != nil {
				t.Fatalf("VerifyHeld before the step: %v", err)
			}
			r.mono.advance(row.step)
			row.meanwhile(r, token, caller.jkt)
			decided, until, err := r.verifier.Recheck(t.Context(), request, verified)
			switch {
			case row.want == nil && (err != nil || decided.Session != row.session || !until.Equal(began.Add(row.until))):
				t.Fatalf("Recheck after a step %s = %+v until %s, %v; want the caller of %s admitted until %s", row.name, decided, until, err, row.session, began.Add(row.until))
			case row.want != nil && !errors.Is(err, row.want):
				t.Fatalf("Recheck after a step %s = %+v, %v; want %v", row.name, decided, err, row.want)
			case r.broker.Count() != row.introspections:
				t.Fatalf("Recheck after a step %s cost %d introspections in all, want %d: an answer that ran out during the step is asked for once more, and only once", row.name, r.broker.Count(), row.introspections)
			}
		})
	}
	t.Run("a holder step after a proof whose replay store waited to the deadline", func(t *testing.T) {
		var r *deadlineRig
		caller := newSigner(t)
		const token = "a-token-asked-again-before-its-holder-step"
		r = newDeadlineRig(t, func(o *ciphertoken.Options) {
			o.Replay = slowReplay{DPoPReplayStorage: o.Replay, wait: func() {
				r.mono.advance(3 * time.Second)
				r.broker.Says(token, fresh(caller.jkt))
			}}
		})
		r.broker.Says(token, answerFor(caller.jkt, 3))
		request := caller.at(resourcePath, token)
		verified, err := r.verifier.VerifyHeld(t.Context(), request)
		if err != nil || verified.Caller.Session != "ses_fresh" {
			t.Fatalf("VerifyHeld with the replay store answering at the deadline = %+v, %v; want the fresh answer's caller", verified.Caller, err)
		}
		r.mono.advance(3 * time.Second)
		if _, _, err := r.verifier.Recheck(t.Context(), request, verified); !unavailable(err) || r.broker.Count() != 2 {
			t.Fatalf("Recheck after a step to the fresh answer's deadline = %v after %d introspections, want ErrBrokerUnreachable after 2: a request asks the broker again at most once", err, r.broker.Count())
		}
	})
}

// TestOneIntrospectionIsInFlightForEachToken: requests arriving at once with one cold token
// share one introspection, Verify's and LiveUntil's alike, and two tokens have one flight each, both
// on their way at once. Four requests a token, two of each check, all arrive while their tokens'
// introspections are on their way: two introspections serve the eight, and the requests after
// them are served from the cache.
//
// Control: a flight keyed on anything wider than the token's digest (one flight for every token)
// leaves one introspection on its way at a time, and one keyed on the request costs one
// introspection each; either fails the counts.
func TestOneIntrospectionIsInFlightForEachToken(t *testing.T) {
	const perToken = 4
	r := newDeadlineRig(t, func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Nanosecond, Burst: 100}
	})
	caller := newSigner(t)
	tokens := []string{"the-first-token-of-a-burst", "the-second-token-of-a-burst"}
	for _, token := range tokens {
		r.broker.Says(token, answerFor(caller.jkt, 8))
	}
	var onTheirWay, most atomic.Int64
	release := make(chan struct{})
	r.whileInFlight(func() {
		now := onTheirWay.Add(1)
		for {
			if seen := most.Load(); now <= seen || most.CompareAndSwap(seen, now) {
				break
			}
		}
		<-release
		onTheirWay.Add(-1)
	})
	type check struct {
		name string
		call func() error
	}
	var checks []check
	for _, token := range tokens {
		for i := range perToken / 2 {
			verify := caller.at(fmt.Sprintf("%s/%d", resourcePath, i), token)
			checks = append(checks,
				check{"Verify of " + token, func() error { _, err := r.verifier.Verify(context.Background(), verify); return err }},
				check{"LiveUntil of " + token, func() error {
					_, _, err := r.verifier.LiveUntil(context.Background(), presented(token))
					return err
				}},
			)
		}
	}
	errs := make([]error, len(checks))
	callers := make([]uint64, len(checks))
	var done sync.WaitGroup
	done.Add(len(checks))
	for i, c := range checks {
		callers[i] = goCaller(t, func() {
			defer done.Done()
			errs[i] = c.call()
		})
	}
	testwait.Until(t, "every request to wait on a flight, and every flight the requests opened to be on its way", func() (string, bool) {
		read, held := readFlights(callers...), onTheirWay.Load()
		return fmt.Sprintf("%+v, %d on their way", read, held), len(read.Unsettled) == 0 && int64(read.Flights) == held
	})
	close(release)
	done.Wait()
	for i, c := range checks {
		if errs[i] != nil {
			t.Errorf("%s: %v", c.name, errs[i])
		}
	}
	if r.broker.Count() != int64(len(tokens)) {
		t.Fatalf("%d requests on %d tokens cost %d introspections, want %d: one for each token", len(checks), len(tokens), r.broker.Count(), len(tokens))
	}
	if most.Load() != int64(len(tokens)) {
		t.Fatalf("at most %d introspections were on their way at once, want %d: each token's flight is its own", most.Load(), len(tokens))
	}
	r.whileInFlight(nil)
	for _, token := range tokens {
		if _, _, err := r.verifier.LiveUntil(t.Context(), presented(token)); err != nil {
			t.Fatalf("LiveUntil of %s after its flight: %v", token, err)
		}
	}
	if r.broker.Count() != int64(len(tokens)) {
		t.Fatalf("the requests after the flights cost %d introspections in all, want %d: their answers are kept", r.broker.Count(), len(tokens))
	}
}

// liveForEveryToken is a transport that answers every introspection with one live answer holding
// for eight seconds, in process, counting each: how a test introspects tens of thousands of
// distinct tokens without a round trip each.
type liveForEveryToken struct {
	body  []byte
	asked *atomic.Int64
}

func (l liveForEveryToken) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Body != nil {
		_ = request.Body.Close()
	}
	l.asked.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(l.body)),
		Request:    request,
	}, nil
}

// TestTheCacheHoldsFortyFourThousandAnswers: the cache retains CacheCapacity answers, which is
// 44,000, twice the 21,700 distinct live tokens one process meets at ten times the projected
// load. 44,000 distinct live tokens cost an introspection each, are each served from the cache
// the next time, and one token more is answered every time and retained never, while still
// counting among the live tokens.
//
// Control: a capacity of 4,096 retains that many, and the second pass costs an introspection for
// each token past it.
func TestTheCacheHoldsFortyFourThousandAnswers(t *testing.T) {
	if ciphertoken.CacheCapacity != 44_000 {
		t.Fatalf("CacheCapacity = %d, want 44,000", ciphertoken.CacheCapacity)
	}
	body, err := json.Marshal(answerFor("a-key-no-request-here-proves", 8))
	if err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int64
	r := newRig(t, func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: liveForEveryToken{body: body, asked: &asked}}
	})
	token := func(i int) string { return fmt.Sprintf("a-distinct-live-token-%05d", i) }
	for pass := range 2 {
		for i := range ciphertoken.CacheCapacity {
			if _, _, err := r.verifier.LiveUntil(t.Context(), presented(token(i))); err != nil {
				t.Fatalf("pass %d, token %d: %v", pass, i, err)
			}
		}
		if got := asked.Load(); got != ciphertoken.CacheCapacity {
			t.Fatalf("pass %d over %d distinct tokens has cost %d introspections in all, want %d: each answer is retained", pass, ciphertoken.CacheCapacity, got, ciphertoken.CacheCapacity)
		}
	}
	if retained := ciphertoken.RetainedAnswers(r.verifier); retained != ciphertoken.CacheCapacity {
		t.Fatalf("the cache retains %d answers, want %d", retained, ciphertoken.CacheCapacity)
	}
	past := token(ciphertoken.CacheCapacity)
	for presentation := range 2 {
		if _, _, err := r.verifier.LiveUntil(t.Context(), presented(past)); err != nil {
			t.Fatalf("presentation %d of the token past the capacity: %v", presentation, err)
		}
	}
	if got, want := asked.Load(), int64(ciphertoken.CacheCapacity+2); got != want {
		t.Fatalf("two presentations of the token past the capacity brought the introspections to %d, want %d: it is answered each time and never retained", got, want)
	}
	if peak := r.verifier.LivePeak(); peak != ciphertoken.CacheCapacity+1 {
		t.Fatalf("LivePeak = %d, want %d: the token past the capacity is live too", peak, ciphertoken.CacheCapacity+1)
	}
}

// TestTheVerifierExportsItsPeakOfLiveTokens: the verifier's peak of live tokens counts every
// distinct token admitted within its answer's validity, whether or not the cache retained the
// answer, so it is never capped at the cache's occupancy. With a cache of two, five live tokens are
// a peak of five while the cache retains two; a token presented again is still one; an answer that
// holds for no time is no live token; once the five answers end, three new tokens leave the peak at
// five, the most at once, and not eight; and six at once raise it to six.
//
// Control: the peak read as the cache's retained occupancy is two, and the test fails naming it.
func TestTheVerifierExportsItsPeakOfLiveTokens(t *testing.T) {
	r := newDeadlineRig(t)
	ciphertoken.SetCacheCapacity(r.verifier, 2)
	caller := newSigner(t)
	live := func(token string, seconds int64) error {
		t.Helper()
		r.broker.Says(token, answerFor(caller.jkt, seconds))
		_, _, err := r.verifier.LiveUntil(t.Context(), presented(token))
		return err
	}
	peakIs := func(want int, when string) {
		t.Helper()
		if peak := r.verifier.LivePeak(); peak != want {
			t.Fatalf("LivePeak %s = %d, want %d", when, peak, want)
		}
	}
	for i := range 5 {
		if err := live(fmt.Sprintf("one-of-the-first-five-tokens-%d", i), 3); err != nil {
			t.Fatalf("token %d of the first five: %v", i, err)
		}
	}
	peakIs(5, "after five live tokens through a cache of two")
	if retained := ciphertoken.RetainedAnswers(r.verifier); retained != 2 {
		t.Fatalf("the cache of two retains %d answers, want 2", retained)
	}
	if err := live("one-of-the-first-five-tokens-0", 3); err != nil {
		t.Fatalf("the first token again: %v", err)
	}
	peakIs(5, "after the first token again")
	if err := live("a-token-whose-answer-holds-for-no-time", 0); !errors.Is(err, ciphertoken.ErrExpiring) {
		t.Fatalf("a token whose answer holds for no time = %v, want ErrExpiring", err)
	}
	peakIs(5, "after an answer that holds for no time")
	r.mono.advance(3 * time.Second)
	for i := range 3 {
		if err := live(fmt.Sprintf("a-token-after-the-first-five-end-%d", i), 3); err != nil {
			t.Fatalf("token %d after the first five ended: %v", i, err)
		}
	}
	peakIs(5, "after three new tokens, the first five ended")
	for i := range 3 {
		if err := live(fmt.Sprintf("a-token-beside-the-three-%d", i), 3); err != nil {
			t.Fatalf("token %d beside the three: %v", i, err)
		}
	}
	peakIs(6, "with six live at once")
}

// TestOldAndNewIntrospectionAnswersRollOutInEitherOrder: the broker that writes valid_for
// deploys first, and this strict holder after it. Whichever order a rollout or a
// rollback takes, the holder admits nobody on an answer without valid_for, an older broker's, and
// answers it unavailable every time, the first request included: no one-request grace, and no
// such answer kept. In order, the new broker's answer admits and still carries the absolute exp a
// reader before valid_for reads (LiveUntil answers it); with the holder first, every request is
// ErrBrokerUnreachable until the broker that writes valid_for answers; with the broker rolled back
// under the holder, a kept answer serves until its own deadline and not past it. That a holder
// built before valid_for reads the new broker's answers as before is the producer's test
// (cmd/cipherd, released_scalar_client_test.go).
//
// Control: a verifier that admits an answer naming no validity once, or keeps it for any time,
// admits the old broker's first request, and the test fails naming it.
func TestOldAndNewIntrospectionAnswersRollOutInEitherOrder(t *testing.T) {
	old := func(jkt string) ciphertoken.Introspection {
		answer := liveToken(jkt, time.Hour)
		answer.ValidFor = nil
		return answer
	}
	t.Run("the broker, then the holder", func(t *testing.T) {
		r := newDeadlineRig(t)
		caller := newSigner(t)
		const token = "a-token-the-new-broker-answers"
		answer := answerFor(caller.jkt, 8)
		r.broker.Says(token, answer)
		if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
			t.Fatalf("Verify of the new broker's answer: %v", err)
		}
		if _, until, err := r.verifier.LiveUntil(t.Context(), presented(token)); err != nil || !until.Equal(time.Unix(answer.ExpiresAt, 0)) {
			t.Fatalf("LiveUntil of the new broker's answer = %v, %v; want its exp %v, which a reader before valid_for reads", until, err, time.Unix(answer.ExpiresAt, 0))
		}
	})
	t.Run("the holder, then the broker", func(t *testing.T) {
		r := newDeadlineRig(t)
		caller := newSigner(t)
		const token = "a-token-an-old-broker-answers"
		r.broker.Says(token, old(caller.jkt))
		for request := range 2 {
			if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); !unavailable(err) || r.broker.Count() != int64(request+1) {
				t.Fatalf("request %d to a strict holder of an old broker's answer = %v after %d introspections, want ErrBrokerUnreachable from an introspection of its own", request, err, r.broker.Count())
			}
		}
		if _, _, err := r.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token)); !unavailable(err) {
			t.Fatalf("LiveUntil of the old broker's answer = %v, want ErrBrokerUnreachable", err)
		}
		r.broker.Says(token, answerFor(caller.jkt, 8))
		if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
			t.Fatalf("Verify once the broker writes valid_for: %v", err)
		}
	})
	t.Run("the broker rolled back under the holder", func(t *testing.T) {
		r := newDeadlineRig(t)
		caller := newSigner(t)
		const token = "a-token-a-rolled-back-broker-answers"
		r.broker.Says(token, answerFor(caller.jkt, 3))
		if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
			t.Fatalf("Verify of the new broker's answer: %v", err)
		}
		r.broker.Says(token, old(caller.jkt))
		r.mono.advance(3*time.Second - time.Nanosecond)
		if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil || r.broker.Count() != 1 {
			t.Fatalf("Verify before the kept answer's deadline = %v after %d introspections, want the kept answer and 1", err, r.broker.Count())
		}
		r.mono.advance(time.Nanosecond)
		for request := range 2 {
			if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); !unavailable(err) || r.broker.Count() != int64(request+2) {
				t.Fatalf("request %d past the kept answer's deadline = %v after %d introspections, want ErrBrokerUnreachable from an introspection of its own", request, err, r.broker.Count())
			}
		}
	})
}

// assertFlightExpiredCacheHitIntrospects drives two callers past their outer cache lookups, lets a
// predecessor populate the cache before their flight runs, and advances the clock past that
// predecessor answer's deadline while the flight's own cache lookup runs. Both callers must be
// answered from a fresh introspection, not ErrBrokerUnreachable.
func assertFlightExpiredCacheHitIntrospects(t *testing.T, r *deadlineRig) {
	t.Helper()
	caller := newSigner(t)
	const token = "a-token-whose-flight-cache-hit-runs-out-in-lookup"
	r.broker.Says(token, answerFor(caller.jkt, 3))
	if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
		t.Fatalf("initial Verify: %v", err)
	}
	// Two callers hit the first cached answer at 3s-1ns, wait on the cache lock past its 3s
	// deadline, and pause right before entering flight.Do.
	r.mono.advance(3*time.Second - time.Nanosecond)
	unlock := ciphertoken.LockCache(r.verifier)
	outerEntered := make(chan struct{}, 2)
	r.mono.setHook(func() { outerEntered <- struct{}{} })
	req1 := caller.at(resourcePath+"/first", token)
	req2 := caller.at(resourcePath+"/second", token)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	callers := []uint64{
		goCaller(t, func() {
			defer wg.Done()
			_, errs[0] = r.verifier.Verify(context.Background(), req1)
		}),
		goCaller(t, func() {
			defer wg.Done()
			_, errs[1] = r.verifier.Verify(context.Background(), req2)
		}),
	}
	<-outerEntered
	<-outerEntered
	r.mono.advance(time.Nanosecond)
	outerDone := make(chan struct{}, 2)
	releaseOuter := make(chan struct{})
	r.mono.setHook(func() {
		outerDone <- struct{}{}
		<-releaseOuter
	})
	unlock()
	<-outerDone
	<-outerDone
	r.mono.setHook(nil)

	// A predecessor populates the cache after the two callers' outer lookups missed their deadline.
	if _, err := r.verifier.Verify(t.Context(), caller.at(resourcePath+"/predecessor", token)); err != nil {
		t.Fatalf("predecessor Verify: %v", err)
	}
	if r.broker.Count() != 2 {
		t.Fatalf("after predecessor, broker count = %d, want 2", r.broker.Count())
	}

	// Advance to 6s-1ns, one nanosecond before the predecessor answer's deadline. Pause the
	// flight's own lookup right after it reads 6s-1ns, and once both callers wait on that flight,
	// advance to 6s, then release it.
	r.mono.advance(3*time.Second - time.Nanosecond)
	innerEntered := make(chan struct{})
	releaseInner := make(chan struct{})
	r.mono.afterNextReading(func() {
		close(innerEntered)
		<-releaseInner
	})
	close(releaseOuter)
	<-innerEntered
	callersWait(t, "both callers to wait on the flight whose own lookup is paused", callers...)
	r.mono.advance(time.Nanosecond)
	close(releaseInner)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("caller %d after flight cache hit expired during lookup = %v, want admitted from a fresh introspection", i, err)
		}
	}
	if r.broker.Count() != 3 {
		t.Fatalf("introspection count = %d, want 3: an expired flight cache hit must fall through to introspect", r.broker.Count())
	}
}
