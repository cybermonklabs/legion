//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// pageWait stays the compiled wait for both ordinary and guarded capacity rigs.
const pageWait = api.GrantLogPageWait

const (
	// pageInterval is the gap between two pages one reader account sends one broker: the admitted
	// page rate, 5 a second per account in each broker process. The few pages the probe, the burst
	// and the held pages send beside it stay inside an account's burst of 20. The page rate's own
	// bucket is the contract sibling's; each reader holds to it here.
	pageInterval = time.Second / 5
	// gaugeInterval is the period of each broker's cipher_grant_log_pages_building samples, and
	// gaugeGapLimit the longest gap between two of a broker's answered samples, or between a judged
	// case's ends and its nearest sample, that still covers the case.
	gaugeInterval = 100 * time.Millisecond
	gaugeGapLimit = time.Second
	// pageProbeSpan is how long the in-flight probe keeps holding page reads after each broker's
	// relay holds the bound's: long enough for a page more than the bound to reach its read.
	pageProbeSpan = 3 * time.Second
	// pagesLead is how long before a lag sample is due the held pages and the waiting pages of
	// page-bound-before-connection start, and pageOverloadSettle how long the waiting pages run
	// before a lag sample counts: by then more pages wait than the work pool has connections free
	// of the held pages, so a build whose waiting pages take a connection has none left to give.
	pagesLead          = 4 * time.Second
	pageOverloadSettle = time.Second
)

const (
	pagesBuildingSeries = "cipher_grant_log_pages_building"
	pagesRefusedSeries  = "cipher_grant_log_pages_refused_total"
)

// pageAnswer is how one grant-log page a reader sent was answered: the broker it went to, the
// reader account that sent it (its place in exportReaderAccounts), when it was sent and answered,
// its status, and for any other status than 200 its code, the SHA-256 of its body and its
// Retry-After. Status 0 is no whole answer. A page's body is drained, never kept.
type pageAnswer struct {
	Slot           int
	Account        int
	Sent, Answered time.Time
	Status         int
	Code           string
	BodySHA256     string
	RetryAfter     string
}

// pageOffer is the page rate one broker was offered over a case: how many reader accounts sent it
// pages, the pages they sent in the case, the pages a second that is, and each account's own pages
// a second, none above the admitted five.
type pageOffer struct {
	Accounts          int       `json:"reader_accounts"`
	Sent              int       `json:"pages_sent"`
	PerSecond         float64   `json:"pages_per_second"`
	AccountPerSecond  []float64 `json:"per_account_pages_per_second"`
	AccountsAdmitted  int       `json:"reader_accounts_listed"`
	AdmittedPerSecond float64   `json:"admitted_pages_per_second_per_account"`
}

func judgePageOffer(answers []pageAnswer, accounts int, from, to time.Time) pageOffer {
	o := pageOffer{AccountPerSecond: make([]float64, accounts), AccountsAdmitted: accounts, AdmittedPerSecond: float64(time.Second / pageInterval)}
	seconds := to.Sub(from).Seconds()
	sent := make([]int, accounts)
	for _, a := range answers {
		if a.Sent.Before(from) || a.Sent.After(to) || a.Account < 0 || a.Account >= accounts {
			continue
		}
		o.Sent++
		sent[a.Account]++
	}
	for i, n := range sent {
		if n > 0 {
			o.Accounts++
		}
		if seconds > 0 {
			o.AccountPerSecond[i] = float64(n) / seconds
		}
	}
	if seconds > 0 {
		o.PerSecond = float64(o.Sent) / seconds
	}
	return o
}

// pageRefusal is a refusal as evidence holds it: its status, its code, the SHA-256 of its body and
// its Retry-After, never the body.
type pageRefusal struct {
	Status     int    `json:"status"`
	Code       string `json:"code"`
	BodySHA256 string `json:"body_sha256"`
	RetryAfter string `json:"retry_after"`
}

func (a pageAnswer) refusal() pageRefusal {
	return pageRefusal{Status: a.Status, Code: a.Code, BodySHA256: a.BodySHA256, RetryAfter: a.RetryAfter}
}

// grantLogPeriod is the query of one page of the period from since to until, a page of the route's
// largest size.
func grantLogPeriod(since, until time.Time) url.Values {
	return url.Values{"since": {since.UTC().Format(time.RFC3339Nano)}, "until": {until.UTC().Format(time.RFC3339Nano)}, "limit": {"1000"}}
}

