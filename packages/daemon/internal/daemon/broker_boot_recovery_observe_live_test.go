//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var bootOutcomeLines = map[string]string{
	"agent-secrets: registered the pod to trade under its session":                                       "registered",
	"agent-secrets: the pod's session registration is queued":                                            "queued",
	"agent-secrets: the pod's session registration was not written; writing it again":                    "retry",
	"agent-secrets: the pod's session registration cannot be written for this pod; not writing it again": "refused",
	"agent-secrets: the broker refused the pod's session registration; asking again":                     "refused",
	"agent-secrets: the pod's session registration write was cancelled":                                  "cancelled",
	"agent-secrets: the pod's session registration was cancelled":                                        "registration-cancelled",
}

const bootAppliedLine = "broker: registered a pod to write under a session name"

type bootOutcome struct {
	Time                time.Time
	keeper              *bootKeeper
	Kind, Reason, Stage string
	Write               int
}

type bootLogHandler struct {
	run     *bootRun
	process string
	attrs   []slog.Attr
	sink    slog.Handler
}

func (h *bootLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *bootLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := *h
	next.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	next.sink = h.sink.WithAttrs(attrs)
	return &next
}

func (h *bootLogHandler) WithGroup(name string) slog.Handler {
	next := *h
	next.sink = h.sink.WithGroup(name)
	return &next
}

func (h *bootLogHandler) Handle(ctx context.Context, record slog.Record) error {
	if err := h.sink.Handle(ctx, record); err != nil {
		return err
	}
	kind, ok := bootOutcomeLines[record.Message]
	if !ok {
		return nil
	}
	values := map[string]string{}
	read := func(a slog.Attr) bool {
		values[a.Key] = a.Value.String()
		return true
	}
	for _, a := range h.attrs {
		read(a)
	}
	record.Attrs(read)
	generation, _ := strconv.ParseUint(values["generation"], 10, 64)
	write, _ := strconv.Atoi(values["write"])
	h.run.mu.Lock()
	defer h.run.mu.Unlock()
	for i := len(h.run.keepers) - 1; i >= 0; i-- {
		k := h.run.keepers[i]
		if k.process != h.process || k.role.pod != values["pod"] || k.role.session != values["session"] ||
			generation != 0 && generation != k.role.generation {
			continue
		}
		if write == 0 && (kind != "registration-cancelled" || !bootRecoveryCandidate) {
			k.mu.Lock()
			write = len(k.attempts)
			k.mu.Unlock()
		}
		h.run.events = append(h.run.events, bootOutcome{Time: record.Time, keeper: k, Kind: kind, Reason: values["reason"],
			Stage: values["stage"], Write: write})
		return nil
	}
	return nil
}

type bootApplied struct {
	Time              time.Time
	Pod, Session, Key string
	Generation        uint64
}

func bootTuple(pod, session, key string, generation uint64) string {
	return fmt.Sprintf("%s|%s|%s|%d", pod, session, key, generation)
}

func (a bootApplied) tuple() string {
	return bootTuple(a.Pod, a.Session, a.Key, a.Generation)
}

func bootTupleOf(role *bootRole) string {
	return bootTuple(role.pod, role.session, role.thumbprint, role.generation)
}

func (r *bootRun) applied() []bootApplied {
	var writes []bootApplied
	for _, broker := range r.infra.brokers {
		for _, line := range bootJSONLines(broker.output.String()) {
			if line["message"] != bootAppliedLine {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["time"]))
			generation, ok := line["generation"].(float64)
			if err != nil || !ok {
				r.t.Errorf("a line of the broker's applied writes has no time or generation: %v", line)
				continue
			}
			writes = append(writes, bootApplied{Time: at, Pod: fmt.Sprint(line["pod"]), Session: fmt.Sprint(line["session"]),
				Key: fmt.Sprint(line["thumbprint"]), Generation: uint64(generation)})
		}
	}
	sort.SliceStable(writes, func(i, j int) bool { return writes[i].Time.Before(writes[j].Time) })
	return writes
}

type bootWriteKey struct {
	keeper *bootKeeper
	write  int
}

