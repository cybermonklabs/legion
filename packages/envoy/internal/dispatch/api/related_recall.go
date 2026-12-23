package api

import (
	"bufio"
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

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// recallRecord is one line of the corpus file: an issue (record "issue") or a pair of issues, one
// closed into the other (record "pair"). Times are the server's.
type recallRecord struct {
	Record    string    `json:"record"`
	Key       string    `json:"key"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	number    int
	// Status and ClosedAt are the issue as the server holds it now. A done issue is loaded done,
	// so the open-first order the check applies is the order a reader of that server would see,
	// and R1's count, which is of pairs whose target is open, can leave the rest out.
	Status   string     `json:"status"`
	ClosedAt *time.Time `json:"closed_at"`
	Spec     string     `json:"spec"`
	// SpecVersions holds the versions a pair needs besides the latest: a query's first, a
	// target's as of each of its queries' filing.
	SpecVersions []struct {
		Number    int       `json:"number"`
		CreatedAt time.Time `json:"created_at"`
		Markdown  string    `json:"markdown"`
	} `json:"spec_versions"`
	// TitleVersions is a pair's issue's titles over time, present only when it changed.
	TitleVersions []struct {
		CreatedAt time.Time `json:"created_at"`
		Title     string    `json:"title"`
	} `json:"title_versions"`

	// Closed is the done issue whose close reason names Survivor, in Wording ("duplicate of",
	// "folded into" and the rest). Query is the later-filed of the two, searched with as it was
	// filed, and Target the earlier, the issue the check should list: Direction is "forward"
	// when Query is Closed, "reversed" when it is Survivor.
	Closed         string    `json:"closed"`
	Survivor       string    `json:"survivor"`
	Wording        string    `json:"wording"`
	Direction      string    `json:"direction"`
	Query          string    `json:"query"`
	Target         string    `json:"target"`
	QueryCreatedAt time.Time `json:"query_created_at"`
}

type recallCorpus struct {
	project string
	issues  map[string]recallRecord
	pairs   []recallRecord
	keys    []string // issue keys in numeric order
}

func readRecallCorpus(path string) (recallCorpus, error) {
	file, err := os.Open(path)
	if err != nil {
		return recallCorpus{}, fmt.Errorf("open the recall corpus: %w", err)
	}
	defer file.Close()
	corpus := recallCorpus{issues: map[string]recallRecord{}}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for scanner.Scan() {
		var record recallRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return recallCorpus{}, fmt.Errorf("decode a recall corpus line: %w", err)
		}
		switch record.Record {
		case "issue":
			project, number, err := replayIssueKey(record.Key)
			if err != nil {
				return recallCorpus{}, err
			}
			corpus.project = project
			record.number = number
			corpus.issues[record.Key] = record
		case "pair":
			corpus.pairs = append(corpus.pairs, record)
		default:
			return recallCorpus{}, fmt.Errorf("recall corpus record %q is neither an issue nor a pair", record.Record)
		}
	}
	if err := scanner.Err(); err != nil {
		return recallCorpus{}, fmt.Errorf("read the recall corpus: %w", err)
	}
	if len(corpus.issues) == 0 {
		return recallCorpus{}, errors.New("the recall corpus holds no issue")
	}
	corpus.keys = make([]string, 0, len(corpus.issues))
	for key := range corpus.issues {
		corpus.keys = append(corpus.keys, key)
	}
	slices.SortFunc(corpus.keys, func(a, b string) int { return corpus.issues[a].number - corpus.issues[b].number })
	return corpus, nil
}

// specAt is the issue's spec as it stood at the given time: the latest copied version created by
// then, or none.
func (corpus recallCorpus) specAt(key string, at time.Time) string {
	spec := ""
	for _, version := range corpus.issues[key].SpecVersions {
		if !version.CreatedAt.After(at) {
			spec = version.Markdown
		}
	}
	return spec
}

// titleAt is the issue's title as it stood at the given time; an issue whose title never changed
// has its title.
func (corpus recallCorpus) titleAt(key string, at time.Time) string {
	issue := corpus.issues[key]
	title := issue.Title
	for index, version := range issue.TitleVersions {
		if index == 0 || !version.CreatedAt.After(at) {
			title = version.Title
		}
	}
	return title
}

// queryTitle is a pair's query's title at its filing, the part of queryText the check reads
// surfaces from.
func (corpus recallCorpus) queryTitle(pair recallRecord) string {
	return corpus.titleAt(pair.Query, corpus.issues[pair.Query].CreatedAt)
}

// queryText is the text the check reads for a pair's query at its filing: its title and its first
// spec version, as an issue create joins them.
func (corpus recallCorpus) queryText(pair recallRecord) string {
	first := ""
	for _, version := range corpus.issues[pair.Query].SpecVersions {
		if version.Number == 1 {
			first = version.Markdown
		}
	}
	return corpus.queryTitle(pair) + "\n" + first
}

// loadRecallCorpus creates the corpus's project and issues in a fresh database under their own
// keys (a text naming an issue key matches that issue, as on the server it came from), each with
// its latest title and spec and its server's creation and update times, and each done issue
// closed as the server holds it, so a target that is done ranks where a reader would find it.
// loadOpen imports every issue open for a comparison against a replay that ignores close times.
func loadRecallCorpus(ctx context.Context, out *corpusOutput, database *store.Store, handler http.Handler, corpus recallCorpus, loadOpen bool) (time.Duration, error) {
	if err := createReplayProject(ctx, handler, corpus.project); err != nil {
		return 0, err
	}

	for _, key := range corpus.keys {
		issue := corpus.issues[key]
		if err := createReplayIssue(ctx, database, handler, key, issue.number, replayIssueInput{
			Project: corpus.project, Title: issue.Title, Spec: issue.Spec, Force: true,
		}); err != nil {
			return 0, err
		}
		if _, err := database.Pool.Exec(ctx, `update issues set created_at = $2, updated_at = $3 where key = $1`,
			key, issue.CreatedAt, issue.UpdatedAt); err != nil {
			return 0, fmt.Errorf("date %s: %w", key, err)
		}
		if issue.Status == "done" && !loadOpen {
			closedAt := issue.UpdatedAt
			if issue.ClosedAt != nil {
				closedAt = *issue.ClosedAt
			}
			if _, err := database.Pool.Exec(ctx, `
				update issues set status = 'done', closed_at = $2 where key = $1
			`, key, closedAt); err != nil {
				return 0, fmt.Errorf("close %s: %w", key, err)
			}
		}
	}

	started := time.Now()
	refresh, err := refreshSearchTermStats(ctx, database.Pool, corpus.project)
	if err != nil {
		return 0, fmt.Errorf("refresh the term statistics: %w", err)
	}
	refreshed := time.Since(started)
	out.printf("loaded %d issues (%d searchable items); refresh took %v", len(corpus.keys), refresh.Items, refreshed)
	return refreshed, out.err
}

// recallStagePair sets the database as it stood when a pair's query was filed, as far as the
// check reads it, and answers what puts it back as loadRecallCorpus left it. The target takes its
// title and spec as of that filing, so an issue that is the target of several queries filed at
// different times holds, for each, its text at that query's filing. The query is taken out of
// the search, its issue's and its spec's vectors emptied: it is not a competitor of its own text.
// Every other issue stays as it is now. The term statistics are refreshed after, as each pair's
// picker would have read them over that state.
func recallStagePair(ctx context.Context, database *store.Store, corpus recallCorpus, pair recallRecord) (restore func() error, err error) {
	exec := func(what, statement string, arguments ...any) error {
		if _, err := database.Pool.Exec(ctx, statement, arguments...); err != nil {
			return fmt.Errorf("%s for %s: %w", what, pair.Query, err)
		}
		return nil
	}
	var title, artifactID, markdown string
	var number int
	if err := database.Pool.QueryRow(ctx, `
		select i.title, v.artifact_id::text, v.number, v.markdown
		  from issues i
		  join artifacts a on a.issue_key = i.key and a.is_primary
		  join lateral (select artifact_id, number, markdown from artifact_versions
		                 where artifact_id = a.id order by number desc limit 1) v on true
		 where i.key = $1`, pair.Target).Scan(&title, &artifactID, &number, &markdown); err != nil {
		return nil, fmt.Errorf("read %s's title and spec: %w", pair.Target, err)
	}
	const setTitle = `update issues set title = $2 where key = $1`
	const setSpec = `update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2`
	if err := exec("set the target's title", setTitle, pair.Target, corpus.titleAt(pair.Target, pair.QueryCreatedAt)); err != nil {
		return nil, err
	}
	if err := exec("set the target's spec", setSpec, artifactID, number, corpus.specAt(pair.Target, pair.QueryCreatedAt)); err != nil {
		return nil, err
	}
	// The search triggers fill a vector only when its title or markdown is written, so an emptied
	// vector stays empty until restore writes them back unchanged.
	if err := exec("empty the query's issue vector", `update issues set search = ''::tsvector where key = $1`, pair.Query); err != nil {
		return nil, err
	}
	if err := exec("empty the query's spec vectors", `
		update artifact_versions v set search = ''::tsvector
		  from artifacts a where a.id = v.artifact_id and a.issue_key = $1 and a.is_primary`, pair.Query); err != nil {
		return nil, err
	}
	if _, err := refreshSearchTermStats(ctx, database.Pool, corpus.project); err != nil {
		return nil, fmt.Errorf("refresh the term statistics for %s: %w", pair.Query, err)
	}
	return func() error {
		if err := exec("restore the target's title", setTitle, pair.Target, title); err != nil {
			return err
		}
		if err := exec("restore the target's spec", setSpec, artifactID, number, markdown); err != nil {
			return err
		}
		if err := exec("refill the query's issue vector", `update issues set title = title where key = $1`, pair.Query); err != nil {
			return err
		}
		return exec("refill the query's spec vectors", `
			update artifact_versions v set markdown = v.markdown
			  from artifacts a where a.id = v.artifact_id and a.issue_key = $1 and a.is_primary`, pair.Query)
	}, nil
}

// recallOldQuery is the check's query before this rebuild, suggestionQuery as it stood at 08c345f7,
// kept here only to measure the new keyword search against: up to 40 distinct words of the text
// joined with OR for websearch_to_tsquery.
func recallOldQuery(text string) string {
	const wordLimit = 40
	seen := map[string]bool{}
	terms := make([]string, 0, wordLimit)
	for _, word := range strings.Fields(text) {
		word = strings.ToLower(strings.Trim(word, ".,!?;:\"'()[]{}*_`"))
		if word == "" || word == "or" || word == "and" || seen[word] {
			continue
		}
		seen[word] = true
		terms = append(terms, word)
		if len(terms) >= wordLimit {
			break
		}
	}
	return strings.Join(terms, " OR ")
}