// grantLogPage reads one grant-log page of the broker at addr with q, token its bearer, on a
// transport of its own (readGrantLogPage).
func grantLogPage(ctx context.Context, addr, token string, q url.Values) pageAnswer {
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	return readGrantLogPage(ctx, &http.Client{Transport: transport}, addr, token, q)
}

// readGrantLogPage reads one grant-log page through client and answers how it was answered
// (pageAnswer). A refusal's body is read only to digest it and to read its code. The answer
// recorder adds to every refusal an answer id that no two answers share (answer.Header names it);
// it is digested as one fixed word, so the digest is of the body the refusal's writer wrote, and a
// body that holds its id other than once is digested as it came, which matches no reference.
func readGrantLogPage(ctx context.Context, client *http.Client, addr, token string, q url.Values) (a pageAnswer) {
	a.Sent = time.Now()
	defer func() { a.Answered = time.Now() }()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/v1/grant-log?"+q.Encode(), nil)
	if err != nil {
		return a
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return a
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if err != nil {
			return a
		}
		if id := resp.Header.Get(answer.Header); id != "" && bytes.Count(body, []byte(id)) == 1 {
			body = bytes.Replace(body, []byte(id), []byte("ANSWER-ID"), 1)
		}
		sum := sha256.Sum256(body)
		var coded struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(body, &coded)
		a.Code, a.BodySHA256, a.RetryAfter = coded.Code, hex.EncodeToString(sum[:]), resp.Header.Get("Retry-After")
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return a
	}
	a.Status = resp.StatusCode
	return a
}

// accountRefusal spends the address bucket of the broker at addr, the one bucket every route a
// ServiceAccount token authenticates shares per source address (api.DefaultAccountLimit), with GET
// /v1/grant-log calls whose bearer is no token at all, which the bucket meets before any token is
// read, until one is refused, and answers that refusal: the real account-bucket refusal of that
// broker, which page-bound-refusal holds the bound's refusals to. It answers false when no call was
// refused within four buckets' worth of calls, or a call got no whole answer.
func accountRefusal(ctx context.Context, addr string) (pageRefusal, int, bool) {
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	q := grantLogPeriod(time.Now().Add(-3*time.Hour), time.Now().Add(-2*time.Hour))
	calls := 4 * api.DefaultAccountLimit.Burst
	for sent := 1; sent <= calls; sent++ {
		a := readGrantLogPage(ctx, client, addr, "address-bucket-probe", q)
		switch a.Status {
		case http.StatusTooManyRequests:
			return a.refusal(), sent, true
		case 0:
			return pageRefusal{}, sent, false
		}
	}
	return pageRefusal{}, calls, false
}

// accountRefill is how long an address bucket accountRefusal spent takes to fill again, and a
// second more: the pages that follow from the same address then never meet that bucket.
func accountRefill() time.Duration {
	return time.Duration(api.DefaultAccountLimit.Burst)*api.DefaultAccountLimit.Every + time.Second
}

// sampleValue is the value text of metric's one unlabelled sample in text, a metrics port's scrape
// in the Prometheus text format, and whether text holds that sample's line.
func sampleValue(text, metric string) (string, bool) {
	for line := range strings.Lines(text) {
		line = strings.TrimSuffix(line, "\n")
		name, value, ok := strings.Cut(line, " ")
		if !ok || name != metric {
			continue
		}
		return strings.TrimSpace(value), true
	}
	return "", false
}

// metricSample is the value of metric's one unlabelled sample in text, a metrics port's scrape in
// the Prometheus text format, and whether text holds it: false for text with no such line and for
// a line whose value does not parse.
func metricSample(text, metric string) (float64, bool) {
	value, ok := sampleValue(text, metric)
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseFloat(value, 64)
	return v, err == nil
}

// counterSample is the value of counter metric's one unlabelled sample in text, a metrics port's
// whole scrape in the Prometheus text format, and whether it was read. Text with no such line
// reads 0: a counter writes no sample before its first increment (internal/metrics Counter.Add),
// and newPageLoad's scrape (scrapeMetric) reads an absent line as 0 too. A line whose value does
// not parse is false.
func counterSample(text, metric string) (float64, bool) {
	value, ok := sampleValue(text, metric)
	if !ok {
		return 0, true
	}
	v, err := strconv.ParseFloat(value, 64)
	return v, err == nil
}

// scrapeText scrapes the metrics port at addr through client and answers the scrape's whole body,
// for a goroutine other than the test's: a failed scrape (an error, or a status other than 200) is
// false, never a failed t.
func scrapeText(ctx context.Context, client *http.Client, addr string) (string, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/metrics", nil)
	if err != nil {
		return "", false
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		return "", false
	}
	return string(body), true
}