type bootLedger struct {
	keepers                []*bootKeeper
	asked                  map[bootWriteKey]time.Time
	outcomes               map[bootWriteKey][]bootOutcome
	queued                 map[bootWriteKey]int
	cancelledRegistrations map[*bootKeeper]int
	writes                 []bootWriteKey
}

func (r *bootRun) ledger() bootLedger {
	r.mu.Lock()
	keepers := append([]*bootKeeper(nil), r.keepers...)
	events := append([]bootOutcome(nil), r.events...)
	r.mu.Unlock()
	l := bootLedger{keepers: keepers, asked: map[bootWriteKey]time.Time{}, outcomes: map[bootWriteKey][]bootOutcome{},
		queued: map[bootWriteKey]int{}, cancelledRegistrations: map[*bootKeeper]int{}}
	seen := map[bootWriteKey]bool{}
	note := func(key bootWriteKey) {
		if !seen[key] {
			seen[key] = true
			l.writes = append(l.writes, key)
		}
	}
	for _, k := range keepers {
		k.mu.Lock()
		for _, attempt := range k.attempts {
			key := bootWriteKey{k, attempt.number}
			l.asked[key] = attempt.asked
			note(key)
		}
		k.mu.Unlock()
	}
	for _, e := range events {
		key := bootWriteKey{e.keeper, e.Write}
		switch e.Kind {
		case "registration-cancelled":
			l.cancelledRegistrations[e.keeper]++
			continue
		case "queued":
			l.queued[key]++
		default:
			l.outcomes[key] = append(l.outcomes[key], e)
		}
		note(key)
	}
	return l
}

func (r *bootRun) join(l bootLedger, applied []bootApplied) (map[bootWriteKey]time.Time, int, int) {
	arrivals := map[string][]int{}
	traffic := r.traffic.snapshot()
	for i, q := range traffic {
		if q.Phase == "received" && q.Operation == "registration" && q.Status == http.StatusOK {
			tuple := bootTuple(q.Pod, q.Session, q.Key, q.Generation)
			arrivals[q.Process+"|"+tuple] = append(arrivals[q.Process+"|"+tuple], i)
		}
	}
	writes := map[string][]int{}
	for i, a := range applied {
		writes[a.tuple()] = append(writes[a.tuple()], i)
	}
	usedArrival, usedWrite := map[int]bool{}, map[int]bool{}
	taken := map[bootWriteKey]time.Time{}
	var joins []map[string]any
	registered, unmatched := 0, 0
	for _, key := range l.writes {
		outcomes := l.outcomes[key]
		if len(outcomes) != 1 || outcomes[0].Kind != "registered" {
			continue
		}
		registered++
		e, role := outcomes[0], key.keeper.role
		arrival := -1
		for _, i := range arrivals[key.keeper.process+"|"+bootTupleOf(role)] {
			if !usedArrival[i] && !traffic[i].Start.After(e.Time) && (arrival < 0 || traffic[i].Start.After(traffic[arrival].Start)) {
				arrival = i
			}
		}
		write := -1
		if arrival >= 0 {
			from, to := traffic[arrival].Start.Add(-time.Millisecond), traffic[arrival].End.Add(time.Millisecond)
			for _, i := range writes[bootTupleOf(role)] {
				if !usedWrite[i] && !applied[i].Time.Before(from) && !applied[i].Time.After(to) {
					write = i
					break
				}
			}
		}
		if write < 0 {
			unmatched++
			continue
		}
		usedArrival[arrival], usedWrite[write] = true, true
		taken[key] = applied[write].Time
		joins = append(joins, map[string]any{"process": key.keeper.process, "pod": role.pod, "session": role.session,
			"generation": role.generation, "key": role.thumbprint, "write": key.write, "outcome_at": e.Time,
			"arrival": traffic[arrival].ID, "applied_at": applied[write].Time})
	}
	data, err := json.MarshalIndent(joins, "", "  ")
	if err == nil {
		bootWriteFile(r.t, r.dir, "registered-writes.json", string(data)+"\n")
	}
	return taken, registered, unmatched
}

