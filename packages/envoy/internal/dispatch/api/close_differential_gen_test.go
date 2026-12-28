package api

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	diffSelf  = "self"
	diffOther = "other"
)

var diffMergedAt = time.Date(2026, time.June, 1, 0, 0, 0, 0, time.UTC)

type diffPull struct {
	repo           string
	number         int
	head, headRef  string
	baseRef, state string
	credit         string
	merge          string
	mergedAt       *time.Time
	rule           int
}

type diffHold struct {
	repo, commit, merge string
	holds               bool
}

type diffBranch struct {
	repo, branch, sha string
	on                bool
}

type diffCheck struct {
	id, when string
	ci       bool
}

type diffResult struct {
	check, verdict, commit, repo string
	absent                       bool
}

type diffEvent struct {
	repo, sha, conclusion string
	run                   int64
}

type diffRecord struct {
	repo, sha, conclusion string
	number                int
}

type diffGraph struct {
	seed         uint64
	index, copy  int
	repo, linked string
	trunk        string
	defaults     map[string]string
	links        []string
	hops         int
	checks       []diffCheck
	pulls        []diffPull
	holds        []diffHold
	branches     []diffBranch
	results      []diffResult
	events       []diffEvent
	records      []diffRecord
	commits      int
}

func (g *diffGraph) sha() string {
	g.commits++
	return fmt.Sprintf("%x%04x%035x", g.copy, g.index, g.commits)
}

func (g *diffGraph) mergedAt(minutes int) *time.Time {
	at := diffMergedAt.Add(time.Duration(g.index*200+minutes) * time.Minute)
	return &at
}

func diffPick[T any](r *rand.Rand, values []T) T {
	return values[r.IntN(len(values))]
}

