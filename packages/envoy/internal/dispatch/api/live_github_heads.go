package api

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const githubHeadNoticeChannel = "dispatch_github_head_changed"
const githubHeadNoticeWait = 10 * time.Second
const githubHeadVerdictLimit = 2048

type githubHeadKey struct{ repo, head string }

type githubHeadBatch struct {
	ci    bool
	pulls []int
}

type visibleGitHubHead struct {
	frame    live.LiveGitHubHeadChanged
	projects []string
	epoch    <-chan struct{}
}

func (head visibleGitHubHead) visibleTo(caller model.Actor) bool {
	viewer := caller.Viewer
	return caller.Kind == "user" && viewer != nil && !viewer.Restricted &&
		(access.SeesEveryRow(*viewer) || slices.ContainsFunc(head.projects, func(project string) bool {
			return slices.Contains(viewer.Sees, project)
		}))
}

type githubHeadNotices struct {
	server   *server
	mu       sync.Mutex
	queued   map[githubHeadKey]*githubHeadBatch
	feeds    map[chan []visibleGitHubHead]struct{}
	verdicts map[githubHeadKey]sentGitHubCIVerdict
	sent     uint64
	epoch    uint64
}

type githubCIVerdict struct {
	verdict string
	whole   bool
}

type sentGitHubCIVerdict struct {
	githubCIVerdict
	order uint64
}

func (notices *githubHeadNotices) subscribe() (<-chan []visibleGitHubHead, func()) {
	if notices == nil {
		return nil, func() {}
	}
	notices.mu.Lock()
	defer notices.mu.Unlock()
	feed := make(chan []visibleGitHubHead, liveEventsBuffer)
	notices.feeds[feed] = struct{}{}
	return feed, func() {
		notices.mu.Lock()
		defer notices.mu.Unlock()
		delete(notices.feeds, feed)
	}
}

func (notices *githubHeadNotices) reset() {
	notices.mu.Lock()
	defer notices.mu.Unlock()
	if invalidate := notices.server.deps.invalidateGitHubAnswers; invalidate != nil {
		invalidate()
	}
	notices.epoch++
	clear(notices.verdicts)
	for feed := range notices.feeds {
		close(feed)
		delete(notices.feeds, feed)
	}
}

func githubCardCIVerdict(record cievents.Head) githubCIVerdict {
	view := record.Checks()
	suites := make(map[int64]cievents.Suite, len(view.Suites))
	for _, suite := range view.Suites {
		suites[suite.ID] = suite
	}
	type checkIdentity struct {
		name, path, event string
		app, suite        int64
	}
	latest := make(map[checkIdentity]cievidence.CheckRun)
	for _, run := range view.Runs {
		key := checkIdentity{name: run.Name}
		suite := suites[run.CheckSuiteID]
		switch {
		case suite.Workflow != nil:
			if suite.NewestAttempt > 1 && view.Placed[run.ID] != suite.NewestAttempt {
				continue
			}
			switch suite.Workflow.Event {
			case "deployment", "deployment_status", "pull_request", "pull_request_review", "pull_request_target", "push":
				key.path, key.event = suite.Workflow.Path, suite.Workflow.Event
			default:
				continue
			}
		case run.CheckSuiteID != 0 && (run.AppID == 0 || run.AppID == cichecks.GitHubActionsAppID):
			key.suite = run.CheckSuiteID
		default:
			key.app = run.AppID
		}
		if newest, ok := latest[key]; !ok || run.ID > newest.ID {
			latest[key] = run
		}
	}
	result := githubCIVerdict{whole: view.Known && view.Whole()}
	for _, run := range latest {
		switch run.Conclusion {
		case cievidence.ConclusionActionRequired, cievidence.ConclusionCancelled, cievidence.ConclusionFailure, cievidence.ConclusionTimedOut:
			result.verdict = "failure"
			return result
		}
		if run.Conclusion == "" || run.Status != "completed" {
			result.verdict = "pending"
		} else if result.verdict == "" {
			result.verdict = "success"
		}
	}
	return result
}