// readMetric scrapes the metrics port at addr through client and answers metric's unlabelled
// sample, for a goroutine other than the test's: a failed scrape (scrapeText), a scrape with no
// such sample and a sample whose value does not parse (metricSample) are each false, never a
// failed t.
func readMetric(ctx context.Context, client *http.Client, addr, metric string) (float64, bool) {
	text, ok := scrapeText(ctx, client, addr)
	if !ok {
		return 0, false
	}
	return metricSample(text, metric)
}

// gaugeSample is one 100-ms scrape of a broker's cipher_grant_log_pages_building: when it was
// sent, when its answer arrived and its value, Read false for a scrape that answered no value.
type gaugeSample struct {
	Slot     int
	Sent, At time.Time
	Value    float64
	Read     bool
}

// pageLoad is the page load of c-export-fence's timed cases, in each broker the rig started: every
// reader account (exportReaderAccounts) reads real grant-log pages of one period at the admitted
// rate, a page sent every pageInterval whatever became of the last, from run until stop; a probe
// before it holds the page reads that reach the relay at once; and each broker's building gauge
// is sampled every gaugeInterval from newPageLoad until stop. Pages are sent on the rig's context
// and stop lets every page in flight be answered, so each refusal the broker counts between the two
// scrapes of its refusal counter is one a reader received.
type pageLoad struct {
	r           *exportRig
	bound       int
	slots       []int
	addrs       map[int]string
	metrics     map[int]string
	tokens      []string
	cancel      context.CancelFunc
	pacers      sync.WaitGroup
	pages       sync.WaitGroup
	gaugeCancel context.CancelFunc
	gauges      sync.WaitGroup
	mu          sync.Mutex
	answers     []pageAnswer
	gauge       []gaugeSample
	runStarted  time.Time
	refusedFrom map[int]float64
	refusedTo   map[int]float64
	probeHeld   map[int]int
	Started     time.Time
	Stopped     time.Time
}

// newPageLoad scrapes each started broker's refusal counter and starts sampling its building gauge.
func (r *exportRig) newPageLoad() *pageLoad {
	r.t.Helper()
	l := &pageLoad{r: r, bound: r.pageBound, addrs: map[int]string{}, metrics: map[int]string{}, tokens: r.readerTokens(), refusedFrom: map[int]float64{}, refusedTo: map[int]float64{}, probeHeld: map[int]int{}}
	for slot, b := range r.brokers {
		if b == nil {
			continue
		}
		l.slots = append(l.slots, slot)
		l.addrs[slot] = b.p.Addr
		l.metrics[slot] = b.p.MetricsAddr(r.t)
		l.refusedFrom[slot] = scrapeMetric(r.t, l.metrics[slot], pagesRefusedSeries)[""]
	}
	var ctx context.Context
	ctx, l.gaugeCancel = context.WithCancel(r.ctx)
	for _, slot := range l.slots {
		l.gauges.Add(1)
		go l.sampleGauge(ctx, slot)
	}
	l.Started = time.Now()
	r.t.Cleanup(l.halt)
	return l
}

func (l *pageLoad) sampleGauge(ctx context.Context, slot int) {
	defer l.gauges.Done()
	client := &http.Client{Timeout: time.Second}
	ticker := time.NewTicker(gaugeInterval)
	defer ticker.Stop()
	for {
		sent := time.Now()
		value, read := readMetric(ctx, client, l.metrics[slot], pagesBuildingSeries)
		if ctx.Err() != nil {
			return
		}
		l.mu.Lock()
		l.gauge = append(l.gauge, gaugeSample{Slot: slot, Sent: sent, At: time.Now(), Value: value, Read: read})
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (l *pageLoad) record(a pageAnswer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.answers = append(l.answers, a)
}

// probe sends each broker bound+2 pages at once, inside one account's burst of 20, while its
// relay holds every page read that reaches it at its wire Execute, until each relay holds the
// bound's and for pageProbeSpan after; then it lets them go and waits for every probe page's
// answer. A held read keeps its page's place, so the most reads a relay held is how many pages its
// broker builds at once: the bound, or one more in a build that admits one more. The pages past
// those wait for a place and are refused meanwhile. The probe reads a period of no rows, and runs
// before the burst's fixture row exists, so no held fill keeps a page more than the bound from its
// work connection. It waits for the brokers' own mark ticks to close that period first, since a
// page of a period no mark has closed is refused in its place and never reaches the read held here.
func (l *pageLoad) probe() {
	r := l.r
	r.t.Helper()
	gate := make(chan struct{})
	var mu sync.Mutex
	held, done := map[int]int{}, false
	var stops []func()
	for _, slot := range l.slots {
		stops = append(stops, r.relays[slot].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
			if !resourceLogSQL(s.SQL) {
				return pgrelay.Steering{}
			}
			mu.Lock()
			defer mu.Unlock()
			if done {
				return pgrelay.Steering{}
			}
			held[slot]++
			return pgrelay.Steering{Hold: gate}
		}))
	}
	since, until := time.Now().Add(-3*time.Hour), time.Now().Add(-2*time.Hour)
	awaitGrantLogPeriodClosed(r.t, r.dsn, until)
	q := grantLogPeriod(since, until)
	var probes sync.WaitGroup
	for _, slot := range l.slots {
		for range l.bound + 2 {
			probes.Add(1)
			go func() {
				defer probes.Done()
				a := grantLogPage(r.ctx, l.addrs[slot], l.tokens[0], q)
				a.Slot = slot
				l.record(a)
			}()
		}
	}
	auditWait(30*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, slot := range l.slots {
			if held[slot] < l.bound {
				return false
			}
		}
		return true
	})
	timer := time.NewTimer(pageProbeSpan)
	<-timer.C
	mu.Lock()
	done = true
	for slot, n := range held {
		l.probeHeld[slot] = n
	}
	mu.Unlock()
	close(gate)
	for _, stop := range stops {
		stop()
	}
	probes.Wait()
}

