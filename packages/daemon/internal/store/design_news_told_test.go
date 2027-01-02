package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type toldRig struct {
	*keptRig
	reviewer supervise.Claim
}

const (
	toldRoot  = "LEGION-400"
	toldChild = "LEGION-401"
)

func newToldRig(t *testing.T) *toldRig {
	t.Helper()
	r := &toldRig{keptRig: newKeptRig(t)}
	r.issue(toldRoot, toldRoot)
	r.issue(toldChild, toldRoot)
	token, err := claim.NewToken("legion", toldChild, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	r.reviewer = supervise.Claim{Token: token, Project: "legion", Tree: toldRoot, Issue: toldChild, Role: claim.RoleReviewer,
		Generation: 1, State: supervise.StateReady}
	if _, err := r.store.PutClaim(r.ctx, r.reviewer); err != nil {
		t.Fatalf("put the reviewer's claim: %v", err)
	}
	return r
}

func (r *toldRig) tell(issue string, audience record.DesignAudience, versions map[record.DesignStep]int, openingOwed bool) {
	r.t.Helper()
	encoded, err := json.Marshal(versions)
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec(`insert into design_news_told (issue, audience, versions, opening_owed, told_at) values ($1, $2, $3, $4, $5)
		on conflict (issue, audience, agent) do update set versions = excluded.versions, opening_owed = excluded.opening_owed`,
		issue, string(audience), encoded, openingOwed, r.at)
}

func (r *toldRig) told(issue string, audience record.DesignAudience) (map[record.DesignStep]int, bool, time.Time) {
	r.t.Helper()
	var encoded []byte
	var owed bool
	var at *time.Time
	if err := r.store.Pool().QueryRow(r.ctx, `select versions, opening_owed, told_at from design_news_told_in($3)
		where issue = $1 and audience = $2`, issue, string(audience), toldRoot).Scan(&encoded, &owed, &at); err != nil {
		r.t.Fatalf("read the %s row of %s: %v", audience, issue, err)
	}
	var versions map[record.DesignStep]int
	if err := json.Unmarshal(encoded, &versions); err != nil {
		r.t.Fatal(err)
	}
	if at == nil {
		return versions, owed, time.Time{}
	}
	return versions, owed, at.UTC()
}

func (r *toldRig) wantTold(why string, issue string, audience record.DesignAudience, versions map[record.DesignStep]int, owed bool) {
	r.t.Helper()
	got, gotOwed, _ := r.told(issue, audience)
	if !maps.Equal(got, versions) || gotOwed != owed {
		r.t.Fatalf("%s: the %s row of %s holds %v and owes the opening %t, want %v and %t", why, audience, issue, got, gotOwed, versions, owed)
	}
}

func (r *toldRig) newsOf(news record.DeliveryNews) []byte {
	r.t.Helper()
	encoded, err := json.Marshal(news)
	if err != nil {
		r.t.Fatal(err)
	}
	return encoded
}

func (r *toldRig) news() record.DeliveryNews {
	return record.DeliveryNews{Task: "Review the change.", Items: []record.DeliveryNewsItem{
		{Issue: toldChild, Audience: record.AudienceHolder, Step: record.DesignStepSpec, Artifact: "artifact-spec", From: new(3), To: 5,
			Generation: 1, TreeGeneration: 1},
		{Issue: toldRoot, Audience: record.AudienceArchitect, Step: record.DesignStepCriteria, Artifact: "artifact-checks", To: 2,
			Generation: 1, TreeGeneration: 1},
	}, Openings: []record.DeliveryOpening{{Issue: toldChild, Audience: record.AudienceHolder, Generation: 1, TreeGeneration: 1}}}
}

func (r *toldRig) tellNews(what string, news []byte, at time.Time) {
	r.t.Helper()
	if err := Transact(r.ctx, r.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return TellDesignNews(ctx, tx, "outbox row 7", news, at)
	}); err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}

