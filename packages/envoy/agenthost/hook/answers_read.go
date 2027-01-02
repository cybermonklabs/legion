package hook

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchhttp"
	"github.com/sjawhar/envoy/agenthost/dispatchsettings"
	"github.com/sjawhar/envoy/agenthost/hookkit"
	"golang.org/x/net/idna"
)

const (
	answersUserAgent      = "claude-envoy-hooks/1.0.0"
	answersCacheFile      = "answers.json"
	answersReadTimeout    = 10 * time.Second
	answersWaitRecordFile = "ENVOY_ANSWERS_WAIT_RECORD_FILE"
)

type answersRead struct {
	text     *string
	source   string
	reason   *string
	notice   *string
	snapshot *answersSnapshot
}

type answersCache struct {
	dispatchURL string
	readAt      string
	total       float64
	items       []any
	asOf        *string
}

func (c *answersCache) value() hookkit.Object {
	object := hookkit.Object{
		{Key: "dispatch_url", Value: c.dispatchURL},
		{Key: "read_at", Value: c.readAt},
		{Key: "total", Value: c.total},
		{Key: "items", Value: c.items},
	}
	if c.asOf != nil {
		object = append(object, hookkit.Field{Key: "as_of", Value: *c.asOf})
	}
	return object
}

func answersParseFile(raw []byte) (any, error) {
	if len(raw) >= 3 && raw[0] == 0xef && raw[1] == 0xbb && raw[2] == 0xbf {
		return nil, errors.New("a byte order mark is not JSON")
	}
	if _, err := hookkit.ParseJSON(raw); err != nil {
		return nil, err
	}
	return hookkit.DecodeJS(raw)
}

func answersReadCache(directory, url string) *answersCache {
	raw, err := os.ReadFile(filepath.Join(directory, answersCacheFile))
	if err != nil {
		return nil
	}
	value, err := answersParseFile(raw)
	if err != nil {
		return nil
	}
	object, ok := value.(hookkit.Object)
	if !ok {
		return nil
	}
	dispatchURL, ok := answerField(object, "dispatch_url").(string)
	if !ok || dispatchURL != url {
		return nil
	}
	readAt, ok := answerField(object, "read_at").(string)
	if !ok {
		return nil
	}
	total, ok := answerField(object, "total").(float64)
	if !ok {
		return nil
	}
	items, ok := answerField(object, "items").([]any)
	if !ok {
		return nil
	}
	cache := &answersCache{dispatchURL: dispatchURL, readAt: readAt, total: total, items: items}
	if asOf, ok := answerField(object, "as_of").(string); ok {
		cache.asOf = &asOf
	}
	return cache
}

func answersWriteAtomically(path, text string) error {
	temporary := path + "." + strconv.Itoa(os.Getpid()) + "." + hookkit.RandomUUID() + ".tmp"
	if err := os.WriteFile(temporary, []byte(text), 0o600); err != nil {
		_ = os.Remove(temporary)
		return hookkit.NodeError(err, "open", temporary, "")
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return hookkit.NodeError(err, "rename", temporary, path)
	}
	return nil
}

func answersAppendLine(file string, value hookkit.Object) {
	handle, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o666)
	if err != nil {
		return
	}
	_, _ = handle.WriteString(hookkit.StringifyValue(value) + "\n")
	_ = handle.Close()
}

func answersWereLeftOut(answer dispatchhttp.Answer) bool {
	leftOut := func(pointer string) bool {
		for _, absent := range answer.Absent {
			if absent == pointer {
				return true
			}
		}
		return false
	}
	object, ok := answer.Value.(hookkit.Object)
	if !ok || !leftOut("/items") || !leftOut("/total") {
		return false
	}
	if _, ok := answerField(object, "session_id").(string); !ok {
		return false
	}
	if _, ok := answerField(object, "since").(string); !ok {
		return false
	}
	_, hasItems := object.Get("items")
	_, hasTotal := object.Get("total")
	return !hasItems && !hasTotal
}

type answersProcess struct {
	run     *Run
	mu      sync.Mutex
	closed  bool
	pending sync.WaitGroup
}

func (p *answersProcess) write(do func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		do()
	}
}

func (p *answersProcess) close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
}

