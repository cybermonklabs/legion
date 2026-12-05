package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/askreplay"
	"github.com/sjawhar/envoy/internal/dispatch/decisiondoc"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchterms"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const askReplayFixture = "../askreplay/testdata/"

// TestAskRepeatRefusalReplay measures the refusal bar against a frozen ask-repeat-replay.sh export.
// DISPATCH_ASKREPEAT_CORPUS names the export (required to run); DISPATCH_TEST_DATABASE_URL names
// the scratch Postgres. Set DISPATCH_ASKREPEAT_SEED to reproduce the sample, DISPATCH_ASKREPEAT_SAMPLE
// to change its size (default 400; at least 400 or the whole population, whichever is smaller),
// and DISPATCH_ASKREPEAT_TRIALS to a fresh output path. Append the judges' verdicts to that file,
// then run ask-repeat-table -verdicts <file>. An unjudged replay does not choose a bar.
// For dashboard links in decisions, pass the serving build's DISPATCH_SERVER_URL,
// DISPATCH_SERVED_ORIGINS and DISPATCH_FORMER_ORIGINS. The replay makes no network requests.
func TestAskRepeatRefusalReplay(t *testing.T) {
	t.Parallel()
	path := os.Getenv("DISPATCH_ASKREPEAT_CORPUS")
	if path == "" {
		t.Skip("DISPATCH_ASKREPEAT_CORPUS must name a file scripts/ask-repeat-replay.sh wrote")
	}
	output := os.Getenv("DISPATCH_ASKREPEAT_TRIALS")
	if output == "" {
		t.Fatal("DISPATCH_ASKREPEAT_TRIALS must name a fresh trial file")
	}
	seed, err := strconv.ParseUint(os.Getenv("DISPATCH_ASKREPEAT_SEED"), 10, 64)
	if err != nil {
		t.Fatalf("DISPATCH_ASKREPEAT_SEED must be an unsigned integer: %v", err)
	}
	const minimumSample = 400
	requested := minimumSample
	if value := os.Getenv("DISPATCH_ASKREPEAT_SAMPLE"); value != "" {
		requested, err = strconv.Atoi(value)
		if err != nil || requested < 1 {
			t.Fatalf("DISPATCH_ASKREPEAT_SAMPLE must be a positive integer, got %q", value)
		}
	}

	corpus := readAskReplayCorpus(t, path)
	r := newAskReplay(t, corpus)
	r.server.deps.Origins = text.ServerOrigins(os.Getenv("DISPATCH_SERVER_URL"),
		strings.Split(os.Getenv("DISPATCH_SERVED_ORIGINS"), ","), strings.Split(os.Getenv("DISPATCH_FORMER_ORIGINS"), ","))
	writeAskReplayPreflight(testLogWriter{t}, corpus)
	trials, summary := replayAskTrials(t, r)
	if requested < min(minimumSample, len(trials)) {
		t.Fatalf("requested %d trials; need at least %d of %d", requested, min(minimumSample, len(trials)), len(trials))
	}
	summary.Seed = seed
	summary.Sample = make([]string, 0, min(requested, len(trials)))
	rng := rand.New(rand.NewPCG(seed, 0))
	for _, index := range rng.Perm(len(trials))[:cap(summary.Sample)] {
		summary.Sample = append(summary.Sample, trials[index].Ask)
	}
	writeAskReplayTrials(t, output, trials, summary)
	t.Logf("replayed %d asks: %d trials, %d no-trial asks; largest decision document read: %d; %d statistics passes",
		summary.ReplayedAsks, summary.Trials, summary.NoTrialAsks, r.mostDecisions, r.passes)
	t.Logf("seed %d: sampled %d of %d trials (requested %d); wrote %s", seed, len(summary.Sample), len(trials), requested, output)
}

func readAskReplayCorpus(t *testing.T, path string) *askreplay.Corpus {
	t.Helper()
	corpus, err := askreplay.ReadCorpus(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = corpus.Close() })
	return corpus
}

