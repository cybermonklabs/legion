package api

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// nearCopyRecord is one line of the corpus: an issue, a query (a create to replay) or a pair.
type nearCopyRecord struct {
	number        int
	Record        string            `json:"record"`
	Key           string            `json:"key"`
	CreatedAt     time.Time         `json:"created_at"`
	StatusHistory []nearCopyStatus  `json:"status_history"`
	ParentHistory []nearCopyParent  `json:"parent_history"`
	TitleHistory  []nearCopyTitle   `json:"title_history"`
	Ancestors     []string          `json:"ancestors"`
	SpecVersions  []nearCopyVersion `json:"spec_versions"`
	Query         string            `json:"query"`
	Target        string            `json:"target"`
}

type nearCopyStatus struct {
	At     time.Time `json:"at"`
	Status string    `json:"status"`
}

type nearCopyParent struct {
	At     time.Time `json:"at"`
	Parent *string   `json:"parent"`
}

type nearCopyTitle struct {
	At    time.Time `json:"at"`
	Title string    `json:"title"`
}

type nearCopyVersion struct {
	Number    int       `json:"number"`
	CreatedAt time.Time `json:"created_at"`
	Markdown  string    `json:"markdown"`
}

type nearCopyCorpus struct {
	project string
	issues  map[string]nearCopyRecord
	queries []string
	pairs   []nearCopyRecord
}

func readNearCopyCorpus(path string) (nearCopyCorpus, error) {
	file, err := os.Open(path)
	if err != nil {
		return nearCopyCorpus{}, fmt.Errorf("open the near-copy corpus: %w", err)
	}
	defer file.Close()
	corpus := nearCopyCorpus{issues: map[string]nearCopyRecord{}}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for scanner.Scan() {
		var record nearCopyRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return nearCopyCorpus{}, fmt.Errorf("decode a near-copy corpus line: %w", err)
		}
		switch record.Record {
		case "issue":
			project, number, err := replayIssueKey(record.Key)
			if err != nil {
				return nearCopyCorpus{}, err
			}
			record.number = number
			corpus.issues[record.Key] = record
			corpus.project = project
		case "query":
			corpus.queries = append(corpus.queries, record.Key)
		case "pair":
			corpus.pairs = append(corpus.pairs, record)
		default:
			return nearCopyCorpus{}, fmt.Errorf("near-copy corpus record %q is none of issue, query or pair", record.Record)
		}
	}
	if err := scanner.Err(); err != nil {
		return nearCopyCorpus{}, fmt.Errorf("read the near-copy corpus: %w", err)
	}
	if len(corpus.issues) == 0 || len(corpus.queries) == 0 {
		return nearCopyCorpus{}, errors.New("the near-copy corpus holds no issue or no query")
	}
	for _, key := range corpus.queries {
		if _, exists := corpus.issues[key]; !exists {
			return nearCopyCorpus{}, fmt.Errorf("the near-copy corpus holds no issue for query %s", key)
		}
	}
	return corpus, nil
}

func (corpus nearCopyCorpus) firstSpec(key string) string {
	for _, version := range corpus.issues[key].SpecVersions {
		if version.Number == 1 {
			return version.Markdown
		}
	}
	return ""
}

func (corpus nearCopyCorpus) firstTitle(key string) string {
	if history := corpus.issues[key].TitleHistory; len(history) > 0 {
		return history[0].Title
	}
	return ""
}

// nearCopyEvent is one change the walk applies, in the project's own order.
type nearCopyEvent struct {
	at   time.Time
	key  string
	kind string // "create", "title", "status", "parent" or "spec"
	// what the change sets, by kind.
	title   string
	status  string
	parent  *string
	version nearCopyVersion
}

