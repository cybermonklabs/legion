package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// sideServers is one side of a world as the run reaches it: its servers and the clone they serve, the
// control server of the process that serves them, and the id this side's server made in place of
// each the recorder's made.
type sideServers struct {
	which   sidebyside.ComparisonSide
	servers map[string]string
	control string
	pool    *pgxpool.Pool
	logged  sidebyside.ChangeCursor
	ids     map[string]string
	// pages holds, for each continued list the recorder answered a page of, by its id, that page's token
	// and the one this side answered in its place.
	pages map[uuid.UUID][2]continuation.Token
	// serials maps, for each sequence (by the domain tableShape.Serial names), each number a row
	// carried on the recorder to the number this side gave the row in its place, once a replay wrote
	// the row or a line named it.
	serials map[string]map[string]string
	search  sidebyside.SearchOrder
	tagKey  []byte
}

func newSide(which sidebyside.ComparisonSide) *sideServers {
	return &sideServers{which: which, ids: map[string]string{}, pages: map[uuid.UUID][2]continuation.Token{}, serials: map[string]map[string]string{}}
}

// runner sends each request of a world to both sides at once and compares what each answered, stored and
// published.
type runner struct {
	cmp      *comparer
	client   *http.Client
	sides    [2]*sideServers
	shapes   map[string]sidebyside.ComparisonTable
	keys     map[string]*ecdsa.PrivateKey
	origin   string
	log      *runLog
	progress io.Writer
	// evidence takes what both sides did at each request at which they differ or wrote a row in other
	// steps, where it is set.
	evidence *json.Encoder
	// private is each side's path from each table to projects (privatePaths), by which a row a
	// Setup wrote is found in a private project.
	private [2]map[string][]privateStep
	// settleBound and restlessFor stand in for the constants of these names where a test sets them.
	settleBound, restlessFor time.Duration
	// moved holds, for each time a drive read from the recorder's clock, as a request named it, the
	// time both sides are sent in its place: one text moves once, so a request sent again is the same.
	moved map[string]string
}

// requestBound is the longest the run waits for one answer: a drive's request answers in the
// recorder's own process, so one that has not answered by then hangs.
const requestBound = 2 * time.Minute

// settleRounds bounds the settles after one request: work a settle finishes can start more, such as
// a document's settlement appending events that other work follows, so the run settles again while
// a round finds new changes.
const settleRounds = 8

func newClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{DisableCompression: true, MaxIdleConnsPerHost: 4},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: requestBound,
	}
}

// served is what one side did with one line of the stream: its answer, the rows it wrote and what it
// published, up to the end of its settle; the owed tables among those rows that still hold work, and
// those whose row it put in a private project; and the rows the line names that the side holds none
// of. list is the whole of the list the answer is a page of, on a route of idOrdered.
type served struct {
	// sent is the request as this side was sent it.
	sent                  sidebyside.Request
	answer                answer
	list                  []any
	changes               []sidebyside.ComparisonChange
	published             sidebyside.Published
	owed, private, unheld []string
	// unsettled is what the side still did where it had not settled in time.
	unsettled  string
	start, end time.Time
}