// run starts the readers: each reader account sends each broker a page of the period from since to
// until every pageInterval, on a goroutine of its own, until stop. Its caller first waits for the
// brokers' own mark ticks to close the period (exportRig.awaitLogClosed), so every page reads one
// closed.
func (l *pageLoad) run(since, until time.Time) {
	ctx, cancel := context.WithCancel(l.r.ctx)
	l.cancel = cancel
	q := grantLogPeriod(since, until)
	l.mu.Lock()
	l.runStarted = time.Now()
	l.mu.Unlock()
	for _, slot := range l.slots {
		for account, token := range l.tokens {
			l.pacers.Add(1)
			go func() {
				defer l.pacers.Done()
				ticker := time.NewTicker(pageInterval)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
					}
					l.pages.Add(1)
					go func() {
						defer l.pages.Done()
						a := grantLogPage(l.r.ctx, l.addrs[slot], token, q)
						a.Slot, a.Account = slot, account
						l.record(a)
					}()
				}
			}()
		}
	}
}

// awaitFull waits up to within for the latest building sample of every broker scraped after run
// started to read the bound, and reports whether it did. A pre-run scrape's late answer counts
// only in the gauge history, never toward readiness.
func (l *pageLoad) awaitFull(within time.Duration) bool {
	return auditWait(within, func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.runStarted.IsZero() {
			return false
		}
		latest := map[int]gaugeSample{}
		for _, s := range l.gauge {
			if !s.Sent.Before(l.runStarted) {
				latest[s.Slot] = s
			}
		}
		for _, slot := range l.slots {
			if s, ok := latest[slot]; !ok || !s.Read || s.Value != float64(l.bound) {
				return false
			}
		}
		return true
	})
}

// stop stops the readers, waits until every page in flight is answered, stops the gauge samples
// and scrapes each broker's refusal counter again. A scrape that answers 200 with no refusal
// counter line reads 0, as newPageLoad's scrape before the load does: a counter writes no sample
// before its first increment (counterSample). A broker whose scrape fails now (an error, or a
// status other than 200: one that exited under the load), or whose counter line holds a value
// that does not parse, leaves its entry out of refusedTo, so its refusal judgment is UNKNOWN while
// every other judgment of the case still runs.
func (l *pageLoad) stop() {
	if l.cancel != nil {
		l.cancel()
	}
	l.pacers.Wait()
	l.pages.Wait()
	l.Stopped = time.Now()
	l.gaugeCancel()
	l.gauges.Wait()
	client := &http.Client{Timeout: 5 * time.Second}
	for _, slot := range l.slots {
		text, answered := scrapeText(l.r.ctx, client, l.metrics[slot])
		if !answered {
			continue
		}
		if value, read := counterSample(text, pagesRefusedSeries); read {
			l.refusedTo[slot] = value
		}
	}
}

// halt ends the readers and the gauge samples of a test that ended before stop.
func (l *pageLoad) halt() {
	if l.cancel != nil {
		l.cancel()
	}
	l.gaugeCancel()
}