func (p *answersProcess) settled() <-chan struct{} {
	done := make(chan struct{})
	go func() {
		p.pending.Wait()
		close(done)
	}()
	return done
}

func (p *answersProcess) windowEnd(asOf *string) float64 {
	if asOf != nil {
		if at, ok := answersDateParse(*asOf); ok {
			return at
		}
	}
	return float64(p.run.Now().UnixMilli())
}

type answersReadOptions struct {
	session         string
	dispatch        dispatchsettings.Settings
	dispatchURL     *string
	deadlineMs      float64
	includeSnapshot bool
}

type answersOutcome struct {
	cache     *answersCache
	failure   string
	omittedAt string
	noRoute   bool
}

func (p *answersProcess) carry(cache *answersCache, reason string, noRoute bool, includeSnapshot bool) answersRead {
	var asOf *string
	if cache != nil {
		asOf = cache.asOf
	}
	options := hookkit.Object{{Key: "now", Value: p.windowEnd(asOf)}}
	if cache != nil {
		options = append(options,
			hookkit.Field{Key: "total", Value: cache.total},
			hookkit.Field{Key: "cached", Value: hookkit.Object{{Key: "readAt", Value: cache.readAt}, {Key: "reason", Value: reason}}},
		)
	}
	options = append(options, hookkit.Field{Key: "withoutCommand", Value: noRoute})
	if asOf != nil {
		options = append(options, hookkit.Field{Key: "asOf", Value: *asOf})
	}
	read := answersRead{reason: &reason}
	var text *string
	if cache != nil {
		var shown []any
		text, shown = answersRender(cache.items, answersOptions{object: options})
		if includeSnapshot {
			read.snapshot = &answersSnapshot{items: cache.items, options: answersOptions{object: options}, shown: shown}
		}
	}
	if cache == nil || text == nil {
		if noRoute {
			read.source = "unavailable"
			return read
		}
		line := answersFailureLine(reason)
		read.text = &line
		read.source = "failure"
		return read
	}
	read.text = text
	read.source = "cache"
	return read
}

func (p *answersProcess) readSessionAnswers(ctx context.Context, options answersReadOptions) answersRead {
	run := p.run
	dispatch := options.dispatch
	if !dispatch.Enabled && dispatch.Error == nil {
		return answersRead{source: "off", reason: dispatch.Notice}
	}
	directory, dirErr := run.SessionDirectory(options.session)
	hasDirectory := dirErr == nil
	if !dispatch.Enabled {
		if options.dispatchURL == nil {
			return p.carry(nil, *dispatch.Error, false, options.includeSnapshot)
		}
		var cache *answersCache
		if hasDirectory {
			cache = answersReadCache(directory, *options.dispatchURL)
		}
		return p.carry(cache, *dispatch.Error, false, options.includeSnapshot)
	}
	url := dispatch.URL
	var cache *answersCache
	if hasDirectory {
		cache = answersReadCache(directory, url)
	}
	results := make(chan answersOutcome, 1)
	p.pending.Add(1)
	go func() {
		defer p.pending.Done()
		results <- p.fetch(ctx, options, cache, directory, hasDirectory)
	}()
	timer := time.NewTimer(answersDuration(options.deadlineMs))
	defer timer.Stop()
	var outcome answersOutcome
	select {
	case outcome = <-results:
		p.recordWait(options.deadlineMs, "answered")
	case <-timer.C:
		p.recordWait(options.deadlineMs, "deadline")
		return p.carry(cache, "Dispatch did not answer within "+hookkit.FormatJSNumber(options.deadlineMs)+" ms", false, options.includeSnapshot)
	}
	switch {
	case outcome.noRoute:
		read := p.carry(cache, noAnswersRouteReason, true, options.includeSnapshot)
		notice := "Dispatch at " + answersURLText(url, "the configured Dispatch URL") + " has no answers route (its build is older than the route), so people's answers cannot be read from it"
		read.notice = &notice
		return read
	case outcome.cache == nil && outcome.omittedAt == "":
		return p.carry(cache, outcome.failure, false, options.includeSnapshot)
	case outcome.cache == nil:
		text := sessionAnswersMarker + "\n\nThe list was " + answersLeftOutWords(&outcome.omittedAt) + ". Do not use an earlier list as the answer at this cut."
		read := answersRead{text: &text, source: "omitted"}
		if options.includeSnapshot {
			read.snapshot = &answersSnapshot{
				items:   []any{},
				options: answersOptions{object: hookkit.Object{{Key: "now", Value: p.windowEnd(&outcome.omittedAt)}, {Key: "asOf", Value: outcome.omittedAt}}},
				shown:   []any{},
			}
		}
		return read
	}
	fresh := outcome.cache
	renderOptions := hookkit.Object{{Key: "now", Value: p.windowEnd(fresh.asOf)}, {Key: "total", Value: fresh.total}}
	if fresh.asOf != nil {
		renderOptions = append(renderOptions, hookkit.Field{Key: "asOf", Value: *fresh.asOf})
	}
	text, shown := answersRender(fresh.items, answersOptions{object: renderOptions})
	read := answersRead{text: text, source: "fresh"}
	if options.includeSnapshot {
		read.snapshot = &answersSnapshot{items: fresh.items, options: answersOptions{object: renderOptions}, shown: shown}
	}
	return read
}

