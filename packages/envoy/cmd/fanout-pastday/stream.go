package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/time/rate"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The two request subjects the copy sends, and nothing else: one read of the stream's information,
// then stored-message gets. A consumer, a direct get or any other API call is outside the grant the
// copy runs under.
const (
	streamInfoSubject = "$JS.API.STREAM.INFO."
	msgGetSubject     = "$JS.API.STREAM.MSG.GET."
)

// deadLetterKeyPrefix opens the dedupe key of a kept copy's dead letter, a notice to its sender
// (cmd/listener's deadLetterKeyPrefix).
const deadLetterKeyPrefix = "envoy.dead-letter."

// streamCopy is the stream command's inputs.
type streamCopy struct {
	natsURL     string
	user        string
	tokenFile   string
	inboxPrefix string
	stream      string
	out         string
	from, to    time.Time
	ceiling     float64
	inFlight    int
	timeout     time.Duration
	chunk       uint64
	// tokenCheck is how often the token file is read again; a token that changed, or a
	// connection older than tokenRefresh, is reconnected with the file's newest token.
	tokenCheck   time.Duration
	tokenRefresh time.Duration
	// baselineFor is how long the first gets run before their p99 becomes the latency baseline;
	// judgeEvery is the window whose p99 is held to twice that baseline.
	baselineFor time.Duration
	judgeEvery  time.Duration
	// afterChunk, when set, is called with the next sequence once each chunk and the state are
	// written.
	afterChunk func(next uint64)
}

func runStream(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("fanout-pastday stream", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var cfg streamCopy
	var from, to string
	flags.StringVar(&cfg.natsURL, "nats-url", "", "the NATS server's URL (required)")
	flags.StringVar(&cfg.user, "nats-user", "", "the NATS user to connect as (required)")
	flags.StringVar(&cfg.tokenFile, "token-file", "", "the file holding the user's password, read again at each connect (required)")
	flags.StringVar(&cfg.inboxPrefix, "inbox-prefix", "", "the prefix of the connection's reply subjects, the one the user's grant allows (required)")
	flags.StringVar(&cfg.out, "out", "", "the directory the chunks, the state and the progress log go in (required)")
	flags.StringVar(&cfg.stream, "stream", "ENVOY_NOTIFICATIONS", "the stream to copy")
	flags.StringVar(&from, "from", "2026-12-23T00:00:00Z", "the start of the day, RFC 3339")
	flags.StringVar(&to, "to", "2026-12-24T00:00:00Z", "the end of the day, RFC 3339, not included")
	flags.Float64Var(&cfg.ceiling, "rate", 200, "the most requests a second")
	flags.IntVar(&cfg.inFlight, "in-flight", 4, "the most requests waiting for their answer at once")
	flags.DurationVar(&cfg.timeout, "timeout", 5*time.Second, "how long one request waits for its answer")
	flags.Uint64Var(&cfg.chunk, "chunk", 10000, "the sequences in one chunk file")
	flags.DurationVar(&cfg.tokenCheck, "token-check", time.Minute, "how often the token file is read again")
	flags.DurationVar(&cfg.tokenRefresh, "token-refresh", 50*time.Minute, "the longest a connection is kept before it is made again with the newest token")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	var err error
	if cfg.from, err = time.Parse(time.RFC3339, from); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday stream: -from: %v\n", err)
		return 2
	}
	if cfg.to, err = time.Parse(time.RFC3339, to); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday stream: -to: %v\n", err)
		return 2
	}
	cfg.baselineFor, cfg.judgeEvery = time.Minute, 10*time.Second
	if problem := cfg.check(); problem != "" {
		fmt.Fprintf(stderr, "fanout-pastday stream: %s\n", problem)
		flags.Usage()
		return 2
	}
	if err := copyStream(ctx, cfg, stderr); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday stream: %v\n", err)
		return 1
	}
	return 0
}

func (cfg streamCopy) check() string {
	switch {
	case cfg.natsURL == "" || cfg.user == "" || cfg.tokenFile == "" || cfg.inboxPrefix == "" || cfg.out == "":
		return "-nats-url, -nats-user, -token-file, -inbox-prefix and -out are required"
	case cfg.stream == "":
		return "-stream is empty"
	case !cfg.from.Before(cfg.to):
		return "-from is not before -to"
	case cfg.ceiling <= 0 || cfg.inFlight <= 0 || cfg.timeout <= 0 || cfg.chunk == 0:
		return "-rate, -in-flight, -timeout and -chunk must be positive"
	case cfg.tokenCheck <= 0 || cfg.tokenRefresh <= 0 || cfg.tokenRefresh > time.Hour:
		return "-token-check must be positive and -token-refresh between 0 and 1h"
	}
	return ""
}