// recallOldSearch runs the old 40-word query after the preparation the search route makes.
// The replay does not run a search-items worker: the issues it writes and the vectors
// recallStagePair empties reach search_items through prepareSearchOfThePresent's queue drain.
func recallOldSearch(ctx context.Context, srv *server, project, text string) ([]displaymodel.SearchResult, error) {
	if recallOldQuery(text) == "" {
		return nil, nil
	}
	if _, err := srv.prepareSearchOfThePresent(ctx); err != nil {
		return nil, err
	}
	return recallOldKeywordSearch(ctx, srv, project, text)
}

// recallOldKeywordSearch is the old query's search with no preparation: nothing for a text with no
// word or a query of stopwords alone, else search's own keyword search (runKeywordSearch) under
// the normal statement bound. It ranks by BM25 over search_items, which the database measured must
// hold filled, not by the weighted statement runFusedSearch ran. It bypasses the route that
// would normally put the viewer in the request context.
func recallOldKeywordSearch(ctx context.Context, srv *server, project, text string) ([]displaymodel.SearchResult, error) {
	query := recallOldQuery(text)
	if query == "" {
		return nil, nil
	}
	var nodes int
	if err := srv.deps.Store.Pool.QueryRow(ctx, "select numnode(websearch_to_tsquery('english', $1))", query).Scan(&nodes); err != nil {
		return nil, err
	}
	if nodes == 0 {
		return nil, nil
	}
	viewer := *model.ServerViewer
	response, err := srv.runKeywordSearch(withHeldViewer(ctx, viewer), searchParameters{text: query, project: project, limit: suggestionSearchDepth, viewer: viewer}, searchStatementBound)
	return response.Results, err
}