func (r *toldRig) seedTold() {
	r.t.Helper()
	r.tell(toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 3}, true)
	r.tell(toldRoot, record.AudienceArchitect, map[record.DesignStep]int{record.DesignStepSpec: 5}, false)
}

func TestAToldMessageRaisesWhatItsNewsToldInItsOwnTransaction(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	news := r.newsOf(r.news())
	toldAt := r.at.Add(time.Minute)
	refused := errors.New("the transaction that tells fails after the news is written")
	if err := Transact(r.ctx, r.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := TellDesignNews(ctx, tx, "outbox row 7", news, toldAt); err != nil {
			return err
		}
		return refused
	}); !errors.Is(err, refused) {
		t.Fatalf("the failed tell answered %v, want %v", err, refused)
	}
	r.wantTold("after a tell its transaction rolled back", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 3}, true)
	r.wantTold("after a tell its transaction rolled back", toldRoot, record.AudienceArchitect,
		map[record.DesignStep]int{record.DesignStepSpec: 5}, false)

	r.tellNews("tell the news", news, toldAt)
	r.wantTold("after the tell", toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 5}, false)
	r.wantTold("after the tell", toldRoot, record.AudienceArchitect,
		map[record.DesignStep]int{record.DesignStepSpec: 5, record.DesignStepCriteria: 2}, false)
	if _, _, at := r.told(toldChild, record.AudienceHolder); !at.Equal(toldAt) {
		t.Fatalf("the child's holder row rose at %s, want the moment of the tell %s", at, toldAt)
	}
}

func TestAToldMessageNeverLowersAToldVersion(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	r.tell(toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 6}, true)
	r.tellNews("tell version 5", r.newsOf(r.news()), r.at.Add(time.Minute))
	r.wantTold("after a tell of version 5 over a row at 6", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 6}, false)
}

func TestAFoldKeepsAWriteOfTheSameRowThatCommitsWhileItWaits(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	fill, err := r.store.Pool().BeginTx(r.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the fill: %v", err)
	}
	defer func() { _ = fill.Rollback(r.ctx) }()
	var fillPID int
	if err := fill.QueryRow(r.ctx, `select pg_backend_pid()`).Scan(&fillPID); err != nil {
		t.Fatalf("read the fill's backend: %v", err)
	}
	if _, err := fill.Exec(r.ctx, `insert into design_news_told (issue, audience, versions, opening_owed, told_at)
		values ($1, 'holder', '{"criteria": 2}', false, $2)
		on conflict (issue, audience, agent) do update set versions = excluded.versions || design_news_told.versions`, toldChild, r.at); err != nil {
		t.Fatalf("fill the child's holder row: %v", err)
	}

	folded := make(chan error, 1)
	go func() {
		folded <- Transact(r.ctx, r.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return TellDesignNews(ctx, tx, "outbox row 7", r.newsOf(r.news()), r.at.Add(time.Minute))
		})
	}()
	waitedOn := false
	for deadline := time.Now().Add(30 * time.Second); !waitedOn && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if err := r.store.Pool().QueryRow(r.ctx, `select exists (select 1 from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`,
			fillPID).Scan(&waitedOn); err != nil {
			t.Fatalf("read whether the fold waits on the fill: %v", err)
		}
	}
	if !waitedOn {
		t.Fatal("the fold never waited on the fill's lock of the child's holder row, so the two did not meet")
	}
	if err := fill.Commit(r.ctx); err != nil {
		t.Fatalf("commit the fill: %v", err)
	}
	if err := testwait.Receive(t, "the fold to commit once the fill committed", folded); err != nil {
		t.Fatalf("tell the news: %v", err)
	}
	r.wantTold("after a fold that waited on a fill of the same row", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 5, record.DesignStepCriteria: 2}, false)
}