func replayAskTrials(t *testing.T, r *askReplay) ([]askreplay.Trial, askreplay.Summary) {
	t.Helper()
	c := r.corpus
	ids := c.Trials()
	trials := make([]askreplay.Trial, 0, len(ids))
	bars := askreplay.Bars()
	for _, id := range ids {
		ask, ref := c.Asks[id], c.AskRef(id)
		if ref == "" {
			t.Fatalf("ask %s has no reference in the export", id)
		}
		at := c.OpenedAt(id)
		r.before(at)
		if c.UnderParentInOtherProject(id) {
			t.Logf("parent in another project: %s; its parent's items are not replayed for it", ref)
		}
		status := c.StatusOf(id)
		if status.NoTrial {
			t.Logf("no trial: %s: %s", ref, status.Reason)
			continue
		}
		trial := askreplay.Trial{Record: askreplay.RecordTrial, Ask: ref, Unresolved: status.Unresolved}
		if status.Unresolved {
			t.Logf("unresolved: %s: unknown post text at statistics pass %s (%s); no measured score or pairs", ref,
				status.Pass.Format(time.RFC3339), strings.Join(status.Posts, ", "))
		} else {
			question, _, _ := c.OpenedWording(id)
			caller := model.Actor{Kind: ask.Author.Kind, ID: ask.Author.ID}
			matches := r.score(question, caller, bars[:])
			trial.Bars = make([]askreplay.BarMatch, 0, len(bars))
			top := 0.0
			for i, bar := range bars {
				listed := make([]askreplay.Match, 0, len(matches[i]))
				for _, match := range matches[i] {
					listed = append(listed, replayMatch(match))
					top = max(top, match.Score)
				}
				trial.Bars = append(trial.Bars, askreplay.BarMatch{Bar: bar, Matches: listed})
			}
			if top == 0 {
				if below := r.score(question, caller, []float64{0})[0]; len(below) > 0 {
					top = below[0].Score
				}
			}
			trial.TopScore = &top
			t.Logf("trial %s: top score %.12g", ref, top)
			for _, bar := range trial.Bars {
				for _, match := range bar.Matches {
					t.Logf("  bar %.2f: %s %s heading=%q occurrence=%d score=%.12g",
						bar.Bar, match.Kind, match.Ref, match.Heading, match.Occurrence, match.Score)
				}
			}
		}
		trials = append(trials, trial)
	}
	r.before(c.Header.To)
	return trials, askreplay.Summary{
		Record: askreplay.RecordSummary, Trials: len(trials), ReplayedAsks: len(ids), NoTrialAsks: len(ids) - len(trials),
		ReservedItems: c.End.Hidden, BlocksUnestablished: c.End.BlocksUnestablished,
		BlocksUnverified: c.End.BlocksUnverified, VersionsRefused: c.End.VersionsRefused,
	}
}

func replayMatch(match scoredAskRepeat) askreplay.Match {
	c := match.Candidate
	return askreplay.Match{ItemName: askreplay.ItemName{Kind: c.Kind, Ref: c.Ref, Heading: c.Heading, Occurrence: c.Occurrence}, Score: match.Score}
}

