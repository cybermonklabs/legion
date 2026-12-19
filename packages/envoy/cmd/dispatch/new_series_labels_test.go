package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// newSeries is every series of the server's /metrics that the instruments of README's "The
// server's series" add, by name, with whether it is a histogram, whose samples carry `le`.
var newSeries = map[string]bool{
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
	"envoy_dispatch_room_append_queue_max_updates": false,
	"envoy_dispatch_room_sync_sends_total":         false,
	"envoy_dispatch_ci_oldest_unread_head_seconds": false,
	"envoy_dispatch_ci_unread_undated_heads":       false,
	"envoy_dispatch_db_pool_connections":           false,
	"envoy_dispatch_webhook_projection_seconds":    true,
	"envoy_dispatch_db_statement_seconds":          true,
	"envoy_dispatch_access_lines_total":            false,
	"envoy_dispatch_db_table_bytes":                false,
	"envoy_dispatch_db_index_bytes":                false,
	"envoy_dispatch_db_sizes_read_at_seconds":      false,
}

// newSeriesLabels is every label key a new series may carry, but `le` on a histogram's buckets.
var newSeriesLabels = []string{"type", "destination", "module", "statement", "kind", "channel", "pool", "state", "event", "projection", "outcome", "table", "index"}

// labelScale is how many of each kind of identity one run of the labels scenario writes with.
type labelScale struct{ projects, issues, sessions, roles, people int }

// identityValue matches a label value that names an identity the scenario wrote with: a project
// key, an issue key, a session id, an email or a role's route or topic.
var identityValue = regexp.MustCompile(`(?i)\bLBL[A-Z]?(-[0-9]+)?\b|\blabels-session-[0-9]+\b|@example\.com|\blabels-role-[0-9]+\b|role:|notifications\.role\.`)