func (p *answersProcess) recordWait(armedMs float64, endedBy string) {
	file := p.run.Env(answersWaitRecordFile)
	if file == "" {
		return
	}
	answersAppendLine(file, hookkit.Object{{Key: "armedMs", Value: armedMs}, {Key: "endedBy", Value: endedBy}})
}

func (p *answersProcess) fetch(ctx context.Context, options answersReadOptions, cache *answersCache, directory string, hasDirectory bool) answersOutcome {
	run := p.run
	dispatch := options.dispatch
	url := dispatch.URL
	client := dispatchhttp.New(url, dispatch.Credential, dispatchhttp.Options{
		Deadline:     answersReadTimeout,
		UserAgent:    answersUserAgent,
		RetryNoRoute: false,
		Held:         &run.Held,
	})
	ask := func(atCut bool) (dispatchhttp.Answer, error) {
		query := dispatchhttp.AnswersQuery{MaxChars: answersMaxChars, CommandOutcomes: true, TargetedComments: true}
		if !atCut {
			since := answersISO(run.Now().Add(-answersWindowMs * time.Millisecond))
			query.Since = &since
		}
		return client.SessionAnswers(ctx, options.session, query)
	}
	askedAtCut := cache != nil && cache.asOf != nil
	answer, err := ask(askedAtCut)
	if err == nil {
		if atCut := answer.AsOf != nil; atCut != askedAtCut {
			answer, err = ask(atCut)
		}
	}
	if err != nil {
		if answeredByOlderBuild(err) {
			return answersOutcome{noRoute: true}
		}
		return answersOutcome{failure: run.Held.MessageFor(err)}
	}
	asOf := answer.AsOf
	if asOf != nil && answersWereLeftOut(answer) {
		if hasDirectory {
			p.write(func() { answersForgetCache(directory, url) })
		}
		return answersOutcome{omittedAt: *asOf}
	}
	items, isArray := answerField(answer.Value, "items").([]any)
	total, isNumber := answerField(answer.Value, "total").(float64)
	if !isArray || !isNumber {
		return answersOutcome{failure: "Dispatch answered with something that is not an answers list"}
	}
	fresh := &answersCache{dispatchURL: url, readAt: answersISO(run.Now()), total: total, items: items, asOf: asOf}
	if hasDirectory {
		p.write(func() {
			if err := hookkit.MkdirAllMode(directory, 0o700); err != nil {
				return
			}
			_ = answersWriteAtomically(filepath.Join(directory, answersCacheFile), hookkit.StringifyValue(fresh.value()))
		})
	}
	return answersOutcome{cache: fresh}
}

func answersForgetCache(directory, url string) {
	file := filepath.Join(directory, answersCacheFile)
	raw, err := os.ReadFile(file)
	if err != nil {
		return
	}
	value, err := answersParseFile(raw)
	if err != nil {
		return
	}
	if answerField(value, "dispatch_url") == url {
		_ = os.Remove(file)
	}
}

func answersURLText(url, setting string) string {
	if answersCleanURL(url) {
		return url
	}
	return setting + " (not printed: it carries a credential or is not a plain http(s) URL)"
}