func writeAskReplayTrials(t *testing.T, path string, trials []askreplay.Trial, summary askreplay.Summary) {
	t.Helper()
	// The judges append to this file; never overwrite one that may already hold their verdicts.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	encoder := json.NewEncoder(file)
	for _, trial := range trials {
		if err := encoder.Encode(trial); err != nil {
			t.Fatal(err)
		}
	}
	if err := encoder.Encode(summary); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

type testLogWriter struct{ t *testing.T }

func (w testLogWriter) Write(p []byte) (int, error) {
	w.t.Helper()
	w.t.Log(strings.TrimSuffix(string(p), "\n"))
	return len(p), nil
}

func writeAskReplayPreflight(w io.Writer, c *askreplay.Corpus) {
	fmt.Fprintf(w, "reserved items detected: %d; their effect on their own authors' trials is not measured\n", c.End.Hidden)
	for _, item := range c.Hidden {
		fmt.Fprintf(w, "  reserved %s: %s\n", item.Kind, item.Ref)
	}
	fmt.Fprintf(w, "blocks withheld for want of an established id: %d; blocks with an unverified id: %d; versions withheld for a refused block read: %d; their effect is not measured\n",
		c.End.BlocksUnestablished, c.End.BlocksUnverified, c.End.VersionsRefused)
	for _, id := range c.DocumentIDs() {
		doc := c.Documents[id]
		owner := doc.Project
		if doc.IssueKey != nil {
			owner = *doc.IssueKey
		}
		for _, v := range c.Versions(id) {
			name := fmt.Sprintf("dispatch://%s/artifact/%s@v%d at %s", owner, doc.Slug, v.Number, v.At.Format(time.RFC3339Nano))
			if v.Withheld.Unestablished > 0 {
				fmt.Fprintf(w, "  %s: %d blocks with no established id\n", name, v.Withheld.Unestablished)
			}
			if v.Withheld.Unverified > 0 {
				fmt.Fprintf(w, "  %s: %d blocks with an unverified id\n", name, v.Withheld.Unverified)
			}
			if v.Form == askreplay.FormRefused {
				fmt.Fprintf(w, "  %s: version withheld (%s)\n", name, deref(v.Refused))
			}
		}
	}
	for _, id := range c.PostIDs() {
		post := c.Posts[id]
		for i, text := range post.Texts {
			if text.Body != nil {
				continue
			}
			end := c.Header.To
			if i+1 < len(post.Texts) && post.Texts[i+1].At.Before(end) {
				end = post.Texts[i+1].At
			}
			if text.At.Before(end) {
				fmt.Fprintf(w, "unknown %s text: %s from %s to %s (exclusive)\n", post.Kind, id,
					text.At.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano))
			}
		}
	}
}

type askReplayChange struct {
	at time.Time
	id string
}

// Each queue names the rows that may have changed at a cut. The reader supplies the state at
// that cut, not the queued event's payload: there may be several changes to a row between reads.
func askReplayChanges(changes []askReplayChange, at time.Time) ([]askReplayChange, []string) {
	var ids []string
	seen := make(map[string]bool)
	for len(changes) > 0 && !changes[0].at.After(at) {
		id := changes[0].id
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
		changes = changes[1:]
	}
	return changes, ids
}

type askReplay struct {
	t             *testing.T
	corpus        *askreplay.Corpus
	database      *store.Store
	server        *server
	project       string
	documents     []string
	issues        []askReplayChange
	names         []askReplayChange
	asks          []askReplayChange
	posts         []askReplayChange
	decisions     map[string]string // issue key to its current decisions document
	versions      map[string]int    // artifact id to the version staged in the database
	nextPass      time.Time
	passes        int
	mostDecisions int
}

func newAskReplay(t *testing.T, c *askreplay.Corpus) *askReplay {
	t.Helper()
	database := storetest.Open(t)
	r := &askReplay{
		t: t, corpus: c, database: database, server: directServer(Deps{Store: database}), project: c.Header.Project,
		documents: c.DocumentIDs(), decisions: make(map[string]string), versions: make(map[string]int),
		nextPass: askreplay.LastPass(c.Header.From),
	}
	execNearCopy(t, t.Context(), database, `insert into projects (key, name, default_assignee) values ($1, $1, 'replay')`, r.project)
	for key, issue := range c.Issues {
		r.issues = append(r.issues, askReplayChange{issue.CreatedAt, key})
		for _, title := range issue.Titles {
			r.issues = append(r.issues, askReplayChange{title.At, key})
		}
	}
	for _, id := range r.documents {
		doc := c.Documents[id]
		r.names = append(r.names, askReplayChange{doc.CreatedAt, id})
		for _, name := range doc.Names {
			r.names = append(r.names, askReplayChange{name.At, id})
		}
	}
	for _, id := range c.AskIDs() {
		r.asks = append(r.asks, askReplayChange{c.Asks[id].CreatedAt, id})
		for _, event := range c.AskEvents(id) {
			r.asks = append(r.asks, askReplayChange{event.At, id})
		}
	}
	for _, id := range c.PostIDs() {
		for _, text := range c.Posts[id].Texts {
			r.posts = append(r.posts, askReplayChange{text.At, id})
		}
	}
	for _, changes := range [][]askReplayChange{r.issues, r.names, r.asks, r.posts} {
		slices.SortFunc(changes, func(a, b askReplayChange) int {
			if order := a.at.Compare(b.at); order != 0 {
				return order
			}
			return cmp.Compare(a.id, b.id)
		})
	}
	return r
}

