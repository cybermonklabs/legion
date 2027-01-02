package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/testnatsstream"
)

func (r *eventLinesRun) checkNotFound(lines []keptLine) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkNotFoundLocked(lines, r.marks)
}

func (r *eventLinesRun) checkNotFoundLocked(lines []keptLine, marks map[string]int) []string {
	at, ok := marks["10014"]
	if !ok {
		return []string{"the 10014 check reads the capture bound, which the run did not mark"}
	}
	callers := []string{heldLookupCaller, heldCreateCaller, ciReadCaller, ciStreamReadCaller, clickHouseReadCaller}
	var failures []string
	byKind := map[lineKind][]keptLine{}
	for _, line := range notFoundOf(lines[:min(at, len(lines))]) {
		kind := kindOf(line)
		removal := kind == lineKind{jobRemovalCaller, consumerNotFound}
		if line.fields["family"] != familyOf(kind.caller) || !removal && !slices.Contains(callers, kind.caller) {
			failures = append(failures, unknownNotFoundLine(line))
			continue
		}
		if removal {
			continue
		}
		byKind[kind] = append(byKind[kind], line)
	}
	for _, caller := range callers {
		for _, code := range notFoundCodes {
			kind := lineKind{caller, code}
			var requests []infoRequest
			for _, request := range r.held {
				if request.caller == caller && request.code == code {
					requests = append(requests, request)
				}
			}
			matched := matchHeldLines(requests, byKind[kind])
			used := make([]bool, len(byKind[kind]))
			for i, line := range matched {
				switch {
				case line >= 0:
					used[line] = true
				case requests[i].required:
					failures = append(failures, noHeldLine(requests[i]))
				}
			}
			for i, line := range byKind[kind] {
				if !used[i] {
					failures = append(failures, unansweredNotFoundLine(line))
				}
			}
		}
	}
	return failures
}

type lineKind struct {
	caller string
	code   int
}

func kindOf(line keptLine) lineKind {
	caller, _ := line.fields["caller"].(string)
	return lineKind{caller, int(number(line.fields["code"]))}
}

func notFoundOf(lines []keptLine) []keptLine {
	var notFound []keptLine
	for _, line := range lines {
		if line.fields["event"] == "envoy.jetstream_api_error" && slices.Contains(notFoundCodes, kindOf(line).code) {
			notFound = append(notFound, line)
		}
	}
	return notFound
}

func noHeldLine(request infoRequest) string {
	return fmt.Sprintf("the %d answer to %s's %s request %d has no line of %s in its window", request.code, request.name, familyOf(request.caller), request.index+1, request.caller)
}

func unknownNotFoundLine(line keptLine) string {
	return fmt.Sprintf("a %v line of neither a held durable's lookup or its create's read, a CI lane's read of its durable or its stream nor a read of ClickHouse's durable: %s", line.fields["code"], line.raw)
}

func unansweredNotFoundLine(line keptLine) string {
	return fmt.Sprintf("a %v line of %v answers no request in its window: %s", line.fields["code"], line.fields["caller"], line.raw)
}

func matchHeldLines(requests []infoRequest, lines []keptLine) []int {
	stamps := make([]time.Time, len(lines))
	for i, line := range lines {
		stamps[i], _ = time.Parse(time.RFC3339Nano, fmt.Sprint(line.fields["time"]))
	}
	byStamp := make([]int, len(lines))
	for j := range byStamp {
		byStamp[j] = j
	}
	slices.SortStableFunc(byStamp, func(a, b int) int { return stamps[a].Compare(stamps[b]) })
	order := make([]int, len(requests))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		x, y := requests[a], requests[b]
		return cmp.Or(
			cmp.Compare(boolOrder(!x.required), boolOrder(!y.required)),
			cmp.Compare(boolOrder(x.before.IsZero()), boolOrder(y.before.IsZero())),
			x.before.Compare(y.before),
		)
	})
	matched := slices.Repeat([]int{-1}, len(requests))
	answering := slices.Repeat([]int{-1}, len(lines))
	var take func(request int, tried []bool) bool
	take = func(request int, tried []bool) bool {
		for _, line := range byStamp {
			if tried[line] || !requests[request].holds(stamps[line]) {
				continue
			}
			tried[line] = true
			if answering[line] < 0 || take(answering[line], tried) {
				answering[line], matched[request] = request, line
				return true
			}
		}
		return false
	}
	for _, request := range order {
		take(request, make([]bool, len(lines)))
	}
	return matched
}