func (r *runner) sendAll(ctx context.Context, requests []sidebyside.Request) error {
	beaten := time.Now()
	for at, request := range requests {
		request = r.moveTimes(request)
		var sides [2]served
		var failed [2]error
		var serving sync.WaitGroup
		for which := range sides {
			serving.Go(func() { sides[which], failed[which] = r.serve(ctx, sidebyside.ComparisonSide(which), at, request) })
		}
		serving.Wait()
		for which, err := range failed {
			if err != nil {
				return fmt.Errorf("request %d (%s as %s) on the %s: %w", at, request.Mount, request.Caller, sidebyside.ComparisonSide(which), err)
			}
		}
		for which, done := range sides {
			r.log.Sent[which]++
			r.cmp.SetWindow(sidebyside.ComparisonSide(which), at, sidebyside.ComparisonWindow{Started: done.start, Finished: done.end})
			for _, table := range done.owed {
				if r.log.Owed[request.Mount] == nil {
					r.log.Owed[request.Mount] = map[string]bool{}
				}
				r.log.Owed[request.Mount][table] = true
			}
			for _, table := range done.private {
				marked := r.log.Private[table]
				marked[which] = true
				r.log.Private[table] = marked
			}
			for _, written := range done.changes {
				r.log.Changed[written.Table] = true
			}
			for _, row := range done.unheld {
				r.log.Unheld = append(r.log.Unheld, unheld{Request: at, Route: request.Mount, Side: sidebyside.ComparisonSide(which).String(), Row: row})
			}
		}
		known, rewritten := len(r.log.Differences), len(r.log.Rewritten)
		settled := sides[sidebyside.ComparisonBase].unsettled == "" && sides[sidebyside.ComparisonHead].unsettled == ""
		var compared error
		if settled {
			compared = r.compare(at, request, sides)
		} else {
			compared = r.stop(at, requests, sides)
		}
		if compared != nil {
			return fmt.Errorf("request %d (%s as %s): %w", at, request.Mount, request.Caller, compared)
		}
		if err := r.keep(at, request, sides, r.log.Differences[known:], len(r.log.Rewritten) > rewritten); err != nil {
			return err
		}
		if !settled {
			return nil
		}
		if r.progress != nil && time.Since(beaten) >= beat {
			say(r.progress, "%s: %d of %d requests sent to both sides, the last %s; %d differences", request.World, at+1, len(requests),
				request.Mount, len(r.log.Differences))
			beaten = time.Now()
		}
	}
	return nil
}

// moveTimes answers the request with each time its drive read from the recorder's clock moved to the
// run's: as far from now as the drive's was from then. Both sides are sent the same.
func (r *runner) moveTimes(request sidebyside.Request) sidebyside.Request {
	if len(request.Clock) == 0 {
		return request
	}
	r.log.Moved++
	if r.moved == nil {
		r.moved = map[string]string{}
	}
	now := time.Now()
	for _, read := range request.Clock {
		if _, known := r.moved[read.Text]; !known {
			r.moved[read.Text] = now.Add(read.Offset).UTC().Format(read.Layout)
		}
		to := r.moved[read.Text]
		request.Target = strings.NewReplacer(read.Text, to, url.QueryEscape(read.Text), url.QueryEscape(to)).Replace(request.Target)
		request.Body = bytes.ReplaceAll(request.Body, []byte(read.Text), []byte(to))
	}
	return request
}