// answersOf is every answer of slot's pages: the probe's and the readers', in the order they came.
func (l *pageLoad) answersOf(slot int) []pageAnswer {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []pageAnswer
	for _, a := range l.answers {
		if a.Slot == slot {
			out = append(out, a)
		}
	}
	return out
}

// outcome counts the readers' answers that were 200 and those that were neither 200 nor their
// broker's account-bucket refusal, refs.
func (l *pageLoad) outcome(refs map[int]pageRefusal) (good, bad int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, a := range l.answers {
		switch ref, known := refs[a.Slot]; {
		case a.Status == http.StatusOK:
			good++
		case !known || a.refusal() != ref:
			bad++
		}
	}
	return good, bad
}

// gaugeSpan is what one broker's building samples show over a case: Samples answered a value in
// it, Below and Above of them read less and more than the bound, BelowAt the first ten of the
// below ones, each as its seconds after the case's start and the value it read, MaxGap is the
// longest gap between two of them or between the case's ends and its nearest, Unread scrapes
// answered no value, and Max is the largest value any of its samples read, in the case or not.
type gaugeSpan struct {
	Samples int          `json:"samples"`
	Unread  int          `json:"unread"`
	Below   int          `json:"below_bound"`
	BelowAt [][2]float64 `json:"below_bound_at"`
	Above   int          `json:"above_bound"`
	MaxGap  float64      `json:"max_gap_seconds"`
	Max     float64      `json:"max_ever"`
}

func judgeGaugeSpan(samples []gaugeSample, slot, bound int, start, end time.Time) gaugeSpan {
	var g gaugeSpan
	last := start
	for _, s := range samples {
		if s.Slot != slot {
			continue
		}
		if !s.Read {
			if !s.At.Before(start) && !s.At.After(end) {
				g.Unread++
			}
			continue
		}
		g.Max = max(g.Max, s.Value)
		if s.At.Before(start) || s.At.After(end) {
			continue
		}
		g.Samples++
		g.MaxGap = max(g.MaxGap, s.At.Sub(last).Seconds())
		last = s.At
		switch {
		case s.Value < float64(bound):
			g.Below++
			if len(g.BelowAt) < 10 {
				g.BelowAt = append(g.BelowAt, [2]float64{s.At.Sub(start).Seconds(), s.Value})
			}
		case s.Value > float64(bound):
			g.Above++
		}
	}
	g.MaxGap = max(g.MaxGap, end.Sub(last).Seconds())
	return g
}

// pagesInFlight is the most grant-log page reads (resourceLogSQL) that were in flight at once on
// one relay between from and to, each from when its Execute reached the relay to when its answer
// ended there, one with no end still in flight at to. A read sits inside its page's place, from
// before its read to after its answer is written, so a broker that builds no more pages than the
// bound shows no more reads than the bound here.
func pagesInFlight(statements []pgrelay.Statement, from, to time.Time) int {
	type edge struct {
		at    time.Time
		delta int
	}
	var edges []edge
	for _, s := range statements {
		if !resourceLogSQL(s.SQL) {
			continue
		}
		end := s.End
		if end.IsZero() {
			end = to
		}
		if end.Before(from) || s.Start.After(to) {
			continue
		}
		edges = append(edges, edge{s.Start, 1}, edge{end, -1})
	}
	// At one instant an end comes before a start: a read that ended as another began overlaps none.
	slices.SortFunc(edges, func(a, b edge) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return a.delta - b.delta
	})
	most, now := 0, 0
	for _, e := range edges {
		now += e.delta
		most = max(most, now)
	}
	return most
}

// pageWaits is what one broker's page answers show of the wait: OK answered 200, Refused were
// refused 429, Early of those were refused sooner than the bound's wait after they were sent, and
// Other answered anything else or nothing whole. MinRefusalWait is the shortest wait of a refusal.
type pageWaits struct {
	OK             int     `json:"answered_200"`
	Refused        int     `json:"refused_429"`
	Early          int     `json:"refused_before_the_wait"`
	Other          int     `json:"other_answers"`
	MinRefusalWait float64 `json:"min_refusal_wait_seconds"`
}

func judgePageWaits(answers []pageAnswer) pageWaits {
	var w pageWaits
	for _, a := range answers {
		switch a.Status {
		case http.StatusOK:
			w.OK++
		case http.StatusTooManyRequests:
			waited := a.Answered.Sub(a.Sent)
			if w.Refused == 0 || waited.Seconds() < w.MinRefusalWait {
				w.MinRefusalWait = waited.Seconds()
			}
			w.Refused++
			if waited < pageWait {
				w.Early++
			}
		default:
			w.Other++
		}
	}
	return w
}

