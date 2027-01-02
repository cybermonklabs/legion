package issuekit

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func isExternalLinksSubset(requested, existing []model.ExternalLink) bool {
	existingURLs := make(map[string]bool, len(existing))
	for _, link := range existing {
		existingURLs[refs.StoredLink(link.URL)] = true
	}
	for _, link := range requested {
		if !existingURLs[link.URL] {
			return false
		}
	}
	return true
}

func storedLinks(typed []model.ExternalLink) []model.ExternalLink {
	stored := make([]model.ExternalLink, 0, len(typed))
	for _, link := range typed {
		link.Kind = lineending.ToLF(link.Kind)
		if address := refs.StoredLink(link.URL); address != link.URL {
			holds := func(other model.ExternalLink) bool { return other.URL == address }
			if slices.ContainsFunc(typed, holds) || slices.ContainsFunc(stored, holds) {
				continue
			}
			link.URL = address
		}
		stored = append(stored, link)
	}
	return stored
}

// githubIssueLinkPattern captures the GitHub repository, repository name, number and trailing slash.
var githubIssueLinkPattern = regexp.MustCompile(`^(?i:https?://github\.com/)((?:` + refs.GitHubOwnerPattern + `)/(` + refs.GitHubNamePattern + `))/(?i:issues|pull)/([1-9][0-9]*)(/?)$`)

type githubExternalLink struct {
	lockKey    string
	comparison string
	issuesURL  string
	pullURL    string
}

// githubLinkForms identifies the GitHub number and both URL forms. The comparison retains the
// scheme, trailing slash and exact suffix, and the stored link keeps its original spelling.
func githubLinkForms(linkURL string) (githubExternalLink, bool) {
	end := strings.IndexAny(linkURL, "?#")
	if end < 0 {
		end = len(linkURL)
	}
	address, suffix := linkURL[:end], linkURL[end:]
	match := githubIssueLinkPattern.FindStringSubmatch(address)
	if match == nil || match[2] == "." || match[2] == ".." {
		return githubExternalLink{}, false
	}
	scheme, _, _ := strings.Cut(address, "://")
	base, path := scheme+"://github.com/"+match[1]+"/", match[3]+match[4]
	issuesURL := base + "issues/" + path
	return githubExternalLink{
		lockKey:    githubIssueLockKey(match[1], match[3]),
		comparison: strings.ToLower(issuesURL) + suffix,
		issuesURL:  issuesURL + suffix,
		pullURL:    base + "pull/" + path + suffix,
	}, true
}

// githubIssueLockKey names the reservation shared by imports and patches of one GitHub number.
func githubIssueLockKey(repo, number string) string {
	return strings.ToLower(repo) + "#" + number
}

// lockGitHubIssueLinks takes reservations before the caller reads ownership in a new snapshot.
func lockGitHubIssueLinks(ctx context.Context, tx pgx.Tx, keys []string) error {
	return store.LockAdvisories(ctx, tx, `hashtextextended('external-link:' || $1, 0)`, keys)
}

