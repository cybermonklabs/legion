package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type labelScale struct{ projects, issues, sessions, roles, people int }

var identityValue = regexp.MustCompile(`(?i)\bLBL[A-Z]?(-[0-9]+)?\b|\blabels-session-[0-9]+\b|@example\.com|\blabels-role-[0-9]+\b|role:|notifications\.role\.`)

func TestNewSeriesLabelsAreBounded(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	small := newSeriesLabelSets(t, labelScale{projects: 1, issues: 3, sessions: 2, roles: 1, people: 1})
	large := newSeriesLabelSets(t, labelScale{projects: 3, issues: 9, sessions: 5, roles: 3, people: 3})
	if len(large) == 0 {
		t.Fatal("the larger run's /metrics declares no series of the server")
	}
	for name, sets := range large {
		why, undriven := undrivenSeries[name]
		switch {
		case len(sets) == 0 && undriven:
			t.Logf("%s has no sample here: %s", name, why)
		case len(sets) == 0:
			t.Errorf("the larger run's /metrics declares %s with no sample, and undrivenSeries gives no reason this run leaves it unsampled", name)
		case undriven:
			t.Logf("%s has a sample here, though undrivenSeries says: %s", name, why)
		}
	}
	for name := range undrivenSeries {
		if _, declared := large[name]; !declared {
			t.Errorf("undrivenSeries names %s, which the larger run's /metrics does not declare", name)
		}
	}
	t.Run("every registered database sampler series is covered", func(t *testing.T) {
		registry := metrics.New()
		store.NewDBSampler(nil, registry, store.DBSampleInterval, nil)
		for _, series := range registry.Series() {
			if _, covered := large[series.Name]; !covered {
				t.Errorf("the database sampler registers %s, but the larger run's /metrics does not declare it", series.Name)
			}
		}
	})
	for name := range small {
		if _, ok := large[name]; !ok {
			t.Errorf("%s is declared after the smaller run and not after the larger", name)
		}
	}
	for name := range large {
		if _, ok := schemaSeries[name]; ok {
			continue
		}
		if got, want := sortedKeys(large[name]), sortedKeys(small[name]); !slices.Equal(got, want) {
			t.Errorf("%s has %d label sets after the larger run and %d after the smaller; the larger run's that the smaller lacks: %v",
				name, len(got), len(want), without(got, want))
		}
	}
}

const (
	noCIMessage     = "no CI-lane message reaches the server's CI intake"
	noGitHubApp     = "the server has no GitHub App, so it sends GitHub no request"
	noListReadAhead = "no reader lists the events ahead of the order they commit in"
	noMeaningGraph  = "the server builds no meaning vector graph and runs no prewarm or repeat pass"
	noAgentRun      = "no agent run relays or replays a frame"
	noCSPReport     = "no page posts a CSP report"
	noBrokerToken   = "the server holds no broker-token verifier, so the gauge writes no sample"
)