// pageRefusals is what one broker's refusals show against its account-bucket refusal ref:
// how many there were, how many differ from ref, and the first few distinct ones that do.
type pageRefusals struct {
	Refusals   int           `json:"refusals"`
	Mismatched int           `json:"mismatched"`
	Differing  []pageRefusal `json:"differing,omitempty"`
}

func judgePageRefusals(answers []pageAnswer, ref pageRefusal) pageRefusals {
	var p pageRefusals
	for _, a := range answers {
		if a.Status != http.StatusTooManyRequests {
			continue
		}
		p.Refusals++
		if got := a.refusal(); got != ref {
			p.Mismatched++
			if len(p.Differing) < 5 && !slices.Contains(p.Differing, got) {
				p.Differing = append(p.Differing, got)
			}
		}
	}
	return p
}

// judgePageBound judges page-bound-holds and page-bound-refusal for each broker of a timed case
// under l, the case running from start to end: burst is the admitted burst's observation
// (observeBurst), whose answers are pages beside l's, and refs each broker's account-bucket refusal.
//
// page-bound-holds: every answered building sample of the case reads the bound and the samples
// cover the case; no sample ever reads more, and the relay never carried more page reads in flight
// at once, the probe included; every page refused was refused no sooner than the wait after it was
// sent, and none answered anything but 200 or 429; and, where the bound and the exporter's fill
// reach the work pool's four connections, the burst's 100-ms monitor observation showed four work
// backends of the broker active at once in one probe before the burst's held work was let go. A
// case whose samples do not cover it, whose probe never held the bound's reads, or where no page
// met the bound is UNKNOWN.
//
// page-bound-refusal: every refusal a page met equals its broker's account-bucket refusal in
// status, code, body and Retry-After, and the broker's refusal counter rose by exactly the
// refusals its pages received. A broker with no reference refusal, or whose pages met no refusal,
// is UNKNOWN.
func (r *exportRig) judgePageBound(name string, l *pageLoad, refs map[int]pageRefusal, burst exportBurstResult, start, end time.Time) {
	l.mu.Lock()
	gauge := append([]gaugeSample(nil), l.gauge...)
	l.mu.Unlock()
	bound := l.bound
	fourApplies := bound+1 >= store.WorkPoolSize
	for _, slot := range l.slots {
		answers := l.answersOf(slot)
		for _, a := range burst.answers {
			if a.Slot == slot {
				answers = append(answers, a)
			}
		}
		g := judgeGaugeSpan(gauge, slot, bound, start, end)
		inFlight := pagesInFlight(r.relays[slot].Statements(), l.Started, l.Stopped)
		waits := judgePageWaits(answers)
		four := map[string]any{"applies": fourApplies, "bound": bound, "work_pool": store.WorkPoolSize}
		fourOK := true
		if fourApplies {
			fourOK = burst.seenIn(slot, store.WorkPoolSize)
			four["seen"], four["burst"] = fourOK, burst.observed(slot)
		} else {
			four["why"] = "the bound and the exporter's fill reach fewer than the work pool's four connections, so no sample can show four"
		}
		caseName := name + "-broker-" + strconv.Itoa(slot)
		observed := map[string]any{"broker": slot, "bound": bound, "wait_seconds": pageWait.Seconds(), "case_seconds": end.Sub(start).Seconds(), "offered": judgePageOffer(answers, len(l.tokens), start, end), "gauge": g, "relay_most_in_flight": inFlight, "probe_held_at_once": l.probeHeld[slot], "waits": waits, "four_active": four}
		const holdsExpected = "100-ms samples show the bound's places full in this broker for the whole case and never more; the relay never carries more page reads at once than the bound; each page past the bound answered 200 or was refused after at least the wait; four work backends active where the bound and the fill reach four"
		switch {
		case g.Samples == 0 || g.MaxGap > gaugeGapLimit.Seconds():
			r.x.unknownWith("page-bound-holds", caseName, holdsExpected, "the building-gauge samples did not cover the case", observed)
		case l.probeHeld[slot] < bound:
			r.x.unknownWith("page-bound-holds", caseName, holdsExpected, "the in-flight probe never held the bound's page reads at once", observed)
		case waits.Refused == 0:
			r.x.unknownWith("page-bound-holds", caseName, holdsExpected, "no page past the bound was observed", observed)
		default:
			ok := g.Below == 0 && g.Above == 0 && g.Max <= float64(bound) && inFlight <= bound && l.probeHeld[slot] <= bound && waits.Early == 0 && waits.Other == 0 && fourOK
			r.x.judge("page-bound-holds", caseName, ok, holdsExpected, observed)
		}
		ref, known := refs[slot]
		refusals := judgePageRefusals(answers, ref)
		after, counted := l.refusedTo[slot]
		delta := after - l.refusedFrom[slot]
		refusalObserved := map[string]any{"broker": slot, "reference": ref, "refusals": refusals, "counter_before": l.refusedFrom[slot], "counter_after": after, "counter_read_after": counted, "counter_delta": delta}
		const refusalExpected = "every refusal at the bound equals this broker's real account-bucket refusal in status, code, body and Retry-After, and cipher_grant_log_pages_refused_total rose by exactly one for each refusal the readers received"
		switch {
		case !known:
			r.x.unknownWith("page-bound-refusal", caseName, refusalExpected, "no account-bucket refusal was captured from this broker", refusalObserved)
		case !counted:
			r.x.unknownWith("page-bound-refusal", caseName, refusalExpected, "the broker answered no refusal counter after the load", refusalObserved)
		case refusals.Refusals == 0:
			r.x.unknownWith("page-bound-refusal", caseName, refusalExpected, "no page met the bound's refusal", refusalObserved)
		default:
			r.x.judge("page-bound-refusal", caseName, refusals.Mismatched == 0 && delta == float64(refusals.Refusals), refusalExpected, refusalObserved)
		}
	}
}

