package api

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const githubHeadNoticeChannel = "dispatch_github_head_changed"
const githubHeadNoticeWait = 10 * time.Second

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
	server *server
	mu     sync.Mutex
	queued map[githubHeadKey]*githubHeadBatch
	feeds  map[chan []visibleGitHubHead]struct{}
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
	notices.mu.Unlock()
	if !needed {
		return
	}
	ctx, cancel := context.WithTimeout(notices.server.lifetime, 5*time.Second)
	defer cancel()
	heads, err := notices.server.linkedGitHubHeads(ctx, key, *batch)
	if err != nil {
		notices.server.log().Warn("dispatch: read linked GitHub head changes", "error", err)
		return
	}
	if len(heads) == 0 {
		return
	}
	notices.mu.Lock()
	defer notices.mu.Unlock()
	for feed := range notices.feeds {
		select {
		case feed <- heads:
		default:
			close(feed)
			delete(notices.feeds, feed)
		}
	}
}

func (s *server) linkedGitHubHeads(ctx context.Context, key githubHeadKey, batch githubHeadBatch) ([]visibleGitHubHead, error) {
	epoch := s.socketAccess.Epoch()
	rows, err := s.deps.Store.Pool.Query(ctx, `
		with spellings as materialized (select check_states_repo_spellings($1) as repos),
		targets as (
		    select h.repo, h.number from pull_request_heads h, spellings
		    where lower(h.repo) = any(spellings.repos) and h.head_sha = $2
		        and (($3 and h.state = 'open') or coalesce(h.number = any($4::integer[]), false))
		    union
		    select h.repo, h.number from pull_request_heads h, spellings
		    where $3 and h.head_sha = $2 and h.state = 'open' and h.read_via is not null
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
		    join issue_external_links l on lower(l.url) = 'https://github.com/' || name.repo || '/pull/' || h.number
		    where l.url ~ '`+refs.PullRequestURLPattern+`' and split_part(name.repo, '/', 2) not in ('.', '..')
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