func answersCleanURL(raw string) bool {
	for i := range len(raw) {
		c := raw[i]
		if c <= 0x20 || c >= 0x7f || strings.IndexByte(`@%?#\`, c) >= 0 {
			return false
		}
	}
	lower := strings.ToLower(raw)
	var rest string
	switch {
	case strings.HasPrefix(lower, "http://"):
		rest = raw[len("http://"):]
	case strings.HasPrefix(lower, "https://"):
		rest = raw[len("https://"):]
	default:
		return false
	}
	hostPort, path := rest, ""
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		hostPort, path = rest[:slash], rest[slash:]
	}
	if !answersCleanHostPort(hostPort) {
		return false
	}
	for i := range len(path) {
		c := path[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("._~/-", c) >= 0) {
			return false
		}
	}
	return true
}

func answersCleanHostPort(hostPort string) bool {
	host, port, hasPort := hostPort, "", false
	if strings.HasPrefix(hostPort, "[") {
		end := strings.IndexByte(hostPort, ']')
		if end < 0 {
			return false
		}
		host = hostPort[1:end]
		after := hostPort[end+1:]
		if after != "" {
			if !strings.HasPrefix(after, ":") {
				return false
			}
			port, hasPort = after[1:], true
		}
		if host == "" || strings.Trim(host, "0123456789abcdefABCDEF:.") != "" || !strings.Contains(host, ":") || net.ParseIP(host) == nil {
			return false
		}
	} else {
		if colon := strings.IndexByte(hostPort, ':'); colon >= 0 {
			host, port, hasPort = hostPort[:colon], hostPort[colon+1:], true
		}
		if !answersDNSName(host) || !answersIPv4Valid(host) || !answersPunycodeValid(host) {
			return false
		}
	}
	if !hasPort {
		return true
	}
	if len(port) < 1 || len(port) > 5 {
		return false
	}
	value := 0
	for i := range len(port) {
		if port[i] < '0' || port[i] > '9' {
			return false
		}
		value = value*10 + int(port[i]-'0')
	}
	return value <= 65535
}

var answersUTS46 = idna.New(
	idna.MapForLookup(),
	idna.Transitional(false),
	idna.CheckHyphens(false),
	idna.BidiRule(),
	idna.CheckJoiners(true),
	idna.StrictDomainName(false),
	idna.VerifyDNSLength(false),
)

func answersPunycodeValid(host string) bool {
	if !strings.Contains(strings.ToLower(host), "xn--") {
		return true
	}
	ascii, err := answersUTS46.ToASCII(host)
	return err == nil && ascii != ""
}

func answersIPv4Valid(host string) bool {
	parts := strings.Split(host, ".")
	last := parts[len(parts)-1]
	if _, ok := answersIPv4Number(last); !ok && strings.Trim(last, "0123456789") != "" {
		return true
	}
	if len(parts) > 4 {
		return false
	}
	for i, part := range parts {
		n, ok := answersIPv4Number(part)
		if !ok {
			return false
		}
		if i < len(parts)-1 && n > 255 {
			return false
		}
		if i == len(parts)-1 && n >= 1<<(8*(5-len(parts))) {
			return false
		}
	}
	return true
}

func answersIPv4Number(part string) (uint64, bool) {
	base := 10
	switch {
	case len(part) >= 2 && (part[:2] == "0x" || part[:2] == "0X"):
		part, base = part[2:], 16
	case len(part) >= 2 && part[0] == '0':
		part, base = part[1:], 8
	}
	if part == "" {
		return 0, true
	}
	var n uint64
	for i := range len(part) {
		c := part[i]
		var digit uint64
		switch {
		case c >= '0' && c <= '9':
			digit = uint64(c - '0')
		case c >= 'a' && c <= 'f':
			digit = uint64(c-'a') + 10
		case c >= 'A' && c <= 'F':
			digit = uint64(c-'A') + 10
		default:
			return 0, false
		}
		if digit >= uint64(base) {
			return 0, false
		}
		n = n*uint64(base) + digit
		if n > 1<<40 {
			n = 1 << 40
		}
	}
	return n, true
}

func answersDNSName(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		for i := range len(label) {
			c := label[i]
			alnum := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
			if !alnum && !(c == '-' && i > 0 && i < len(label)-1) {
				return false
			}
		}
	}
	return true
}