func (r *runner) compare(at int, request sidebyside.Request, sides [2]served) error {
	r.cmp.setRequest(request.Mount, at)
	r.cmp.here = nil
	for k, order := range r.cmp.accepted {
		if order.holdsAt(request) {
			r.cmp.here = append(r.cmp.here, k)
		}
	}
	r.log.Answered = append(r.log.Answered, answeredBy(sides[sidebyside.ComparisonBase].answer))
	r.cmp.PairTokens(sides[sidebyside.ComparisonBase].answer.comparison(), sides[sidebyside.ComparisonHead].answer.comparison())
	here, counted := r.cmp.here, slices.Clone(r.cmp.counted)
	left, right := r.cmp.OpenRows(sides[sidebyside.ComparisonBase].changes), r.cmp.OpenRows(sides[sidebyside.ComparisonHead].changes)
	var undone [2]map[string][]int
	var leftEnds, rightEnds []sidebyside.ComparisonChange
	leftEnds, undone[sidebyside.ComparisonBase] = sidebyside.FoldComparisonRows(r.shapes, left)
	rightEnds, undone[sidebyside.ComparisonHead] = sidebyside.FoldComparisonRows(r.shapes, right)
	pairings := r.cmp.PairRows(at, r.shapes, leftEnds, rightEnds)
	rows := r.cmp.RowDifferences(pairings)
	found := r.cmp.Published(at, sides[sidebyside.ComparisonBase].published, sides[sidebyside.ComparisonHead].published)
	if request.Sent() {
		var replies []sidebyside.ComparisonDifference
		var err error
		if _, listed := idOrdered[request.Mount]; listed && request.Setup == 0 {
			replies, err = r.cmp.lists(at, sides[sidebyside.ComparisonBase], sides[sidebyside.ComparisonHead])
		} else {
			replies, err = r.cmp.answers(at, sides[sidebyside.ComparisonBase], sides[sidebyside.ComparisonHead])
		}
		if err != nil {
			return err
		}
		found = append(replies, found...)
		if served := sides[sidebyside.ComparisonBase].answer.Status; request.Answer != nil && served != request.Answer.Status {
			r.log.ServedOtherwise = append(r.log.ServedOtherwise, servedOtherwise{Request: at, Route: request.Mount, Caller: request.Caller,
				Recorded: request.Answer.Status, Served: served})
		} else if request.Answer != nil {
			for _, list := range emptiedLists(request.Answer.Body, sides[sidebyside.ComparisonBase].answer.Body, sides[sidebyside.ComparisonHead].answer.Body) {
				r.log.Emptied = append(r.log.Emptied, emptied{Request: at, Route: request.Mount, Caller: request.Caller, List: list})
			}
		}
	}
	switch again := len(leftEnds) < len(left) || len(rightEnds) < len(right); {
	case again && len(rows)+len(found) > 0:
		r.cmp.here = here
		copy(r.cmp.counted, counted)
		rows = r.cmp.ByWrite(pairings, r.cmp.PairRows(at, r.shapes, left, right))
	case again:
		r.log.Rewritten = append(r.log.Rewritten, r.cmp.SteppedOtherwise(at, pairings, undone)...)
	}
	r.log.Differences = append(append(r.log.Differences, rows...), found...)
	return nil
}

// serve sends the line at of the stream to one side, and settles the side where the line writes.
func (r *runner) serve(ctx context.Context, which sidebyside.ComparisonSide, at int, request sidebyside.Request) (served, error) {
	s := r.sides[which]
	done := served{start: time.Now()}
	if _, err := s.call(ctx, r.client, http.MethodPost, "/line", []byte(strconv.Itoa(at))); err != nil {
		return done, fmt.Errorf("start the line: %w", err)
	}
	var err error
	if done.unheld, err = s.learnRows(ctx, request.Names); err != nil {
		return done, err
	}
	switch {
	case request.Replay != nil:
		unheld, err := s.replay(ctx, request.Replay, r.shapes)
		if err != nil {
			return done, fmt.Errorf("the store writes of its Setup: %w", err)
		}
		done.unheld = append(done.unheld, unheld...)
	case request.State != nil:
		if err := s.set(ctx, r.client, *request.State); err != nil {
			return done, err
		}
	default:
		if err := r.ask(ctx, s, request, &done); err != nil {
			return done, err
		}
	}
	if done.changes, err = readChanges(ctx, s.pool, &s.logged); err != nil {
		return done, err
	}
	if request.Writes || !request.Sent() || len(done.changes) > 0 {
		for round := 1; ; round++ {
			if done.unsettled, err = r.settle(ctx, s, &done); err != nil {
				return done, err
			}
			if done.unsettled != "" {
				done.end = time.Now()
				return done, nil
			}
			later, err := readChanges(ctx, s.pool, &s.logged)
			if err != nil {
				return done, err
			}
			done.changes = append(done.changes, later...)
			if len(later) == 0 {
				break
			}
			if round == settleRounds {
				done.unsettled, err = s.still(ctx, done, fmt.Sprintf("still wrote after each of %d settles, the last time %s", settleRounds, rowsByTable(later)))
				done.end = time.Now()
				return done, err
			}
		}
	}
	done.end = time.Now()
	for _, written := range done.changes {
		s.search.Wrote(written.Table)
	}
	if request.Setup > 0 || !request.Sent() {
		if done.private, err = r.privateTables(ctx, which, done.changes); err != nil {
			return done, err
		}
	}
	if done.published, err = s.published(ctx, r.client); err != nil {
		return done, err
	}
	done.owed, err = stillOwed(ctx, s.pool, done.changes)
	return done, err
}