func (r *bootRun) accounting(l bootLedger, registered, unmatched int) {
	outcomes := map[string]int{}
	unaccounted, duplicated, stillQueued, stoppedWrong, stopped := 0, 0, 0, 0, 0
	for _, key := range l.writes {
		switch got := l.outcomes[key]; {
		case len(got) == 1:
			outcomes[got[0].Kind]++
		case len(got) == 0 && l.queued[key] == 1:
			stillQueued++
		case len(got) == 0:
			unaccounted++
		default:
			duplicated++
		}
		if l.queued[key] > 1 {
			duplicated++
		}
	}
	if bootRecoveryCandidate {
		for _, k := range l.keepers {
			if k.isEnded() {
				stopped++
				if l.cancelledRegistrations[k] != 1 {
					stoppedWrong++
				}
			}
		}
	}
	r.condition("write-accounting", unaccounted == 0 && duplicated == 0 && stillQueued == 0 && stoppedWrong == 0 && unmatched == 0,
		map[string]any{"writes": len(l.writes), "outcomes": outcomes, "no_outcome": unaccounted, "more_than_one_outcome": duplicated,
			"still_queued": stillQueued, "stopped_registrations": stopped, "stopped_without_one_cancelled_line": stoppedWrong,
			"registered": registered, "registered_without_the_brokers_applied_write": unmatched,
			"stopped_lines_checked": bootRecoveryCandidate})
}

func (r *bootRun) writeBounds(l bootLedger, taken map[bootWriteKey]time.Time) {
	bindings, others, cancelled, fixture, violations := 0, 0, 0, 0, 0
	var longest time.Duration
	var examples []string
	untaken := bootIndexed(r.originals, bootUntaken, bootSessions)
	for _, key := range l.writes {
		k, role := key.keeper, key.keeper.role
		if got := l.outcomes[key]; len(got) == 1 && got[0].Kind == "cancelled" {
			cancelled++
			continue
		}
		role.mu.Lock()
		outage := role.firstOutage
		role.mu.Unlock()
		if k.process == "A" && (untaken(role) || outage) {
			fixture++
			continue
		}
		k.mu.Lock()
		binding, returned := k.binding, k.returned
		k.mu.Unlock()
		at, took := taken[key]
		asked, wasAsked := l.asked[key]
		late := false
		if binding && key.write == 1 {
			bindings++
			late = !took || at.After(returned)
		} else {
			others++
			late = !took || !wasAsked || at.Sub(asked) > 45*time.Second
		}
		if took && wasAsked {
			longest = max(longest, at.Sub(asked))
		}
		if late {
			violations++
			if len(examples) < 10 {
				examples = append(examples, fmt.Sprintf("%s %s write %d of process %s", role.pod, role.session, key.write, k.process))
			}
		}
	}
	r.condition("write-bounds", violations == 0, map[string]any{"binding_writes": bindings, "other_writes": others,
		"cancelled_by_the_timeline": cancelled, "fixture_failures_of_A": fixture, "violations": violations, "examples": examples,
		"longest_seconds": longest.Seconds(), "bound_seconds": 45})
}

func (r *bootRun) trades(applied []bootApplied) {
	traffic := r.traffic.snapshot()
	roles := r.rolesSnapshot()
	traded, violations := 0, 0
	var examples []string
	for _, role := range roles {
		role.mu.Lock()
		trading, outage := role.trading, role.firstOutage
		role.mu.Unlock()
		if !trading {
			continue
		}
		traded++
		var mine []bootRequest
		for _, q := range traffic {
			if q.Phase == "offered" && q.Caller == "role-trade" && q.Session == role.session && q.Key == role.thumbprint {
				mine = append(mine, q)
			}
		}
		sort.SliceStable(mine, func(i, j int) bool { return mine[i].Start.Before(mine[j].Start) })
		holds := len(mine) > 0 && mine[0].Status == http.StatusOK || len(mine) > 1 && mine[1].Status == http.StatusOK
		if outage {
			holds = false
			for _, write := range applied {
				if write.tuple() != bootTupleOf(role) {
					continue
				}
				for _, trade := range mine {
					if !trade.Start.Before(write.Time) {
						holds = trade.Status == http.StatusOK
						break
					}
				}
				break
			}
		}
		if !holds {
			violations++
			if len(examples) < 10 {
				examples = append(examples, fmt.Sprintf("%s %s after %d trades", role.pod, role.session, len(mine)))
			}
		}
	}
	refused := r.roleRefusals.Load()
	r.condition("role-trades", violations == 0 && refused == 0, map[string]any{"roles_that_traded": traded,
		"without_a_token_in_time": violations, "examples": examples, "final_refusals": refused})
}