func (notices *githubHeadNotices) rememberVerdict(key githubHeadKey, verdict githubCIVerdict) {
	if notices.verdicts == nil {
		notices.verdicts = make(map[githubHeadKey]sentGitHubCIVerdict)
	}
	if _, held := notices.verdicts[key]; !held && len(notices.verdicts) >= githubHeadVerdictLimit {
		var oldestKey githubHeadKey
		oldestOrder := notices.sent
		for stored, last := range notices.verdicts {
			if last.order <= oldestOrder {
				oldestKey, oldestOrder = stored, last.order
			}
		}
		delete(notices.verdicts, oldestKey)
	}
	notices.sent++
	notices.verdicts[key] = sentGitHubCIVerdict{githubCIVerdict: verdict, order: notices.sent}
}

func (notices *githubHeadNotices) changed(payload string) {
	var change struct {
		Repo   string `json:"repo"`
		Head   string `json:"head"`
		Number int    `json:"number"`
	}
	if json.Unmarshal([]byte(payload), &change) != nil || change.Repo == "" || change.Head == "" {
		return
	}
	key := githubHeadKey{change.Repo, change.Head}
	if invalidate := notices.server.deps.invalidateGitHubHead; invalidate != nil {
		invalidate(key.repo, key.head, change.Number)
	}
	notices.mu.Lock()
	defer notices.mu.Unlock()
	if len(notices.feeds) == 0 {
		return
	}
	batch := notices.queued[key]
	if batch == nil {
		batch = &githubHeadBatch{}
		notices.queued[key] = batch
		timer := notices.server.clock().NewTimer(githubHeadNoticeWait)
		go func() {
			defer timer.Stop()
			select {
			case <-notices.server.lifetime.Done():
			case <-timer.C():
				notices.flush(key)
			}
		}()
	}
	if change.Number == 0 {
		batch.ci = true
	} else if !slices.Contains(batch.pulls, change.Number) {
		batch.pulls = append(batch.pulls, change.Number)
	}
}

func (notices *githubHeadNotices) flush(key githubHeadKey) {
	notices.mu.Lock()
	batch := notices.queued[key]
	delete(notices.queued, key)
	needed := len(notices.feeds) != 0
	epoch := notices.epoch
	notices.mu.Unlock()
	if !needed || batch == nil {
		return
	}
	ctx, cancel := context.WithTimeout(notices.server.lifetime, 5*time.Second)
	defer cancel()
	heads, err := notices.server.linkedGitHubHeads(ctx, key, *batch)
	if err != nil {
		notices.server.log().Warn("dispatch: read linked GitHub head changes", "error", err)
		notices.reset()
		return
	}
	if len(heads) == 0 {
		return
	}
	var verdict githubCIVerdict
	var haveVerdict bool
	if batch.ci {
		record, err := cievents.Read(ctx, notices.server.deps.Store.Pool, key.repo, key.head)
		if err != nil {
			notices.server.log().Warn("dispatch: read CI verdict for GitHub head change", "error", err)
		} else {
			verdict, haveVerdict = githubCardCIVerdict(record), true
		}
	}
	notices.mu.Lock()
	defer notices.mu.Unlock()
	if notices.epoch != epoch {
		return
	}
	whole := false
	if haveVerdict {
		previous, remembered := notices.verdicts[key]
		if remembered && previous.verdict == verdict.verdict && (previous.whole || !verdict.whole) {
			previous.whole = verdict.whole
			notices.verdicts[key] = previous
			heads = slices.DeleteFunc(heads, func(head visibleGitHubHead) bool { return head.frame.State == "" })
		} else {
			whole = verdict.whole && (!remembered || !previous.whole)
		}
	}
	if len(heads) == 0 {
		return
	}
	if whole {
		for i := range heads {
			heads[i].frame.Whole = true
		}
	}
	if invalidate := notices.server.deps.invalidateGitHubHead; invalidate != nil {
		for _, head := range heads {
			if head.frame.Repo != key.repo {
				invalidate(head.frame.Repo, key.head, 0)
			}
		}
	}
	sent := false
	for feed := range notices.feeds {
		select {
		case feed <- heads:
			sent = true
		default:
			close(feed)
			delete(notices.feeds, feed)
		}
	}
	if sent && haveVerdict {
		notices.rememberVerdict(key, verdict)
	}
}

