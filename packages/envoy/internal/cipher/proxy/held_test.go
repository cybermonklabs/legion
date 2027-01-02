package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Ada's grant is the rig's own. Bob has a grant for the same host and a value of his own.
const (
	heldPerson   = "ada@example.com"
	servedPerson = "bob@example.com"
	bobGrantID   = "grant-bob-00000"
	bobEnrollID  = "enrollment-bob-00000"
	bobValue     = "ghp-the-real-bob-token"
)

var bobPlaceholder = placeholder.Prefix + "bobbobbobbobbobbobbobbobbobbob01"

const (
	adaHeld         = "Your credentials are held by the sign-in service. Sign in to Dispatch again to end the hold. Nothing needs to be issued again."
	holdUnavailable = "Cipher cannot reach the sign-in service, so it cannot check holds. Nothing is revoked. Try again in a few minutes. A new sign-in does not help."
)

// heldStand is the service behind the bound host for these rows: a joined connection and a
// streamed answer for each person, at a path of each one's own, and the stand-in service's own
// line everywhere else.
type heldStand struct {
	joins   map[string]*frameStand
	streams map[string]chan error
}

func (h *heldStand) Answer(w http.ResponseWriter, request *http.Request, seen proxyrulestest.Request) bool {
	if join, ok := h.joins[seen.Path]; ok {
		return join.Answer(w, request, seen)
	}
	ended, ok := h.streams[seen.Path]
	if !ok {
		return false
	}
	w.WriteHeader(http.StatusOK)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, _ = io.WriteString(w, "a line of the stream\n")
		_ = http.NewResponseController(w).Flush()
		select {
		case <-request.Context().Done():
			ended <- request.Context().Err()
			return true
		case <-ticker.C:
		}
	}
}

// heldRig gives the proxy a hold source and grants for two people.
type heldRig struct {
	*rig
	holds    *projectaccesstest.Server
	registry *metrics.Registry
	accepts  atomic.Int64
	stand    *heldStand
}

// newHeldRig builds the rig with ada's grant and bob's, the proxy counting its answers on answers,
// broker_answers_total on registry, which it makes there when answers is nil: a table that counts
// many rigs' answers on one counter hands its own.
func newHeldRig(t *testing.T, registry *metrics.Registry, answers *metrics.Counter) *heldRig {
	t.Helper()
	if answers == nil {
		answers = answer.NewAnswers(registry)
	}
	h := &heldRig{
		holds:    projectaccesstest.NewServer(t, nil, nil),
		registry: registry,
		stand:    &heldStand{joins: map[string]*frameStand{}, streams: map[string]chan error{}},
	}
	gate := hold.New(h.holds.HoldSource)
	h.rig = newRig(t, Options{Hold: gate, Watch: watchFast, Answers: answers}, func(c net.Conn) net.Conn {
		h.accepts.Add(1)
		return c
	})

	ada := testConnection()
	ada.Operator = heldPerson
	h.grants.setConnection(workerPlaceholder, ada)
	bob := testConnection()
	bob.GrantID, bob.EnrollmentID, bob.Operator = bobGrantID, bobEnrollID, servedPerson
	bob.Names = map[string]requests.AirlockGrantName{workerName: {Slots: map[string]string{requests.SlotValue: bobPlaceholder}}}
	h.grants.setConnection(bobPlaceholder, bob)
	h.grants.setValues(bobGrantID, storedValues(workerName, bobValue))
	for _, who := range []string{"ada", "bob"} {
		h.stand.joins[joinPathOf(who)] = &frameStand{path: joinPathOf(who), done: make(chan struct{})}
		h.stand.streams[streamPathOf(who)] = make(chan error, 1)
	}
	h.answerWith(h.stand.Answer)
	return h
}

// joinPathOf and streamPathOf are the paths the stand answers one person's joined connection and
// streamed answer at.
func joinPathOf(who string) string   { return "/v1/socket/" + who }
func streamPathOf(who string) string { return "/v1/stream/" + who }

