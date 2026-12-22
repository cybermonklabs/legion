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

type TaskPullRequestReadDone struct {
	PullRequestLinkReadDone
	Generation  uint64
	Task        string
	PlanVersion int
}

// linkIndex is the decoder's index of the pull requests the issues link (decision 17 of the plan
// of dispatch://INFRA-5910), held in memory beside the repositories GitHub intake hears: each
// linked pull request by its repository and number, with the issue that links it and its head
// branch. decodePullRequest takes a pull request event of a branch no issue's name gives
// (claim.BranchIssue) only for a pull request it holds, and decodePush takes a push of such a
// branch as a Push only for a head branch it holds, so an event of any other pull request of a
// heard repository still costs no transaction, as it did before any issue linked one. It is read
// on every GitHub event the consumer decodes, under a lock of its own, so a change of the links
// never waits on the consumer's filters (Consumers.mu, which SetRepositories holds across its
// JetStream call).
//
// A repository is held by its canonical name, the repository lowercased and, for either name of a
// configured rename, the name it moved to (canonical): a link, an event and a record keep the name
// they were written under, so a link written before a transfer finds the events GitHub sends after
// it, and one name of each pull request is held. Dispatch's linkedPullRequestTerms holds a link's
// repository as its URL names it, lowercased, and maps no old name of a repository to a new one.
// A read that GitHub answered in a repository of another canonical name, one GitHub renamed with
// no configured rename, holds that name of the pull request too (setRepository), unless its head
// branch is an issue's: GitHub sends the pull request's events under that name, and they decode
// under the name the index holds the link under, which is the name the record keeps its row under.
// The index holds what its caller loads (Consumers.LoadLinks) and changes (Consumers.ReplaceLinks,
// Consumers.SetLinkHead, Consumers.SetLinkRepository), and nothing else: no decode adds to it.
type linkIndex struct {
	renames ghrepo.Renames
	mu      sync.RWMutex
	// pulls is each linked pull request, keyed by its canonical repository and its number.
	pulls map[linkKey]linkEntry
	bound map[linkKey]string
	// heads counts the linked pull requests on each head branch, keyed by the canonical repository
	// and the branch: a push names a branch and no number, and two pull requests may stand on one
	// branch (D1 of dispatch://INFRA-5910).
	heads map[headKey]int
	// answered is each linked pull request a read answered in a repository of another canonical
	// name than its key's, keyed by that name and its number, to the key the index holds it under.
	answered map[linkKey]linkKey
}

type linkKey struct {
	repo   string
	number int
}

type linkEntry struct {
	issue, branch string
	// answered is the canonical name of the repository a read answered the pull request in, where
	// it is not its key's, "" otherwise.
	answered string
}

type headKey struct {
	repo, branch string
}

func newLinkIndex(renames ghrepo.Renames) *linkIndex {
	return &linkIndex{renames: renames, pulls: map[linkKey]linkEntry{}, heads: map[headKey]int{}, answered: map[linkKey]linkKey{}}
}

// canonical is the name the index holds repo under: repo lowercased, and, where repo is either
// name of a configured rename, the name the pair moved it to, lowercased. A deployment that
// configures no rename makes no lookup of the pairs, and a name with no capital allocates nothing.
func (l *linkIndex) canonical(repo string) string {
	partner, paired := l.renames.Partner(repo)
	if !paired {
		return strings.ToLower(repo)
	}
	if _, partnerMoved := l.renames.MovedTo(partner); partnerMoved {
		// The partner is the pair's from, so repo is the name the pair moved to.
		return strings.ToLower(repo)
	}
	return strings.ToLower(partner.String())
}