// recallPick is the check's term selection (runRelatedCheck's stage 1): the text's rarest words.
func recallPick(ctx context.Context, srv *server, project, text, title, exclude string) (relatedTerms, error) {
	return srv.pickRelatedTerms(ctx, srv.deps.Store.Pool, project, text, title, relatedExclusion{issueKey: exclude}, probeUnknownTerms)
}

// recallNewSearch runs the check's keyword statement (relatedKeywordQuery) over the picked
// terms, leaving nothing out, since the rank of every item is what is measured; nothing when no
// term was picked.
func recallNewSearch(ctx context.Context, srv *server, project string, picked relatedTerms) ([]displaymodel.SearchResult, error) {
	if picked.NoLexemes || len(picked.Terms) == 0 {
		return nil, nil
	}
	response, err := srv.relatedSearch(ctx, srv.deps.Store.Pool, relatedKeywordStatement, project, *model.ServerViewer, picked, nil, false)
	return response.Results, err
}

// recallRank is the 1-based position of the target's first item (the issue, its spec or anything
// else it owns) among the search's results, before any post-processing, or 0.
func recallRank(results []displaymodel.SearchResult, target string) int {
	for index, result := range results {
		if ownedByIssue(result, target) {
			return index + 1
		}
	}
	return 0
}