// counted is the count of the proxy's answers under outcome and code.
func (h *heldRig) counted(t *testing.T, outcome, code string) int {
	t.Helper()
	return answersCounted(t, h.registry, `outcome="`+outcome+`",code="`+code+`",caller_class="`+answer.CallerAirlock+`"`)
}

// side is one person's calls through the proxy, each opened before any hold: a client whose one
// connection stays open between its requests, a joined connection and a streamed answer.
type side struct {
	who, placeholder, value, grantID string

	open       *http.Client
	join       net.Conn
	joinReader *bufio.Reader
	joinStand  *frameStand
	stream     *bufio.Reader
	streamEnd  chan error
}

// openSide serves each of one person's calls once, as before any hold: a new connection, a request
// on that open connection answered from the grant's values the first one cached, a joined
// connection carrying a frame, and a streamed answer's first line.
func (h *heldRig) openSide(t *testing.T, who, placeholder, value, grantID string) *side {
	t.Helper()
	s := &side{who: who, placeholder: placeholder, value: value, grantID: grantID, open: h.client(placeholder)}
	h.served(t, s.open, s, "a new connection")
	reads, accepts := h.grants.valueReads(grantID), h.accepts.Load()
	h.served(t, s.open, s, "a request on its open connection")
	if got := h.grants.valueReads(grantID); got != reads {
		t.Fatalf("%s's second request read the grant's values %d times more; want it answered from the values its connection's first request cached", who, got-reads)
	}
	if got := h.accepts.Load(); got != accepts {
		t.Fatalf("%s's second request opened %d connections; want it carried on the open one", who, got-accepts)
	}

	s.joinStand, s.streamEnd = h.stand.joins[joinPathOf(who)], h.stand.streams[streamPathOf(who)]
	upgraded, join, joinReader := upgradeThroughPath(t, h.rig, placeholder, http.MethodGet, joinPathOf(who))
	if upgraded.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("%s's upgrade answered %d; want 101", who, upgraded.StatusCode)
	}
	s.join, s.joinReader = join, joinReader
	frame(t, s.join, s.joinReader, who+"'s frame before any hold")
	s.stream = h.streamAs(t, placeholder, streamPathOf(who))
	return s
}

// served makes one request through client and fails t unless the service answered it with the
// person's own value in it.
func (h *heldRig) served(t *testing.T, client *http.Client, s *side, what string) {
	t.Helper()
	seen := len(h.requests())
	got, body := h.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+s.placeholder)
	if got.StatusCode != http.StatusOK {
		t.Fatalf("%s: %s was answered %d %q; want the service's 200", s.who, what, got.StatusCode, body)
	}
	seenNow := h.requests()
	if len(seenNow) != seen+1 {
		t.Fatalf("%s: %s reached the service %d times; want once", s.who, what, len(seenNow)-seen)
	}
	if auth := seenNow[len(seenNow)-1].Header.Get("Authorization"); auth != "Bearer "+s.value {
		t.Fatalf("%s: %s reached the service with Authorization %q; want %s's own value", s.who, what, auth, s.who)
	}
}

// streamAs opens a streamed answer at path through the proxy with placeholder as its proxy
// password, reads its first line, and answers the rest of it, which runs until the row ends or
// the proxy cuts it.
func (h *heldRig) streamAs(t *testing.T, placeholder, path string) *bufio.Reader {
	t.Helper()
	client := h.client(placeholder)
	client.Timeout = 0
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+boundHost+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+placeholder)
	streamed, err := client.Do(request)
	if err != nil {
		t.Fatalf("the streamed call through the proxy: %v", err)
	}
	t.Cleanup(func() { streamed.Body.Close() })
	reader := bufio.NewReader(streamed.Body)
	if line, err := reader.ReadString('\n'); err != nil || line != "a line of the stream\n" {
		t.Fatalf("the stream's first line is %q (%v), want the service's", line, err)
	}
	return reader
}