// streamRow is the whole of what the copy keeps of one stored message. The body is decoded in
// memory for the envelope's source, dedupe key and topic, and only the classes below are kept.
type streamRow struct {
	Seq         uint64    `json:"seq"`
	Time        time.Time `json:"time"`
	Subject     string    `json:"subject"`
	DataBytes   int       `json:"data_bytes"`
	HeaderNames []string  `json:"header_names"`
	Source      string    `json:"source"`
	DeadLetter  bool      `json:"dead_letter"`
	RoleForward string    `json:"role_forward"`
}

// roleForwardClass is how the listener's durable reads a stored copy (cmd/listener's
// listenerDeliveryHandler): a copy on an agent subject whose envelope keeps a topic other than
// that subject is a forward, delivered to the session the subject names. "role" is a forward of a
// role message, whose topic is the role's; "other" is any other such copy; "" is no forward.
func roleForwardClass(subject, topic string) string {
	if !strings.HasPrefix(subject, contracts.AgentTopicPrefix) || topic == subject {
		return ""
	}
	if strings.HasPrefix(topic, contracts.RoleTopicPrefix) {
		return "role"
	}
	return "other"
}

// storedMessage is a stored-message get's message, as the API answers it.
type storedMessage struct {
	Subject string    `json:"subject"`
	Seq     uint64    `json:"seq"`
	Header  []byte    `json:"hdrs"`
	Data    []byte    `json:"data"`
	Time    time.Time `json:"time"`
}

type apiError struct {
	Code        int    `json:"code"`
	ErrCode     int    `json:"err_code"`
	Description string `json:"description"`
}

func (e *apiError) Error() string {
	return fmt.Sprintf("JetStream API error %d (%d): %s", e.Code, e.ErrCode, e.Description)
}

// noMessage is the server's answer to a stored-message get past the stream's last message; the
// same 404 also answers a stream that is gone (10059), which must stop the copy, not end the day.
func (e *apiError) noMessage() bool { return e.Code == 404 && e.ErrCode == 10037 }

// keptRow is msg as the copy keeps it, and whether its body was an envelope at all.
func keptRow(msg *storedMessage) (streamRow, bool, error) {
	row := streamRow{Seq: msg.Seq, Time: msg.Time.UTC(), Subject: msg.Subject, DataBytes: len(msg.Data), HeaderNames: []string{}}
	if len(msg.Header) > 0 {
		header, err := nats.DecodeHeadersMsg(msg.Header)
		if err != nil {
			return streamRow{}, false, fmt.Errorf("sequence %d: decode its headers: %w", msg.Seq, err)
		}
		for name := range header {
			row.HeaderNames = append(row.HeaderNames, name)
		}
		slices.Sort(row.HeaderNames)
	}
	var envelope struct {
		Source    string `json:"source"`
		DedupeKey string `json:"dedupe_key"`
		Topic     string `json:"topic"`
	}
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		return row, false, nil
	}
	row.Source = envelope.Source
	row.DeadLetter = strings.HasPrefix(envelope.DedupeKey, deadLetterKeyPrefix)
	row.RoleForward = roleForwardClass(msg.Subject, envelope.Topic)
	return row, true, nil
}

// copyState is the state file: the day's range, the first sequence no written chunk holds and the
// written chunks' totals. A state without totals leaves the closing check nothing to hold the
// chunks' kept and deleted counts to, and no undecoded count.
type copyState struct {
	Stream   string      `json:"stream"`
	From     time.Time   `json:"from"`
	To       time.Time   `json:"to"`
	Chunk    uint64      `json:"chunk"`
	FirstSeq uint64      `json:"first_seq"`
	EndSeq   uint64      `json:"end_seq"`
	NextSeq  uint64      `json:"next_seq"`
	Totals   *copyTotals `json:"totals,omitempty"`
}

type copyTotals struct {
	Kept      uint64 `json:"kept"`
	Deleted   uint64 `json:"deleted"`
	Undecoded uint64 `json:"undecoded"`
}

// tokenFile is the password file, read again at each connect so a reconnect takes its newest
// token.
type tokenFile struct {
	path string
	mu   sync.Mutex
	used string
}

func (f *tokenFile) read() (string, error) {
	data, err := os.ReadFile(f.path)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("%s is empty", f.path)
	}
	return token, nil
}

// forConnect is the token a connect presents: the file's, or the one presented last when the
// file cannot be read.
func (f *tokenFile) forConnect() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if token, err := f.read(); err == nil {
		f.used = token
	}
	return f.used
}