func boolOrder(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Requests of one durable run sequentially, so their causal proxy timestamps divide that
// durable's lines into disjoint windows even when the test's subscriber is slow.
func TestEachHeldLineAnswersOneRequestInItsWindow(t *testing.T) {
	t.Parallel()
	at := func(seconds int) time.Time { return time.Date(2026, 12, 22, 12, 0, seconds, 0, time.UTC) }
	line := func(seconds int) keptLine {
		return keptLine{fields: map[string]any{"time": at(seconds).Format(time.RFC3339Nano)}}
	}
	lookup := infoRequest{name: infoName{testnatsstream.NotificationsStream, "delivery-events"}, index: 0, caller: heldLookupCaller, after: at(0), before: at(10)}
	read := infoRequest{name: infoName{testnatsstream.NotificationsStream, "delivery-events"}, index: 1, caller: heldLookupCaller, after: at(10), before: at(20)}
	for _, row := range []struct {
		name  string
		lines []keptLine
		want  []int
	}{
		{"a line at each request", []keptLine{line(5), line(15)}, []int{0, 1}},
		{"no line at the lookup and two at the read", []keptLine{line(15), line(15)}, []int{-1, 0}},
		{"the lookup's line past the read's request", []keptLine{line(12), line(15)}, []int{-1, 0}},
		{"one line for both", []keptLine{line(5)}, []int{0, -1}},
		{"no line at the read and two at the lookup", []keptLine{line(5), line(5)}, []int{0, -1}},
		{"a line before its own request", []keptLine{line(-1), line(15)}, []int{-1, 1}},
		{"a line at the request's pre-forward time", []keptLine{line(0), line(10)}, []int{0, 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := matchHeldLines([]infoRequest{lookup, read}, row.lines); !slices.Equal(got, row.want) {
				t.Fatalf("matchHeldLines = %v, want %v", got, row.want)
			}
		})
	}
}

// Dispatch's github_rate pass reads ClickHouse's durable on its own clock, and the rig's server
// has none. The clause still handles no answers and no lines, rejects a missing required line,
// and rejects extra lines or a caller for which it records no request.
func TestEachClickHouseReadAnsweredBeforeTheBoundHasOneLine(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	clickHouse := infoName{testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable}
	answered := infoRequest{name: clickHouse, caller: clickHouseReadCaller, code: consumerNotFound, after: start, before: start.Add(10 * time.Second), required: true}
	late := infoRequest{name: clickHouse, caller: clickHouseReadCaller, code: consumerNotFound, after: start, before: start.Add(10 * time.Second)}
	read, unknown := notFoundLine(t, clickHouseReadCaller, consumerNotFound, 5), notFoundLine(t, "Client.OtherRead", consumerNotFound, 5)
	removal := notFoundLine(t, jobRemovalCaller, consumerNotFound, 5)
	for _, row := range []struct {
		name  string
		held  []infoRequest
		lines []keptLine
		want  []string
	}{
		{"no answer and no line", nil, nil, nil},
		{"an answer and its line", []infoRequest{answered}, []keptLine{read}, nil},
		{"an answer with no line", []infoRequest{answered}, nil, []string{noHeldLine(answered)}},
		{"an answer after the bound with no line", []infoRequest{late}, nil, nil},
		{"an answer after the bound and its line", []infoRequest{late}, []keptLine{read}, nil},
		{"a line and no answer", nil, []keptLine{read}, []string{unansweredNotFoundLine(read)}},
		{"a line of a caller the check does not read", nil, []keptLine{unknown}, []string{unknownNotFoundLine(unknown)}},
		{"the line of a reconcile pass that finds the older build's job consumer gone", nil, []keptLine{removal}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := &eventLinesRun{held: row.held}
			if got := run.checkNotFoundLocked(row.lines, map[string]int{"10014": len(row.lines)}); !slices.Equal(got, row.want) {
				t.Fatalf("checkNotFoundLocked = %q, want %q", got, row.want)
			}
		})
	}
}