// The series of newSeries carry the same label sets whether a server's data holds 1 project,
// 3 issues, 2 sessions, 1 role and 1 person or 3, 9, 5, 3 and 3, each label key is one of
// newSeriesLabels (and `le` only on a histogram's buckets, each a bound the registry writes), and no
// label value names a project, an issue, a session, a person or a role. A label that took a value
// from the data would give the larger run more label sets, or a value that names one of them.
// The statement timer's label sets are left out of the count: they grow with the code paths a run
// reaches, its background loops' included, and the longer run reaches more;
// TestStatementNamesDoNotGrowWithTheData proves that one statement keeps one name whatever the data.
// So are the size series' (schemaSeries).
func TestNewSeriesLabelsAreBounded(t *testing.T) {
	t.Parallel()
	// The smaller run's process still runs when the larger run starts its own.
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
		if name == "envoy_dispatch_db_statement_seconds" {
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

// undrivenSeries are the new series the labels scenario cannot give a sample, each with why and
// the test that reads its labels instead. Every other series must have one.
var undrivenSeries = map[string]string{
	"envoy_dispatch_ci_oldest_unread_head_seconds": "the server has no GitHub App, so it runs no CI reconcile; the series carries no label (TestOldestUnreadHeadAgeIsServedByEveryProcess)",
	"envoy_dispatch_ci_unread_undated_heads":       "the server has no GitHub App, so it runs no CI reconcile; the series carries no label (TestOldestUnreadHeadAgeIsServedByEveryProcess)",
	"envoy_dispatch_webhook_projection_seconds":    "no GitHub message reaches the delivery intake; its event and projection labels are closed sets (TestEveryWebhookProjectionWriteIsTimed)",
	"envoy_dispatch_room_round_trip_seconds":       "no document socket sends an update; its outcome label is applied or refused (TestRoomRoundTripEndsWhenTheEditorIsAnswered)",
}

// schemaSeries are the series whose labels name the schema's tables and indexes. An index the
// server builds in the background, a project's partition and _hnsw graph at the index pass a minute
// after the project or a search index at the start, can be in one run's scrape and not yet in the
// other's, so the two runs' label sets are not compared; their keys and values are checked as every
// series' are, and TestTheServerServesTheSizeOfEachTableAndIndex compares them with pg_class,
// partitions included.
var schemaSeries = map[string]bool{
	"envoy_dispatch_db_table_bytes": true,
	"envoy_dispatch_db_index_bytes": true,
}

// newSeriesLabelSets runs the labels scenario at scale on a server of its own and answers, for each
// new series, the label sets /metrics serves of it, each written `k="v",...` in key order; it fails
// the test for a label key outside newSeriesLabels, an `le` off a histogram's buckets or not one of
// the registry's bounds, and a value that names an identity.
func newSeriesLabelSets(t *testing.T, scale labelScale) map[string]map[string]bool {
	t.Helper()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	for i := range scale.people {
		if _, err := database.Pool.Exec(ctx, `insert into people (email) values ($1) on conflict do nothing`, labelsPerson(i)); err != nil {
			t.Fatalf("seed a person: %v", err)
		}
	}
	_, natsURL := testnats.Start(t)
	// Reads each second, so a first read of the sampler or of the sizes that fails is read again
	// before awaitDatabaseReads gives up, not a minute or a day later.
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL,
		Env:     map[string]string{"DISPATCH_TEST_DB_SAMPLE_INTERVAL": "1s", "DISPATCH_TEST_DB_SIZE_INTERVAL": "1s"},
	})
	process.waitHealthy(t)
	for p := range scale.projects {
		project := labelsProject(p)
		process.call(t, http.MethodPost, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":"Labels %d"}`, project, p), http.StatusCreated)
	}
	var keys []string
	for i := range scale.issues {
		person := labelsPerson(i % scale.people)
		created := process.send(t, http.MethodPost, "/api/v1/issues",
			censusBody(t, map[string]any{"project": labelsProject(i % scale.projects), "title": fmt.Sprintf("Labels %d", i), "spec": "before"}), asUser(person))
		if created.status != http.StatusCreated {
			t.Fatalf("create issue %d: %s", i, created)
		}
		key := createdKey(t, created.body)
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
	awaitDatabaseReads(t, process)
	return scrapeNewSeries(t, ctx, process.url("/metrics"))
}

// awaitDatabaseReads waits until process's /metrics serves the complete-read time of the database
// sampler and of the size read (store.DBSampledAtMetric, store.DBSizesReadAtMetric), so each
// reader's series are served: the first complete read can land after the scenario has ended,
// which would leave the series out of one run's label sets and not the other's.
func awaitDatabaseReads(t *testing.T, process *dispatchProcess) {
	t.Helper()
	samples := []string{"\n" + store.DBSampledAtMetric + " ", "\n" + store.DBSizesReadAtMetric + " "}
	testwait.Until(t, "the database sampler's and the size read's complete reads on /metrics", func() (string, bool) {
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

// labelsPerson is the email of the scenario's i-th person.
func labelsPerson(i int) string { return fmt.Sprintf("labels-person-%d@example.com", i) }

// labelsProject is the key of the scenario's p-th project.
func labelsProject(p int) string { return "LBL" + string(rune('A'+p)) }

// createdKey is the key of the issue a create answered.
func createdKey(t *testing.T, body []byte) string {
	t.Helper()
	key := regexp.MustCompile(`"key":"(LBL[A-Z]-[0-9]+)"`).FindSubmatch(body)
	if key == nil {
		t.Fatalf("the create answered no key: %s", body)
	}
	return string(key[1])
}

// scrapeNewSeries reads /metrics at url and answers the label sets of each new series.
func scrapeNewSeries(t *testing.T, ctx context.Context, url string) map[string]map[string]bool {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer response.Body.Close()
	text, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics: %d %v", response.StatusCode, err)
	}
	bounds := map[string]bool{"+Inf": true}
	for _, bound := range slices.Concat(metrics.DefaultBuckets, metrics.LimitBuckets) {
		bounds[strconv.FormatFloat(bound, 'g', -1, 64)] = true
	}
	sets := map[string]map[string]bool{}
	for line := range strings.Lines(string(text)) {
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

// sampleSeries answers the new series a sample name belongs to, "" for none, whether that series
// is a histogram, and whether the sample is one of its buckets.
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

// splitLabels splits a sample's label text at each comma outside a quoted value.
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

// without is the members of got that want lacks.
func without(got, want []string) []string {
	var extra []string
	for _, member := range got {
		if !slices.Contains(want, member) {
			extra = append(extra, member)
		}
	}
	return extra
}