func TestAToldMessageClearsOnlyTheOpeningItCarries(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	r.exec(`select design_news_opening_settled($1, 'holder', '', false)`, toldChild)
	r.exec(`select design_news_opening_settled($1, 'holder', '', true)`, toldChild)
	r.tellNews("tell news rendered under the earlier opening", r.newsOf(r.news()), r.at.Add(time.Minute))
	r.wantTold("after a tell that carried the earlier opening", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 5}, true)

	var seq int
	if err := r.store.Pool().QueryRow(r.ctx, `select opening_seq from design_news_told where issue = $1 and audience = 'holder'`,
		toldChild).Scan(&seq); err != nil {
		t.Fatalf("read the child's opening number: %v", err)
	}
	current := r.news()
	current.Openings[0].Seq = seq
	r.tellNews("tell news rendered under the current opening", r.newsOf(current), r.at.Add(2*time.Minute))
	r.wantTold("after a tell that carried the current opening", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 5}, false)
}

func (r *toldRig) agentRecord(agent claim.Agent) (read, stored int) {
	r.t.Helper()
	if err := r.store.Pool().QueryRow(r.ctx, `select coalesce((told.versions ->> 'spec')::int, -1),
			coalesce((select (stored.versions ->> 'spec')::int from design_news_told stored
				where stored.issue = told.issue and stored.audience = told.audience and stored.agent = told.agent), -1)
		from design_news_told_in($1) told where told.issue = $2 and told.audience = 'holder' and told.agent = $3`,
		toldRoot, toldChild, string(agent)).Scan(&read, &stored); err != nil {
		r.t.Fatalf("read the record of %s: %v", agent, err)
	}
	return read, stored
}

func TestAToldMessageRaisesOnlyTheRecordOfTheAgentItNames(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	for _, agent := range []claim.Agent{"p", "q"} {
		token, err := claim.AgentToken("legion", toldChild, agent)
		if err != nil {
			t.Fatal(err)
		}
		c := supervise.Claim{Token: token, Project: "legion", Tree: toldRoot, Issue: toldChild, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateReady, Session: "ses-" + string(agent)}
		if _, err := r.store.PutClaim(r.ctx, c); err != nil {
			t.Fatalf("put the claim of %s: %v", agent, err)
		}
		r.exec(`insert into design_news_told (issue, audience, agent, session, versions, told_at) values ($1, 'holder', $2, $3, '{"spec": 3}', $4)`,
			toldChild, string(agent), "ses-"+string(agent), r.at)
	}
	news := func(agent claim.Agent, to int) []byte {
		return r.newsOf(record.DeliveryNews{Task: "Work the step.", Items: []record.DeliveryNewsItem{
			{Issue: toldChild, Audience: record.AudienceHolder, Agent: agent, Step: record.DesignStepSpec, Artifact: "artifact-spec",
				From: new(3), To: to, Generation: 1, TreeGeneration: 1}}})
	}
	want := func(when string, agent claim.Agent, version int) {
		t.Helper()
		if read, stored := r.agentRecord(agent); read != version || stored != version {
			t.Fatalf("%s: the record of %s reads version %d and holds %d, want %d", when, agent, read, stored, version)
		}
	}
	r.tellNews("tell p", news("p", 5), r.at.Add(time.Minute))
	want("after the tell of p", "p", 5)
	want("after the tell of p", "q", 3)
	r.tellNews("tell q", news("q", 4), r.at.Add(2*time.Minute))
	want("after the tell of q", "p", 5)
	want("after the tell of q", "q", 4)
}