// RefuseTakenExternalLinks checks committed owners in request order. A write holds the GitHub
// link reservations, and an issue may retain any exact spelling it already holds.
func RefuseTakenExternalLinks(ctx context.Context, q core.Queryer, key string, existing, links []model.ExternalLink) error {
	if len(links) == 0 {
		return nil
	}
	var exactURLs, foldedURLs []string
	for _, link := range links {
		if github, ok := githubLinkForms(link.URL); ok {
			foldedURLs = append(foldedURLs, github.issuesURL, github.pullURL)
		} else {
			exactURLs = append(exactURLs, link.URL)
		}
	}
	rows, err := q.Query(ctx, `select l.url, l.issue_key, i.project_key from issue_external_links l join issues i on i.key = l.issue_key
		where (l.url = any($1) or lower(l.url) = any(array(select lower(url) from unnest($2::text[]) as input(url))))
			and l.issue_key <> $3
		order by l.issue_key`, exactURLs, foldedURLs, key)
	if err != nil {
		return err
	}
	viewer, held := core.ViewerFrom(ctx)
	hides := held && !access.SeesEveryRow(viewer)
	exactOwners := make(map[string]string, len(links))
	foldedOwners := make(map[string]string, len(foldedURLs))
	var url, owner, project string
	if _, err := pgx.ForEachRow(rows, []any{&url, &owner, &project}, func() error {
		if hides && !slices.Contains(viewer.Sees, project) {
			owner = core.HiddenLinkHolder
		}
		exactOwners[url] = owner
		if github, ok := githubLinkForms(url); ok {
			if prior := foldedOwners[github.comparison]; prior == "" || prior == core.HiddenLinkHolder {
				foldedOwners[github.comparison] = owner
			}
		}
		return nil
	}); err != nil {
		return err
	}
	retained := make(map[string]bool, len(existing))
	for _, link := range existing {
		retained[link.URL] = true
	}
	for _, link := range links {
		if err := validateExternalURL(link.URL); err != nil {
			return err
		}
		owner := exactOwners[link.URL]
		if (owner == "" || owner == core.HiddenLinkHolder) && !retained[link.URL] {
			if github, ok := githubLinkForms(link.URL); ok {
				owner = cmp.Or(foldedOwners[github.comparison], owner)
			}
		}
		if owner != "" {
			return core.Errorf(apicode.ExternalLinkTaken, "%s is already linked from %s", link.URL, owner)
		}
		exactOwners[link.URL] = key
	}
	return nil
}

func writeExternalLinks(ctx context.Context, tx pgx.Tx, key string, held, links []model.ExternalLink) error {
	gone := make(map[string]string, len(held))
	for _, link := range held {
		gone[link.URL] = link.Kind
	}
	var urls, kinds []string
	for _, link := range links {
		kind := cmp.Or(link.Kind, "url")
		if gone[link.URL] == kind {
			delete(gone, link.URL)
			continue
		}
		urls, kinds = append(urls, link.URL), append(kinds, kind)
	}
	if len(gone) > 0 {
		if _, err := tx.Exec(ctx, `delete from issue_external_links where issue_key = $1 and url = any($2)`, key, slices.Sorted(maps.Keys(gone))); err != nil {
			return err
		}
	}
	if len(urls) == 0 {
		return nil
	}
	var written []string
	batch := &pgx.Batch{}
	batch.Queue(store.LimitSaveLocks)
	batch.Queue(`
		insert into issue_external_links (issue_key, url, kind)
		select $1, link.url, link.kind from unnest($2::text[], $3::text[]) as link(url, kind)
		order by link.url
		on conflict (url) do nothing
		returning url
	`, key, urls, kinds).Query(func(rows pgx.Rows) (err error) {
		written, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return valueLockRefusal(err)
	}
	for _, url := range slices.Sorted(slices.Values(urls)) {
		if !slices.Contains(written, url) {
			return core.Errorf(apicode.ExternalLinkTaken, "%s is already linked from another issue", url)
		}
	}
	return nil
}

func valueLockRefusal(err error) error {
	if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return err
	}
	return core.Errorf(apicode.TransactionTimeout,
		"a pull request that names what the request stores was being written for longer than %s, so the request was stopped before its commit, nothing was written, and sending it again is safe",
		store.SaveLockWait)
}

func (s *Server) leaveRelinkedHeadsUnread(ctx context.Context, changed []string) {
	if len(changed) == 0 {
		return
	}
	if err := s.Deps.Attributor.LeaveLinkedHeadsUnread(ctx, s.Deps.Store.Pool, changed); err != nil {
		slog.Warn("dispatch: leave the pull request heads of changed links unread", "links", len(changed), "error", err)
	}
}

func changedLinkURLs(before, after []model.ExternalLink) []string {
	held := make(map[string]bool, len(before))
	for _, link := range before {
		held[link.URL] = true
	}
	var changed []string
	for _, link := range after {
		if held[link.URL] {
			delete(held, link.URL)
			continue
		}
		changed = append(changed, link.URL)
	}
	for url := range held {
		changed = append(changed, url)
	}
	return changed
}