var undrivenSeries = map[string]string{
	"envoy_dispatch_block_index_owed_seconds":   "every write here indexes its own version; the series carries no label (TestAWriteThatLeavesItsIndexWakesThePassThatCompletesIt)",
	"envoy_dispatch_ci_unread_undated_heads":    "the server has no GitHub App, so it runs no CI reconcile; the series carries no label (TestOldestUnreadHeadAgeIsServedByEveryProcess)",
	"envoy_dispatch_webhook_projection_seconds": "no GitHub message reaches the delivery intake; its event and projection labels are closed sets (TestAHeadAndACheckStatesWriteAreTimed)",

	"envoy_dispatch_advisory_lock_cancelled_total":       "no advisory lock take here ends its context before its batch is answered",
	"envoy_dispatch_agent_frame_relay_seconds":           noAgentRun,
	"envoy_dispatch_agent_replay_seconds":                noAgentRun,
	"envoy_dispatch_broker_token_cache_capacity":         noBrokerToken,
	"envoy_dispatch_broker_token_live_peak":              noBrokerToken,
	"envoy_dispatch_ci_intake_applied_total":             noCIMessage,
	"envoy_dispatch_ci_intake_apply_seconds":             noCIMessage,
	"envoy_dispatch_ci_intake_gap_messages_total":        noCIMessage,
	"envoy_dispatch_ci_intake_parked_total":              noCIMessage,
	"envoy_dispatch_ci_intake_refused_total":             noCIMessage,
	"envoy_dispatch_ci_intake_replayed_total":            noCIMessage,
	"envoy_dispatch_ci_intake_window_failures_total":     noCIMessage,
	"envoy_dispatch_ci_parked_retry_attempts":            noCIMessage,
	"envoy_dispatch_ci_repair_answers_total":             noCIMessage,
	"envoy_dispatch_csp_reports_refused_total":           noCSPReport,
	"envoy_dispatch_csp_reports_total":                   noCSPReport,
	"envoy_dispatch_delivery_accept_seconds":             "no GitHub webhook delivery reaches the server",
	"envoy_dispatch_file_replacements_unguarded_total":   "no document file is replaced",
	"envoy_dispatch_github_graphql_points_total":         noGitHubApp,
	"envoy_dispatch_github_graphql_pool_waits_total":     noGitHubApp,
	"envoy_dispatch_github_request_seconds":              noGitHubApp,
	"envoy_dispatch_github_requests_total":               noGitHubApp,
	"envoy_dispatch_legion_fence_checks_total":           "no request passes a Legion fence",
	"envoy_dispatch_legion_fence_raises_total":           "no request passes a Legion fence",
	"envoy_dispatch_list_gaps_dropped_total":             noListReadAhead,
	"envoy_dispatch_list_marks_ahead_total":              noListReadAhead,
	"envoy_dispatch_list_marks_ordered_total":            noListReadAhead,
	"envoy_dispatch_list_read_ahead_held_total":          noListReadAhead,
	"envoy_dispatch_list_read_ahead_statements_total":    noListReadAhead,
	"envoy_dispatch_list_read_ahead_timeouts_total":      noListReadAhead,
	"envoy_dispatch_list_read_ahead_turns_total":         noListReadAhead,
	"envoy_dispatch_list_rows_read_ahead_total":          noListReadAhead,
	"envoy_dispatch_meaning_graph_misses":                noMeaningGraph,
	"envoy_dispatch_meaning_prewarm_bytes_total":         noMeaningGraph,
	"envoy_dispatch_meaning_prewarm_passes_total":        noMeaningGraph,
	"envoy_dispatch_meaning_prewarm_read_seconds_total":  noMeaningGraph,
	"envoy_dispatch_meaning_vector_repeat_queue_rows":    noMeaningGraph,
	"envoy_dispatch_outbox_role_forwards_held_total":     "no role here has a holder, so no role forward waits on one",
	"envoy_dispatch_outbox_windows_total":                "the outbox hands no run of publishes to a JetStream fast batch",
	"envoy_dispatch_overload_refusals_total":             "no request is refused for overload",
	"envoy_dispatch_priorities_request_duration_seconds": "no request reads priorities",
	"envoy_dispatch_result_roles_named_total":            "no result write names a role",
	"envoy_dispatch_search_record_failures_total":        "no search is recorded, so none fails",
}

var schemaSeries = map[string]bool{
	store.DBTableBytesMetric: true,
	store.DBIndexBytesMetric: true,
}