func TestTheMarkOfARecordsOpeningOrdersItsLastWrite(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	records := record.NewStore()
	const reviewer, tester claim.Agent = "reviewer", "tester"
	write := func(what string, fn func(ctx context.Context, tx pgx.Tx) error) {
		t.Helper()
		if err := Transact(r.ctx, r.store.Pool(), fn); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	facts := func() record.NewsFacts {
		t.Helper()
		var facts record.NewsFacts
		write("read the tree's news facts", func(ctx context.Context, tx pgx.Tx) error {
			var err error
			facts, err = record.TreeNewsFacts(ctx, records, tx, nil, toldRoot)
			return err
		})
		return facts
	}
	read := func(agent claim.Agent) record.DesignTold {
		t.Helper()
		told := facts().Told
		for _, row := range told {
			if row.Issue == toldChild && row.Audience == record.AudienceHolder && row.Agent == agent {
				return row
			}
		}
		t.Fatalf("the told rows of %s hold no record of %s: %+v", toldChild, agent, told)
		return record.DesignTold{}
	}
	untold := func() record.UntoldReason {
		t.Helper()
		return record.OwedNews(facts()).Untold[toldChild]
	}
	settle := func(agent claim.Agent, owed bool) {
		t.Helper()
		write("settle the opening", func(ctx context.Context, tx pgx.Tx) error {
			return records.SettleOpening(ctx, tx, toldChild, record.AudienceHolder, agent, owed)
		})
	}
	news := func(text string) []byte {
		t.Helper()
		return r.newsOf(record.DeliveryNews{Task: text, Openings: []record.DeliveryOpening{{Issue: toldChild,
			Audience: record.AudienceHolder, Agent: reviewer, Seq: read(reviewer).Opening, Generation: 1, TreeGeneration: 1}}})
	}

	write("open the root's gate at spec 3", func(ctx context.Context, tx pgx.Tx) error {
		return records.PutGate(ctx, tx, record.DesignGate{Issue: toldRoot, Step: record.DesignStepSpec, ArtifactID: "artifact-spec",
			LatestVersion: 3, ApprovedVersion: new(3)})
	})
	write("enter the reviewer from the gate", func(ctx context.Context, tx pgx.Tx) error {
		return records.BaselineAgentTold(ctx, tx, toldChild, record.ToldAgent{Name: reviewer}, toldRoot, r.at)
	})
	if got := read(reviewer); got.OpeningMark != 0 {
		t.Fatalf("the record an entry wrote from the gate is marked %d, want 0", got.OpeningMark)
	}
	var last int64
	for i, owed := range []bool{true, false, true} {
		settle(reviewer, owed)
		got := read(reviewer)
		if got.OpeningMark <= last || got.OpeningOwed != owed {
			t.Fatalf("settlement %d, owed %t, left the reviewer's record owing %t at mark %d, want a mark above %d",
				i+1, owed, got.OpeningOwed, got.OpeningMark, last)
		}
		last = got.OpeningMark
	}
	write("raise and fill the reviewer's record", func(ctx context.Context, tx pgx.Tx) error {
		if err := records.RaiseTold(ctx, tx, toldChild, record.AudienceHolder, reviewer,
			[]record.NewsItem{{Step: record.DesignStepSpec, ArtifactID: "artifact-spec", To: 3}}, r.at); err != nil {
			return err
		}
		return records.FillTold(ctx, tx, toldChild, record.AudienceHolder, reviewer, map[record.DesignStep]int{record.DesignStepCriteria: 1}, r.at)
	})
	if got := read(reviewer); got.OpeningMark != last {
		t.Fatalf("a raise and a fill moved the reviewer's mark to %d, want %d", got.OpeningMark, last)
	}
	write("enter the tester after the reviewer", func(ctx context.Context, tx pgx.Tx) error {
		return records.BaselineAgentTold(ctx, tx, toldChild, record.ToldAgent{Name: tester,
			BeforeOf: func() (claim.Agent, error) { return reviewer, nil }}, toldRoot, r.at)
	})
	if got := read(tester); got.OpeningMark != last || !got.OpeningOwed {
		t.Fatalf("the tester's record copied from the reviewer's owes %t at mark %d, want the opening owed at the reviewer's mark %d",
			got.OpeningOwed, got.OpeningMark, last)
	}

	settle(tester, true)
	settled := read(tester).OpeningMark
	if got := untold(); got != record.UntoldAdmitted {
		t.Fatalf("the child after the tester's settlement reads %q, want %q: owed the opening", got, record.UntoldAdmitted)
	}
	r.tellNews("tell the reviewer after the tester's settlement", news("Review the change again."), r.at.Add(time.Minute))
	standing := read(reviewer)
	if standing.OpeningOwed || standing.OpeningMark <= settled {
		t.Fatalf("the reviewer's record after a tell written after the tester's settlement owes %t at mark %d, want the opening taken at a mark above %d",
			standing.OpeningOwed, standing.OpeningMark, settled)
	}
	if got := untold(); got != record.UntoldTaken {
		t.Fatalf("the child after a tell written after the tester's settlement reads %q, want %q", got, record.UntoldTaken)
	}

	write("close the gate", func(ctx context.Context, tx pgx.Tx) error { return records.CloseOpenings(ctx, tx, toldRoot) })
	var returning record.DesignTold
	for _, agent := range []claim.Agent{reviewer, tester} {
		got := read(agent)
		if got.OpeningOwed || got.OpeningMark <= standing.OpeningMark {
			t.Fatalf("the %s's record after the close owes %t at mark %d, want no opening owed at a mark above %d",
				agent, got.OpeningOwed, got.OpeningMark, standing.OpeningMark)
		}
		if agent == reviewer {
			returning = got
		}
	}

	settle(tester, true)
	later := read(tester)
	if !later.OpeningOwed || later.OpeningMark <= returning.OpeningMark {
		t.Fatalf("the tester's later settlement owes %t at mark %d, want the opening owed above the reviewer's earlier mark %d",
			later.OpeningOwed, later.OpeningMark, returning.OpeningMark)
	}
	write("enter the returning reviewer after the tester's settlement", func(ctx context.Context, tx pgx.Tx) error {
		return records.BaselineAgentTold(ctx, tx, toldChild, record.ToldAgent{Name: reviewer, Session: returning.Session}, toldRoot, r.at)
	})
	if got := read(reviewer); got.OpeningOwed || got.OpeningMark != returning.OpeningMark || got.OpeningMark >= later.OpeningMark {
		t.Errorf("the returning reviewer's record owes %t at mark %d, want no opening owed at its own earlier mark %d below the tester's later mark %d",
			got.OpeningOwed, got.OpeningMark, returning.OpeningMark, later.OpeningMark)
	}

	for _, tc := range []struct {
		name   string
		at     phase.Phase
		merged bool
		want   record.UntoldReason
	}{
		{name: "waiting on a person", at: phase.AwaitingPerson, want: record.UntoldAwaitingPerson},
		{name: "already merged", at: phase.Done, merged: true, want: record.UntoldMerged},
	} {
		moveRunIssue(t, r.store, toldChild, tc.at, func(issue *record.Issue) {
			issue.Repo, issue.GitHubRepo, issue.DefaultBranch = "acme/widgets", "acme/widgets", "main"
			issue.Awaiting = nil
			if tc.at == phase.AwaitingPerson {
				issue.Awaiting = &record.Awaiting{Ask: "ask-design", Since: record.EventMark{Seq: 1, At: r.at}}
			}
		})
		if tc.merged {
			write("record the child's already merged pull request", func(ctx context.Context, tx pgx.Tx) error {
				return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: toldChild, Repo: "acme/widgets", Number: 42,
					Branch: "legion/" + toldChild, Base: "main", HeadSHA: "head-42", MergeSHA: "merge-42",
					Failing: []string{}, State: record.PullRequestMerged})
			})
		}
		got := facts()
		if !slices.ContainsFunc(got.Members, func(member record.Issue) bool {
			return member.Key == toldChild && member.Phase == tc.at && len(member.Running) == 0
		}) || got.Merged[toldChild] != tc.merged {
			t.Fatalf("the child %s has members %+v and merges %v, want phase %s, no running step and merged %t",
				tc.name, got.Members, got.Merged, tc.at, tc.merged)
		}
		if why := record.OwedNews(got).Untold[toldChild]; why != tc.want {
			t.Errorf("the child %s after the reviewer's return reads %q, want %q: the tester's later settlement still owes the opening",
				tc.name, why, tc.want)
		}
	}
}