func (r *bootRun) rows(applied []bootApplied) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, r.infra.database)
	if err != nil {
		r.condition("live-row-freshness", false, map[string]any{"reason": "the broker's database could not be read: " + err.Error()})
		return
	}
	defer conn.Close(context.Background())
	type stored struct {
		key        string
		generation uint64
		expires    time.Time
		released   bool
	}
	held := map[string]stored{}
	rows, err := conn.Query(ctx, `select pod_uid, session, coalesce(jkt, ''), generation, expires_at, released_at is not null from oauth_pod_sessions`)
	if err == nil {
		for rows.Next() {
			var pod, session string
			var row stored
			var generation int64
			if err = rows.Scan(&pod, &session, &row.key, &generation, &row.expires, &row.released); err != nil {
				break
			}
			row.generation = uint64(generation)
			held[pod+"|"+session] = row
		}
		rows.Close()
		if err == nil {
			err = rows.Err()
		}
	}
	if err != nil {
		r.condition("live-row-freshness", false, map[string]any{"reason": "the broker's rows could not be read: " + err.Error()})
		return
	}
	renewedAfter := r.start.Add(14 * time.Minute)
	written := map[string]bool{}
	for _, write := range applied {
		if !write.Time.Before(renewedAfter) {
			written[write.tuple()] = true
		}
	}
	roles := r.rolesSnapshot()
	live, stopped, unused, wrong := 0, 0, 0, 0
	var examples []string
	for _, role := range roles {
		role.mu.Lock()
		active, retired := role.active, role.retired
		role.mu.Unlock()
		switch {
		case !active:
			unused++
			continue
		case retired:
			stopped++
			continue
		}
		live++
		row, found := held[role.pod+"|"+role.session]
		if found && !row.released && row.key == role.thumbprint && row.generation == role.generation &&
			written[bootTupleOf(role)] && !row.expires.Before(renewedAfter.Add(24*time.Hour)) {
			continue
		}
		wrong++
		if len(examples) < 10 {
			examples = append(examples, fmt.Sprintf("%s %s found=%t released=%t key_matches=%t generation=%d written_after_minute_14=%t",
				role.pod, role.session, found, row.released, row.key == role.thumbprint, row.generation, written[bootTupleOf(role)]))
		}
	}
	r.condition("live-row-freshness", wrong == 0 && live > 0, map[string]any{"live_sessions": live, "wrong_missing_or_stale": wrong,
		"examples": examples, "stopped_roles_excluded": stopped, "fixture_roles_this_case_never_ran": unused,
		"retention_hours": 24, "written_after_minute": 14})
}

func (r *bootRun) refusals() {
	role := r.loadRoles[0]
	request, err := http.NewRequest(http.MethodGet, r.dispatch.base+"/api/v1/whoami", nil)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "DPoP a-fixture-token-the-broker-never-issued")
	request.Header.Set("X-Forwarded-For", bootControlSource+", 192.0.2.1")
	unknown, unknownCode := bootAnswer(&http.Client{Transport: cipherclient.NewDPoPTransport(role.key, r.reader), Timeout: 30 * time.Second}, request)
	token := r.infra.mint(r.t, bootUnlistedAccount, bootBrokerAudience, "fixture-unlisted-pod")
	body, err := json.Marshal(map[string]any{"pod_token": role.podToken, "session": "fixture-unlisted-session", "thumbprint": role.thumbprint, "generation": 1})
	if err != nil {
		r.t.Fatal(err)
	}
	request, err = http.NewRequest(http.MethodPost, r.infra.origin+bootRegistrationPath, strings.NewReader(string(body)))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	unlisted, unlistedCode := bootAnswer(&http.Client{Transport: r.transport(bootTransport{caller: "authorization-control", source: bootControlSource}), Timeout: 30 * time.Second}, request)
	r.condition("authorization", unknown == http.StatusUnauthorized && unknownCode == "BROKER_TOKEN_NOT_ACTIVE" &&
		unlisted == http.StatusForbidden && unlistedCode == "POD_REGISTRAR_NOT_LISTED",
		map[string]any{"unknown_token": fmt.Sprintf("%d %s", unknown, unknownCode), "unlisted_registrar": fmt.Sprintf("%d %s", unlisted, unlistedCode)})
}