func (f *tokenFile) presented() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.used
}

// progressLog is the progress file, one JSON object a line, mirrored on stderr. The NATS client's
// handlers write to it from their own goroutine.
type progressLog struct {
	mu     sync.Mutex
	file   *os.File
	stderr io.Writer
}

func (p *progressLog) event(kind string, fields map[string]any) {
	fields["event"] = kind
	fields["time"] = time.Now().UTC().Format(time.RFC3339Nano)
	line, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _ = p.file.Write(append(line, '\n'))
	fmt.Fprintf(p.stderr, "fanout-pastday stream: %s\n", line)
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// percentile is the q-th quantile of latencies, nearest rank; latencies is sorted in place.
func percentile(latencies []time.Duration, q float64) time.Duration {
	if len(latencies) == 0 {
		return 0
	}
	slices.Sort(latencies)
	rank := int(q*float64(len(latencies))+0.999999) - 1
	return latencies[max(0, min(rank, len(latencies)-1))]
}

// rateControl sets the limiter's rate: the ceiling to start, half the rate whenever the last
// window's p99 is more than twice the first gets' p99 or an answer times out, and back up toward
// the ceiling while the p99 stays under that bound. The rate a halving leaves becomes the most the
// rate climbs back to. Only the copy's loop calls it.
type rateControl struct {
	limiter     *rate.Limiter
	log         *progressLog
	ceiling     float64
	current     float64
	started     time.Time
	baselineFor time.Duration
	judgeEvery  time.Duration
	baseline    time.Duration
	first       []time.Duration
	window      []time.Duration
	lastJudge   time.Time
	lastHalving time.Time
}

const lowestRate = 1

// limiterBurst lets the limiter make up for a wake that comes late, which a sandboxed timer often
// does by milliseconds; a burst of 1 then holds the copy well under its rate. Taking the burst off
// the limit keeps any one second at or under the rate itself.
const limiterBurst = 4

func limiterFor(perSecond float64) (rate.Limit, int) {
	if perSecond >= 2*limiterBurst {
		return rate.Limit(perSecond - limiterBurst), limiterBurst
	}
	return rate.Limit(perSecond), 1
}

func newRateControl(ceiling float64, baselineFor, judgeEvery time.Duration, log *progressLog, now time.Time) *rateControl {
	limit, burst := limiterFor(ceiling)
	return &rateControl{
		limiter: rate.NewLimiter(limit, burst), log: log, ceiling: ceiling, current: ceiling,
		started: now, baselineFor: baselineFor, judgeEvery: judgeEvery, lastJudge: now,
	}
}

func (r *rateControl) observe(latency time.Duration) {
	if r.baseline == 0 {
		r.first = append(r.first, latency)
	}
	r.window = append(r.window, latency)
}

func (r *rateControl) set(next float64, now time.Time, cause string, windowP99 time.Duration) {
	old := r.current
	r.current = next
	limit, burst := limiterFor(next)
	r.limiter.SetLimitAt(now, limit)
	r.limiter.SetBurstAt(now, burst)
	r.log.event("rate", map[string]any{
		"cause": cause, "old_rate": old, "new_rate": next, "ceiling": r.ceiling,
		"baseline_p99_ms": ms(r.baseline), "window_p99_ms": ms(windowP99),
	})
}

func (r *rateControl) halve(now time.Time, cause string, windowP99 time.Duration) {
	r.ceiling = min(r.ceiling, r.current)
	r.lastHalving = now
	r.set(max(lowestRate, r.current/2), now, cause, windowP99)
}

// latencyFloor is the p99 below which a window is no sign of load: the leader answers a get in about
// a millisecond, so a p99 of tens of milliseconds is the copying pod's own scheduling noise, not the
// leader's.
const latencyFloor = 250 * time.Millisecond

// minJudged is the fewest gets a window holds before its p99 is judged; a p99 of fewer is one slow
// answer.
const minJudged = 50

// judge acts once a window has passed: it sets the baseline after the first gets, then halves the
// rate or steps it a tenth of the ceiling back up.
func (r *rateControl) judge(now time.Time) {
	if now.Sub(r.lastJudge) < r.judgeEvery {
		return
	}
	r.lastJudge = now
	if r.baseline == 0 {
		if now.Sub(r.started) >= r.baselineFor && len(r.first) > 0 {
			r.baseline = percentile(r.first, 0.99)
			r.first = nil
			r.log.event("baseline", map[string]any{"baseline_p99_ms": ms(r.baseline)})
		}
		r.window = r.window[:0]
		return
	}
	if len(r.window) < minJudged {
		return
	}
	p99 := percentile(r.window, 0.99)
	r.window = r.window[:0]
	switch {
	case p99 > max(2*r.baseline, latencyFloor):
		r.halve(now, "latency", p99)
	case r.current < r.ceiling && now.Sub(r.lastHalving) >= r.judgeEvery:
		r.set(min(r.ceiling, r.current+r.ceiling/10), now, "recovered", p99)
	}
}

// timedOut halves the rate for an answer that did not come, once a window however many of the
// gets in flight time out together, and returns the pause before the next get.
func (r *rateControl) timedOut(now time.Time) time.Duration {
	if now.Sub(r.lastHalving) >= r.judgeEvery {
		r.halve(now, "timeout", 0)
	}
	return time.Second + rand.N(time.Second)
}

// getResult is one stored-message get's outcome.
type getResult struct {
	seq      uint64
	latency  time.Duration
	msg      *storedMessage
	notFound bool
	timedOut bool
	err      error
}

type copier struct {
	cfg         streamCopy
	nc          *nats.Conn
	tokens      *tokenFile
	log         *progressLog
	fatal       chan error
	reconnected chan struct{}
	connectedAt atomic.Int64
}

func copyStream(ctx context.Context, cfg streamCopy, stderr io.Writer) error {
	if err := os.MkdirAll(cfg.out, 0o755); err != nil {
		return err
	}
	progress, err := os.OpenFile(filepath.Join(cfg.out, "progress.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer progress.Close()
	c := &copier{
		cfg:         cfg,
		tokens:      &tokenFile{path: cfg.tokenFile},
		log:         &progressLog{file: progress, stderr: stderr},
		fatal:       make(chan error, 1),
		reconnected: make(chan struct{}, 1),
	}
	if _, err := c.tokens.read(); err != nil {
		return fmt.Errorf("read the token file: %w", err)
	}
	if err := c.connect(); err != nil {
		return err
	}
	defer c.nc.Close()

	state, err := c.loadState()
	if err != nil {
		return err
	}
	if state == nil {
		if state, err = c.findRange(ctx); err != nil {
			return err
		}
		if err := c.writeState(state); err != nil {
			return err
		}
	} else {
		c.log.event("resume", map[string]any{"first_seq": state.FirstSeq, "end_seq": state.EndSeq, "next_seq": state.NextSeq})
	}
	if state.NextSeq >= state.EndSeq {
		return c.finish(state, 0, 0)
	}
	return c.copyRange(ctx, state)
}

func (c *copier) connect() error {
	nc, err := nats.Connect(c.cfg.natsURL,
		nats.Name("fanout-pastday stream copy"),
		nats.CustomInboxPrefix(c.cfg.inboxPrefix),
		nats.UserInfoHandler(func() (string, string) { return c.cfg.user, c.tokens.forConnect() }),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(time.Second),
		// Requests made while disconnected fail at once instead of queueing, so a reconnect sends
		// no burst of stale gets past the rate and in-flight caps.
		nats.ReconnectBufSize(-1),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if errors.Is(err, nats.ErrPermissionViolation) {
				select {
				case c.fatal <- fmt.Errorf("the server refused a request the copy sent: %w", err):
				default:
				}
			}
		}),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			c.log.event("disconnected", map[string]any{"error": fmt.Sprint(err)})
		}),
		nats.ReconnectHandler(func(*nats.Conn) {
			c.connectedAt.Store(time.Now().UnixNano())
			c.log.event("connection_restored", map[string]any{})
			select {
			case c.reconnected <- struct{}{}:
			default:
			}
		}),
	)
	if err != nil {
		return fmt.Errorf("connect to NATS: %w", err)
	}
	c.nc = nc
	c.connectedAt.Store(time.Now().UnixNano())
	return nil
}