// nearCopyTimeline is every change the corpus holds, oldest first. A create carries the issue's
// title, status and parent as it was filed and its first spec version, so the walk inserts the
// issue whole and then applies only what changed after it.
func nearCopyTimeline(corpus nearCopyCorpus) []nearCopyEvent {
	events := make([]nearCopyEvent, 0, len(corpus.issues)*3)
	for key, issue := range corpus.issues {
		create := nearCopyEvent{at: issue.CreatedAt, key: key, kind: "create"}
		if len(issue.TitleHistory) > 0 {
			create.title = issue.TitleHistory[0].Title
		}
		if len(issue.StatusHistory) > 0 {
			create.status = issue.StatusHistory[0].Status
		}
		if len(issue.ParentHistory) > 0 {
			create.parent = issue.ParentHistory[0].Parent
		}
		events = append(events, create)
		for _, entry := range issue.TitleHistory[min(1, len(issue.TitleHistory)):] {
			events = append(events, nearCopyEvent{at: entry.At, key: key, kind: "title", title: entry.Title})
		}
		for _, entry := range issue.StatusHistory[min(1, len(issue.StatusHistory)):] {
			events = append(events, nearCopyEvent{at: entry.At, key: key, kind: "status", status: entry.Status})
		}
		for _, entry := range issue.ParentHistory[min(1, len(issue.ParentHistory)):] {
			events = append(events, nearCopyEvent{at: entry.At, key: key, kind: "parent", parent: entry.Parent})
		}
		for _, version := range issue.SpecVersions {
			if version.Number == 1 {
				continue
			}
			events = append(events, nearCopyEvent{at: version.CreatedAt, key: key, kind: "spec", version: version})
		}
	}
	slices.SortFunc(events, func(a, b nearCopyEvent) int {
		if order := a.at.Compare(b.at); order != 0 {
			return order
		}
		return strings.Compare(a.key, b.key)
	})
	return events
}

// nearCopyScore is what the gate answered for one replayed create, and how long it took. The
// time is what the gate costs on a project of this size, which is the other number this replay
// is run for.
type nearCopyScore struct {
	key            string
	candidate      string
	candidateTitle string
	score          float64
	shared         int
	answered       bool
	took           time.Duration
}

// nearCopyGateBound is the bound the replay runs the gate under. Production's is
// duplicateGateTimeout, which this replay must not be held to: it measures what the gate
// costs, and a read cut off at the bound measures nothing. The gate prices the words a cold
// project's statistics do not hold rather than probing for them (priceUnknownTerms), so no
// early create pays for probes, but the replay's own walk writes the project as it reads it,
// and a read here can take far longer than a warm server's. What the gate costs is reported
// rather than enforced, and the report says how many of the replay's reads production's own
// bound would have cut.
const nearCopyGateBound = time.Minute

// nearCopyMarkedDuplicates are the replayed creates the implementer read and marked real
// duplicates of the issue the gate named, on 2026-11-05 over the INFRA corpus. k4's 5% ceiling
// is of the creates that are not duplicates, so these are left out of it, and
// dispatch://INFRA-1160/artifact/near-copy-replay-md carries the reason for each. The four
// pairs the corpus names are marked by their own record and are not repeated here.
//
// Each is a create whose text restates an open issue's work, judged by reading both titles and
// both specs: an identical title (INFRA-782, INFRA-375, INFRA-452, INFRA-451, INFRA-756,
// INFRA-454, INFRA-453), or the same defect in other words (INFRA-806, INFRA-442, INFRA-757,
// INFRA-70).
var nearCopyMarkedDuplicates = []string{
	"INFRA-806", "INFRA-782", "INFRA-375", "INFRA-452", "INFRA-442",
	"INFRA-451", "INFRA-756", "INFRA-454", "INFRA-757", "INFRA-70", "INFRA-453",
}