func newDiffGraph(seed uint64, index, copy int) diffGraph {
	r := rand.New(rand.NewPCG(seed, uint64(index)))
	g := &diffGraph{
		seed: seed, index: index, copy: copy,
		repo:   fmt.Sprintf("dfg%d-%04d/widgets", copy, index),
		linked: fmt.Sprintf("dfg%d-%04d/tools", copy, index),
		trunk:  "main",
	}
	if r.IntN(4) == 0 {
		g.trunk = "trunk"
	}
	g.defaults = map[string]string{g.repo: g.trunk}
	g.hops = r.IntN(4)
	if r.IntN(8) == 0 {
		g.hops = mergeLandings - 1 + r.IntN(3)
	}
	first := g.trunk
	if g.hops > 0 {
		first = "int/1"
	}
	number := 10
	var own []diffPull
	for m := range 1 + r.IntN(3) {
		pull := diffPull{repo: g.repo, number: number, head: g.sha(), headRef: fmt.Sprintf("legion/work-%d", m), baseRef: first,
			state: "merged", credit: diffSelf, rule: delivery.AttributionRuleVersion}
		number++
		if m > 0 && r.IntN(3) == 0 {
			pull.baseRef = g.trunk
		}
		if r.IntN(5) != 0 {
			pull.merge = g.sha()
		}
		switch r.IntN(6) {
		case 0:
		case 1:
			pull.rule = delivery.AttributionRuleVersion - 1
		default:
			pull.mergedAt = g.mergedAt(m + 1)
		}
		own = append(own, pull)
	}
	g.pulls = append(g.pulls, own...)
	follow := ""
	for _, pull := range own {
		if pull.baseRef == first {
			follow = pull.merge
		}
	}
	var landingHeads []string
	for hop := range g.hops {
		from := fmt.Sprintf("int/%d", hop+1)
		to := g.trunk
		if hop+1 < g.hops {
			to = fmt.Sprintf("int/%d", hop+2)
		}
		if r.IntN(12) == 0 {
			break
		}
		landing := diffPull{repo: g.repo, number: number, headRef: from, baseRef: to, state: "merged",
			merge: g.sha(), mergedAt: g.mergedAt(10 + hop), rule: delivery.AttributionRuleVersion}
		number++
		switch r.IntN(4) {
		case 0:
			landing.head = follow
			if follow == "" {
				landing.head = g.sha()
				g.holds = append(g.holds, diffHold{g.repo, landing.head, "", true})
			}
		case 1:
			landing.head = g.sha()
			g.holds = append(g.holds, diffHold{g.repo, landing.head, follow, true})
		case 2:
			landing.head = g.sha()
			g.holds = append(g.holds, diffHold{g.repo, landing.head, follow, false})
		default:
			landing.head = g.sha()
		}
		if r.IntN(10) == 0 {
			landing.merge = ""
		}
		if r.IntN(10) == 0 {
			landing.mergedAt = nil
		}
		g.pulls = append(g.pulls, landing)
		landingHeads = append(landingHeads, landing.head)
		if r.IntN(4) == 0 {
			decoy := diffPull{repo: g.repo, number: number, head: g.sha(), headRef: from, baseRef: to, state: "merged",
				merge: g.sha(), mergedAt: g.mergedAt(9 + hop + 2*r.IntN(2)), rule: delivery.AttributionRuleVersion}
			number++
			if r.IntN(2) == 0 {
				g.holds = append(g.holds, diffHold{g.repo, decoy.head, follow, false})
			}
			g.pulls = append(g.pulls, decoy)
			landingHeads = append(landingHeads, decoy.head)
		}
		follow = landing.merge
	}
	var open []string
	if r.IntN(4) == 0 {
		for o := range 1 + r.IntN(2) {
			pull := diffPull{repo: g.repo, number: number, head: g.sha(), headRef: fmt.Sprintf("legion/open-%d", o), baseRef: g.trunk,
				state: "open", credit: diffSelf}
			number++
			if o == 0 && r.IntN(3) == 0 {
				pull.head = own[0].head
			}
			g.pulls = append(g.pulls, pull)
			open = append(open, pull.head)
		}
	}
	linkedTrunk, linkedHead, linkedMerge := "main", "", ""
	if r.IntN(3) == 0 {
		if r.IntN(3) == 0 {
			linkedTrunk = "trunk"
		}
		if r.IntN(2) == 0 {
			g.defaults[g.linked] = linkedTrunk
		}
		linkedHead, linkedMerge = g.sha(), g.sha()
		g.pulls = append(g.pulls, diffPull{repo: g.linked, number: 70, head: linkedHead, headRef: "legion/work", baseRef: linkedTrunk,
			state: "merged", merge: linkedMerge, mergedAt: g.mergedAt(5), rule: delivery.AttributionRuleVersion})
		g.links = []string{fmt.Sprintf("https://github.com/%s/pull/70", g.linked)}
	}
	var trunkMerges []string
	for _, pull := range g.pulls {
		if pull.repo == g.repo && pull.state == "merged" && pull.baseRef == g.trunk && pull.merge != "" {
			trunkMerges = append(trunkMerges, pull.merge)
		}
	}
	var ownHeads []string
	for _, pull := range own {
		ownHeads = append(ownHeads, pull.head)
	}
	newest := own[len(own)-1].head
	subjects := ownHeads
	if len(open) > 0 {
		subjects = open
	}
	verdict := func() string {
		if r.IntN(4) == 0 {
			return "fail"
		}
		return "pass"
	}
	placed := func(repo, branch, commit string, merges []string) {
		switch r.IntN(5) {
		case 0:
		case 1:
			g.branches = append(g.branches, diffBranch{repo, branch, commit, false})
		default:
			g.branches = append(g.branches, diffBranch{repo, branch, commit, true})
		}
		for _, merge := range merges {
			switch r.IntN(5) {
			case 0:
			case 1:
				g.holds = append(g.holds, diffHold{repo, commit, merge, false})
			default:
				g.holds = append(g.holds, diffHold{repo, commit, merge, true})
			}
		}
	}
	run := int64((copy*10000+index)*100 + 1)
	heads := slices.Compact(slices.Sorted(slices.Values(slices.Concat(subjects, ownHeads))))
	r.Shuffle(len(heads), func(i, j int) { heads[i], heads[j] = heads[j], heads[i] })
	pair := r.IntN(4) == 0
	g.checks = make([]diffCheck, 1+r.IntN(4))
	if pair && len(g.checks) < 2 {
		g.checks = make([]diffCheck, 2)
	}
	for c := range g.checks {
		check := diffCheck{id: fmt.Sprintf("k%d", c+1), when: "before_merge"}
		switch x := r.IntN(20); {
		case pair && c < 2:
			check.ci = true
		case x < 9:
			check.ci = r.IntN(3) == 0
		case x < 15:
			check.when = checkWhenAfterMerge
		default:
			check.when = checkWhenDefaultBranch
		}
		g.checks[c] = check
		switch {
		case check.ci:
			for _, head := range heads[:1+r.IntN(min(3, len(heads)))] {
				conclusion := "success"
				if r.IntN(10) < 3 {
					conclusion = "failure"
				}
				g.events = append(g.events, diffEvent{repo: g.repo, sha: head, conclusion: conclusion, run: run})
				run++
			}
			if r.IntN(3) == 0 {
				head, conclusion := diffPick(r, heads), "success"
				if r.IntN(10) < 3 {
					conclusion = "failure"
				}
				for _, pull := range g.pulls {
					if pull.repo == g.repo && pull.head == head {
						g.records = append(g.records, diffRecord{repo: g.repo, sha: head, conclusion: conclusion, number: pull.number})
					}
				}
			}
			switch {
			case pair && c == 0:
				g.results = append(g.results, diffResult{check: check.id, verdict: "pass", commit: subjects[0], repo: g.repo, absent: true})
			case pair && c == 1:
			case r.IntN(3) == 0:
				g.results = append(g.results, diffResult{check: check.id, verdict: "pass", commit: diffPick(r, subjects), repo: g.repo, absent: true})
			}
		case check.when == "before_merge":
			for range r.IntN(4) {
				result := diffResult{check: check.id, verdict: verdict()}
				switch x := r.IntN(20); {
				case x < 11:
					result.commit = newest
				case x < 14:
					result.commit = diffPick(r, ownHeads)
				case x < 16 && len(open) > 0:
					result.commit = diffPick(r, open)
				case x < 18 && linkedHead != "":
					result.commit, result.repo = linkedHead, g.linked
				case x < 18:
					result.commit = newest
				default:
					result.commit = g.sha()
				}
				g.results = append(g.results, result)
			}
		default:
			for range r.IntN(4) {
				result := diffResult{check: check.id, verdict: verdict()}
				switch x := r.IntN(20); {
				case x < 6 && len(trunkMerges) > 0:
					result.commit = diffPick(r, trunkMerges)
				case x < 9 && len(landingHeads) > 0:
					result.commit = diffPick(r, landingHeads)
				case x < 11 && linkedMerge != "":
					result.commit, result.repo = linkedMerge, g.linked
				default:
					result.commit = g.sha()
				}
				if result.repo == g.linked {
					placed(g.linked, linkedTrunk, result.commit, []string{linkedMerge})
				} else {
					placed(g.repo, g.trunk, result.commit, trunkMerges)
				}
				g.results = append(g.results, result)
			}
		}
	}
	if len(g.results) > 0 && r.IntN(3) == 0 {
		g.pulls = append(g.pulls, diffPull{repo: g.repo, number: number, head: diffPick(r, g.results).commit, headRef: "legion/other",
			baseRef: g.trunk, state: "merged", credit: diffOther, merge: g.sha(), mergedAt: g.mergedAt(20), rule: delivery.AttributionRuleVersion})
	}
	return *g
}