// reconnect makes the connection again, with the token file's newest token, and waits for it.
func (c *copier) reconnect(ctx context.Context, cause string) error {
	select {
	case <-c.reconnected:
	default:
	}
	if err := c.nc.ForceReconnect(); err != nil {
		return fmt.Errorf("reconnect: %w", err)
	}
	wait := time.NewTimer(2 * time.Minute)
	defer wait.Stop()
	select {
	case <-c.reconnected:
	case err := <-c.fatal:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-wait.C:
		return errors.New("the connection was not made again within 2 minutes")
	}
	c.log.event("reconnected", map[string]any{"cause": cause})
	return nil
}

func (c *copier) request(ctx context.Context, subject string, body []byte, answer any) (time.Duration, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.cfg.timeout)
	defer cancel()
	started := time.Now()
	msg, err := c.nc.RequestWithContext(reqCtx, subject, body)
	latency := time.Since(started)
	if err != nil {
		return latency, err
	}
	if err := json.Unmarshal(msg.Data, answer); err != nil {
		return latency, fmt.Errorf("%s answered no JSON: %w", subject, err)
	}
	return latency, nil
}

func isTimeout(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout)
}

// get is the stored message at seq, or the first one after it the stream still holds.
func (c *copier) get(ctx context.Context, seq uint64, results chan<- getResult) {
	var answer struct {
		Error   *apiError      `json:"error"`
		Message *storedMessage `json:"message"`
	}
	body := fmt.Appendf(nil, `{"seq":%d,"next_by_subj":">"}`, seq)
	latency, err := c.request(ctx, msgGetSubject+c.cfg.stream, body, &answer)
	result := getResult{seq: seq, latency: latency}
	switch {
	case err != nil && isTimeout(err) && ctx.Err() == nil:
		result.timedOut = true
	case err != nil:
		result.err = err
	case answer.Error != nil && answer.Error.noMessage():
		result.notFound = true
	case answer.Error != nil:
		result.err = answer.Error
	case answer.Message == nil:
		result.err = fmt.Errorf("the get of %d answered no message", seq)
	default:
		result.msg = answer.Message
	}
	results <- result
}