// MeasureNearCopyReplay runs the near-copy gate against each create in a corpus from
// scripts/near-copy-replay.sh. Use the frozen corpus attached to dispatch://INFRA-1160 to
// reproduce the calibration. duplicateKeys adds confirmed duplicates to those already marked.
// databaseURL must name a PostgreSQL server on which the command can create a database.
func MeasureNearCopyReplay(ctx context.Context, out io.Writer, databaseURL, corpusPath string, duplicateKeys []string) (err error) {
	if corpusPath == "" {
		return errors.New("--corpus must name a file scripts/near-copy-replay.sh wrote")
	}
	corpus, err := readNearCopyCorpus(corpusPath)
	if err != nil {
		return err
	}
	marked := map[string]bool{}
	for _, pair := range corpus.pairs {
		marked[pair.Query] = true
	}
	for _, key := range nearCopyMarkedDuplicates {
		marked[key] = true
	}
	for _, key := range duplicateKeys {
		if key = strings.TrimSpace(key); key != "" {
			marked[key] = true
		}
	}

	fixture, err := openMeasurementFixture(ctx, databaseURL, nil, replayDocumentSettle)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, fixture.close()) }()
	database := fixture.database
	served := fixture.served
	output := corpusOutput{out: out}
	// The related-item check is not what is being measured, and it runs on every create: give it
	// an allowance already spent, so each create answers that it was not made and the replay pays
	// only for the gate.
	served.suggestionTimeout = -time.Nanosecond
	served.duplicateBound = nearCopyGateBound
	srv := &server{deps: served.deps, lifetime: ctx, duplicateBound: nearCopyGateBound}
	if err := createReplayProject(ctx, fixture.handler, corpus.project); err != nil {
		return err
	}

	queries := map[string]bool{}
	for _, key := range corpus.queries {
		queries[key] = true
	}
	scores := make([]nearCopyScore, 0, len(corpus.queries))
	present := map[string]bool{}
	started := time.Now()
	var refreshedAt time.Time
	refreshes := 0
	for _, event := range nearCopyTimeline(corpus) {
		// The statistics as a live server keeps them: rebuilt every SearchTermStatsInterval of
		// the corpus's own time, before the create that first passes the interval, so each
		// replayed create meets statistics no older than production's.
		if refreshedAt.IsZero() || event.at.Sub(refreshedAt) >= SearchTermStatsInterval {
			if err := refreshNearCopyStats(ctx, database, corpus.project); err != nil {
				return err
			}
			refreshedAt = event.at
			refreshes++
		}
		var eventErr error
		switch event.kind {
		case "create":
			if queries[event.key] {
				score, err := replayNearCopyGate(ctx, srv, corpus, event.key)
				if err != nil {
					return err
				}
				scores = append(scores, score)
			}
			eventErr = insertNearCopyIssue(ctx, database, fixture.handler, corpus, event, present)
			present[event.key] = true
		case "title":
			_, eventErr = database.Pool.Exec(ctx, `update issues set title = $2, updated_at = $3 where key = $1`,
				event.key, event.title, event.at)
		case "status":
			closedAt := any(nil)
			if event.status == "done" {
				closedAt = event.at
			}
			_, eventErr = database.Pool.Exec(ctx,
				`update issues set status = $2, closed_at = $3, updated_at = $4 where key = $1`,
				event.key, event.status, closedAt, event.at)
		case "parent":
			if event.parent == nil || present[*event.parent] {
				_, eventErr = database.Pool.Exec(ctx, `update issues set parent_key = $2 where key = $1`,
					event.key, event.parent)
			}
		case "spec":
			eventErr = insertNearCopySpec(ctx, database, event.key, event.version)
		}
		if eventErr != nil {
			return fmt.Errorf("replay %s for %s: %w", event.kind, event.key, eventErr)
		}
	}
	if err := refreshNearCopyStats(ctx, database, corpus.project); err != nil {
		return err
	}
	output.printf("replayed %d creates over %d issues in %v (term statistics refreshed %d times, every %v of replayed time)",
		len(scores), len(corpus.issues), time.Since(started).Round(time.Second), refreshes, SearchTermStatsInterval)

	if err := measureNearCopyGate(ctx, &output, srv, database, corpus); err != nil {
		return err
	}
	return reportNearCopyReplay(&output, corpusPath, corpus, scores, marked, refreshes)
}