func bootAnswer(client *http.Client, request *http.Request) (int, string) {
	response, err := client.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(response.Body).Decode(&refusal)
	return response.StatusCode, refusal.Code
}

func (r *bootRun) loadCondition(end, warm time.Time) {
	traffic := r.traffic.snapshot()
	var offeredCalls, received, warmReceived [2]int
	readStatuses := map[string]int{}
	exchangeSources := map[string]bool{}
	collapsed := 0
	for _, q := range traffic {
		if q.Start.Before(r.start) || !q.Start.Before(end) {
			continue
		}
		if q.Operation == "dispatch-read" {
			readStatuses[fmt.Sprintf("%d %s", q.Status, q.Code)]++
			continue
		}
		if q.Phase == "received" {
			switch q.Caller {
			case "dispatch":
				if q.Source != bootDispatchSource {
					collapsed++
				}
			case "daemon":
				if q.Source != bootDaemonSource {
					collapsed++
				}
			case "exchange-load":
				exchangeSources[q.Source] = true
			}
		}
		index := -1
		switch {
		case q.Operation == "introspection" && q.Caller == "dispatch":
			index = 0
		case q.Operation == "exchange" && q.Caller == "exchange-load":
			index = 1
		}
		if index < 0 {
			continue
		}
		if q.Phase == "offered" {
			offeredCalls[index]++
			continue
		}
		received[index]++
		if q.Start.Before(warm) {
			warmReceived[index]++
		}
	}
	seconds, warmSeconds := end.Sub(r.start).Seconds(), warm.Sub(r.start).Seconds()
	targets := [2]float64{bootReadsPerSecond, bootExchangesPerSecond}
	var offeredRate, warmRate, receivedRate, brokerOfferedRate [2]float64
	within := true
	for i := range 2 {
		offeredRate[i] = float64(r.offered[i].Load()) / seconds
		warmRate[i] = float64(warmReceived[i]) / warmSeconds
		receivedRate[i] = float64(received[i]) / seconds
		brokerOfferedRate[i] = float64(offeredCalls[i]) / seconds
		within = within && offeredRate[i] >= 0.95*targets[i] && offeredRate[i] <= 1.05*targets[i] &&
			warmRate[i] >= 0.9*targets[i] && warmRate[i] <= 1.1*targets[i]
	}
	pass := within && len(r.loadRoles) >= 150 && len(exchangeSources) >= 150 && collapsed == 0 &&
		r.workloadErrors.Load() == 0 && r.loadRefusals.Load() == 0
	r.condition("fixture-load", pass, map[string]any{
		"target_introspections_per_second": bootReadsPerSecond, "target_exchanges_per_second": bootExchangesPerSecond,
		"offered_reads_and_exchanges_per_second": offeredRate, "offered_tolerance": 0.05,
		"received_while_warm_per_second": warmRate, "warm_seconds": warmSeconds, "received_while_warm_tolerance": 0.10,
		"introspections_and_exchanges_offered_at_the_broker_per_second": brokerOfferedRate,
		"introspections_and_exchanges_received_per_second":              receivedRate,
		"distinct_live_role_tokens":                                     len(r.loadRoles), "distinct_exchange_sources_received": len(exchangeSources),
		"sources_not_as_sent": collapsed, "dispatch_read_answers": readStatuses, "dispatch_reads_unanswered_in_10s": r.unansweredReads.Load(),
		"load_client_errors": r.workloadErrors.Load(), "load_final_refusals": r.loadRefusals.Load(),
	})
}

func (r *bootRun) availability(from, to time.Time) (int, int) {
	timeouts, unavailable, before := 0, 0, 0
	for _, q := range r.traffic.snapshot() {
		failed := q.Phase == "offered" && q.Operation == "introspection" && q.Caller == "dispatch" && q.DeadlineReached ||
			q.Operation == "dispatch-read" && q.Status == http.StatusServiceUnavailable && q.Code == "BROKER_UNAVAILABLE"
		switch {
		case !failed:
		case q.Start.Before(from):
			before++
		case q.Start.Before(to) && q.Operation == "introspection":
			timeouts++
		case q.Start.Before(to):
			unavailable++
		}
	}
	r.condition("introspection-availability", timeouts == 0 && unavailable == 0, map[string]any{
		"introspection_deadlines": timeouts, "dispatch_503_broker_unavailable": unavailable,
		"from_second": from.Sub(r.start).Seconds(), "to_second": to.Sub(r.start).Seconds(),
		"deadline_seconds": bootDispatchDeadline.Seconds(), "failures_before_the_window": before,
	})
	return timeouts, unavailable
}