// before leaves the database just before a trial's open, or just before the window's exclusive
// end. The gate reads the words the last pass counted, but scores the candidates standing now.
func (r *askReplay) before(at time.Time) {
	r.t.Helper()
	cut := at.Add(-time.Nanosecond)
	for !r.nextPass.After(at) && r.nextPass.Before(r.corpus.Header.To) {
		passCut := r.nextPass
		if passCut.Equal(at) {
			passCut = cut // Even on a pass boundary, do not count the ask being checked.
		}
		r.stage(passCut, true)
		refreshNearCopyStats(r.t, r.t.Context(), r.database, r.project)
		r.passes++
		r.nextPass = r.nextPass.Add(searchterms.StatsInterval)
	}
	r.stage(cut, false)
}

func (r *askReplay) stage(at time.Time, stats bool) {
	r.t.Helper()
	c := r.corpus
	var batch pgx.Batch
	var ids []string
	r.issues, ids = askReplayChanges(r.issues, at)
	for _, key := range ids {
		issue := c.Issues[key]
		if issue.Project != r.project || issue.CreatedAt.After(at) {
			continue
		}
		pos := slices.IndexFunc(issue.Titles, func(title askreplay.TitleAt) bool { return title.At.After(at) })
		if pos == -1 {
			pos = len(issue.Titles)
		}
		// The creation event gives the initial title even when its timestamp differs from
		// the issue row's creation time.
		title := issue.Titles[max(pos-1, 0)].Title
		number := nearCopyNumber(r.t, key)
		batch.Queue(`insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
			values ($1, $2, $3, $4, '{"kind":"user","id":"replay"}', $1, $5, $5)
			on conflict (key) do update set title = excluded.title`, key, r.project, number, title, issue.CreatedAt)
	}
	r.names, ids = askReplayChanges(r.names, at)
	changedOwners := make(map[string]bool)
	roleSlug := decisiondoc.RoleSlug()
	for _, id := range ids {
		doc := c.Documents[id]
		name, exists := c.NameAt(id, at)
		if doc.Project != r.project || !exists {
			continue
		}
		batch.Queue(`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
			values ($1, $2, $3, $4, $5, $6, '{"kind":"user","id":"replay"}', $7)
			on conflict (id) do update set name = excluded.name`, id, doc.IssueKey, r.project, doc.Slug, name, doc.Kind, doc.CreatedAt)
		if doc.IssueKey != nil && (doc.Slug == roleSlug || slices.ContainsFunc(doc.Names, func(n askreplay.NameAt) bool {
			return n.Name == decisiondoc.DocumentName
		})) {
			changedOwners[*doc.IssueKey] = true
		}
	}
	for key := range changedOwners {
		if id := c.DecisionsDocumentAt(key, at); id != "" {
			r.decisions[key] = id
		} else {
			delete(r.decisions, key)
		}
	}
	r.asks, ids = askReplayChanges(r.asks, at)
	for _, id := range ids {
		if c.ProjectOf(id) == r.project {
			r.stageAsk(&batch, id, at)
		}
	}
	if stats {
		for _, id := range r.documents {
			if c.Documents[id].Project == r.project {
				r.stageVersion(&batch, id, at)
			}
		}
		r.posts, ids = askReplayChanges(r.posts, at)
		for _, id := range ids {
			if c.ProjectOfPost(id) == r.project {
				r.stagePost(&batch, id, at)
			}
		}
	} else {
		for _, id := range r.decisions {
			r.stageVersion(&batch, id, at)
		}
	}
	if batch.Len() > 0 {
		if err := r.database.Pool.SendBatch(r.t.Context(), &batch).Close(); err != nil {
			r.t.Fatalf("stage corpus rows at %s: %v", at, err)
		}
	}
}