// getAtTime is the first stored message at or after t, nil where the stream holds none.
func (c *copier) getAtTime(ctx context.Context, t time.Time) (*storedMessage, error) {
	var answer struct {
		Error   *apiError      `json:"error"`
		Message *storedMessage `json:"message"`
	}
	body := fmt.Appendf(nil, `{"start_time":%q,"next_by_subj":">"}`, t.UTC().Format(time.RFC3339Nano))
	if _, err := c.request(ctx, msgGetSubject+c.cfg.stream, body, &answer); err != nil {
		return nil, fmt.Errorf("get the first message at %s: %w", t.Format(time.RFC3339), err)
	}
	switch {
	case answer.Error != nil && answer.Error.noMessage():
		return nil, nil
	case answer.Error != nil:
		return nil, fmt.Errorf("get the first message at %s: %w", t.Format(time.RFC3339), answer.Error)
	case answer.Message == nil:
		return nil, fmt.Errorf("get the first message at %s: no message in the answer", t.Format(time.RFC3339))
	}
	return answer.Message, nil
}

// findRange reads the stream's information once and the day's first sequence and the first
// sequence after it by their stored times.
func (c *copier) findRange(ctx context.Context) (*copyState, error) {
	var info struct {
		Error  *apiError `json:"error"`
		Config struct {
			Name      string `json:"name"`
			Retention string `json:"retention"`
			MaxAge    int64  `json:"max_age"`
		} `json:"config"`
		State struct {
			Messages   uint64    `json:"messages"`
			FirstSeq   uint64    `json:"first_seq"`
			FirstTime  time.Time `json:"first_ts"`
			LastSeq    uint64    `json:"last_seq"`
			LastTime   time.Time `json:"last_ts"`
			NumDeleted uint64    `json:"num_deleted"`
		} `json:"state"`
	}
	if _, err := c.request(ctx, streamInfoSubject+c.cfg.stream, nil, &info); err != nil {
		return nil, fmt.Errorf("read the stream's information: %w", err)
	}
	if info.Error != nil {
		return nil, fmt.Errorf("read the stream's information: %w", info.Error)
	}
	c.log.event("stream", map[string]any{
		"name": info.Config.Name, "retention": info.Config.Retention, "max_age_ns": info.Config.MaxAge,
		"messages": info.State.Messages, "first_seq": info.State.FirstSeq, "first_ts": info.State.FirstTime,
		"last_seq": info.State.LastSeq, "last_ts": info.State.LastTime, "num_deleted": info.State.NumDeleted,
	})
	first, err := c.getAtTime(ctx, c.cfg.from)
	if err != nil {
		return nil, err
	}
	if first == nil {
		return nil, fmt.Errorf("the stream holds no message stored at or after %s", c.cfg.from.Format(time.RFC3339))
	}
	after, err := c.getAtTime(ctx, c.cfg.to)
	if err != nil {
		return nil, err
	}
	state := &copyState{
		Stream: c.cfg.stream, From: c.cfg.from, To: c.cfg.to, Chunk: c.cfg.chunk, FirstSeq: first.Seq, Totals: &copyTotals{},
	}
	endFrom, endTime := "start_time get", time.Time{}
	if after != nil {
		state.EndSeq, endTime = after.Seq, after.Time
	} else {
		state.EndSeq, endTime, endFrom = info.State.LastSeq+1, info.State.LastTime, "stream information's last sequence"
	}
	if !first.Time.Before(c.cfg.to) {
		state.FirstSeq = state.EndSeq
	}
	state.NextSeq = state.FirstSeq
	c.log.event("range", map[string]any{
		"first_seq": state.FirstSeq, "first_time": first.Time, "end_seq": state.EndSeq, "end_time": endTime,
		"end_from": endFrom, "sequences": state.EndSeq - state.FirstSeq,
	})
	return state, nil
}