func (r *bootRun) sidecarCPU(from, to time.Time) {
	pass, details := bootSidecarCPU(r.start, from, to, r.cpu.snapshot())
	r.condition("sidecar-cpu", pass, details)
}

type bootThrottling struct{ periods, throttled, throttledUsec int64 }

type bootCPURead struct {
	at   time.Time
	end  bool
	stat bootThrottling
	err  error
}

func bootCPUStat(content string) (bootThrottling, error) {
	figures := map[string]int64{}
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		switch fields[0] {
		case "nr_periods", "nr_throttled", "throttled_usec":
			value, err := strconv.ParseUint(fields[1], 10, 63)
			if err != nil {
				return bootThrottling{}, fmt.Errorf("cpu.stat's %s is %q, no count", fields[0], fields[1])
			}
			figures[fields[0]] = int64(value)
		}
	}
	for _, name := range []string{"nr_periods", "nr_throttled", "throttled_usec"} {
		if _, ok := figures[name]; !ok {
			return bootThrottling{}, fmt.Errorf("cpu.stat holds no %s", name)
		}
	}
	return bootThrottling{periods: figures["nr_periods"], throttled: figures["nr_throttled"], throttledUsec: figures["throttled_usec"]}, nil
}

func bootThrottlingGrowth(start, from time.Time, reads []bootCPURead) (first, last bootCPURead, growth bootThrottling, err error) {
	end := -1
	for i, read := range reads {
		if read.end {
			end = i
		}
	}
	if end < 0 {
		return first, last, growth, errors.New("it has no end read")
	}
	last = reads[end]
	if last.err != nil {
		return first, last, growth, fmt.Errorf("its end read failed: %w", last.err)
	}
	var previous *bootCPURead
	for i := range reads {
		read := &reads[i]
		if read.err != nil {
			continue
		}
		if previous != nil {
			var fell []string
			for _, counter := range []struct {
				name     string
				was, now int64
			}{{"nr_periods", previous.stat.periods, read.stat.periods}, {"nr_throttled", previous.stat.throttled, read.stat.throttled},
				{"throttled_usec", previous.stat.throttledUsec, read.stat.throttledUsec}} {
				if counter.now < counter.was {
					fell = append(fell, fmt.Sprintf("%s fell from %d to %d", counter.name, counter.was, counter.now))
				}
			}
			if len(fell) > 0 {
				return first, last, growth, fmt.Errorf("cpu.stat's %s between its reads at second %.3f and second %.3f",
					strings.Join(fell, " and "), previous.at.Sub(start).Seconds(), read.at.Sub(start).Seconds())
			}
		}
		previous = read
	}
	for _, read := range reads[:end] {
		if read.err == nil && !read.at.Before(from) && read.at.Before(last.at) {
			growth = bootThrottling{periods: last.stat.periods - read.stat.periods, throttled: last.stat.throttled - read.stat.throttled,
				throttledUsec: last.stat.throttledUsec - read.stat.throttledUsec}
			return read, last, growth, nil
		}
	}
	return first, last, growth, errors.New("it has no successful read from the window's start before its end read")
}