// recallItem is one of the check's related items as the harness reports it: the owner it fills
// a place for (an issue's key, or a project document's id) and the kind of item that was
// matched. R1 is about which kinds take the three places, so the kind is recorded beside the
// owner rather than thrown away.
type recallItem struct {
	owner string
	kind  string
}

func (item recallItem) String() string { return item.owner + "(" + item.kind + ")" }

// recallListed is the check's related items for results, in order. Every query's results go
// through the check's own post-processing (fillRelatedItems): the query's own items left out,
// one item per owner, open issues first, then other items on open owners, then everything a
// done issue owns, and the best three of those.
func recallListed(ctx context.Context, srv *server, project, query string, results []displaymodel.SearchResult) []recallItem {
	suggestions := &displaymodel.Suggestions{}
	srv.fillRelatedItems(ctx, relatedInput{project: project, source: suggestionSource{kind: "issue", issueKey: query}}, results, suggestions)
	listed := make([]recallItem, 0, len(suggestions.Related))
	for _, item := range suggestions.Related {
		owner := item.Owner.ArtifactID
		if key := suggestedIssueKey(item); key != nil {
			owner = *key
		}
		listed = append(listed, recallItem{owner: owner, kind: item.Kind})
	}
	return listed
}

// MeasureRelatedRecall compares the old 40-word OR query with the related-item check's keyword
// query. For each pair it searches with the later issue's text at filing and reports where each
// query ranks the earlier issue, including which results made the final list of three.
//
// The counts are of the pairs whose target is open, which is the population R1 is about: a
// target already done is one the check deliberately ranks below every open item, so counting it
// would measure the rule the check applies against the rule it does not. Every pair is still
// replayed and printed; the pairs with a done target are counted apart.
// requireNoLoss returns an error if the check lists fewer open targets than the old query.
// databaseURL must name a PostgreSQL server on which the command can create a database.
func MeasureRelatedRecall(ctx context.Context, out io.Writer, databaseURL, corpusPath string, loadOpen, requireNoLoss bool) (err error) {
	if corpusPath == "" {
		return errors.New("--corpus must name a file scripts/related-recall.sh wrote")
	}
	corpus, err := readRecallCorpus(corpusPath)
	if err != nil {
		return err
	}
	if len(corpus.pairs) == 0 {
		return errors.New("the recall corpus holds no pair")
	}
	for _, pair := range corpus.pairs {
		if _, exists := corpus.issues[pair.Query]; !exists {
			return fmt.Errorf("the recall corpus holds no issue for query %s", pair.Query)
		}
	}
	fixture, err := openMeasurementFixture(ctx, databaseURL, nil, replayDocumentSettle)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, fixture.close()) }()
	database := fixture.database
	srv := &server{deps: fixture.served.deps, lifetime: ctx}
	output := corpusOutput{out: out}
	if _, err := loadRecallCorpus(ctx, &output, database, fixture.handler, corpus, loadOpen); err != nil {
		return err
	}

	rankings := []string{"old 40-word OR query", "the check's keyword query"}
	// listed[wording][ranking] counts the pairs whose target that ranking's search listed, over
	// the pairs R1 counts (the target open); pairs counts each wording's such pairs. everyPair
	// counts the same over every pair whatever its target's status, which is the number a run of
	// this harness at main answers, where every corpus issue is loaded open: the two runs are
	// compared on that line and on no other.
	listed := map[string][]int{}
	pairs := map[string]int{}
	everyPair := make([]int, 2)
	// done counts the replayed pairs R1 leaves out: those whose target is already closed.
	done := 0
	for _, pair := range corpus.pairs {
		restore, err := recallStagePair(ctx, database, corpus, pair)
		if err != nil {
			return err
		}
		text := corpus.queryText(pair)
		picked, err := recallPick(ctx, srv, corpus.project, text, corpus.queryTitle(pair), pair.Query)
		if err != nil {
			return fmt.Errorf("pick terms for %s: %w", pair.Query, err)
		}
		searches := make([][]displaymodel.SearchResult, len(rankings))
		if searches[0], err = recallOldSearch(ctx, srv, corpus.project, text); err != nil {
			return fmt.Errorf("old query for %s: %w", pair.Query, err)
		}
		if searches[1], err = recallNewSearch(ctx, srv, corpus.project, picked); err != nil {
			return fmt.Errorf("the check's keyword query for %s: %w", pair.Query, err)
		}
		counted := corpus.issues[pair.Target].Status != "done"
		if !counted {
			done++
		}
		if counted {
			if listed[pair.Wording] == nil {
				listed[pair.Wording] = make([]int, len(rankings))
			}
			pairs[pair.Wording]++
		}
		var report []string
		for index, results := range searches {
			rank := "absent"
			if position := recallRank(results, pair.Target); position > 0 {
				rank = fmt.Sprintf("%d of %d", position, len(results))
			}
			items := recallListed(ctx, srv, corpus.project, pair.Query, results)
			shown := "not listed"
			position := slices.IndexFunc(items, func(item recallItem) bool { return item.owner == pair.Target })
			if position >= 0 {
				shown = fmt.Sprintf("listed %d of %d", position+1, len(items))
				everyPair[index]++
				if counted {
					listed[pair.Wording][index]++
				}
			}
			report = append(report, fmt.Sprintf("%s: ranked %s, %s %v", rankings[index], rank, shown, items))
		}
		if err := restore(); err != nil {
			return err
		}
		output.printf("%s %q %s, %s: query %s, target %s [%s]%s (%d terms): %s",
			pair.Closed, pair.Wording, pair.Survivor, pair.Direction, pair.Query, pair.Target,
			corpus.issues[pair.Target].Status, map[bool]string{false: " not counted"}[counted],
			len(picked.Terms), strings.Join(report, "; "))
	}

	wordings := make([]string, 0, len(pairs))
	for wording := range pairs {
		wordings = append(wordings, wording)
	}
	slices.Sort(wordings)
	total := make([]int, len(rankings))
	for _, wording := range wordings {
		for index := range rankings {
			total[index] += listed[wording][index]
		}
	}
	totals := func(group string, counts []int, of int) {
		parts := make([]string, len(rankings))
		for index, name := range rankings {
			parts[index] = fmt.Sprintf("%s %d of %d", name, counts[index], of)
		}
		output.printf("target among the three related items, %s: %s", group, strings.Join(parts, ", "))
	}
	for _, wording := range wordings {
		totals(fmt.Sprintf("%q", wording), listed[wording], pairs[wording])
	}
	counted := len(corpus.pairs) - done
	totals("every pair whose target is open", total, counted)
	totals("every pair, as a run at main counts them", everyPair, len(corpus.pairs))
	output.printf("pairs replayed: %d; counted (target open): %d; left out (target done): %d",
		len(corpus.pairs), counted, done)
	if requireNoLoss && total[1] < total[0] {
		return errors.Join(output.err, fmt.Errorf("the check's ranking lists %d targets, the old query %d", total[1], total[0]))
	}
	return output.err
}