func (r *askReplay) stageAsk(batch *pgx.Batch, id string, at time.Time) {
	c := r.corpus
	ask := c.Asks[id]
	cut := c.AskAt(id, at)
	if !cut.Exists() && (ask.Opened != nil || ask.CreatedAt.After(at)) {
		return
	}
	state := cut.State
	if state == "" {
		state = "open"
	}
	if cut.Options == nil {
		cut.Options = []askreplay.Option{}
	}
	if cut.Urgency == "" {
		cut.Urgency = "med"
	}
	// Unknown wording gives a row with no question words, not a guess from a newer event.
	// StatusOf excludes trials this wording could have affected.
	var answer, resolution any
	if cut.Answer != nil {
		answer = cut.Answer
	}
	if state == "resolved" && cut.Event != nil {
		resolution = cut.Event.Resolution
	}
	blockArtifact := ask.BlockArtifactID
	if blockArtifact != nil && c.Documents[*blockArtifact] == nil {
		blockArtifact = nil // the export does not read the reserved document
	}
	// The export keeps approval wording for the statistics, not the target metadata. Supply
	// an inert target to satisfy the row constraint; neither the picker nor scoring reads it.
	batch.Queue(`insert into asks (id, issue_key, artifact_id, block_artifact_id, block_id, author, kind,
			question, options, multiple, urgency, state, answer, resolution, created_at, approval)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15,
			case when $7 = 'approval' then jsonb_build_object('artifact_id', $1::uuid, 'name', '', 'version', 1) end)
		on conflict (id) do update set question = excluded.question, options = excluded.options,
			multiple = excluded.multiple, urgency = excluded.urgency, state = excluded.state,
			answer = excluded.answer, resolution = excluded.resolution`, id, ask.IssueKey, ask.ArtifactID,
		blockArtifact, ask.BlockID, model.Actor{Kind: ask.Author.Kind, ID: ask.Author.ID}, ask.Kind,
		cut.Question, cut.Options, cut.Multiple, cut.Urgency, state, answer, resolution, ask.CreatedAt)
}

func (r *askReplay) stageVersion(batch *pgx.Batch, id string, at time.Time) {
	r.t.Helper()
	c := r.corpus
	v := c.VersionAt(id, at)
	if v == nil || r.versions[id] == v.Number {
		return
	}
	markdown, err := c.MarkdownAt(id, at)
	if err != nil {
		r.t.Fatal(err)
	}
	if v.Form == askreplay.FormRefused {
		// The export withheld text, not the row. Keep the document in the statistics' item count.
		empty := ""
		markdown = &empty
	}
	// A file contributes no words. Also discard a higher-numbered index row if a version
	// with a lower number became current later: VersionAt orders by time, then by number.
	if v.Form == askreplay.FormFile || v.Number < r.versions[id] {
		batch.Queue(`delete from document_search where artifact_id = $1`, id)
	}
	batch.Queue(`insert into artifact_versions (artifact_id, number, markdown, created_at) values ($1, $2, $3, $4)`,
		id, v.Number, markdown, v.At)
	// A stored version (blocks unchecked: a document other than a decisions.md) reaches the gate
	// only through document_search, which its insert has just set, so the document's other
	// versions are dropped: an export's stored texts are more than the replay's database can hold
	// on the issue's volume, and no statement the gate runs reads them. A decisions.md keeps every
	// version, as the decisions arm reads its versions.
	if v.Blocks != nil && *v.Blocks == askreplay.BlocksUnchecked {
		batch.Queue(`delete from artifact_versions where artifact_id = $1 and number <> $2`, id, v.Number)
	}
	r.versions[id] = v.Number
}