// accountRefusals captures each started broker's real account-bucket refusal (accountRefusal),
// then waits until every bucket it spent has filled again (accountRefill), so no page that follows
// meets that bucket. A broker none was captured from has no entry.
func (r *exportRig) accountRefusals() map[int]pageRefusal {
	refs := map[int]pageRefusal{}
	for slot, b := range r.brokers {
		if b == nil {
			continue
		}
		if ref, _, ok := accountRefusal(r.ctx, b.p.Addr); ok {
			refs[slot] = ref
		}
	}
	timer := time.NewTimer(accountRefill())
	<-timer.C
	return refs
}

// lagSampleStarts is when each lag sample the relay saw begin at or after since began, earliest
// first.
func lagSampleStarts(relay *pgrelay.Relay, since time.Time) []time.Time {
	var starts []time.Time
	for _, tx := range relay.Transactions() {
		if !tx.Begin.Before(since) && sourceKindOf(tx) == "sampler" {
			starts = append(starts, tx.Begin)
		}
	}
	slices.SortFunc(starts, time.Time.Compare)
	return starts
}

// nextLagSample is when the lag sampler behind relay, whose broker started at since, samples next
// at least lead from now. The sampler samples once as it starts and then on a ticker of
// auditexport.LagSampleInterval (auditexport.Exporter.Run), so its ticks follow its first sample.
// It answers false when the relay saw no sample since since.
func nextLagSample(relay *pgrelay.Relay, since time.Time, lead time.Duration) (time.Time, bool) {
	starts := lagSampleStarts(relay, since)
	if len(starts) == 0 {
		return time.Time{}, false
	}
	tick := starts[0]
	for time.Until(tick) < lead {
		tick = tick.Add(auditexport.LagSampleInterval)
	}
	return tick, true
}

// lagSampleBetween is the first lag sample on relay that began at or after from and ended by to,
// and whether there was one.
func lagSampleBetween(relay *pgrelay.Relay, from, to time.Time) (pgrelay.Transaction, bool) {
	for _, tx := range relay.Transactions() {
		if !tx.Begin.Before(from) && !tx.End.IsZero() && !tx.End.After(to) && sourceKindOf(tx) == "sampler" {
			return tx, true
		}
	}
	return pgrelay.Transaction{}, false
}

// lagSamplerHold holds the next lag sample a relay sees at its wire Execute: its setup statement
// (lagSampleSetupSQL), the first after its BEGIN, so its transaction has read nothing. That sample
// keeps its work connection until the hold is let go or its own context,
// auditexport.LagSampleInterval from its start, ends; a hold never let go before that leaves a
// transaction of one BEGIN and one held statement, which no premise takes for a sample.
type lagSamplerHold struct {
	gate    chan struct{}
	entered chan lagSamplerHeld
	stop    func()
	once    sync.Once
	// At is when the held statement reached the relay, and Conn its relay connection.
	At   time.Time
	Conn int
}

// lagSamplerHeld is the held statement's relay connection and when the hold took it.
type lagSamplerHeld struct {
	conn int
	at   time.Time
}

