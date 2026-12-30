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
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
)

type sideServers struct {
	which   comparison.Side
	servers map[string]string
	control string
	pool    *pgxpool.Pool
	logged  sidebyside.ChangeCursor
	ids     map[string]string
	pages   map[uuid.UUID][2]continuation.Token
	serials map[string]map[string]string
	search  sidebyside.SearchOrder
	tagKey  []byte
}

func newSide(which comparison.Side) *sideServers {
	return &sideServers{which: which, ids: map[string]string{}, pages: map[uuid.UUID][2]continuation.Token{}, serials: map[string]map[string]string{}}
}

type runner struct {
	cmp                      *comparer
	client                   *http.Client
	sides                    [2]*sideServers
	shapes                   map[string]comparison.Table
	keys                     map[string]*ecdsa.PrivateKey
	origin                   string
	log                      *runLog
	progress                 io.Writer
	evidence                 *json.Encoder
	private                  [2]map[string][]privateStep
	settleBound, restlessFor time.Duration
	moved                    map[string]string
	world                    string
}

const requestBound = 2 * time.Minute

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

type served struct {
	sent                  sidebyside.Request
	answer                comparison.Answer
	list                  comparison.List
	changes               []comparison.Change
	published             sidebyside.Published
	owed, private, unheld []string
	unsettled             string
	start, end            time.Time
}

func (r *runner) sendAll(ctx context.Context, requests []sidebyside.Request) error {
	beaten := time.Now()
	for at, request := range requests {
		request = r.moveTimes(request)
		var sides [2]served
		var failed [2]error
		var serving sync.WaitGroup
		for which := range sides {
			serving.Go(func() { sides[which], failed[which] = r.serve(ctx, comparison.Side(which), at, request) })
		}
		serving.Wait()
		for which, err := range failed {
			if err != nil {
				return fmt.Errorf("request %d (%s as %s) on the %s: %w", at, request.Mount, request.Caller, comparison.Side(which), err)
			}
		}
		for which, done := range sides {
			r.log.Sent[which]++
			r.cmp.SetWindow(comparison.Side(which), at, comparison.Window{Started: done.start, Finished: done.end})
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
			if request.Sent() {
				for _, written := range done.changes {
					r.log.Changed[written.Table] = true
				}
			}
			for _, row := range done.unheld {
				r.log.Unheld = append(r.log.Unheld, unheld{Request: at, Route: request.Mount, Side: comparison.Side(which).String(), Row: row})
			}
		}
		known, rewritten := len(r.log.Differences), len(r.log.Rewritten)
		stopped, unsettled := unsettledAt(at, len(requests)-at-1, sides)
		var compared error
		if stopped == nil {
			compared = r.compare(at, request, sides)
		} else {
			compared = r.stop(stopped, unsettled, requests, sides)
		}
		if compared != nil {
			return fmt.Errorf("request %d (%s as %s): %w", at, request.Mount, request.Caller, compared)
		}
		if err := r.keep(at, request, sides, r.log.Differences[known:], len(r.log.Rewritten) > rewritten); err != nil {
			return err
		}
		if stopped != nil {
			return nil
		}
		if r.progress != nil && time.Since(beaten) >= beat {
			say(r.progress, "%s: %d of %d requests sent to both sides, the last %s; %d differences", request.World, at+1, len(requests),
				request.Mount, len(r.log.Differences))
			beaten = time.Now()
		}
	}
	return r.finish(ctx, requests)
}

const afterLast = "(after the last request)"