func (r *askReplay) stagePost(batch *pgx.Batch, id string, at time.Time) {
	post := r.corpus.Posts[id]
	cut := r.corpus.PostAt(id, at)
	if !cut.Exists {
		return
	}
	// The live pass counts these rows even if their bodies are empty. A trial that depends on
	// a pass through an unknown body is unresolved rather than scored against this placeholder.
	if post.Kind == "comment" {
		batch.Queue(`insert into comments (id, issue_key, artifact_id, author, body, created_at)
			values ($1, $2, $3, '{"kind":"user","id":"replay"}', $4, $5)
			on conflict (id) do update set body = excluded.body`, id, post.IssueKey, post.ArtifactID, cut.Text, post.CreatedAt)
	} else {
		batch.Queue(`insert into messages (id, issue_key, author, body, created_at)
			values ($1, $2, '{"kind":"user","id":"replay"}', $3, $4)
			on conflict (id) do update set body = excluded.body`, id, post.IssueKey, cut.Text, post.CreatedAt)
	}
}

func (r *askReplay) score(question string, caller model.Actor, bars []float64) [][]scoredAskRepeat {
	r.t.Helper()
	ctx := r.t.Context()
	matches := make([][]scoredAskRepeat, len(bars))
	_, err := r.server.runNearCopyRead(ctx, r.project, question, question, nearCopyGateBound, func(read nearCopyReadTx) error {
		visible := []string{r.project} // No credential was recorded. The ask proves access to this project alone.
		for i, bar := range bars {
			one, unreadable, documents, err := r.server.readAskRepeatMatchesInTx(ctx, read, r.project, question, []string{}, visible, caller, bar)
			if err != nil {
				return err
			}
			if unreadable {
				return fmt.Errorf("the export supplied a decision version the check could not read at bar %.2f", bar)
			}
			matches[i] = one
			r.mostDecisions = max(r.mostDecisions, documents)
		}
		return nil
	})
	if err != nil {
		r.t.Fatalf("score %q: %v", question, err)
	}
	return matches
}