// load replaces everything the index holds with linked. Of two entries of one pull request, the
// later is held.
func (l *linkIndex) load(linked []LinkedPullRequest) {
	loaded := &linkIndex{renames: l.renames, pulls: make(map[linkKey]linkEntry, len(linked)), heads: make(map[headKey]int, len(linked)),
		answered: map[linkKey]linkKey{}}
	for _, pull := range linked {
		loaded.put(linkKey{repo: l.canonical(pull.Repo), number: pull.Number}, linkEntry{issue: pull.Issue, branch: pull.Branch})
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pulls, l.heads, l.answered = loaded.pulls, loaded.heads, loaded.answered
	for key, branch := range l.bound {
		l.heads[headKey{repo: key.repo, branch: branch}]++
	}
}

// replace makes links the links of issue: each pull request issue linked that links does not name
// goes, and each that links names and the index does not hold for issue is held for it, with the
// head branch and the repository a read answered it in that the index held for it before, under
// another issue's link (Dispatch lets one URL link one issue alone, so the link moved), or none. A
// pull request that stays keeps both.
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

// setHead holds branch as the head branch of repo#number where the index holds that pull request,
// and changes nothing where it does not: a read of a pull request no issue links adds none.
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

// setRepository holds answered, the repository a read of repo#number answered that pull request
// in, as another name of it where answered's canonical name is not repo's and branch, the head
// branch the read answered, is no issue's branch (claim.BranchIssue), and no other name otherwise;
// it changes nothing where the index does not hold that pull request. A pull request on an issue's
// branch is a task's own, which the record keeps under the name its own events carry: its
// lifecycle events decode under that name whether or not an issue links it (decodePullRequest),
// and so do its reviews and checks settlements, which name no branch, since they are named by
// another name only through this one.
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

// put holds entry for key, in place of what the index held for it. l.mu is held.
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

// drop takes key out of the index, with the other name a read answered it under, and its head
// branch once no other linked pull request stands on that branch. l.mu is held.
func (l *linkIndex) drop(key linkKey) {
	entry, held := l.pulls[key]
	if !held {
		return
	}
	delete(l.pulls, key)
	if answered := (linkKey{repo: entry.answered, number: key.number}); entry.answered != "" && l.answered[answered] == key {
		delete(l.answered, answered)
	}
	l.dropHead(key, entry.branch)
}

func (l *linkIndex) dropHead(key linkKey, branch string) {
	if branch == "" {
		return
	}
	head := headKey{repo: key.repo, branch: branch}
	if l.heads[head] <= 1 {
		delete(l.heads, head)
		return
	}
	l.heads[head]--
}

// linked is the name of its repository that a fact of pull request number of repo, a heard
// repository's name as GitHub spells it, carries, where an issue links that pull request: repo,
// or, for one the index holds under another name that a read answered as repo (setRepository),
// the name the index holds it under, the one the record keeps its row under. It is false where no
// issue links that pull request. A nil index, a replay's built by hand (Records), links none.
func (l *linkIndex) linked(repo string, number int) (string, bool) {
	if l == nil {
		return "", false
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	if len(l.pulls) == 0 && len(l.bound) == 0 {
		return "", false
	}
	key := linkKey{repo: l.canonical(repo), number: number}
	if _, held := l.pulls[key]; held {
		return repo, true
	}
	if _, held := l.bound[key]; held {
		return repo, true
	}
	if held, answered := l.answered[key]; answered {
		return held.repo, true
	}
	return "", false
}

// headLinked is the name of its repository that a push of branch of repo, a heard repository's
// name as GitHub spells it, carries, where branch is the head branch of a pull request an issue
// links: repo, or, for one the index holds under another name that a read answered as repo
// (setRepository), the name the index holds it under. It is false where branch heads no linked
// pull request. A nil index links none. The pull requests a read answered under another name are
// few, the links of repositories GitHub renamed with no configured rename, so they are looked
// through one by one rather than kept in an index of their own.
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

// SetBoundPullRequest keeps task work independent of Dispatch link replacements.
func (c *Consumers) SetBoundPullRequest(repo string, number int, branch string) {
	l := c.links
	key := linkKey{repo: l.canonical(repo), number: number}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropHead(key, l.bound[key])
	if branch == "" {
		delete(l.bound, key)
		return
	}
	if l.bound == nil {
		l.bound = make(map[linkKey]string)
	}
	l.bound[key] = branch
	l.heads[headKey{repo: key.repo, branch: branch}]++
}