// measureNearCopyGate times the gate on the loaded project, which holds the whole history the
// corpus carries and so is the production-like surface this measurement needs. It times the
// three parts the gate is made of beside the whole of it, for an ordinary text and for a very
// long spec, and prints the scoring statement's plan.
func measureNearCopyGate(
	ctx context.Context, out *corpusOutput, srv *server, database *store.Store, corpus nearCopyCorpus,
) error {
	const runs = 20
	// An ordinary text: the longest-specced create of the replay, and a very long one built from
	// the corpus's own words, as a 10,000-word spec would be.
	ordinary, longest := "", 0
	words := make([]string, 0, 16384)
	for key := range corpus.issues {
		spec := corpus.firstSpec(key)
		if len(spec) > longest {
			ordinary, longest = corpus.firstTitle(key)+"\n"+spec, len(spec)
		}
		if len(words) < 10000 {
			words = append(words, strings.Fields(spec)...)
		}
	}
	if len(words) > 10000 {
		words = words[:10000]
	}
	texts := map[string]string{"an ordinary text": ordinary, "a 10,000-word spec": strings.Join(words, " ")}
	// The gate drops every lexeme an issue key contributes before it scores, so the timings and
	// the plan below are of the parameters the gate really sends (nearCopyScoreTerms).
	keyLexemes, err := duplicateKeyLexemes(ctx, database.Pool, corpus.project)
	if err != nil {
		return fmt.Errorf("read the project's issue-key lexemes: %w", err)
	}

	for name, text := range texts {
		title, _, _ := strings.Cut(text, "\n")
		whole := make([]time.Duration, 0, runs)
		ancestors := make([]time.Duration, 0, runs)
		picks := make([]time.Duration, 0, runs)
		scoring := make([]time.Duration, 0, runs)
		for run := range runs + 1 {
			started := time.Now()
			if _, err := srv.readDuplicateCandidates(ctx, corpus.project, title, text, nil, nearCopyGateBound, duplicateNudgeScore); err != nil {
				return fmt.Errorf("the gate did not answer for %s: %w", name, err)
			}
			gate := time.Since(started)

			started = time.Now()
			if _, err := refs.IssueAncestors(ctx, database.Pool, corpus.queries[len(corpus.queries)-1]); err != nil {
				return fmt.Errorf("read the ancestors: %w", err)
			}
			ancestor := time.Since(started)

			started = time.Now()
			picked, err := srv.pickRelatedTerms(ctx, database.Pool, corpus.project, text, title, relatedExclusion{}, priceUnknownTerms)
			if err != nil {
				return fmt.Errorf("pick the terms for %s: %w", name, err)
			}
			pick := time.Since(started)

			lexemes, weights := nearCopyScoreTerms(picked, keyLexemes)
			started = time.Now()
			rows, err := database.Pool.Query(ctx, duplicateScoreQuery,
				corpus.project, lexemes, weights, []string{}, duplicateNudgeScore, title)
			if err != nil {
				return fmt.Errorf("score for %s: %w", name, err)
			}
			if _, err := scanDuplicateCandidates(rows); err != nil {
				return fmt.Errorf("read the scores for %s: %w", name, err)
			}
			score := time.Since(started)

			if run == 0 {
				continue // the first run warms the plans and the cache
			}
			whole = append(whole, gate)
			ancestors = append(ancestors, ancestor)
			picks = append(picks, pick)
			scoring = append(scoring, score)
		}
		for label, times := range map[string][]time.Duration{
			"the whole gate": whole, "the ancestor read": ancestors,
			"the term pick": picks, "the scoring statement": scoring,
		} {
			slices.Sort(times)
			out.printf("latency, %s, %s over %d runs: p50 %v, p95 %v, max %v", name, label, len(times),
				times[len(times)/2].Round(time.Millisecond),
				times[min(int(0.95*float64(len(times))), len(times)-1)].Round(time.Millisecond),
				times[len(times)-1].Round(time.Millisecond))
		}
	}

	title, _, _ := strings.Cut(ordinary, "\n")
	picked, err := srv.pickRelatedTerms(ctx, database.Pool, corpus.project, ordinary, title, relatedExclusion{}, priceUnknownTerms)
	if err != nil {
		return fmt.Errorf("pick the terms for the plan: %w", err)
	}
	lexemes, weights := nearCopyScoreTerms(picked, keyLexemes)
	plan, err := database.Pool.Query(ctx, "explain (analyze, buffers) "+duplicateScoreQuery,
		corpus.project, lexemes, weights, []string{}, duplicateNudgeScore, title)
	if err != nil {
		return fmt.Errorf("explain the scoring statement: %w", err)
	}
	defer plan.Close()
	for plan.Next() {
		var line string
		if err := plan.Scan(&line); err != nil {
			return fmt.Errorf("read the plan: %w", err)
		}
		out.printf("plan: %s", line)
	}
	if err := plan.Err(); err != nil {
		return fmt.Errorf("read the plan: %w", err)
	}
	return out.err
}