// refusedNewConnection makes a new connection and a plain request as s, and fails t unless each is
// refused with status, code and words, and nothing reaches the service.
func (h *heldRig) refusedNewConnection(t *testing.T, s *side, status int, code, words, when string) {
	t.Helper()
	seen := len(h.requests())
	h.refused(t, status, code, words, s.who+"'s new connection "+when, func() proxyAnswer {
		return connectAnswer(t, h.rig, net.JoinHostPort(boundHost, "443"), basic(s.placeholder))
	})
	h.refused(t, status, code, words, s.who+"'s plain request "+when, func() proxyAnswer {
		return answeredBy(h.plainRaw(tunnelHost, "/", basic(s.placeholder)))
	})
	if got := len(h.requests()) - seen; got != 0 {
		t.Fatalf("%s's new connection and plain request %s reached the service %d times; want no value to leave", s.who, when, got)
	}
}

// refusedOnOpen makes one request on s's connection opened before the hold, and fails t unless it
// is refused with status, code and words on that connection, with nothing reaching the service.
func (h *heldRig) refusedOnOpen(t *testing.T, s *side, status int, code, words, when string) {
	t.Helper()
	seen, accepts := len(h.requests()), h.accepts.Load()
	h.refused(t, status, code, words, s.who+"'s next request on the connection opened before the hold "+when, func() proxyAnswer {
		return answeredBy(h.get(s.open, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+s.placeholder))
	})
	if opened := h.accepts.Load() - accepts; opened != 0 {
		t.Fatalf("%s's next request %s opened %d connections; want it carried on the open one", s.who, when, opened)
	}
	if got := len(h.requests()) - seen; got != 0 {
		t.Fatalf("%s's next request on the open connection %s reached the service %d times; want no value to leave", s.who, when, got)
	}
}

// refused drives one answer and fails t unless it is a refusal of status with code and words: a
// 403's text ends with its answer id, which its one refusal record names with the code, and a 503
// is counted once under its code as a failure, as every answer of this port that refuses nothing
// is. An answer that served the call names the case it was served in.
func (h *heldRig) refused(t *testing.T, status int, code, words, what string, drive func() proxyAnswer) {
	t.Helper()
	failures := h.counted(t, "failed", code)
	got := drive()
	if got.status != status || got.header.Get(codeHeader) != code {
		t.Fatalf("%s was answered %d %s %q; want %d %s", what, got.status, got.header.Get(codeHeader), got.body, status, code)
	}
	id := got.id()
	if !answerIDPattern.MatchString(id) {
		t.Fatalf("%s carries %s %q, want an answer id", what, answer.Header, id)
	}
	if status == http.StatusForbidden {
		if want := "airlock: " + words + " (answer " + id + ")\n"; got.body != want {
			t.Fatalf("%s was answered %q; want %q", what, got.body, want)
		}
		records := linesNaming(h.logs.refusals(), id)
		if len(records) != 1 || records[0].fields["code"] != code || records[0].fields["reason"] != words {
			t.Fatalf("%s wrote the refusal records %v; want one coded %s with its words", what, records, code)
		}
		return
	}
	if want := "airlock: " + words + "\n"; got.body != want {
		t.Fatalf("%s was answered %q; want %q", what, got.body, want)
	}
	answersCountedReach(t, h.registry, `outcome="failed",code="`+code+`",caller_class="`+answer.CallerAirlock+`"`, failures+1)
}

// cutWithinTheWatch fails t unless s's joined connection and streamed answer are each cut by the
// watch, the joined connection and the stream each logging one line with status 403 and the words
// the gate gives a hold of ada, and the service's side of the stream ended.
func (h *heldRig) cutWithinTheWatch(t *testing.T, s *side, when string) {
	t.Helper()
	h.cutWithin(t, s, http.StatusForbidden, adaHeld, when)
}