func TestAskRepeatReplayOfTheFixtureScoresAsItsLiveCheck(t *testing.T) {
	t.Parallel()
	var live struct {
		Project        string    `json:"project"`
		Session        string    `json:"session"`
		StatisticsPass time.Time `json:"statistics_pass"`
		Questions      []struct {
			Question    string                         `json:"question"`
			Outcome     string                         `json:"outcome"`
			RefuseScore float64                        `json:"refuse_score"`
			Candidates  []model.NearCopyCheckCandidate `json:"candidates"`
		} `json:"questions"`
	}
	data, err := os.ReadFile(askReplayFixture + "live_scores.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &live); err != nil {
		t.Fatal(err)
	}
	c := readAskReplayCorpus(t, askReplayFixture+"shapes.jsonl")
	if c.Header.Project != live.Project || live.Session == "" || !askreplay.LastPass(c.Header.To.Add(-time.Nanosecond)).Equal(live.StatisticsPass) {
		t.Fatal("the captured checks and the export must use the same project and final statistics pass")
	}
	r := newAskReplay(t, c)
	r.before(c.Header.To)
	caller := model.Actor{Kind: "session", ID: live.Session}
	const weighted = "Is the saffron sandstone kiosk for the quokka?"
	const epsilon = 1e-12
	weightedScore := 0.0
	var weightedItem askreplay.ItemName
	for _, q := range live.Questions {
		got := r.score(q.Question, caller, []float64{q.RefuseScore})[0]
		candidates, restricted := askNearCopyRowCandidates(got)
		outcome := "passed"
		if len(got) > 0 {
			outcome = "refused"
		}
		if outcome != q.Outcome || len(candidates) != len(q.Candidates) || len(restricted) != 0 {
			t.Fatalf("%q: replay %s %v (restricted: %v), live %s %v", q.Question, outcome, candidates, restricted, q.Outcome, q.Candidates)
		}
		for i, cand := range candidates {
			want := q.Candidates[i]
			if cand.Key != want.Key || cand.Kind != want.Kind || cand.Title != want.Title || math.Abs(cand.Score-want.Score) > epsilon {
				t.Errorf("%q: replay candidate %+v, live %+v", q.Question, cand, want)
			}
		}
		if q.Question == weighted && len(got) > 0 && got[0].Score > q.RefuseScore && got[0].Score < 1 {
			weightedScore, weightedItem = got[0].Score, replayMatch(got[0]).ItemName
		}
	}
	if weightedScore == 0 {
		t.Fatalf("the capture lacks a refused %q with a score strictly between its bar and 1", weighted)
	}
	// Only the statistics depend on comments. Rewind the rows that the final pass counted by
	// leaving them out and using the same refresh; nothing else has changed since that pass for
	// the control's statistics if we take this cut on a separate walk.
	control := newAskReplay(t, c)
	control.before(live.StatisticsPass.Add(time.Nanosecond))
	execNearCopy(t, t.Context(), control.database, `delete from comments`)
	refreshNearCopyStats(t, t.Context(), control.database, control.project)
	control.before(c.Header.To)
	got := control.score(weighted, caller, []float64{0})[0]
	for _, match := range got {
		if replayMatch(match).ItemName != weightedItem {
			continue
		}
		t.Logf("weighted pair %s: with comments %.16g; without comments %.16g", weightedItem.Ref, weightedScore, match.Score)
		if math.Abs(weightedScore-match.Score) <= epsilon {
			t.Errorf("the weighted pair scored the same without comments in the statistics")
		}
		return
	}
	t.Fatalf("the gate did not return the weighted pair %s without comments", weightedItem.Ref)
}

func TestAskRepeatReplayReportsTheHiddenItemsItCounted(t *testing.T) {
	t.Parallel()
	c := readAskReplayCorpus(t, askReplayFixture+"shapes.jsonl")
	var output bytes.Buffer
	writeAskReplayPreflight(&output, c)
	for _, want := range []string{
		"reserved items detected: 5; their effect on their own authors' trials is not measured",
		"reserved issue: dispatch://SHP-17",
		"reserved ask: dispatch://SHP-5/ask/",
		"reserved comment: dispatch://SHP-1/comment/",
		"reserved artifact: dispatch://SHP-18/artifact/decisions-md",
		"reserved block: dispatch://SHP-19/artifact/decisions-md#b-",
		"blocks withheld for want of an established id: 2; blocks with an unverified id: 1; versions withheld for a refused block read: 1; their effect is not measured",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("preflight did not print %q:\n%s", want, &output)
		}
	}
	for _, want := range []struct {
		issue, detail string
		version       int
	}{
		{"SHP-10", "2 blocks with no established id", 1},
		{"SHP-7", "version withheld (DOC_SCHEMA)", 1},
	} {
		id := c.DecisionsDocumentAt(want.issue, c.Header.To)
		versions := c.Versions(id)
		i := slices.IndexFunc(versions, func(v askreplay.Version) bool { return v.Number == want.version })
		if i == -1 {
			t.Fatalf("fixture has no version %d of the decisions document of %s", want.version, want.issue)
		}
		line := fmt.Sprintf("dispatch://%s/artifact/decisions-md@v%d at %s: %s",
			want.issue, want.version, versions[i].At.Format(time.RFC3339Nano), want.detail)
		if !strings.Contains(output.String(), line) {
			t.Errorf("preflight did not print %q:\n%s", line, &output)
		}
	}
	if strings.Contains(output.String(), "exact") {
		t.Errorf("the preflight must not call the replay exact:\n%s", &output)
	}
}