func (s *server) linkedGitHubHeads(ctx context.Context, key githubHeadKey, batch githubHeadBatch) ([]visibleGitHubHead, error) {
	epoch := s.socketAccess.Epoch()
	rows, err := s.deps.Store.Pool.Query(ctx, `
		with spellings as materialized (select check_states_repo_spellings($1) as repos),
		targets as (
		    select h.repo, h.number from pull_request_heads h, spellings
		    where lower(h.repo) = any(spellings.repos) and h.head_sha = $2
		        and ($3 or coalesce(h.number = any($4::integer[]), false))
		    union
		    select h.repo, h.number from pull_request_heads h, spellings
		    where $3 and h.head_sha = $2 and h.read_via is not null
		        and lower(h.read_via) = any(spellings.repos)
		)
		select lower(h.repo), h.number, h.head_sha,
		    case when coalesce(h.number = any($4::integer[]), false) and lower(h.repo) = any(spellings.repos)
		        then h.state else '' end,
		    array_agg(distinct i.project_key)
		from targets t
		join pull_request_heads h on h.repo = t.repo and h.number = t.number
		cross join spellings
		cross join lateral (
		    select h.issue_key
		    union
		    select l.issue_key
		    from unnest(check_states_repo_spellings(h.repo)) as name(repo)
		    join issue_external_links l on
		        lower(regexp_replace(
		            regexp_replace(
		                btrim(split_part(split_part(l.url, '?', 1), '#', 1), E' \t\r\n'),
		                '^https?://([^/?#@]+@)?github[.]com(:[0-9]{1,5})?/', '', 'i'
		            ), '/$', ''
		        )) = name.repo || '/pull/' || h.number
		        and split_part(l.url, '/', 6) = 'pull'
		    where l.url ~* '^[[:space:]]*https?://([^/?#@]+@)?github[.]com(:[0-9]{1,5})?/'
		        and coalesce(substring(l.url from '[?#].*$'), '') !~* 'github[.]com'
		        and l.url !~ '(^|[^[:alnum:]_&/#])#[1-9][0-9]{1,5}([^[:alnum:]_]|$)'
		        and split_part(name.repo, '/', 2) not in ('.', '..')
		) holders
		join issues i on i.key = holders.issue_key
		group by h.repo, h.number, h.head_sha, h.state, spellings.repos
		order by h.repo, h.number`, key.repo, key.head, batch.ci, batch.pulls)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var heads []visibleGitHubHead
	for rows.Next() {
		head := visibleGitHubHead{frame: live.LiveGitHubHeadChanged{Type: "github_head_changed"}, epoch: epoch}
		if err := rows.Scan(&head.frame.Repo, &head.frame.Number, &head.frame.Head, &head.frame.State, &head.projects); err != nil {
			return nil, err
		}
		heads = append(heads, head)
	}
	return heads, rows.Err()
}

type queuedGitHubHead struct {
	frame live.LiveGitHubHeadChanged
	epoch <-chan struct{}
}

func (d *socketEventDelivery) sendGitHubHeads(ctx context.Context, heads []visibleGitHubHead) bool {
	caller, named := model.SocketReader(d.ctx)
	if !named {
		return true
	}
	for _, head := range heads {
		if head.epoch != d.epoch || !head.visibleTo(caller) {
			continue
		}
		head.frame.Sub = d.sub
		if d.stream.SendWait(ctx, queuedGitHubHead{frame: head.frame, epoch: head.epoch}) != nil {
			return false
		}
	}
	return true
}