func (g diffGraph) document() string {
	blocks := make([]string, len(g.checks))
	for index, check := range g.checks {
		attributes := ciCheckOrdinary
		switch {
		case check.ci:
			attributes = ciCheckKept
		case check.when != "before_merge":
			attributes += ` when="` + check.when + `"`
		}
		blocks[index] = ciCheckBlock(check.id, attributes)
	}
	return strings.Join(blocks, "\n")
}

func (g diffGraph) String() string {
	var text strings.Builder
	fmt.Fprintf(&text, "graph %d (seed %d, copy %d): repo %s default %q, linked %s readable %t, links %v, %d integration hops\n",
		g.index, g.seed, g.copy, g.repo, g.trunk, g.linked, g.defaults[g.linked] != "", g.links, g.hops)
	for _, check := range g.checks {
		fmt.Fprintf(&text, "  check %s when=%s ci=%t\n", check.id, check.when, check.ci)
	}
	for _, pull := range g.pulls {
		at := "-"
		if pull.mergedAt != nil {
			at = pull.mergedAt.Format(time.RFC3339)
		}
		fmt.Fprintf(&text, "  pull %s#%d %s head=%s %s->%s credit=%s merge=%q merged_at=%s rule=%d\n",
			pull.repo, pull.number, pull.state, pull.head, pull.headRef, pull.baseRef, pull.credit, pull.merge, at, pull.rule)
	}
	for _, hold := range g.holds {
		fmt.Fprintf(&text, "  commit_holds %s %s holds %q: %t\n", hold.repo, hold.commit, hold.merge, hold.holds)
	}
	for _, branch := range g.branches {
		fmt.Fprintf(&text, "  branch_commits %s %s %s on_branch=%t\n", branch.repo, branch.branch, branch.sha, branch.on)
	}
	for _, result := range g.results {
		fmt.Fprintf(&text, "  result %s %s at %s repo=%q ci_absent=%t\n", result.check, result.verdict, result.commit, result.repo, result.absent)
	}
	for _, event := range g.events {
		fmt.Fprintf(&text, "  ci event %s@%s run %d %s\n", event.repo, event.sha, event.run, event.conclusion)
	}
	for _, record := range g.records {
		fmt.Fprintf(&text, "  listener record %s#%d@%s %s\n", record.repo, record.number, record.sha, record.conclusion)
	}
	return text.String()
}

type diffRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	ci       *cieventstest.Writer
	records  *diffRecords
	hooks    *sync.Map
}

type diffRecords struct {
	mu     sync.Mutex
	states map[string]cistore.State
}

func (d *diffRecords) Head(_ context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	state, held := d.states[owner+"/"+repo+"#"+number+"@"+sha]
	return state, held, nil
}

func (d *diffRecords) put(record diffRecord) {
	owner, repo, _ := strings.Cut(record.repo, "/")
	number := strconv.Itoa(record.number)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.states[record.repo+"#"+number+"@"+record.sha] = cistore.State{Owner: owner, Repo: repo, Number: number, SHA: record.sha,
		Checks: map[string]cistore.Check{ciCheckRun: {Name: ciCheckRun, Status: "completed", Conclusion: record.conclusion,
			ObservedAt: diffMergedAt.Format(time.RFC3339), AppID: "15368"}}}
}

func newDiffRig(t *testing.T, graphs []diffGraph) diffRig {
	t.Helper()
	defaults := map[string]string{}
	for _, g := range graphs {
		for repo, branch := range g.defaults {
			defaults[repo] = branch
		}
	}
	readable := func(r *http.Request) (string, bool) {
		name := r.PathValue("owner") + "/" + r.PathValue("repo")
		branch, held := defaults[name]
		return branch, held
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if _, held := readable(r); !held {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		branch, held := readable(r)
		if !held {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":%q}`, r.PathValue("owner")+"/"+r.PathValue("repo"), branch)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"Internal Server Error"}`)
	})
	upstream := githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
	records := &diffRecords{states: map[string]cistore.State{}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase: upstream.URL(),
		ciRecords:     records,
	})
	rig := diffRig{handler: handler, database: database, served: served, ci: cieventstest.New(t, database.Pool), records: records, hooks: &sync.Map{}}
	served.closeConfirming = func(ctx context.Context, key string) func() {
		if hook, held := rig.hooks.Load(key); held {
			return hook.(func(context.Context, string) func())(ctx, key)
		}
		return nil
	}
	return rig
}