// finish settles both sides once more after the last request, and compares what came since its settle: a
// write that a read started late, which the run settles for no read, is in no request's place.
func (r *runner) finish(ctx context.Context, requests []sidebyside.Request) error {
	end := len(requests)
	var sides [2]served
	for which, s := range r.sides {
		done := &sides[which]
		done.start = time.Now()
		if err := r.gather(ctx, s, done); err != nil {
			return fmt.Errorf("the %s after the last request: %w", comparison.Side(which), err)
		}
		done.end = time.Now()
		r.cmp.SetWindow(comparison.Side(which), end, comparison.Window{Started: done.start, Finished: done.end})
		if done.unsettled != "" {
			continue
		}
		var err error
		if done.published, err = s.published(ctx, r.client); err != nil {
			return fmt.Errorf("the %s after the last request: %w", comparison.Side(which), err)
		}
	}
	line := sidebyside.Request{World: r.world, Mount: afterLast}
	r.cmp.SetRequest(afterLast, end)
	r.cmp.here = nil
	known, rewritten := len(r.log.Differences), len(r.log.Rewritten)
	if stopped, found := unsettledAt(end, 0, sides); stopped != nil {
		r.log.Stopped, r.log.Differences = stopped, append(r.log.Differences, found)
	} else {
		stored := r.stored(sides)
		published := r.cmp.Published(sides[comparison.Base].published, sides[comparison.Head].published)
		r.conclude(stored, published)
	}
	return r.keep(end, line, sides, r.log.Differences[known:], len(r.log.Rewritten) > rewritten)
}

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
	left, right := sides[comparison.Base], sides[comparison.Head]
	r.cmp.SetRequest(request.Mount, at)
	r.cmp.here = nil
	for k, order := range r.cmp.accepted {
		if order.holdsAt(request) {
			r.cmp.here = append(r.cmp.here, k)
		}
	}
	r.log.Answered = append(r.log.Answered, answeredBy(left.answer))
	r.cmp.PairTokens(left.answer, right.answer)
	stored := r.stored(sides)
	found := r.cmp.Published(left.published, right.published)
	if request.Sent() {
		var replies []comparison.Difference
		var err error
		if why, listed := idOrdered[request.Mount]; listed && request.Setup == 0 {
			if left.answer.Status == http.StatusOK && right.answer.Status == http.StatusOK {
				r.cmp.Note(comparison.Rule{Name: "the order of a list", Why: "it goes " + why}, "body /items")
			}
			replies, err = r.cmp.Lists(left.answer, right.answer, left.list, right.list)
		} else {
			replies, err = r.cmp.answers(request.Caller, left, right)
		}
		if err != nil {
			return err
		}
		found = append(replies, found...)
		r.meant(at, request, left.answer, right.answer)
	}
	r.conclude(stored, found)
	return nil
}

// meant notes where the base answered otherwise than the recorder, or neither side filled a list that the
// recorder did.
func (r *runner) meant(at int, request sidebyside.Request, left, right comparison.Answer) {
	switch {
	case request.Answer == nil:
	case left.Status != request.Answer.Status:
		r.log.ServedOtherwise = append(r.log.ServedOtherwise, servedOtherwise{Request: at, Route: request.Mount, Caller: request.Caller,
			Recorded: request.Answer.Status, Served: left.Status})
	default:
		for _, list := range emptiedLists(request.Answer.Body, left.Body, right.Body) {
			r.log.Emptied = append(r.log.Emptied, emptied{Request: at, Route: request.Mount, Caller: request.Caller, List: list})
		}
	}
}

// storedRows is what both sides wrote: each write, and in pairs the rows as each transaction left them,
// with their differences. here are the accepted differences that the request could meet.
type storedRows struct {
	writes [2][]comparison.Change
	undone [2]map[string][]int
	pairs  []*comparison.Pairing
	folded bool
	found  []comparison.Difference
	here   []int
}

func (r *runner) stored(sides [2]served) storedRows {
	rows := storedRows{here: r.cmp.here}
	var ends [2][]comparison.Change
	for which := range sides {
		rows.writes[which] = r.cmp.OpenRows(sides[which].changes)
		ends[which], rows.undone[which] = comparison.Fold(r.shapes, rows.writes[which])
		rows.folded = rows.folded || len(ends[which]) < len(rows.writes[which])
	}
	rows.pairs = r.cmp.PairRows(r.shapes, ends[comparison.Base], ends[comparison.Head])
	rows.found = r.cmp.RowDifferences(rows.pairs)
	return rows
}