// cutWithin fails t unless s's joined connection and streamed answer are each cut by the watch,
// the joined connection and the stream each logging one line with status and reason, and the
// service's side of the stream ended.
func (h *heldRig) cutWithin(t *testing.T, s *side, status int, reason, when string, extraFrames ...string) {
	t.Helper()
	if err := s.join.SetReadDeadline(time.Now().Add(cutWait)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	if rest, err := io.ReadAll(s.joinReader); err != nil || len(rest) != 0 {
		t.Fatalf("%s's joined connection %s was not cut within %v, the watch interval being %v (%q, %v)", s.who, when, cutWait, watchFast, rest, err)
	}
	_, _ = s.join.Write([]byte("a frame after the cut\n"))
	time.Sleep(5 * watchFast)
	wantFrames := append([]string{s.who + "'s frame before any hold"}, extraFrames...)
	if frames := s.joinStand.read(); !slices.Equal(frames, wantFrames) {
		t.Fatalf("the service read %q on %s's joined connection; want the frames %q from before the cut", frames, s.who, wantFrames)
	}

	if err := streamEnd(t, fmt.Sprintf("%s's streamed answer %s to be cut by the watch, its interval being %v", s.who, when, watchFast), s.stream); err == nil {
		t.Fatalf("%s's streamed answer %s ended cleanly; want it cut", s.who, when)
	}
	if err := testwait.Receive(t, "the service's side of "+s.who+"'s stream to end once the proxy cut the command's side", s.streamEnd); !errors.Is(err, context.Canceled) {
		t.Errorf("the service's side of %s's stream ended with %v, want it cancelled", s.who, err)
	}

	for _, lines := range [][]logLine{h.logs.joins(), h.logs.cuts()} {
		naming := 0
		for _, line := range lines {
			if line.fields["grant"] != s.grantID {
				continue
			}
			naming++
			if line.fields["reason"] != reason || line.fields["status"] != int64(status) {
				t.Errorf("the cut of %s's call logged status %v and reason %v; want %d and %q", s.who, line.fields["status"], line.fields["reason"], status, reason)
			}
		}
		if naming != 1 {
			t.Fatalf("the proxy logged %d lines for the cut of %s's call; want one: %v", naming, s.who, lines)
		}
	}
}

// carriesOn fails t unless s's joined connection still carries a frame and the stream still
// streams, with no line of a cut naming s's grant.
func (h *heldRig) carriesOn(t *testing.T, s *side, when string) {
	t.Helper()
	frame(t, s.join, s.joinReader, s.who+"'s frame "+when)
	select {
	case err := <-s.streamEnd:
		t.Fatalf("the service's side of %s's stream ended %s (%v); want it carried on", s.who, when, err)
	default:
	}
	if line, err := s.stream.ReadString('\n'); err != nil || line != "a line of the stream\n" {
		t.Fatalf("%s's stream %s read %q (%v); want it carried on", s.who, when, line, err)
	}
	for _, line := range append(h.logs.joins(), h.logs.cuts()...) {
		if line.fields["grant"] == s.grantID {
			t.Fatalf("the proxy cut %s's call %s: %v", s.who, when, line.fields)
		}
	}
}

func TestTheNextProxyCallRefusesAHoldFromTheSource(t *testing.T) {
	t.Parallel()
	h := newHeldRig(t, metrics.New(), nil)
	ada := &side{
		who: "ada", placeholder: workerPlaceholder, value: workerValue,
		grantID: testGrantID, open: h.client(workerPlaceholder),
	}
	h.served(t, ada.open, ada, "before the hold")

	const bound = 10 * time.Second
	start := time.Now()
	h.holds.SetHeld(heldPerson, true)
	ada.open.Timeout = bound
	h.refusedOnOpen(t, ada, http.StatusForbidden, "MEMBERSHIP_HELD", adaHeld, "after the hold")
	if elapsed := time.Since(start); elapsed > bound {
		t.Errorf("the next proxy request took %v after the hold, want at most %v", elapsed, bound)
	}
}

// TestHeldAirlockOpenConnectionIsRefused checks the hold before any more values reach the service.
func TestHeldAirlockOpenConnectionIsRefused(t *testing.T) {
	t.Run("the source holds ada", func(t *testing.T) {
		h := newHeldRig(t, metrics.New(), nil)
		ada := h.openSide(t, "ada", workerPlaceholder, workerValue, testGrantID)
		bob := h.openSide(t, "bob", bobPlaceholder, bobValue, bobGrantID)

		h.holds.SetHeld(heldPerson, true)
		h.cutWithinTheWatch(t, ada, "after the hold")
		h.refusedNewConnection(t, ada, http.StatusForbidden, "MEMBERSHIP_HELD", adaHeld, "after the hold")
		h.grants.setPolicyVersion("policy-after-the-hold")
		reads := h.grants.valueReads(testGrantID)
		h.refusedOnOpen(t, ada, http.StatusForbidden, "MEMBERSHIP_HELD", adaHeld, "after the hold")
		if got := h.grants.valueReads(testGrantID) - reads; got != 0 {
			t.Fatalf("ada's next request on the open connection read the grant's values %d times; want the hold checked before any value is read", got)
		}

		h.served(t, h.client(bobPlaceholder), bob, "a new connection after the hold")
		h.served(t, bob.open, bob, "the next request on his open connection after the hold")
		h.carriesOn(t, bob, "after the hold")
	})

	t.Run("the source is uncheckable", func(t *testing.T) {
		h := newHeldRig(t, metrics.New(), nil)
		ada := h.openSide(t, "ada", workerPlaceholder, workerValue, testGrantID)
		bob := h.openSide(t, "bob", bobPlaceholder, bobValue, bobGrantID)

		h.holds.SetHoldUncheckable(true)
		const when = "while the hold source is uncheckable"
		for _, s := range []*side{ada, bob} {
			h.refusedNewConnection(t, s, http.StatusServiceUnavailable, "HOLD_UNCHECKABLE", holdUnavailable, when)
			h.refusedOnOpen(t, s, http.StatusServiceUnavailable, "HOLD_UNCHECKABLE", holdUnavailable, when)
		}
		before := len(h.logs.lines(holdUnreadable))
		testwait.Until(t, "the watch to log more unreadable holds", func() (int, bool) {
			n := len(h.logs.lines(holdUnreadable))
			return n, n >= before+3
		})
		h.carriesOn(t, ada, when)
		h.carriesOn(t, bob, when)

		h.grants.endGrant(workerPlaceholder, testGrantID)
		h.cutWithin(t, ada, http.StatusProxyAuthRequired, requests.ErrGrantNotLive.Error(), "after her grant ends", "ada's frame "+when)
		h.carriesOn(t, bob, "after ada's grant ends")
	})
}

// TestHeldAirlockCarriedCallWhileProjectAccessIsUnavailable checks the hold independently of a failed project read.
func TestHeldAirlockCarriedCallWhileProjectAccessIsUnavailable(t *testing.T) {
	h := newHeldRig(t, metrics.New(), nil)
	ada := h.openSide(t, "ada", workerPlaceholder, workerValue, testGrantID)
	bob := h.openSide(t, "bob", bobPlaceholder, bobValue, bobGrantID)

	unavailable := fmt.Errorf("airlock connection: the project check: %w", requests.ErrProjectAccessUnavailable)
	h.grants.refuseConnection(workerPlaceholder, unavailable)
	h.grants.refuseConnection(bobPlaceholder, unavailable)
	h.holds.SetHeld(heldPerson, true)
	h.cutWithinTheWatch(t, ada, "while project access is unavailable")
	h.carriesOn(t, bob, "while project access is unavailable")
}