// ask sends a request to one side and learns from its answer the ids that side made, but for a list in
// the order of random ids, where the recorder's row at a place is not the side's.
func (r *runner) ask(ctx context.Context, s *sideServers, request sidebyside.Request, done *served) error {
	if err := s.search.Before(ctx, s.pool, request.Target); err != nil {
		return err
	}
	sent := s.rewrite(request)
	done.sent = sent
	proof, err := r.prove(sent)
	if err != nil {
		return err
	}
	done.start = time.Now()
	if done.answer, err = s.send(ctx, r.client, sent, proof); err != nil {
		return err
	}
	if _, listed := idOrdered[request.Mount]; !listed || request.Setup > 0 {
		s.learn(request.Answer, done.answer)
		return nil
	}
	if done.answer.Status == http.StatusOK {
		done.list, err = r.wholeList(ctx, s, sent)
	}
	return err
}

// prove signs a broker token's DPoP proof for the request as one side sends it, with the key the
// recorder bound the token to.
func (r *runner) prove(request sidebyside.Request) (string, error) {
	if request.DPoPKey == "" {
		return "", nil
	}
	key := r.keys[request.DPoPKey]
	if key == nil {
		return "", fmt.Errorf("the recording holds no DPoP key %q", request.DPoPKey)
	}
	return signProof(key, request.Method, r.origin+request.Target, request.Header.Get("Authorization"))
}

type capturedSigning struct{ signed *http.Request }

func (c *capturedSigning) RoundTrip(request *http.Request) (*http.Response, error) {
	c.signed = request
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: request}, nil
}

func signProof(key *ecdsa.PrivateKey, method, target, authorization string) (string, error) {
	capture := &capturedSigning{}
	signing, err := http.NewRequest(method, target, nil)
	if err != nil {
		return "", fmt.Errorf("build the request to sign: %w", err)
	}
	signing.Header.Set("Authorization", authorization)
	response, err := cipherclient.NewDPoPTransport(key, capture).RoundTrip(signing)
	if err != nil {
		return "", fmt.Errorf("sign the request's DPoP proof: %w", err)
	}
	response.Body.Close()
	return capture.signed.Header.Get("DPoP"), nil
}

func parseKey(text string) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, errors.New("the DPoP key holds no PEM block")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("read the DPoP key: %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("the DPoP key is a %T, not an ECDSA key", parsed)
	}
	return key, nil
}

var socketHeaders = []string{"Upgrade", "Connection", "Sec-Websocket-Key", "Sec-Websocket-Version", "Sec-Websocket-Extensions", "Sec-Websocket-Protocol"}

func (s *sideServers) send(ctx context.Context, client *http.Client, request sidebyside.Request, proof string) (answer, error) {
	address, ok := s.servers[request.Server]
	if !ok {
		return answer{}, fmt.Errorf("the %s serves no %q server", s.which, request.Server)
	}
	header := request.Header.Clone()
	if header == nil {
		header = http.Header{}
	}
	if proof != "" {
		header.Set("DPoP", proof)
	}
	if request.Socket {
		got, err := dialSocket(ctx, address, request, header)
		if err != nil {
			return answer{}, err
		}
		if err := s.openQuestionMapTag(ctx, client, &got); err != nil {
			return answer{}, err
		}
		return got, nil
	}
	sent := time.Now()
	sending, err := http.NewRequestWithContext(ctx, request.Method, address+request.Target, bytes.NewReader(request.Pad.Of(request.Body)))
	if err != nil {
		return answer{}, fmt.Errorf("build the request: %w", err)
	}
	sending.Header = header
	if request.Host != "" {
		sending.Host = request.Host
	}
	response, err := client.Do(sending)
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return answer{Status: -1, Body: []byte(fmt.Sprintf("no answer within %s", requestBound))}, nil
	}
	if err != nil {
		return answer{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return answer{}, fmt.Errorf("read the answer: %w", err)
	}
	if body, err = sidebyside.PlainBody(response.Header, body); err != nil {
		return answer{}, err
	}
	got := answer{Status: response.StatusCode, Header: response.Header, Body: body, asked: window{start: sent, end: time.Now()}}
	if err := s.openQuestionMapTag(ctx, client, &got); err != nil {
		return answer{}, err
	}
	return got, nil
}