// conclude keeps the differences of a request. Where a transaction wrote a row more than once, the single
// writes are no difference of their own: they explain those that something else at the request shows.
func (r *runner) conclude(rows storedRows, found []comparison.Difference) {
	switch {
	case rows.folded && len(rows.found)+len(found) > 0:
		met := slices.Clone(r.cmp.counted)
		r.cmp.here = rows.here
		rows.found = append(rows.found, r.cmp.ByWrite(r.shapes, rows.pairs, rows.writes[comparison.Base], rows.writes[comparison.Head])...)
		copy(r.cmp.counted, met)
	case rows.folded:
		r.log.Rewritten = append(r.log.Rewritten, r.cmp.SteppedOtherwise(rows.pairs, rows.undone)...)
	}
	r.log.Differences = append(append(r.log.Differences, rows.found...), found...)
}

func (r *runner) serve(ctx context.Context, which comparison.Side, at int, request sidebyside.Request) (served, error) {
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
		err = r.gather(ctx, s, &done)
	}
	done.end = time.Now()
	if err != nil || done.unsettled != "" {
		return done, err
	}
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

// gather settles the side until a settle leaves nothing more written, and adds to done what it wrote.
func (r *runner) gather(ctx context.Context, s *sideServers, done *served) error {
	for round := 1; ; round++ {
		var err error
		if done.unsettled, err = r.settle(ctx, s, done); err != nil || done.unsettled != "" {
			return err
		}
		later, err := readChanges(ctx, s.pool, &s.logged)
		if err != nil {
			return err
		}
		done.changes = append(done.changes, later...)
		if len(later) == 0 {
			return nil
		}
		if round == settleRounds {
			done.unsettled, err = s.still(ctx, *done, fmt.Sprintf("still wrote after each of %d settles, the last time %s", settleRounds, rowsByTable(later)))
			return err
		}
	}
}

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

func (s *sideServers) send(ctx context.Context, client *http.Client, request sidebyside.Request, proof string) (comparison.Answer, error) {
	address, ok := s.servers[request.Server]
	if !ok {
		return comparison.Answer{}, fmt.Errorf("the %s serves no %q server", s.which, request.Server)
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
			return comparison.Answer{}, err
		}
		if err := s.openQuestionMapTag(ctx, client, &got); err != nil {
			return comparison.Answer{}, err
		}
		return got, nil
	}
	sent := time.Now()
	sending, err := http.NewRequestWithContext(ctx, request.Method, address+request.Target, bytes.NewReader(request.Pad.Of(request.Body)))
	if err != nil {
		return comparison.Answer{}, fmt.Errorf("build the request: %w", err)
	}
	sending.Header = header
	if request.Host != "" {
		sending.Host = request.Host
	}
	response, err := client.Do(sending)
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return comparison.Answer{Status: -1, Body: []byte(fmt.Sprintf("no answer within %s", requestBound))}, nil
	}
	if err != nil {
		return comparison.Answer{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return comparison.Answer{}, fmt.Errorf("read the answer: %w", err)
	}
	got := comparison.Answer{Status: response.StatusCode, Header: response.Header, Size: len(body), Asked: comparison.Window{Started: sent, Finished: time.Now()}}
	if got.Body, err = sidebyside.PlainBody(response.Header, body); err != nil {
		return comparison.Answer{}, err
	}
	if err := s.openQuestionMapTag(ctx, client, &got); err != nil {
		return comparison.Answer{}, err
	}
	return got, nil
}

func (s *sideServers) openQuestionMapTag(ctx context.Context, client *http.Client, got *comparison.Answer) error {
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
	got.QuestionMapState, got.QuestionMapAAD = plain, captured.AAD
	return nil
}

func dialSocket(ctx context.Context, address string, request sidebyside.Request, header http.Header) (comparison.Answer, error) {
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
		return comparison.Answer{}, fmt.Errorf("the upgrade got no answer: %w", err)
	}
	defer response.Body.Close()
	body, readErr := io.ReadAll(response.Body)
	if readErr != nil {
		return comparison.Answer{}, fmt.Errorf("read the upgrade's answer: %w", readErr)
	}
	got := comparison.Answer{Status: response.StatusCode, Header: response.Header, Body: body}
	if err != nil && response.StatusCode == http.StatusSwitchingProtocols {
		got.Refused = err.Error()
	}
	return got, nil
}

func (s *sideServers) settle(ctx context.Context, client *http.Client) error {
	if _, err := s.call(ctx, client, http.MethodPost, "/settle", nil); err != nil {
		return fmt.Errorf("settle: %w", err)
	}
	return nil
}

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