func bootSidecarCPU(start, from, to time.Time, sidecars [][]bootCPURead) (bool, map[string]any) {
	reads, failed, throttledSidecars := 0, 0, 0
	var sum bootThrottling
	readErrors, perSidecar := []string{}, []map[string]any{}
	pass := len(sidecars) > 0
	for i, sidecar := range sidecars {
		for _, read := range sidecar {
			reads++
			if read.err == nil {
				continue
			}
			failed++
			if len(readErrors) < 5 {
				readErrors = append(readErrors, fmt.Sprintf("sidecar %d at second %.3f: %v", i, read.at.Sub(start).Seconds(), read.err))
			}
		}
		entry := map[string]any{"index": i, "first_read_second": nil, "end_read_second": nil,
			"nr_periods_growth": nil, "nr_throttled_growth": nil, "throttled_usec_growth": nil}
		first, last, growth, err := bootThrottlingGrowth(start, from, sidecar)
		if err != nil {
			pass = false
			entry["no_growth"] = err.Error()
		} else {
			entry["first_read_second"], entry["end_read_second"] = first.at.Sub(start).Seconds(), last.at.Sub(start).Seconds()
			entry["nr_periods_growth"], entry["nr_throttled_growth"], entry["throttled_usec_growth"] = growth.periods, growth.throttled, growth.throttledUsec
			sum.periods += growth.periods
			sum.throttled += growth.throttled
			sum.throttledUsec += growth.throttledUsec
			if growth.throttled > 0 {
				throttledSidecars++
			}
		}
		perSidecar = append(perSidecar, entry)
	}
	details := map[string]any{
		"from_second": from.Sub(start).Seconds(), "to_second": to.Sub(start).Seconds(),
		"reads": reads, "failed_reads": failed, "sidecars": len(sidecars), "sidecars_throttled": throttledSidecars,
		"nr_periods_growth": nil, "nr_throttled_growth": nil, "throttled_usec_growth": nil,
		"per_sidecar": perSidecar, "read_errors": readErrors,
	}
	if pass {
		details["nr_periods_growth"], details["nr_throttled_growth"], details["throttled_usec_growth"] = sum.periods, sum.throttled, sum.throttledUsec
	}
	return pass && failed == 0, details
}

func (r *bootRun) evaluate(end time.Time) {
	r.alive()
	r.loadCondition(end, r.start.Add(time.Minute))
	from := r.start.Add(2 * time.Minute)
	r.availability(from, end)
	r.sidecarCPU(from, end)
	applied := r.applied()
	l := r.ledger()
	taken, registered, unmatched := r.join(l, applied)
	r.writeBounds(l, taken)
	r.trades(applied)
	r.rows(applied)
	r.accounting(l, registered, unmatched)
	r.refusals()
	r.saveFixture("final-fixture.json")
}

func (r *bootRun) stallControl() {
	r.at(30 * time.Second)
	r.diagnostics.setPhase("stall-active")
	r.infra.hop.stalling(true)
	r.at(90 * time.Second)
	end := time.Now()
	r.diagnostics.setPhase("load-stop")
	r.stopLoad()
	r.diagnostics.setPhase("evaluation")
	r.complete = true
	r.condition("timeline-complete", len(r.late) == 0, map[string]any{"case": r.scenario, "seconds": end.Sub(r.start).Seconds(), "late_steps": r.late})
	r.loadCondition(end, r.start.Add(30*time.Second))
	timeouts, unavailable := r.availability(r.start.Add(30*time.Second), end)
	held := 0
	for _, q := range r.traffic.snapshot() {
		if q.Phase == "received" && q.Operation == "introspection" && q.Held && q.DeadlineReached {
			held++
		}
	}
	r.condition("stall-observed", held > 0 && timeouts > 0 && unavailable > 0, map[string]any{
		"held_introspections_ended_at_their_deadline": held, "introspection_deadlines": timeouts, "dispatch_503_broker_unavailable": unavailable})
	r.alive()
}

