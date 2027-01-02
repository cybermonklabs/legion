package follow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	answerWithin     = 5 * time.Minute
	lastAnswerWithin = 10 * time.Second
	firstPause       = time.Second
	longestPause     = time.Minute
	namedAfter       = 3
	namedEvery       = 10 * time.Minute
	mostAnswerRead   = 64 << 10
	waitSaidAfter    = 15 * time.Second
)

type item struct {
	topic, eventID, project string
	body                    []byte
	putOffs                 uint64
	isAlone                 bool
	isOwn                   bool
	isNext                  bool
	held                    func() (why string)
	handled                 func()
	putOff                  func() uint64
}

func (i *item) String() string {
	if i.topic == "" {
		return "the gap " + i.eventID
	}
	return i.eventID + " of " + i.topic
}

type handover struct {
	address string
	client  *http.Client
	clock   clock.Clock
	say     func(line string)
	mayPost func(ctx context.Context, isOwn bool) bool
	news    chan struct{}
	isNewly chan struct{}
	wait    struct {
		why, said string
		since     time.Time
	}

	mu      sync.Mutex
	queue   []*item
	endTry  context.CancelFunc
	putOffs uint64
	isOver  bool
}

func newHandover(address string, transport http.RoundTripper, c clock.Clock, say func(line string), mayPost func(ctx context.Context, isOwn bool) bool) *handover {
	return &handover{
		address: address,
		client: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		clock:   c,
		say:     say,
		mayPost: mayPost,
		news:    make(chan struct{}, 1),
		isNewly: make(chan struct{}, 1),
	}
}

func (h *handover) add(i *item) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.isOver || !i.isAlone && i.putOffs < h.putOffs {
		h.putsOff(i)
		return
	}
	h.insert(len(h.queue), i)
}

func (h *handover) addNext(gaps ...*item) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, gap := range gaps {
		gap.isNext = true
		if h.isOver {
			h.putsOff(gap)
		}
	}
	switch {
	case h.isOver:
	case h.endTry != nil:
		h.insert(1, gaps...)
	default:
		h.insert(0, gaps...)
	}
}

func (h *handover) insert(at int, items ...*item) {
	h.queue = slices.Insert(h.queue, at, items...)
	signals(h.news)
}

func signals(news chan struct{}) {
	select {
	case news <- struct{}{}:
	default:
	}
}

func (h *handover) looksAgain() { signals(h.isNewly) }

func (h *handover) letsAGapPass() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.endTry == nil || len(h.queue) < 2 || h.queue[0].isNext || !h.queue[1].isNext {
		return false
	}
	h.endTry()
	h.endTry = nil
	h.queue[0], h.queue[1] = h.queue[1], h.queue[0]
	return true
}

func (h *handover) putsOff(i *item) { h.putOffs = max(h.putOffs, i.putOff()) }

func (h *handover) takeBack(project string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	from := slices.IndexFunc(h.queue, func(i *item) bool { return !i.isAlone && i.project == project })
	for at, i := range slices.Backward(h.queue) {
		if i.isAlone && i.project == project || !i.isAlone && from >= 0 && at >= from {
			if at == 0 && h.endTry != nil {
				h.endTry()
				h.endTry = nil
			}
			h.queue = slices.Delete(h.queue, at, at+1)
			h.putsOff(i)
		}
	}
}

func (h *handover) begin(ctx context.Context) (context.Context, *item) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.queue) == 0 {
		return nil, nil
	}
	try, end := context.WithCancel(ctx)
	h.endTry = end
	return try, h.queue[0]
}

func (h *handover) ends(i *item) {
	h.mu.Lock()
	isStillThere := h.endTry != nil
	if isStillThere {
		h.endTry()
		h.endTry, h.queue = nil, h.queue[1:]
	}
	h.mu.Unlock()
	if isStillThere {
		i.handled()
	}
}

func (h *handover) behind() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return max(len(h.queue)-1, 0)
}

func (h *handover) run(ctx context.Context) {
	defer h.close()
	for {
		try, i := h.begin(ctx)
		if i == nil {
			select {
			case <-h.news:
				continue
			case <-ctx.Done():
				return
			}
		}
		if h.handOver(try, i) {
			h.ends(i)
		} else if ctx.Err() != nil {
			return
		}
	}
}

func (h *handover) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.isOver = true
	if h.endTry != nil {
		h.endTry()
	}
	for _, i := range slices.Backward(h.queue) {
		h.putsOff(i)
	}
	h.queue = nil
}

func (h *handover) handOver(ctx context.Context, i *item) (isTaken bool) {
	pause, named := firstPause, time.Time{}
	for tries := 1; ; tries++ {
		if !h.isFree(ctx, i, tries == 1) {
			return false
		}
		err := h.post(ctx, i)
		if err == nil {
			if !named.IsZero() {
				h.say(fmt.Sprintf("the program has taken %s at try %d", i, tries))
			}
			return true
		}
		if now := h.clock.Now(); ctx.Err() == nil && tries >= namedAfter && (named.IsZero() || now.Sub(named) >= namedEvery) {
			named = now
			h.say(fmt.Sprintf("the program has not taken %s, tried %d times: %v; %d behind it wait", i, tries, err, h.behind()))
		}
		if h.clock.Sleep(ctx, pause) != nil {
			return false
		}
		pause = min(2*pause, longestPause)
	}
}

func (h *handover) isFree(ctx context.Context, i *item, isNew bool) bool {
	for {
		select {
		case <-h.isNewly:
		default:
		}
		mayPost, why := h.mayPost(ctx, i.isOwn), ""
		if i.held != nil {
			why = i.held()
		}
		if ctx.Err() != nil || (isNew || why != "") && h.letsAGapPass() {
			return false
		}
		if mayPost {
			if i.held != nil {
				h.saysWhy(why)
			}
			if why == "" {
				return true
			}
		}
		again := h.clock.NewTimer(askedEvery)
		select {
		case <-again.C():
		case <-h.isNewly:
		case <-ctx.Done():
		}
		again.Stop()
	}
}

func (h *handover) saysWhy(why string) {
	now, w := h.clock.Now(), &h.wait
	if why != w.why {
		w.why, w.since = why, now
	}
	switch {
	case why == w.said:
	case why == "":
		w.said = ""
		h.say("the list of topics is right now, so messages go on")
	case now.Sub(w.since) >= waitSaidAfter:
		w.said = why
		h.say("no message is handed on: " + why)
	}
}

func (h *handover) post(ctx context.Context, i *item) error {
	post, cancel := h.clock.WithTimeout(context.WithoutCancel(ctx), answerWithin)
	defer cancel()
	defer context.AfterFunc(ctx, func() {
		last := h.clock.NewTimer(lastAnswerWithin)
		defer last.Stop()
		select {
		case <-last.C():
			cancel()
		case <-post.Done():
		}
	})()
	request, err := http.NewRequestWithContext(post, http.MethodPost, h.address, bytes.NewReader(i.body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	answer, err := h.client.Do(request)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("no answer within %v", answerWithin)
		}
		return err
	}
	defer func() { _ = answer.Body.Close() }()
	_, _ = io.CopyN(io.Discard, answer.Body, mostAnswerRead)
	if answer.StatusCode < 200 || answer.StatusCode > 299 {
		return fmt.Errorf("it answered %s", answer.Status)
	}
	return nil
}