// replayNearCopyGate runs the real gate for one create, against the project as the walk has left
// it: the create's own issue is not inserted yet, so it is no competitor of its own text.
func replayNearCopyGate(ctx context.Context, srv *server, corpus nearCopyCorpus, key string) (nearCopyScore, error) {
	issue := corpus.issues[key]
	started := time.Now()
	// From zero, not from the gate's own floor: the replay must see the whole distribution to
	// report the rate at a bar below today's.
	candidates, err := srv.readDuplicateCandidates(ctx, corpus.project,
		corpus.firstTitle(key), corpus.firstSpec(key), issue.Ancestors, nearCopyGateBound, 0)
	score := nearCopyScore{key: key, answered: err == nil, took: time.Since(started)}
	if err != nil {
		// A read that runs past the bound is cut by statement_timeout, and the create goes in
		// with no check made: that is the gate's own behaviour, not a fault, and its share is
		// what the bound is judged on, so the replay counts it and goes on. Any other error is
		// the change's and fails the run.
		if ctx.Err() != nil || !nearCopyBoundHit(err) {
			return score, fmt.Errorf("the gate did not answer for %s: %w", key, err)
		}
		return score, nil
	}
	if len(candidates) > 0 {
		closest := candidates[0]
		score.candidate, score.score, score.shared = closest.Key, closest.Score, closest.SharedTerms
		score.candidateTitle = closest.Title
	}
	return score, nil
}

func refreshNearCopyStats(ctx context.Context, database *store.Store, project string) error {
	if _, err := refreshSearchTermStats(ctx, database.Pool, project); err != nil {
		return fmt.Errorf("refresh the term statistics: %w", err)
	}
	return nil
}

// insertNearCopyIssue creates the issue through the API, under its own key, then sets the
// columns the corpus holds and the API does not take: its creation time and the status it was
// filed in. The create is forced, so the gate never refuses one; its own gate run is the price
// of going through the real write path.
func insertNearCopyIssue(
	ctx context.Context, database *store.Store, handler http.Handler,
	corpus nearCopyCorpus, event nearCopyEvent, present map[string]bool,
) error {
	body := replayIssueInput{Project: corpus.project, Title: event.title, Spec: corpus.firstSpec(event.key), Force: true}
	// A parent the walk has not reached yet is left off: an event log that lost its issue.created
	// gives the parent a later update set, and the create would be refused for an issue that does
	// not exist. No read of the gate's is on issues.parent_key - the ancestors it leaves out come
	// from the corpus - so the link only has to be right where the history has it.
	if event.parent != nil && present[*event.parent] {
		body.Parent = event.parent
	}
	if err := createReplayIssue(ctx, database, handler, event.key, corpus.issues[event.key].number, body); err != nil {
		return err
	}
	closedAt := any(nil)
	if event.status == "done" {
		closedAt = event.at
	}
	_, err := database.Pool.Exec(ctx, `
		update issues set created_at = $2, updated_at = $2, status = $3, closed_at = $4 where key = $1
	`, event.key, event.at, event.status, closedAt)
	return err
}