func (s *sideServers) openQuestionMapTag(ctx context.Context, client *http.Client, got *answer) error {
	tags := got.Header.Values("ETag")
	if !slices.ContainsFunc(tags, sidebyside.IsQuestionMapTag) {
		return nil
	}
	if len(tags) != 1 {
		return errors.New("the question-map answer has more than one ETag")
	}
	raw, err := s.call(ctx, client, http.MethodPost, "/question-map-tag", []byte(tags[0]))
	if err != nil {
		return fmt.Errorf("read the question-map ETag's captured context: %w", err)
	}
	var captured sidebyside.QuestionMapTagContext
	if err := json.Unmarshal(raw, &captured); err != nil {
		return errors.New("the question-map ETag's captured context is malformed")
	}
	plain, err := sidebyside.OpenQuestionMapTag(s.tagKey, captured.AAD, tags[0])
	if err != nil {
		return err
	}
	got.questionMap = plain
	return nil
}

func dialSocket(ctx context.Context, address string, request sidebyside.Request, header http.Header) (answer, error) {
	for _, name := range socketHeaders {
		header.Del(name)
	}
	if request.Host != "" {
		header.Set("Host", request.Host)
	}
	bounded, cancel := context.WithTimeout(ctx, requestBound)
	defer cancel()
	conn, response, err := gws.DefaultDialer.DialContext(bounded, "ws"+strings.TrimPrefix(address, "http")+request.Target, header)
	if conn != nil {
		_ = conn.Close()
	}
	if response == nil {
		return answer{}, fmt.Errorf("the upgrade got no answer: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return answer{}, fmt.Errorf("read the upgrade's answer: %w", err)
	}
	return answer{Status: response.StatusCode, Header: response.Header, Body: body}, nil
}

func (s *sideServers) settle(ctx context.Context, client *http.Client) error {
	if _, err := s.call(ctx, client, http.MethodPost, "/settle", nil); err != nil {
		return fmt.Errorf("settle: %w", err)
	}
	return nil
}

// set sets on this side what a drive's Setup set outside a request and the database, with this
// side's own ids.
func (s *sideServers) set(ctx context.Context, client *http.Client, state sidebyside.State) error {
	text, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode a state: %w", err)
	}
	if _, err := s.call(ctx, client, http.MethodPost, "/state", []byte(s.rewriteText(string(text)))); err != nil {
		return fmt.Errorf("set a state: %w", err)
	}
	return nil
}

func (s *sideServers) published(ctx context.Context, client *http.Client) (sidebyside.Published, error) {
	body, err := s.call(ctx, client, http.MethodGet, "/published", nil)
	if err != nil {
		return sidebyside.Published{}, fmt.Errorf("read what it published: %w", err)
	}
	var published sidebyside.Published
	if err := json.Unmarshal(body, &published); err != nil {
		return sidebyside.Published{}, fmt.Errorf("decode what it published: %w", err)
	}
	return published, nil
}

// settleBound is the longest a settle may take: the serve mode's waits end at its test binary's
// deadline, far later.
const settleBound = 5 * time.Minute

func (s *sideServers) call(ctx context.Context, client *http.Client, method, path string, body []byte) ([]byte, error) {
	bounded, cancel := context.WithTimeout(ctx, settleBound)
	defer cancel()
	calling, err := http.NewRequestWithContext(bounded, method, s.control+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	unbounded := *client
	unbounded.Timeout = 0
	response, err := unbounded.Do(calling)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	answered, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the control server answered %d: %s", response.StatusCode, answered)
	}
	return answered, nil
}