// MeasureRelatedCheckLatency times the term pick and keyword query for one issue's text and for
// a 10,000-word spec. It reports p50, p95 and max over 20 runs each, after one untimed run, and six
// refreshes of the project's term statistics. databaseURL must permit creating a database.
func MeasureRelatedCheckLatency(ctx context.Context, out io.Writer, databaseURL, corpusPath, issue string, loadOpen bool) (err error) {
	if corpusPath == "" {
		return errors.New("--corpus must name a file scripts/related-recall.sh wrote")
	}
	if issue == "" {
		return errors.New("--issue must name the corpus issue whose text is timed")
	}
	corpus, err := readRecallCorpus(corpusPath)
	if err != nil {
		return err
	}
	timed, ok := corpus.issues[issue]
	if !ok {
		return fmt.Errorf("the recall corpus holds no issue %s", issue)
	}
	fixture, err := openMeasurementFixture(ctx, databaseURL, nil, replayDocumentSettle)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, fixture.close()) }()
	database := fixture.database
	srv := &server{deps: fixture.served.deps, lifetime: ctx}
	output := corpusOutput{out: out}
	refreshed, err := loadRecallCorpus(ctx, &output, database, fixture.handler, corpus, loadOpen)
	if err != nil {
		return err
	}

	refreshes := []time.Duration{refreshed}
	for range 5 {
		started := time.Now()
		if _, err := refreshSearchTermStats(ctx, database.Pool, corpus.project); err != nil {
			return fmt.Errorf("refresh the term statistics: %w", err)
		}
		refreshes = append(refreshes, time.Since(started))
	}
	output.printf("refresh of %s's term statistics: %v", corpus.project, refreshes)

	// The corpus's words in the order they first appear, repeated until there are 10,000.
	var vocabulary []string
	seen := map[string]bool{}
	for _, key := range corpus.keys {
		for _, word := range strings.Fields(corpus.issues[key].Title + " " + corpus.issues[key].Spec) {
			if !seen[word] {
				seen[word] = true
				vocabulary = append(vocabulary, word)
			}
		}
	}
	if len(vocabulary) == 0 {
		return errors.New("the recall corpus has no words to build the long spec")
	}
	var long strings.Builder
	for index := range 10000 {
		switch {
		case index == 0:
		case index%20 == 0:
			long.WriteString("\n")
		default:
			long.WriteString(" ")
		}
		long.WriteString(vocabulary[index%len(vocabulary)])
	}

	// The long spec's title is its first line, as a filer's title is the first thing they write.
	title, _, _ := strings.Cut(long.String(), "\n")
	for _, run := range []struct {
		name, text, title, exclude string
	}{
		{issue + "'s title and spec", timed.Title + "\n" + timed.Spec, timed.Title, issue},
		{"a 10,000-word spec", long.String(), title, corpus.project + "-0"},
	} {
		stageOne := func() ([]displaymodel.SearchResult, relatedTerms, error) {
			picked, err := recallPick(ctx, srv, corpus.project, run.text, run.title, run.exclude)
			if err != nil {
				return nil, picked, err
			}
			results, err := recallNewSearch(ctx, srv, corpus.project, picked)
			return results, picked, err
		}
		results, picked, err := stageOne()
		if err != nil {
			return fmt.Errorf("stage 1 for %s: %w", run.name, err)
		}
		const rounds = 20
		latencies := make([]time.Duration, 0, rounds)
		for range rounds {
			started := time.Now()
			if _, _, err := stageOne(); err != nil {
				return fmt.Errorf("stage 1 for %s: %w", run.name, err)
			}
			latencies = append(latencies, time.Since(started))
		}
		slices.Sort(latencies)
		output.printf("stage 1 for %s (%d words, %d terms, %d results) over %d runs: p50=%v p95=%v max=%v",
			run.name, len(strings.Fields(run.text)), len(picked.Terms), len(results), rounds,
			latencies[(rounds-1)/2], latencies[(rounds*95+99)/100-1], latencies[rounds-1])
	}
	return output.err
}