func (c *copier) statePath() string { return filepath.Join(c.cfg.out, "state.json") }

func (c *copier) loadState() (*copyState, error) {
	data, err := os.ReadFile(c.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var state copyState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("read %s: %w", c.statePath(), err)
	}
	if state.Stream != c.cfg.stream || !state.From.Equal(c.cfg.from) || !state.To.Equal(c.cfg.to) || state.Chunk != c.cfg.chunk {
		return nil, fmt.Errorf("%s is a copy of %s from %s to %s in chunks of %d, not of these flags: use another -out",
			c.statePath(), state.Stream, state.From.Format(time.RFC3339), state.To.Format(time.RFC3339), state.Chunk)
	}
	return &state, nil
}

// writeAtomic writes data to path through a file beside it, so a reader finds the old file or the
// whole new one.
func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (c *copier) writeState(state *copyState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(c.statePath(), append(data, '\n'))
}

// chunkPath names the chunk of the sequences [first, end).
func (c *copier) chunkPath(first, end uint64) string {
	return filepath.Join(c.cfg.out, fmt.Sprintf("stream-%020d-%020d.jsonl", first, end-1))
}

type heldRow struct {
	row       streamRow
	undecoded bool
}

func (c *copier) writeChunk(first, end uint64, rows map[uint64]heldRow) (copyTotals, error) {
	var data bytes.Buffer
	var written copyTotals
	for seq := first; seq < end; seq++ {
		held, ok := rows[seq]
		if !ok {
			continue
		}
		delete(rows, seq)
		if err := appendLine(&data, held.row); err != nil {
			return copyTotals{}, err
		}
		written.Kept++
		if held.undecoded {
			written.Undecoded++
		}
	}
	written.Deleted = end - first - written.Kept
	return written, writeAtomic(c.chunkPath(first, end), data.Bytes())
}

// appendLine writes v to data as one line of JSON, with a subject's `>` as it is rather than
// escaped for HTML.
func appendLine(data *bytes.Buffer, v any) error {
	encoder := json.NewEncoder(data)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(v)
}

// copyStats is what the progress file counts.
type copyStats struct {
	gets, kept, deleted, timeouts, errors int
	minute                                []time.Duration
	minuteGets                            int
	lastMinute                            time.Time
}

