package intake

import (
	"strings"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// LinkedPullRequest is one pull request an issue links in Dispatch, as the decoder's index of the
// links holds it (Consumers.LoadLinks): the issue, the pull request's repository and number
// (PullRequestLink), and its head branch as the record holds it (record.PullRequest.Branch), ""
// while the record holds no read of it.
type LinkedPullRequest struct {
	Issue  string
	Repo   string
	Number int
	Branch string
}

type linkIndex struct {
	renames  ghrepo.Renames
	mu       sync.RWMutex
	pulls    map[linkKey]linkEntry
	heads    map[headKey]int
	answered map[linkKey]linkKey
}

type linkKey struct {
	repo   string
	number int
}

type linkEntry struct {
	issue, branch string
	answered      string
}

type headKey struct {
	repo, branch string
}

func newLinkIndex(renames ghrepo.Renames) *linkIndex {
	return &linkIndex{renames: renames, pulls: map[linkKey]linkEntry{}, heads: map[headKey]int{}, answered: map[linkKey]linkKey{}}
}

func (l *linkIndex) canonical(repo string) string {
	partner, paired := l.renames.Partner(repo)
	if !paired {
		return strings.ToLower(repo)
	}
	if _, partnerMoved := l.renames.MovedTo(partner); partnerMoved {
		return strings.ToLower(repo)
	}
	return strings.ToLower(partner.String())
}

func (l *linkIndex) load(linked []LinkedPullRequest) {
	loaded := &linkIndex{renames: l.renames, pulls: make(map[linkKey]linkEntry, len(linked)), heads: make(map[headKey]int, len(linked)),
		answered: map[linkKey]linkKey{}}
	for _, pull := range linked {
		loaded.put(linkKey{repo: l.canonical(pull.Repo), number: pull.Number}, linkEntry{issue: pull.Issue, branch: pull.Branch})
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pulls, l.heads, l.answered = loaded.pulls, loaded.heads, loaded.answered
}

func (l *linkIndex) replace(issue string, links []PullRequestLink) {
	named := make(map[linkKey]bool, len(links))
	for _, link := range links {
		named[linkKey{repo: l.canonical(link.Repo), number: link.Number}] = true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, entry := range l.pulls {
		if entry.issue == issue && !named[key] {
			l.drop(key)
		}
	}
	for key := range named {
		if entry, held := l.pulls[key]; !held || entry.issue != issue {
			l.put(key, linkEntry{issue: issue, branch: entry.branch, answered: entry.answered})
		}
	}
}

func (l *linkIndex) setHead(repo string, number int, branch string) {
	key := linkKey{repo: l.canonical(repo), number: number}
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, held := l.pulls[key]
	if !held || entry.branch == branch {
		return
	}
	entry.branch = branch
	l.put(key, entry)
}

func (l *linkIndex) setRepository(repo string, number int, answered, branch string) {
	key := linkKey{repo: l.canonical(repo), number: number}
	moved := l.canonical(answered)
	if _, issueBranch := claim.BranchIssue(branch); issueBranch || moved == key.repo {
		moved = ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, held := l.pulls[key]
	if !held || entry.answered == moved {
		return
	}
	entry.answered = moved
	l.put(key, entry)
}

func (l *linkIndex) put(key linkKey, entry linkEntry) {
	l.drop(key)
	l.pulls[key] = entry
	if entry.branch != "" {
		l.heads[headKey{repo: key.repo, branch: entry.branch}]++
	}
	if entry.answered != "" {
		l.answered[linkKey{repo: entry.answered, number: key.number}] = key
	}
}

func (l *linkIndex) drop(key linkKey) {
	entry, held := l.pulls[key]
	if !held {
		return
	}
	delete(l.pulls, key)
	if answered := (linkKey{repo: entry.answered, number: key.number}); entry.answered != "" && l.answered[answered] == key {
		delete(l.answered, answered)
	}
	if entry.branch == "" {
		return
	}
	head := headKey{repo: key.repo, branch: entry.branch}
	if l.heads[head] <= 1 {
		delete(l.heads, head)
		return
	}
	l.heads[head]--
}

func (l *linkIndex) linked(repo string, number int) (string, bool) {
	if l == nil {
		return "", false
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	if len(l.pulls) == 0 {
		return "", false
	}
	key := linkKey{repo: l.canonical(repo), number: number}
	if _, held := l.pulls[key]; held {
		return repo, true
	}
	if held, answered := l.answered[key]; answered {
		return held.repo, true
	}
	return "", false
}

func (l *linkIndex) headLinked(repo, branch string) (string, bool) {
	if l == nil {
		return "", false
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	if len(l.heads) == 0 {
		return "", false
	}
	canonical := l.canonical(repo)
	if l.heads[headKey{repo: canonical, branch: branch}] > 0 {
		return repo, true
	}
	for answered, held := range l.answered {
		if answered.repo == canonical && l.pulls[held].branch == branch {
			return held.repo, true
		}
	}
	return "", false
}

// LoadLinks makes linked the whole of the decoder's index of the pull requests the issues link
// (linkIndex), in place of what it held: what the daemon reads of the record at its boot, each link
// with the head branch of the pull request the record holds for it. Until the first load the index
// holds no link, so the consumers decode every pull request event and push of a branch no issue's
// name gives as they did before any issue linked a pull request.
func (c *Consumers) LoadLinks(linked []LinkedPullRequest) {
	c.links.load(linked)
}

// ReplaceLinks makes links the links of issue in the decoder's index, as the record holds them once
// a fact that replaced them (record.Store.ReplacePullRequestLinks) has committed: a link removed
// stops its pull request's events off legion/<KEY> from decoding, and a link added decodes its
// pull request's events from the call on, and the pushes of its head branch once a read of it has
// told that branch (SetLinkHead). An event delivered between the commit and the call is decoded
// against the links as they stood, and the read the link's change owes reads the pull request as
// GitHub shows it then.
func (c *Consumers) ReplaceLinks(issue string, links []PullRequestLink) {
	c.links.replace(issue, links)
}

// SetLinkHead holds branch as the head branch of repo#number, once the read of that linked pull
// request (PullRequestLinkReadDone) has committed, so a push of branch is decoded as the Push of
// that pull request (decodePush). It adds no link: a read of a pull request the index does not hold
// changes nothing.
func (c *Consumers) SetLinkHead(repo string, number int, branch string) {
	c.links.setHead(repo, number, branch)
}

// SetLinkRepository holds answered, the repository a read of the linked pull request repo#number
// answered it in (PullRequestLinkReadDone.BaseRepo), as another name of that pull request where it
// is another repository than repo, one GitHub renamed with no configured rename, which GitHub sends
// the pull request's events under, and branch, the head branch the read answered, is no issue's
// branch. Each such event, its lifecycle, its reviews, its checks settlements and the pushes of its
// head branch, is decoded under the name the index holds the link under (decodeGitHubFact), the one
// the record keeps the pull request under. The name decides only how an event is named, never
// whether the record holds a row of it, so a read may give it before its fact commits. It adds no
// link: a read of a pull request the index does not hold changes nothing.
func (c *Consumers) SetLinkRepository(repo string, number int, answered, branch string) {
	c.links.setRepository(repo, number, answered, branch)
}