// The CI lanes share a caller for the read of the durable and another for the read of the stream,
// and the rig's server answers the copy and receipt lanes' reads 10059 and the notification lane's
// first read of its durable 10014. The clause matches a line only to a request whose answer has the
// line's code, and to one request alone. A request answered before the capture bound takes a line
// before any request answered after it, and a request answered after it takes a line that the
// requests answered before it can spare.
func TestEachCILaneReadHasOneLineOfItsAnswersCode(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	read := func(lane ciIntakeLane, index, from, to int, required bool) infoRequest {
		return infoRequest{name: lane.name, index: index, caller: ciReadCaller, code: lane.code,
			after: start.Add(time.Duration(from) * time.Second), before: start.Add(time.Duration(to) * time.Second), required: required}
	}
	copyLane, receiptLane, notificationLane := ciLaneOn(t, cievidence.CopiesStream), ciLaneOn(t, cievidence.ReceiptsStream), ciLaneOn(t, testnatsstream.NotificationsStream)
	copyStream := read(copyLane, 0, 0, 10, true)
	copyStream.name, copyStream.caller = copyLane.reads()[1], ciStreamReadCaller
	noCopyStream := notFoundLine(t, ciStreamReadCaller, streamNotFound, 5)
	copies, receipts, notifications := read(copyLane, 0, 0, 10, true), read(receiptLane, 0, 0, 10, true), read(notificationLane, 0, 0, 10, true)
	lateCopy := read(copyLane, 0, 0, 8, false)
	noStream, noDurable := notFoundLine(t, ciReadCaller, streamNotFound, 5), notFoundLine(t, ciReadCaller, consumerNotFound, 5)
	for _, row := range []struct {
		name  string
		held  []infoRequest
		lines []keptLine
		want  []string
	}{
		{"each lane's answer and its line", []infoRequest{copies, receipts, notifications}, []keptLine{noStream, noStream, noDurable}, nil},
		{"the answers to the copy lane's reads of its durable and its stream, and their lines", []infoRequest{copies, copyStream}, []keptLine{noStream, noCopyStream}, nil},
		{"two lines of the durable's read for the answers to the copy lane's two reads", []infoRequest{copies, copyStream}, []keptLine{noStream, noStream},
			[]string{unansweredNotFoundLine(noStream), noHeldLine(copyStream)}},
		{"a 10059 line for the notification lane's 10014 answer", []infoRequest{notifications}, []keptLine{noStream},
			[]string{noHeldLine(notifications), unansweredNotFoundLine(noStream)}},
		{"one 10059 line for the copy and receipt lanes' answers", []infoRequest{copies, receipts}, []keptLine{noStream},
			[]string{noHeldLine(receipts)}},
		{"a 10059 line and no answer", nil, []keptLine{noStream}, []string{unansweredNotFoundLine(noStream)}},
		{"one 10059 line for the copy lane's answer after the bound and the receipt lane's before it, whose window ends later",
			[]infoRequest{lateCopy, receipts}, []keptLine{noStream}, nil},
		{"two rounds of reads whose lines go to the receipt lane's answers before the bound and to the copy lane's after it that the receipt lane can spare",
			[]infoRequest{lateCopy, receipts, read(copyLane, 1, 20, 28, false), read(receiptLane, 1, 20, 40, true)},
			[]keptLine{noStream, notFoundLine(t, ciReadCaller, streamNotFound, 25), notFoundLine(t, ciReadCaller, streamNotFound, 35)}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := &eventLinesRun{held: row.held}
			if got := run.checkNotFoundLocked(row.lines, map[string]int{"10014": len(row.lines)}); !slices.Equal(got, row.want) {
				t.Fatalf("checkNotFoundLocked = %q, want %q", got, row.want)
			}
		})
	}
}

func notFoundLine(t *testing.T, caller string, code, second int) keptLine {
	t.Helper()
	fields := map[string]any{
		"event": "envoy.jetstream_api_error", "family": familyOf(caller), "code": float64(code), "caller": caller,
		"time": time.Date(2026, 12, 22, 12, 0, second, 0, time.UTC).Format(time.RFC3339Nano),
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the line: %v", err)
	}
	return keptLine{raw: string(raw), fields: fields}
}
