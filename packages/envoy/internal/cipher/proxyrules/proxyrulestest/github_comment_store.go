// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_comment_store.go
// GitHubComments is the comments a stand-in of GitHub's write routes holds, made and listed as
// GitHub makes and lists them, and the two faults of a comment write that a write's key must
// survive. GitHubStand holds its issue comments in one, and so does any other stand-in of those
// routes, so they all page a list, and hold and cut a write, alike. DropNextWrite makes the next
// comment and then has its answer cut before a byte of it is sent, which is the lost answer a
// write's key must survive: the comment exists and its caller never learns so. HoldNextWrite has the
// next comment wait before it is made until ReleaseHold, and HeldWrites says how many wait, so a
// check sends an identical write while the first is in flight and releases it when it chooses,
// rather than racing a clock.
package proxyrulestest

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GitHubComment is one comment a stand-in made, as GitHub answers it, with the installation whose
// token made it.
type GitHubComment struct {
	ID           int64     `json:"id"`
	NodeID       string    `json:"node_id"`
	Body         string    `json:"body"`
	URL          string    `json:"url"`
	HTMLURL      string    `json:"html_url"`
	CreatedAt    time.Time `json:"created_at"`
	Installation int64     `json:"-"`
}

// githubCommentsPerPage is the page GitHub lists comments in when a request names no per_page, and
// githubCommentsPageBound the largest page it lists.
const (
	githubCommentsPerPage   = 30
	githubCommentsPageBound = 100
)

// GitHubComments holds comments by the key of what holds them: an issue, or the GraphQL subject a
// stand-in keys a comment by. Its zero value holds none. It serves several callers at once, so it
// holds its records under a lock of its own.
type GitHubComments struct {
	mu    sync.Mutex
	lists map[string][]GitHubComment
	// next is the id of the last comment made, drops how many of the next comment writes have
	// their answer cut (DropNextWrite), holdNext whether the next comment write waits for release
	// before it is made (HoldNextWrite), and holding how many writes wait now (HeldWrites).
	next     int64
	drops    int
	holdNext bool
	release  chan struct{}
	holding  int
}

// DropNextWrite has the next comment Make makes made and its answer cut before a byte of it is
// sent: the connection under it is closed (HTTP/1.1) or its stream reset (HTTP/2), as a GitHub that
// made the comment and then lost the answer does. Every write after it is answered.
func (c *GitHubComments) DropNextWrite() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drops++
}

// HoldNextWrite has the next comment Make makes wait before it is made and answered until
// ReleaseHold: a GitHub slow to make it, so the write is in flight while another arrives. Every
// write after it is made at once.
func (c *GitHubComments) HoldNextWrite() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.holdNext = true
	if c.release == nil {
		c.release = make(chan struct{})
	}
}

// HeldWrites is how many comment writes wait for ReleaseHold now.
func (c *GitHubComments) HeldWrites() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.holding
}

// ReleaseHold lets every held write be made and answered, and takes back a hold no write has met.
func (c *GitHubComments) ReleaseHold() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.holdNext = false
	if c.release != nil {
		close(c.release)
		c.release = nil
	}
}

// Of is every comment key holds, in the order made, as a copy of its own.
func (c *GitHubComments) Of(key string) []GitHubComment {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.lists[key])
}

// Find is the comment whose node id is id, under whichever key holds it.
func (c *GitHubComments) Find(id string) (GitHubComment, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, list := range c.lists {
		for _, comment := range list {
			if comment.NodeID == id {
				return comment, true
			}
		}
	}
	return GitHubComment{}, false
}

// Make makes, under key, the comment that comment builds from the id it is given, first waiting
// for ReleaseHold where HoldNextWrite asked it to. It answers the comment, and whether its answer
// is to be cut (DropNextWrite): the caller then records the call as dropped and cuts the answer
// with panic(http.ErrAbortHandler), which net/http answers by closing the connection or resetting
// the stream, after the comment is made.
func (c *GitHubComments) Make(key string, comment func(id int64) GitHubComment) (made GitHubComment, cut bool) {
	c.mu.Lock()
	var release chan struct{}
	if c.holdNext {
		c.holdNext, release = false, c.release
		c.holding++
	}
	c.mu.Unlock()
	if release != nil {
		<-release
		c.mu.Lock()
		c.holding--
		c.mu.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	made = c.add(key, comment)
	if cut = c.drops > 0; cut {
		c.drops--
	}
	return made, cut
}

// Place makes, under key, the comment that comment builds from the id it is given, held and cut
// by nothing: a comment another writer made, which a row places.
func (c *GitHubComments) Place(key string, comment func(id int64) GitHubComment) GitHubComment {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.add(key, comment)
}

// add is Place under c.mu.
func (c *GitHubComments) add(key string, comment func(id int64) GitHubComment) GitHubComment {
	if c.lists == nil {
		c.lists = map[string][]GitHubComment{}
	}
	c.next++
	made := comment(c.next)
	c.lists[key] = append(c.lists[key], made)
	return made
}

// Page is one page of key's comments as GitHub lists them at path for query: those made at or
// after the query's since, oldest first, per_page of them (githubCommentsPerPage where it names
// none, at most githubCommentsPageBound) from its page (1 where it names none), never nil; and
// GitHub's Link header naming the next, last, first and previous pages, each with the query's
// other parameters, or "" where the list is one page.
func (c *GitHubComments) Page(key, path string, query url.Values) ([]GitHubComment, string) {
	since, _ := time.Parse(time.RFC3339, query.Get("since"))
	listed := []GitHubComment{}
	for _, comment := range c.Of(key) {
		if !comment.CreatedAt.Before(since) {
			listed = append(listed, comment)
		}
	}
	perPage := githubCommentsPerPage
	if n, err := strconv.Atoi(query.Get("per_page")); err == nil && n > 0 {
		perPage = min(n, githubCommentsPageBound)
	}
	page := 1
	if n, err := strconv.Atoi(query.Get("page")); err == nil && n > 0 {
		page = n
	}
	last := max(1, (len(listed)+perPage-1)/perPage)
	start, end := min((page-1)*perPage, len(listed)), min(page*perPage, len(listed))
	rest := url.Values{}
	for name, values := range query {
		if name != "page" && name != "per_page" {
			rest[name] = values
		}
	}
	prefix := ""
	if len(rest) > 0 {
		prefix = rest.Encode() + "&"
	}
	link := func(n int, rel string) string {
		return fmt.Sprintf(`<https://api.github.com%s?%sper_page=%d&page=%d>; rel="%s"`, path, prefix, perPage, n, rel)
	}
	var links []string
	if page < last {
		links = append(links, link(page+1, "next"), link(last, "last"))
	}
	if page > 1 {
		links = append(links, link(1, "first"), link(page-1, "prev"))
	}
	return listed[start:end], strings.Join(links, ", ")
}
