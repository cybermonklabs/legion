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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var newSeries = map[string]bool{
	outbox.UnsentMetric:             false,
	outbox.UnsentAgeMetric:          false,
	outbox.UnsentReadAtMetric:       false,
	outbox.UnsentReadFailuresMetric: false,
	outbox.RoundTripMetric:          true,

	"envoy_dispatch_outbox_oldest_unsent_seconds":  false,
	"envoy_dispatch_horizon_lag_seconds":           false,
	"envoy_dispatch_db_xid_next":                   false,
	"envoy_dispatch_db_xid_age":                    false,
	"envoy_dispatch_db_wal_bytes":                  false,
	"envoy_dispatch_db_sampled_at_seconds":         false,
	"envoy_dispatch_outbox_events_published_total": false,
	"envoy_dispatch_events_committed_total":        false,
	"envoy_dispatch_outbox_send_seconds":           true,
	"envoy_dispatch_room_round_trip_seconds":       true,
	"envoy_dispatch_rooms":                         false,
	"envoy_dispatch_sockets":                       false,
	"envoy_dispatch_document_editors":              false,
	"envoy_dispatch_room_resident_bytes":           false,
	"envoy_dispatch_room_charged_bytes":            false,
	"envoy_dispatch_live_heap_bytes":               false,
	"envoy_dispatch_room_append_queue_max_updates": false,
	"envoy_dispatch_room_sync_sends_total":         false,
	"envoy_dispatch_room_sync_drops_total":         false,
	"envoy_dispatch_room_bus_sends_total":          false,
	"envoy_dispatch_block_index_left_total":        false,
	"envoy_dispatch_block_index_owed_seconds":      true,
	"envoy_dispatch_room_bus_drops_total":          false,
	"envoy_dispatch_ci_oldest_unread_head_seconds": false,
	"envoy_dispatch_ci_unread_undated_heads":       false,
	"envoy_dispatch_ci_receipts_set_aside":         false,
	"envoy_dispatch_webhook_projection_seconds":    true,
	"envoy_dispatch_access_lines_total":            false,
	"envoy_dispatch_diagnostic_lines_total":        false,
	"envoy_dispatch_db_table_bytes":                false,
	"envoy_dispatch_db_index_bytes":                false,
	"envoy_dispatch_db_sizes_read_at_seconds":      false,
	"envoy_dispatch_github_snippet_wait_seconds":   true,
}

var newSeriesLabels = []string{"type", "destination", "kind", "channel", "event", "projection", "outcome", "result", "table", "index", "operation", "write", "reason", "actor"}

type labelScale struct{ projects, issues, sessions, roles, people int }

var identityValue = regexp.MustCompile(`(?i)\bLBL[A-Z]?(-[0-9]+)?\b|\blabels-session-[0-9]+\b|@example\.com|\blabels-role-[0-9]+\b|role:|notifications\.role\.`)

func TestNewSeriesLabelsAreBounded(t *testing.T) {
	t.Parallel()
	t.Run("every registered database sampler series is covered", func(t *testing.T) {
		registry := metrics.New()
		store.NewDBSampler(nil, registry, store.DBSampleInterval, nil)
		for _, series := range registry.Series() {
			if _, covered := newSeries[series.Name]; !covered {
				t.Errorf("the database sampler registers %s, but the bounded-label inventory does not cover it", series.Name)
			}
		}
	})
	dispatchSlots.reserve(t, 2)
	small := newSeriesLabelSets(t, labelScale{projects: 1, issues: 3, sessions: 2, roles: 1, people: 1})
	large := newSeriesLabelSets(t, labelScale{projects: 3, issues: 9, sessions: 5, roles: 3, people: 3})
	for name := range newSeries {
		if _, ok := large[name]; !ok {
			if why, ok := undrivenSeries[name]; ok {
				t.Logf("%s has no sample here: %s", name, why)
				continue
			}
			t.Errorf("the larger run's /metrics has no sample of %s", name)
			continue
		}
		if _, ok := schemaSeries[name]; ok {
			continue
		}
		if got, want := sortedKeys(large[name]), sortedKeys(small[name]); !slices.Equal(got, want) {
			t.Errorf("%s has %d label sets after the larger run and %d after the smaller; the larger run's that the smaller lacks: %v",
				name, len(got), len(want), without(got, want))
		}
	}
}

var undrivenSeries = map[string]string{
	"envoy_dispatch_block_index_owed_seconds":   "every write here indexes its own version; the series carries no label (TestAWriteThatLeavesItsIndexWakesThePassThatCompletesIt)",
	"envoy_dispatch_ci_unread_undated_heads":    "the server has no GitHub App, so it runs no CI reconcile; the series carries no label (TestOldestUnreadHeadAgeIsServedByEveryProcess)",
	"envoy_dispatch_webhook_projection_seconds": "no GitHub message reaches the delivery intake; its event and projection labels are closed sets (TestAHeadAndACheckStatesWriteAreTimed)",
}

var schemaSeries = map[string]bool{
	"envoy_dispatch_db_table_bytes": true,
	"envoy_dispatch_db_index_bytes": true,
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
	bounds := map[string]bool{"+Inf": true}
	for _, bound := range slices.Concat(metrics.DefaultBuckets, metrics.LimitBuckets, outboxSendBuckets) {
		bounds[strconv.FormatFloat(bound, 'g', -1, 64)] = true
	}
	sets := map[string]map[string]bool{}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sample, labels := strings.Fields(line)[0], ""
		if open := strings.IndexByte(line, '{'); open >= 0 {
			sample, labels = line[:open], line[open+1:strings.LastIndexByte(line, '}')]
		}
		name, histogram, bucket := sampleSeries(sample)
		if name == "" {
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
				if !histogram || !bucket || !bounds[value] {
					t.Errorf("%s carries le=%q, which only a histogram's bucket may, at one of its bounds", line, value)
				}
				continue
			}
			if !slices.Contains(newSeriesLabels, key) {
				t.Errorf("%s carries the label %q, which is not one of %v", line, key, newSeriesLabels)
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

func sampleSeries(sample string) (name string, histogram, bucket bool) {
	if isHistogram, ok := newSeries[sample]; ok {
		return sample, isHistogram, false
	}
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		base, found := strings.CutSuffix(sample, suffix)
		if isHistogram := newSeries[base]; found && isHistogram {
			return base, true, suffix == "_bucket"
		}
	}
	return "", false, false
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