func newSeriesLabelSets(t *testing.T, scale labelScale) map[string]map[string]bool {
	t.Helper()
	database := storetest.Open(t)
	cieventstest.ServeForTest(t, database.Pool)
	ctx := testwait.Context(t)
	for i := range scale.people {
		if _, err := database.Pool.Exec(ctx, `insert into people (email) values ($1) on conflict do nothing`, labelsPerson(i)); err != nil {
			t.Fatalf("seed a person: %v", err)
		}
	}
	for i := range scale.issues {
		if _, err := database.Pool.Exec(ctx, `
			insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at)
			values ($1, $2, $3, 'check_run', $2, '', 0, $4, 1, $2, now() - interval '13 hours')`,
			strings.ToLower(labelsProject(i%scale.projects))+"/labels", i+1, fmt.Sprintf("%040x", i+1), fmt.Sprintf("labels-receipt-%d", i)); err != nil {
			t.Fatalf("seed a set-aside CI receipt: %v", err)
		}
	}
	_, natsURL := testnats.Start(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL:     natsURL,
		SettleDelay: time.Hour,
		Env:         map[string]string{"DISPATCH_TEST_DB_SAMPLE_INTERVAL": "1s", "DISPATCH_TEST_DB_SIZE_INTERVAL": "1s"},
	})
	process.waitHealthy(t)
	for p := range scale.projects {
		project := labelsProject(p)
		process.call(t, http.MethodPost, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":"Labels %d"}`, project, p), http.StatusCreated)
	}
	var keys []string
	documents := make([]struct{ artifactID, login string }, scale.issues)
	for i := range scale.issues {
		person := labelsPerson(i % scale.people)
		created := process.send(t, http.MethodPost, "/api/v1/issues",
			censusBody(t, map[string]any{"project": labelsProject(i % scale.projects), "title": fmt.Sprintf("Labels %d", i), "spec": "before"}), asUser(person))
		if created.status != http.StatusCreated {
			t.Fatalf("create issue %d: %s", i, created)
		}
		key := createdKey(t, created.body)
		var issue struct {
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		if err := json.Unmarshal(created.body, &issue); err != nil || issue.PrimaryArtifactID == "" {
			t.Fatalf("create issue %d's primary document: %v: %s", i, err, created.body)
		}
		documents[i].artifactID, documents[i].login = issue.PrimaryArtifactID, person
		keys = append(keys, key)
		role := fmt.Sprintf("role:labels-role-%d", i%scale.roles)
		if routed := process.send(t, http.MethodPatch, "/api/v1/issues/"+key, censusBody(t, map[string]any{"route": role}), asUser(person)); routed.status != http.StatusOK {
			t.Fatalf("route %s to %s: %s", key, role, routed)
		}
		session := fmt.Sprintf("session:labels-session-%d", i%scale.sessions)
		if commented := process.send(t, http.MethodPost, "/api/v1/issues/"+key+"/comments",
			censusBody(t, map[string]any{"body": "Look.", "mentions": []map[string]string{{"target": session}, {"target": role}}}), asUser(person)); commented.status != http.StatusCreated {
			t.Fatalf("comment on %s: %s", key, commented)
		}
	}
	for i := range scale.sessions {
		key := keys[i%len(keys)]
		body := map[string]any{"body": "Done.", "actor": map[string]string{"kind": "session", "id": fmt.Sprintf("labels-session-%d", i)}}
		if commented := process.send(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", censusBody(t, body), agentBearer()); commented.status != http.StatusCreated {
			t.Fatalf("session %d's comment on %s: %s", i, key, commented)
		}
	}
	for i, document := range documents {
		editor := process.openEditorAs(t, document.login, document.artifactID, "before\n")
		defer editor.Close()
		if i == 0 {
			replaceText(t, editor, "before", "after")
		}
	}
	testwait.Eventually(t, "the edit's round trip on /metrics", func() bool {
		return metricSample(t, scrapeMetrics(t, process), `envoy_dispatch_room_round_trip_seconds_count{outcome="applied"}`) > 0
	})
	awaitDatabaseReads(t, process)
	awaitOutbox(t, ctx, process, database)
	text := scrapeMetrics(t, process)
	if got := metricSample(t, text, store.CIReceiptsSetAsideMetric); got != float64(scale.issues) {
		t.Errorf("%s = %v, want %d seeded receipts", store.CIReceiptsSetAsideMetric, got, scale.issues)
	}
	if got := metricSample(t, text, "envoy_dispatch_live_heap_bytes"); got <= 0 {
		t.Errorf("envoy_dispatch_live_heap_bytes = %v, want what the server's last collection found in use", got)
	}
	return scrapeNewSeries(t, text)
}

func awaitDatabaseReads(t *testing.T, process *dispatchProcess) {
	t.Helper()
	samples := []string{"\n" + store.DBSampledAtMetric + " ", "\n" + store.DBSizesReadAtMetric + " ", "\n" + store.CIReceiptsSetAsideMetric}
	testwait.Until(t, "the database sampler's, event-fed CI receipts' and size read's complete reads on /metrics", func() (string, bool) {
		answer, err := process.trySend(http.MethodGet, "/metrics", "", nil)
		if err != nil {
			return err.Error(), false
		}
		if answer.status != http.StatusOK {
			return fmt.Sprintf("GET /metrics answered %d", answer.status), false
		}
		text := "\n" + string(answer.body)
		for _, sample := range samples {
			if !strings.Contains(text, sample) {
				return "no sample like " + strings.TrimSpace(sample), false
			}
		}
		return "", true
	})
}

func awaitOutbox(t *testing.T, ctx context.Context, process *dispatchProcess, database *store.Store) {
	t.Helper()
	testwait.Until(t, "the outbox to have tried all it owes and /metrics to count it", func() (string, bool) {
		var written, published, untried int
		if err := database.Pool.QueryRow(ctx, `
			select count(*), count(published_at), count(*) filter (where published_at is null and next_attempt_at is null)
				+ (select count(*) from delivery_intents where state = 'pending' and attempt_count = 0)
			from event_delivery`).Scan(&written, &published, &untried); err != nil {
			return err.Error(), false
		}
		text := scrapeMetrics(t, process)
		var committed int
		for line := range strings.Lines(text) {
			if strings.HasPrefix(line, events.CommittedMetric+"{") {
				series, _, _ := strings.Cut(line, " ")
				committed += int(metricSample(t, text, series))
			}
		}
		sent := int(metricSample(t, text, outbox.EventsPublishedMetric))
		sampled := strings.Contains(text, "\n"+outbox.OldestUnsentMetric+" ") && strings.Contains(text, "\n"+outbox.UnsentReadAtMetric+" ")
		return fmt.Sprintf("%d events, %d published, %d events and deliveries not tried; /metrics counts %d committed and %d published, both reads of the unsent events sampled: %t",
				written, published, untried, committed, sent, sampled),
			untried == 0 && committed == written && sent == published && sampled
	})
}

func labelsPerson(i int) string { return fmt.Sprintf("labels-person-%d@example.com", i) }

func labelsProject(p int) string { return "LBL" + string(rune('A'+p)) }

func createdKey(t *testing.T, body []byte) string {
	t.Helper()
	key := regexp.MustCompile(`"key":"(LBL[A-Z]-[0-9]+)"`).FindSubmatch(body)
	if key == nil {
		t.Fatalf("the create answered no key: %s", body)
	}
	return string(key[1])
}

func scrapeNewSeries(t *testing.T, text string) map[string]map[string]bool {
	t.Helper()
	histograms := map[string]bool{}
	sets := map[string]map[string]bool{}
	for line := range strings.Lines(text) {
		fields := strings.Fields(line)
		if len(fields) != 4 || fields[0] != "#" || fields[1] != "TYPE" || !strings.HasPrefix(fields[2], "envoy_dispatch_") {
			continue
		}
		histograms[fields[2]] = fields[3] == "histogram"
		sets[fields[2]] = map[string]bool{}
	}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sample, labels := strings.Fields(line)[0], ""
		if open := strings.IndexByte(line, '{'); open >= 0 {
			sample, labels = line[:open], line[open+1:strings.LastIndexByte(line, '}')]
		}
		name, bucket := sample, false
		for _, suffix := range []string{"_bucket", "_sum", "_count"} {
			if base, found := strings.CutSuffix(sample, suffix); found && histograms[base] {
				name, bucket = base, suffix == "_bucket"
			}
		}
		if !strings.HasPrefix(name, "envoy_dispatch_") {
			continue
		}
		var keyed []string
		for _, pair := range splitLabels(labels) {
			key, quoted, _ := strings.Cut(pair, "=")
			value, err := strconv.Unquote(quoted)
			if err != nil {
				t.Errorf("%s: label %q does not unquote: %v", line, pair, err)
				continue
			}
			if key == "le" {
				if _, err := strconv.ParseFloat(value, 64); !bucket || err != nil {
					t.Errorf("%s carries le=%q, which only a histogram's bucket may, at a bound", line, value)
				}
				continue
			}
			if identityValue.MatchString(value) {
				t.Errorf("%s carries %s=%q, which names an identity of the data", line, key, value)
			}
			keyed = append(keyed, key+"="+quoted)
		}
		slices.Sort(keyed)
		if sets[name] == nil {
			sets[name] = map[string]bool{}
		}
		sets[name][strings.Join(keyed, ",")] = true
	}
	return sets
}

func splitLabels(text string) []string {
	var pairs []string
	start, quoted := 0, false
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case '"':
			quoted = !quoted
		case ',':
			if !quoted {
				pairs = append(pairs, text[start:i])
				start = i + 1
			}
		}
	}
	if start < len(text) {
		pairs = append(pairs, text[start:])
	}
	return pairs
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
