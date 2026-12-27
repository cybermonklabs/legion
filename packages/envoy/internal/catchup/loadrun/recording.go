//go:build catchupload

package loadrun

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type openPage struct {
	ordinal int64
	row     Page
}

type openGuard struct {
	ordinal int64
	row     Guard
}

type openRows struct {
	replica *replica
	pages   []openPage
	guards  []openGuard
	release func() bool
}

type secondAnswers struct {
	latencies   []float64
	unavailable uint64
	kinds       map[string]Counts
}

func (l *Load) createRowFiles(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	l.rows = startRowQueue()
	t.Cleanup(func() {
		if err := l.rows.close(); err != nil {
			t.Error(err)
		}
	})
	create := func(name string, completesOutOfOrder bool) *rowFile {
		return must(l.rows.create(dir, name, completesOutOfOrder))
	}
	l.Report.Requests = Rows[Request]{file: create("requests", false)}
	l.Report.Pages = Rows[Page]{file: create("pages", true)}
	l.Report.ThirdPassPages = Rows[Page]{file: create("third-pass-pages", false)}
	l.Report.StreamCalls = Rows[StreamCall]{file: create("stream-calls", false)}
	l.Report.Guards = Rows[Guard]{file: create("guards", true)}
	l.open = make(map[context.Context]*openRows)
	l.answers = make(map[int]*secondAnswers)
	l.tokens = make(map[int]map[int]map[string]uint64)
}

func (l *Load) answered(request Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.Report.Requests.add(request)
	second := l.answers[request.Second]
	if second == nil {
		second = &secondAnswers{kinds: make(map[string]Counts)}
		l.answers[request.Second] = second
	}
	second.latencies = append(second.latencies, request.LatencySeconds)
	counts := second.kinds[request.Kind]
	if counts.Reasons == nil {
		counts.Reasons = make(map[string]uint64)
	}
	counts.Offered++
	if request.Outcome == "admitted" {
		counts.Admitted++
	} else {
		counts.Refused++
		counts.Reasons[request.Refusal]++
		if request.Outcome == "unavailable" {
			counts.Unavailable++
			second.unavailable++
		}
	}
	second.kinds[request.Kind] = counts
}

func (l *Load) replicaWaited(began time.Time) {
	l.Report.Recorder.observe(l.Report.Started, began, time.Now())
}

func (l *Load) readAdmitted(replica int, kind string, at time.Time) {
	began := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.recording {
		return
	}
	defer l.replicaWaited(began)
	offset := at.Sub(l.Report.Started)
	if offset < 0 {
		return
	}
	second := int(offset / time.Second)
	if l.tokens[second] == nil {
		l.tokens[second] = make(map[int]map[string]uint64)
	}
	if l.tokens[second][replica] == nil {
		l.tokens[second][replica] = make(map[string]uint64)
	}
	l.tokens[second][replica][kind]++
}

func (l *Load) rowsUnder(ctx context.Context, r *replica) *openRows {
	open := l.open[ctx]
	if open == nil {
		open = &openRows{replica: r}
		l.open[ctx] = open
		open.release = context.AfterFunc(ctx, func() { l.contextEnded(ctx) })
	}
	return open
}

func (l *Load) pagePassed(ctx context.Context, r *replica, filter string, start uint64, number int, short bool) {
	began := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.recording {
		return
	}
	defer l.replicaWaited(began)
	open := l.rowsUnder(ctx, r)
	at := slices.IndexFunc(open.pages, func(page openPage) bool {
		return page.row.Filter == filter && page.row.StartSequence == start
	})
	if number == 1 || at < 0 {
		stream := "ENVOY_NOTIFICATIONS"
		if strings.HasPrefix(filter, native.SessionMailboxPrefix) || strings.HasPrefix(filter, native.RoleMailboxPrefix) {
			stream = native.MailboxStream
		}
		page := openPage{
			ordinal: l.Report.Pages.reserve(),
			row:     Page{Replica: r.id, Stream: stream, Filter: filter, StartSequence: start, At: time.Now()},
		}
		if at < 0 {
			at = len(open.pages)
			open.pages = append(open.pages, page)
		} else {
			l.Report.Pages.put(open.pages[at].ordinal, open.pages[at].row)
			open.pages[at] = page
		}
	}
	page := &open.pages[at]
	page.row.Passes = append(page.row.Passes, PagePass{Number: number, Short: short})
	if number == 3 {
		third := page.row
		third.Passes = slices.Clone(page.row.Passes)
		l.Report.ThirdPassPages.add(third)
	}
}

func (l *Load) guardStarted(ctx context.Context, r *replica, kind, subject string) {
	began := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.recording {
		return
	}
	defer l.replicaWaited(began)
	open := l.rowsUnder(ctx, r)
	guard := openGuard{
		ordinal: l.Report.Guards.reserve(),
		row:     Guard{Replica: r.id, Kind: kind, Subject: subject, At: time.Now()},
	}
	if at := open.guardOf(subject); at >= 0 {
		l.Report.Guards.put(open.guards[at].ordinal, open.guards[at].row)
		open.guards[at] = guard
		return
	}
	open.guards = append(open.guards, guard)
}

func (o *openRows) guardOf(subject string) int {
	return slices.IndexFunc(o.guards, func(guard openGuard) bool { return guard.row.Subject == subject })
}

func (l *Load) leaderCalled(ctx context.Context, subject string, call StreamCall) {
	began := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.recording {
		return
	}
	defer l.replicaWaited(began)
	if open := l.open[ctx]; open != nil {
		if at := open.guardOf(subject); at >= 0 {
			guard := &open.guards[at]
			call.Guard = int(guard.ordinal) + 1
			guard.row.Calls = append(guard.row.Calls, call)
		}
	}
	l.Report.StreamCalls.add(call)
}

func (l *Load) contextEnded(ctx context.Context) {
	l.mu.Lock()
	defer l.mu.Unlock()
	open := l.open[ctx]
	if open == nil || open.replica.stopping || context.Cause(ctx) != context.Canceled {
		return
	}
	l.write(open)
	delete(l.open, ctx)
}

func (l *Load) write(open *openRows) {
	for _, page := range open.pages {
		l.Report.Pages.put(page.ordinal, page.row)
	}
	for _, guard := range open.guards {
		l.Report.Guards.put(guard.ordinal, guard.row)
	}
}

func (l *Load) sealRows() error {
	l.mu.Lock()
	l.recording = false
	l.Report.Recorder.LongestPendingRows = l.rows.longestPending()
	for _, open := range l.open {
		open.release()
		l.write(open)
	}
	clear(l.open)
	l.mu.Unlock()
	return l.rows.finish()
}