// copyRange copies the sequences from state's next sequence to its end. Up to cfg.inFlight gets
// wait at once, each for the stored message at a sequence or the first after it, so the answer
// tells where the stream is: the sequences between are deleted, and the next get starts after the
// answer. The frontier is the first sequence no answer covers yet; a chunk is written, then the
// state, once the frontier passes the chunk's end.
func (c *copier) copyRange(ctx context.Context, state *copyState) error {
	end := state.EndSeq
	next, frontier, chunkStart := state.NextSeq, state.NextSeq, state.NextSeq
	covered := map[uint64]uint64{}
	rows := map[uint64]heldRow{}
	var retries []uint64
	results := make(chan getResult, c.cfg.inFlight)
	inFlight := 0
	now := time.Now()
	control := newRateControl(c.cfg.ceiling, c.cfg.baselineFor, c.cfg.judgeEvery, c.log, now)
	stats := copyStats{lastMinute: now}
	var pauseUntil, lastTokenCheck time.Time
	reconnectCause := ""
	consecutiveErrors := 0
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	wake := time.NewTimer(time.Hour)
	defer wake.Stop()
	c.log.event("copy", map[string]any{"next_seq": next, "end_seq": end, "rate": c.cfg.ceiling, "in_flight": c.cfg.inFlight})

	chunkEnd := func(start uint64) uint64 { return min(start+c.cfg.chunk, end) }
	for {
		for chunkStart < end && frontier >= chunkEnd(chunkStart) {
			last := chunkEnd(chunkStart)
			written, err := c.writeChunk(chunkStart, last, rows)
			if err != nil {
				return fmt.Errorf("write the chunk of %d to %d: %w", chunkStart, last-1, err)
			}
			stats.deleted += int(written.Deleted)
			if state.Totals != nil {
				state.Totals.Kept += written.Kept
				state.Totals.Deleted += written.Deleted
				state.Totals.Undecoded += written.Undecoded
			}
			chunkStart = last
			state.NextSeq = chunkStart
			if err := c.writeState(state); err != nil {
				return fmt.Errorf("write the state: %w", err)
			}
			if c.cfg.afterChunk != nil {
				c.cfg.afterChunk(chunkStart)
			}
		}
		if chunkStart >= end {
			return c.finish(state, stats.timeouts, stats.errors)
		}

		now = time.Now()
		if reconnectCause != "" && inFlight == 0 {
			if err := c.reconnect(ctx, reconnectCause); err != nil {
				return err
			}
			reconnectCause = ""
		}
		for reconnectCause == "" && !now.Before(pauseUntil) && inFlight < c.cfg.inFlight {
			for len(retries) > 0 && retries[0] < frontier {
				retries = retries[1:]
			}
			var seq uint64
			switch {
			case len(retries) > 0:
				seq = retries[0]
			case next < end:
				seq = next
			default:
				seq = 0
			}
			if seq == 0 {
				break
			}
			reservation := control.limiter.ReserveN(now, 1)
			if delay := reservation.DelayFrom(now); delay > 0 {
				reservation.CancelAt(now)
				wake.Reset(delay)
				break
			}
			if len(retries) > 0 && retries[0] == seq {
				retries = retries[1:]
			} else {
				next++
			}
			inFlight++
			go c.get(ctx, seq, results)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-c.fatal:
			return err
		case <-wake.C:
		case now = <-tick.C:
			control.judge(now)
			c.logMinute(&stats, control, now, next, end)
			if now.Sub(lastTokenCheck) >= c.cfg.tokenCheck {
				lastTokenCheck = now
				if cause := c.tokenDue(now); cause != "" {
					reconnectCause = cause
				}
			}
		case r := <-results:
			inFlight--
			now = time.Now()
			switch {
			case r.timedOut:
				stats.timeouts++
				retries = append(retries, r.seq)
				pauseUntil = now.Add(control.timedOut(now))
				continue
			case r.err != nil:
				stats.errors++
				consecutiveErrors++
				if consecutiveErrors > 30 {
					return fmt.Errorf("30 gets in a row failed, the last at %d: %w", r.seq, r.err)
				}
				c.log.event("get_failed", map[string]any{"seq": r.seq, "error": r.err.Error()})
				retries = append(retries, r.seq)
				pauseUntil = now.Add(time.Second)
				continue
			}
			consecutiveErrors = 0
			stats.gets++
			stats.minuteGets++
			stats.minute = append(stats.minute, r.latency)
			control.observe(r.latency)
			switch {
			case r.notFound || r.msg.Seq >= end:
				covered[r.seq] = end - 1
			default:
				covered[r.seq] = r.msg.Seq
				if _, held := rows[r.msg.Seq]; !held && r.msg.Seq >= frontier {
					row, decoded, err := keptRow(r.msg)
					if err != nil {
						return err
					}
					rows[r.msg.Seq] = heldRow{row: row, undecoded: !decoded}
					stats.kept++
				}
				r.msg = nil
				if covered[r.seq] >= next {
					next = covered[r.seq] + 1
				}
			}
			for moved := true; moved; {
				moved = false
				for from, to := range covered {
					if from > frontier {
						continue
					}
					delete(covered, from)
					if to+1 > frontier {
						frontier, moved = to+1, true
					}
				}
			}
		}
	}
}

// tokenDue is why the connection must be made again now, "" for no reason: the token file holds a
// token other than the one the connection presented, or the connection is older than
// cfg.tokenRefresh.
func (c *copier) tokenDue(now time.Time) string {
	token, err := c.tokens.read()
	switch {
	case err != nil:
		c.log.event("token_unread", map[string]any{"error": err.Error()})
	case token != c.tokens.presented():
		return "token_changed"
	}
	if now.Sub(time.Unix(0, c.connectedAt.Load())) >= c.cfg.tokenRefresh {
		return "token_refresh"
	}
	return ""
}

func (c *copier) logMinute(stats *copyStats, control *rateControl, now time.Time, next, end uint64) {
	elapsed := now.Sub(stats.lastMinute)
	if elapsed < time.Minute {
		return
	}
	perSecond := float64(stats.minuteGets) / elapsed.Seconds()
	fields := map[string]any{
		"rate": control.current, "ceiling": control.ceiling, "gets": stats.minuteGets,
		"p50_ms": ms(percentile(stats.minute, 0.5)), "p99_ms": ms(percentile(stats.minute, 0.99)),
		"next_seq": next, "end_seq": end, "kept": stats.kept, "deleted": stats.deleted,
		"timeouts": stats.timeouts, "errors": stats.errors,
	}
	if perSecond > 0 {
		fields["eta"] = now.Add(time.Duration(float64(end-next) / perSecond * float64(time.Second))).UTC().Format(time.RFC3339)
	}
	c.log.event("minute", fields)
	stats.minute, stats.minuteGets, stats.lastMinute = stats.minute[:0], 0, now
}