type diffBuilt struct {
	issue, other, artifact string
}

func (rig diffRig) build(t *testing.T, g diffGraph) diffBuilt {
	t.Helper()
	project := fmt.Sprintf("DF%d%05d", g.copy, g.index)
	built := diffBuilt{issue: issueInRepository(t, rig.handler, project, g.repo, fmt.Sprintf("Differential graph %d copy %d", g.index, g.copy)).Key}
	built.other = createOutcomeIssue(t, rig.handler, project, "Another issue a pull request is credited to")
	closeCheckDocument(t, rig.handler, built.issue, g.document())
	ctx := t.Context()
	if err := rig.database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and name = 'verification.md'`,
		built.issue).Scan(&built.artifact); err != nil {
		t.Fatalf("read the Verification document of %s: %v", built.issue, err)
	}
	for _, pull := range g.pulls {
		var credited *string
		switch pull.credit {
		case diffSelf:
			credited = &built.issue
		case diffOther:
			credited = &built.other
		}
		seedExec(t, rig.database, "store a pull request of the graph", `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, url, title,
				merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, 'A change', $9, $10, $11, now(), now())
		`, pull.repo, pull.number, pull.head, pull.headRef, pull.baseRef, pull.state, credited,
			fmt.Sprintf("https://github.com/%s/pull/%d", pull.repo, pull.number), pull.merge, pull.mergedAt, pull.rule)
	}
	if len(g.links) > 0 {
		linkPullRequests(t, rig.handler, built.issue, g.links...)
	}
	for _, hold := range g.holds {
		seedExec(t, rig.database, "store whether a commit holds a merge", `
			insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values (lower($1), $2, $3, $4, now())
			on conflict do nothing
		`, hold.repo, hold.commit, hold.merge, hold.holds)
	}
	for _, branch := range g.branches {
		writeBranchAnswer(t, rig.database, branch.repo, branch.branch, branch.sha, branch.on)
	}
	checks := map[string]indexedCheck{}
	for _, check := range g.checks {
		indexed, err := indexedCheckBlock(ctx, rig.database.Pool, checkBlockRef{IssueKey: built.issue, ArtifactID: built.artifact, BlockID: check.id})
		if err != nil || indexed.Version == 0 {
			t.Fatalf("read the indexed check %s of %s: %+v, %v", check.id, built.issue, indexed, err)
		}
		checks[check.id] = indexed
	}
	for n, result := range g.results {
		var repo *string
		if result.repo != "" {
			repo = &result.repo
		}
		indexed := checks[result.check]
		seedExec(t, rig.database, "store a result of the graph", `
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
				role, commit_sha, commit_repo, verdict, negative_control, actor, ci_absent, created_at)
			values ($1, $1, $2::uuid, $3, $4, $5, 'implementer', $6, $7, $8, 'Broke what the check proves and the run failed.',
				'{"kind":"session","id":"ses-implementer"}', $9, $10)
		`, built.issue, built.artifact, result.check, indexed.Version, indexed.SHA256, result.commit, repo, result.verdict, result.absent,
			diffMergedAt.Add(time.Duration(g.index*200+100+n)*time.Minute))
	}
	for _, event := range g.events {
		rig.ci.Head(cieventstest.Run{Repo: event.repo, SHA: event.sha, Name: ciCheckRun, ID: event.run, SuiteID: event.run, Conclusion: event.conclusion})
	}
	for _, record := range g.records {
		rig.records.put(record)
	}
	return built
}