// insertNearCopySpec adds one later version of an issue's primary document, as the server's own
// write does; the document_search trigger keeps the latest version's vector.
func insertNearCopySpec(ctx context.Context, database *store.Store, key string, version nearCopyVersion) error {
	_, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, created_at, doc_update_version)
		select a.id, $2, $3, (select authors from artifact_versions where artifact_id = a.id and number = 1), $4,
		       coalesce((select max(version) from doc_updates where artifact_id = a.id), 0)
		  from artifacts a
		 where a.issue_key = $1 and a.is_primary
		on conflict (artifact_id, number) do update set markdown = excluded.markdown
	`, key, version.Number, version.Markdown, version.CreatedAt)
	return err
}

// reportNearCopyReplay prints the report the pull request and the artifact carry, then holds the
// two bars in code to what it measured.
func reportNearCopyReplay(
	out *corpusOutput, corpusPath string, corpus nearCopyCorpus, scores []nearCopyScore, marked map[string]bool, refreshes int,
) error {
	// A create whose gate ran past its bound got no check at all, so it is no evidence of a bar:
	// it is counted and reported on its own, and the rates below are of the creates the gate
	// answered. Its share is what says whether the bound is set where the creates meet it.
	answered := scores[:0]
	boundHits := 0
	for _, score := range scores {
		if score.answered {
			answered = append(answered, score)
			continue
		}
		boundHits++
		out.printf("the bound: %s got no check; the gate's read took %v",
			score.key, score.took.Round(time.Millisecond))
	}
	out.printf("the bound (%v): %d of %d replayed creates got no check (%.2f%%)",
		nearCopyGateBound, boundHits, len(scores), 100*float64(boundHits)/float64(max(len(scores), 1)))
	scores = answered
	byKey := map[string]nearCopyScore{}
	took := make([]time.Duration, 0, len(scores))
	for _, score := range scores {
		byKey[score.key] = score
		took = append(took, score.took)
	}
	slices.Sort(took)
	if len(took) > 0 {
		at := func(share float64) time.Duration {
			return took[min(int(share*float64(len(took))), len(took)-1)]
		}
		out.printf("the gate's own time over %d answered creates: p50 %v, p95 %v, max %v",
			len(took), at(0.5).Round(time.Millisecond), at(0.95).Round(time.Millisecond),
			took[len(took)-1].Round(time.Millisecond))
		// The replay runs under a bound of its own, so these creates all answered. What a
		// reader needs is the share production's bound would have cut, since such a create
		// gets no check there: the reads at or past duplicateGateTimeout.
		overBound := 0
		for _, one := range took {
			if one >= duplicateGateTimeout {
				overBound++
			}
		}
		out.printf("production's bound (%v): %d of %d answered creates read that long or longer (%.2f%%), and would have got no check",
			duplicateGateTimeout, overBound, len(took), 100*float64(overBound)/float64(len(took)))
	}
	for _, pair := range corpus.pairs {
		score := byKey[pair.Query]
		verdict := "not refused"
		if score.score >= duplicateRefuseScore {
			verdict = "refused"
		}
		out.printf("named pair: %s against %s: closest %s at %.3f (%d shared terms), %s",
			pair.Query, pair.Target, score.candidate, score.score, score.shared, verdict)
	}

	buckets := make([]int, 21)
	for _, score := range scores {
		bucket := int(score.score * 20)
		buckets[min(max(bucket, 0), 20)]++
	}
	for bucket, count := range buckets {
		if count > 0 {
			out.printf("histogram: score in [%.2f, %.2f): %d creates", float64(bucket)/20, float64(bucket+1)/20, count)
		}
	}

	// Every create the gate would name, for the implementer to mark a duplicate or not. The
	// report artifact carries the markings, and every create not marked counts against the 5%
	// ceiling.
	named := make([]nearCopyScore, 0, len(scores))
	for _, score := range scores {
		if score.score >= duplicateNudgeScore {
			named = append(named, score)
		}
	}
	slices.SortFunc(named, func(a, b nearCopyScore) int { return cmp.Compare(b.score, a.score) })
	for _, score := range named {
		out.printf("named: %.3f %s %q -> %s %q (%d shared terms)",
			score.score, score.key, corpus.firstTitle(score.key), score.candidate, score.candidateTitle, score.shared)
	}

	rateAt := func(bar float64) (int, int) {
		refused, false_ := 0, 0
		for _, score := range scores {
			if score.score < bar {
				continue
			}
			refused++
			if !marked[score.key] {
				false_++
			}
		}
		return refused, false_
	}
	nudgedAt := func(nudge, refuse float64) int {
		nudged := 0
		for _, score := range scores {
			if score.score >= nudge && score.score < refuse {
				nudged++
			}
		}
		return nudged
	}
	total := len(scores)
	notDuplicates := 0
	for _, score := range scores {
		if !marked[score.key] {
			notDuplicates++
		}
	}
	for bar := 0.50; bar <= 0.96; bar += 0.05 {
		refused, false_ := rateAt(bar)
		out.printf("refuse bar %.2f: %d refused, %d of them not marked duplicates (%.2f%% of the %d creates not marked)",
			bar, refused, false_, 100*float64(false_)/float64(notDuplicates), notDuplicates)
	}
	for bar := 0.30; bar < duplicateRefuseScore+0.001; bar += 0.05 {
		nudged := nudgedAt(bar, duplicateRefuseScore)
		out.printf("nudge bar %.2f (refuse %.2f): %d nudged (%.2f%% of %d creates)",
			bar, duplicateRefuseScore, nudged, 100*float64(nudged)/float64(total), total)
	}
	out.printf("corpus: %s; creates replayed: %d; marked duplicates: %d; term statistics refreshed %d times, every %v of replayed time",
		corpusPath, total, len(marked), refreshes, SearchTermStatsInterval)
	out.printf("distortions a later reader must know: in a project with no term statistics the gate prices every "+
		"lexeme at document frequency 1, nothing being priced, and reads N as 0, since it prices rather than probes; "+
		"document frequency is counted per project while the index scan is not; every lexeme an issue key "+
		"contributes is dropped; the picker keeps at most %d terms, spends at most %d document frequency, "+
		"and drops a term in more than a tenth of the project or under %d items; a text left with fewer "+
		"than %d terms, or holding no more lexemes than that, is scored by no share at all - it refuses "+
		"only an open issue whose title and spec hold the same lexemes, which the report counts at 1.000; "+
		"the scoring statement leaves out a candidate when both titles name issue keys and the new title "+
		"names neither the candidate's key nor any key its title names (duplicateNamesAnotherIssue). "+
		"A change to any of those invalidates this calibration.",
		relatedTermLimit, relatedMatchBudget, relatedCommonFloor, duplicateMinTerms)

	var problems []error
	for _, pair := range corpus.pairs {
		if byKey[pair.Query].score < duplicateRefuseScore {
			problems = append(problems, fmt.Errorf("the named pair %s against %s scores %.3f, under the refuse bar %.2f",
				pair.Query, pair.Target, byKey[pair.Query].score, duplicateRefuseScore))
		}
	}
	_, falseRefusals := rateAt(duplicateRefuseScore)
	if share := float64(falseRefusals) / float64(notDuplicates); share > 0.05 {
		problems = append(problems, fmt.Errorf("the refuse bar %.2f refuses %.2f%% of the creates not marked duplicates, over the 5%% ceiling",
			duplicateRefuseScore, 100*share))
	}
	if share := float64(nudgedAt(duplicateNudgeScore, duplicateRefuseScore)) / float64(total); share > 0.15 {
		problems = append(problems, fmt.Errorf("the nudge bar %.2f nudges %.2f%% of the creates, over the 15%% ceiling",
			duplicateNudgeScore, 100*share))
	}
	return errors.Join(out.err, errors.Join(problems...))
}