func (c *copier) finish(state *copyState, processTimeouts, processErrors int) error {
	files, err := c.checkChunks(state)
	if err == nil && state.Totals != nil && (files.Kept != state.Totals.Kept || files.Deleted != state.Totals.Deleted) {
		err = fmt.Errorf("the chunks hold %d kept and %d deleted sequences, but the state counted %d kept and %d deleted as it wrote them",
			files.Kept, files.Deleted, state.Totals.Kept, state.Totals.Deleted)
	}
	if err != nil {
		c.log.event("check_failed", map[string]any{"first_seq": state.FirstSeq, "end_seq": state.EndSeq, "failure": err.Error()})
		return fmt.Errorf("the closing check: %w", err)
	}
	fields := map[string]any{
		"first_seq": state.FirstSeq, "end_seq": state.EndSeq, "kept": files.Kept, "deleted": files.Deleted,
		"process_timeouts": processTimeouts, "process_errors": processErrors,
	}
	if state.Totals != nil {
		fields["undecoded"] = state.Totals.Undecoded
	} else {
		fields["unverified"] = []string{"deleted", "undecoded"}
	}
	c.log.event("done", fields)
	return nil
}

func (c *copier) checkChunks(state *copyState) (copyTotals, error) {
	paths, err := filepath.Glob(filepath.Join(c.cfg.out, "stream-*.jsonl"))
	if err != nil {
		return copyTotals{}, err
	}
	type chunkFile struct {
		name        string
		first, last uint64
	}
	chunks := make([]chunkFile, 0, len(paths))
	for _, path := range paths {
		chunk := chunkFile{name: filepath.Base(path)}
		_, err := fmt.Sscanf(chunk.name, "stream-%d-%d.jsonl", &chunk.first, &chunk.last)
		if err != nil || chunk.last < chunk.first || filepath.Base(c.chunkPath(chunk.first, chunk.last+1)) != chunk.name {
			return copyTotals{}, fmt.Errorf("%s is not the name of a chunk the copy writes", chunk.name)
		}
		chunks = append(chunks, chunk)
	}
	slices.SortFunc(chunks, func(a, b chunkFile) int { return cmp.Compare(a.first, b.first) })
	var files copyTotals
	next := state.FirstSeq
	for _, chunk := range chunks {
		switch {
		case chunk.first < state.FirstSeq:
			return copyTotals{}, fmt.Errorf("%s starts before the range's first sequence %d", chunk.name, state.FirstSeq)
		case chunk.first < next:
			return copyTotals{}, fmt.Errorf("%s holds sequences %d to %d, which the chunk before it holds too", chunk.name, chunk.first, min(chunk.last, next-1))
		case chunk.first > next && next < state.EndSeq:
			return copyTotals{}, fmt.Errorf("no chunk holds sequences %d to %d", next, min(chunk.first, state.EndSeq)-1)
		case chunk.last >= state.EndSeq:
			return copyTotals{}, fmt.Errorf("%s ends after the range's last sequence %d", chunk.name, state.EndSeq-1)
		}
		lines, err := checkChunk(filepath.Join(c.cfg.out, chunk.name), chunk.first, chunk.last)
		if err != nil {
			return copyTotals{}, err
		}
		files.Kept += lines
		files.Deleted += chunk.last - chunk.first + 1 - lines
		next = chunk.last + 1
	}
	if next < state.EndSeq {
		return copyTotals{}, fmt.Errorf("no chunk holds sequences %d to %d", next, state.EndSeq-1)
	}
	return files, nil
}

func checkChunk(path string, first, last uint64) (uint64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	name := filepath.Base(path)
	var lines, prev uint64
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var row struct {
			Seq uint64 `json:"seq"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			return 0, fmt.Errorf("line %d of %s is not a row: %w", lines+1, name, err)
		}
		switch {
		case row.Seq < first || row.Seq > last:
			return 0, fmt.Errorf("line %d of %s holds sequence %d, outside the chunk's %d to %d", lines+1, name, row.Seq, first, last)
		case lines > 0 && row.Seq <= prev:
			return 0, fmt.Errorf("line %d of %s holds sequence %d after %d", lines+1, name, row.Seq, prev)
		}
		prev = row.Seq
		lines++
	}
	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("read %s: %w", name, err)
	}
	return lines, nil
}