func (r *bootRun) cancelControl() {
	t := r.t
	flying, endFlying := context.WithCancel(context.Background())
	defer endFlying()
	queuedClient, stopClient, endClient := r.registrar("queued"), r.registrar("stop-flight"), r.registrar("end-flight")
	stopRoles, endRoles, queuedStops := r.originals[:20], r.originals[20:40], r.originals[1700:1800]
	r.at(30 * time.Second)
	for _, role := range r.originals[:40] {
		r.infra.hop.fault(role.session, bootFault{mode: "outage"})
	}
	queuedRest := append(append([]*bootRole(nil), r.originals[40:1700]...), r.originals[1800:]...)
	pending := []*sync.WaitGroup{
		r.wave(context.Background(), queuedClient, "queued", queuedRest, bootNone, bootNone),
		r.wave(context.Background(), stopClient, "stop-flight", stopRoles, bootNone, bootNone),
		r.wave(flying, endClient, "end-flight", endRoles, bootNone, bootNone),
	}
	r.at(31 * time.Second)
	pending = append(pending, r.wave(context.Background(), queuedClient, "queued", queuedStops, bootNone, bootNone))
	r.at(40 * time.Second)
	arrived, release := make(chan string, 64), make(chan struct{})
	for _, role := range r.originals[:40] {
		r.infra.hop.fault(role.session, bootFault{mode: "hold", release: release, arrived: arrived})
	}
	held := map[string]bool{}
	for deadline := time.After(25 * time.Second); len(held) < 40; {
		select {
		case session := <-arrived:
			held[session] = true
		case <-deadline:
			t.Fatalf("setup: the hop held %d of the control's 40 retries", len(held))
		}
	}
	r.diagnostics.setPhase("cancel-stop")
	var stops sync.WaitGroup
	for _, role := range append(append([]*bootRole(nil), queuedStops...), stopRoles...) {
		stops.Add(1)
		go func() {
			defer stops.Done()
			r.stopRole(role)
		}()
	}
	endFlying()
	r.endProcess("end-flight")
	for _, role := range endRoles {
		role.mu.Lock()
		role.retired = true
		role.mu.Unlock()
	}
	testwait.Returns(t, "the stops of the roles to return while the hop holds their writes", stops.Wait)
	r.diagnostics.setPhase("cancel-release")
	close(release)
	for _, role := range r.originals[:40] {
		r.infra.hop.fault(role.session, bootFault{})
	}
	r.at(90 * time.Second)
	for _, wave := range pending {
		testwait.Returns(t, "a wave of Keep calls to return", wave.Wait)
	}
	end := time.Now()
	r.diagnostics.setPhase("load-stop")
	r.stopLoad()
	r.diagnostics.setPhase("evaluation")
	r.complete = true
	r.condition("timeline-complete", len(r.late) == 0, map[string]any{"case": r.scenario, "seconds": end.Sub(r.start).Seconds(), "late_steps": r.late})
	r.loadCondition(end, r.start.Add(30*time.Second))
	l := r.ledger()
	for _, want := range []struct {
		process, reason, stage string
		roles                  []*bootRole
	}{
		{"queued", "stopped", "queued", queuedStops},
		{"stop-flight", "stopped", "call", stopRoles},
		{"end-flight", "context ended", "call", endRoles},
	} {
		expected := map[*bootRole]bool{}
		for _, role := range want.roles {
			expected[role] = true
		}
		writes, registrations, elsewhere := 0, 0, 0
		r.mu.Lock()
		for _, e := range r.events {
			if e.keeper.process != want.process || e.Reason != want.reason || e.Stage != want.stage {
				continue
			}
			if !expected[e.keeper.role] {
				elsewhere++
				continue
			}
			switch e.Kind {
			case "cancelled":
				writes++
			case "registration-cancelled":
				registrations++
			}
		}
		r.mu.Unlock()
		r.condition("cancel-"+want.process, writes == len(want.roles) && registrations == len(want.roles) && elsewhere == 0, map[string]any{
			"roles_stopped": len(want.roles), "write_cancelled": writes, "registration_cancelled": registrations,
			"reason": want.reason, "stage": want.stage, "lines_of_other_roles": elsewhere})
	}
	_, registered, unmatched := r.join(l, r.applied())
	r.accounting(l, registered, unmatched)
	r.refusals()
	r.saveFixture("final-fixture.json")
}

func (r *bootRun) reportPassThrough502() {
	data, err := json.Marshal(r.proxyObserver.snapshot())
	if err != nil {
		r.t.Errorf("encode pass-through 502 data: %v", err)
		return
	}
	fmt.Printf("K9_DATA pass-through-502 %s\n", data)
}

func (r *bootRun) reportSidecarListen() {
	r.cpu.mu.Lock()
	details := bootSidecarListenData(r.start, r.cpu.netReads)
	r.cpu.mu.Unlock()
	data, err := json.Marshal(details)
	if err != nil {
		r.t.Errorf("encode sidecar listen data: %v", err)
		return
	}
	fmt.Printf("K9_DATA sidecar-listen %s\n", data)
}