// lagSampleSetupSQL reports whether sql is the lag sample's setup statement
// (store.SampleAuditExportLag), the first after its BEGIN: one select of two set_config calls, its
// idle bound and its statement timeout, in either order. The sampler's reads, by which
// sourceKindOf knows it, come after this statement, too late for a hold. No other export source
// transaction sets a statement timeout, and the serving beat's select sets lock_timeout beside the
// same two, so a select of a third set_config is no lag sample.
func lagSampleSetupSQL(sql string) bool {
	q := sourceSQL(sql)
	return strings.HasPrefix(q, "select set_config(") && strings.Count(q, "set_config(") == 2 &&
		strings.Contains(q, "set_config('idle_in_transaction_session_timeout',") &&
		strings.Contains(q, "set_config('statement_timeout',")
}

func holdLagSampler(relay *pgrelay.Relay) *lagSamplerHold {
	h := &lagSamplerHold{gate: make(chan struct{}), entered: make(chan lagSamplerHeld, 1)}
	var once sync.Once
	h.stop = relay.Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if !lagSampleSetupSQL(s.SQL) {
			return pgrelay.Steering{}
		}
		held := false
		once.Do(func() { held = true; h.entered <- lagSamplerHeld{conn: s.Conn, at: time.Now()} })
		if !held {
			return pgrelay.Steering{}
		}
		return pgrelay.Steering{Hold: h.gate}
	})
	return h
}

// await waits up to within for the hold to take a sample and reports whether it did.
func (h *lagSamplerHold) await(within time.Duration) bool {
	timer := time.NewTimer(within)
	defer timer.Stop()
	select {
	case s := <-h.entered:
		h.At, h.Conn = s.at, s.conn
		return true
	case <-timer.C:
		return false
	}
}

// intact reports whether the held sample's own context had not yet ended at at, with a second to
// spare: until then its work connection stays taken.
func (h *lagSamplerHold) intact(at time.Time) bool {
	return !h.At.IsZero() && at.Before(h.At.Add(auditexport.LagSampleInterval-time.Second))
}

// letGo lets the held sample go on, and stops holding any other.
func (h *lagSamplerHold) letGo() {
	h.once.Do(func() { close(h.gate) })
	h.stop()
}

// waitedAround reports whether a page of answers was refused at the bound having waited through
// all of from to to: sent no later than from and refused no sooner than to.
func waitedAround(answers []pageAnswer, from, to time.Time) bool {
	for _, a := range answers {
		if a.Status == http.StatusTooManyRequests && !a.Sent.After(from) && !a.Answered.Before(to) {
			return true
		}
	}
	return false
}

// heldPages holds the next n grant-log page reads a relay sees at their wire Execute, without a
// database lock: each keeps its page's place and its work connection until letGo.
type heldPages struct {
	n       int
	gate    chan struct{}
	entered chan int
	stop    func()
	done    chan int
	sent    int
	reached int
	// Conns are the relay connections the held reads came on.
	Conns map[int]bool
}

func holdPages(relay *pgrelay.Relay, n int) *heldPages {
	h := &heldPages{n: n, gate: make(chan struct{}), entered: make(chan int, n), done: make(chan int, n), Conns: map[int]bool{}}
	var mu sync.Mutex
	count := 0
	h.stop = relay.Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if !resourceLogSQL(s.SQL) {
			return pgrelay.Steering{}
		}
		mu.Lock()
		defer mu.Unlock()
		if count == h.n {
			return pgrelay.Steering{}
		}
		count++
		h.entered <- s.Conn
		return pgrelay.Steering{Hold: h.gate}
	})
	return h
}

// send sends the n pages, each read on a goroutine of its own, its status kept for letGo.
func (h *heldPages) send(read func() int) {
	for range h.n {
		h.sent++
		go func() { h.done <- read() }()
	}
}

// await waits up to within for every one of the n reads to reach its hold, and reports whether
// they did.
func (h *heldPages) await(within time.Duration) bool {
	timer := time.NewTimer(within)
	defer timer.Stop()
	for h.reached < h.n {
		select {
		case conn := <-h.entered:
			h.Conns[conn] = true
			h.reached++
		case <-timer.C:
			return false
		}
	}
	return true
}

// letGo lets the held reads go on, stops holding any more and answers each sent page's status.
func (h *heldPages) letGo(within time.Duration) []int {
	close(h.gate)
	h.stop()
	timer := time.NewTimer(within)
	defer timer.Stop()
	statuses := make([]int, 0, h.sent)
	for range h.sent {
		select {
		case status := <-h.done:
			statuses = append(statuses, status)
		case <-timer.C:
			return statuses
		}
	}
	return statuses
}
