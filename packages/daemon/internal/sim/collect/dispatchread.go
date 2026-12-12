package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The largest pages Dispatch serves of the whole event log, of a project's issues and of an
// issue's own event log.
const (
	eventLogPage = 1000
	issuesPage   = 250
	eventsPage   = 200
)

// errNotFound is what Dispatch or GitHub answered 404 for: an issue Dispatch does not have, or a
// pull request GitHub does not have.
var errNotFound = errors.New("the server answered 404 Not Found")

// dispatchReader reads Dispatch's API with GET alone: at Dispatch's URL, the token in the
// Authorization header of each request and nowhere else, or through the unix socket of a
// `dispatch proxy`, which sends each request on with its session's own credential, so the reader
// sends none.
type dispatchReader struct {
	base   string
	token  string
	client *http.Client
	wait   func(ctx context.Context, d time.Duration) error
	reads  *int
	mu     *sync.Mutex
}

// proxyBase is the base of each request the reader sends through a proxy's socket: the proxy
// reads no host of a URL, only the path and the query written after it.
const proxyBase = "http://dispatch"

// newDispatchReader is the reader of the Dispatch cfg names, counting its reads under mu.
func newDispatchReader(cfg Config, reads *int, mu *sync.Mutex) *dispatchReader {
	r := &dispatchReader{
		base:   strings.TrimRight(cfg.DispatchURL, "/"),
		token:  cfg.DispatchToken,
		client: &http.Client{Timeout: time.Minute},
		wait:   waitOf(cfg),
		reads:  reads,
		mu:     mu,
	}
	if socket := cfg.DispatchProxySocket; socket != "" {
		r.base, r.token = proxyBase, ""
		// A transport of its own rather than the default one, which sends a request through the
		// HTTP proxy the environment names with the whole URL as its target: `dispatch proxy`
		// refuses a target that names a host.
		var dialer net.Dialer
		r.client.Transport = &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socket)
			},
		}
	}
	return r
}

// get reads target, a path of Dispatch's API with its query, into into. A read Dispatch refuses
// for now (429, a 5xx, no answer) is tried again with a growing wait; a 404 is errNotFound.
func (r *dispatchReader) get(ctx context.Context, target string, into any) error {
	var body []byte
	err := retry(ctx, r.wait, func(err error) bool {
		var refused *serverRefusal
		if errors.As(err, &refused) {
			return refused.status == http.StatusTooManyRequests || refused.status >= 500
		}
		return errors.Is(err, errUnanswered)
	}, func() (err error) {
		body, err = r.read(ctx, target)
		return err
	})
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("collect: Dispatch's answer of GET %s does not read: %w", target, err)
	}
	return nil
}

// read sends one GET to Dispatch and answers its body.
func (r *dispatchReader) read(ctx context.Context, target string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+target, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	if r.token != "" {
		request.Header.Set("Authorization", "Bearer "+r.token)
	}
	r.mu.Lock()
	*r.reads++
	r.mu.Unlock()
	response, err := r.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("collect: GET %s: %w: %w", target, errUnanswered, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("collect: GET %s: %w: %w", target, errUnanswered, err)
	}
	if response.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("collect: GET %s: %w", target, errNotFound)
	}
	if response.StatusCode/100 != 2 {
		return nil, &serverRefusal{what: "Dispatch", target: target, status: response.StatusCode,
			body: string(trimBody(body))}
	}
	return body, nil
}

// issueFacts is what a collection keeps of one issue: the repository its events name, the
// issues they name beside it, each parent they show, and the pull requests they move from one
// issue to another. todos is each moment the issue entered Legion's line at todo from no status
// or from one out of the workflow (raw.OutOfWorkflow), where a root's tree starts a generation: a
// todo written over a status in the workflow, the retry of a held root among them, starts none.
type issueFacts struct {
	repo         string
	related      []string
	parents      []string
	attributions []raw.DispatchAttribution
	todos        []time.Time
	lastStatus   string
}

// readDispatch reads, with GET alone, the project's settings events and the events of every
// issue the window's lines, the project's listing or Dispatch's event log names, of every issue
// of another project whose events link a pull request of the window's repositories (readLinked),
// of every blocker and child those name, and of every issue on the Dispatch parent chain of each
// of those, in any project, up to raw.AncestorLevels above it. It writes each issue's events as
// an input of the raw directory and keeps each issue Dispatch does not have.
func (c *collection) readDispatch(ctx context.Context) error {
	// Reuse first-read details independently of event discovery: zero-event and missing
	// outcomes may be read again, but their earlier immutable facts must not be replaced.
	if c.earlier != nil {
		for _, name := range sortedKeys(c.earlier.takes) {
			if strings.HasPrefix(name, raw.RawIssuesDir+"/") {
				if _, _, err := c.reuseDispatch(name); err != nil {
					return err
				}
			}
		}
	}
	if c.finished != nil || c.cfg.RefreshLogs {
		return c.restoreDispatch(ctx)
	}
	if err := c.discoverIssues(ctx); err != nil {
		return err
	}
	if err := c.readIssues(ctx, c.discovered.Lines); err != nil {
		return err
	}
	if _, err := c.readRelated(ctx, c.discovered.Lines); err != nil {
		return err
	}
	// Every issue of the project, so that a signal which reads every ask of the project reads
	// them all: the listing's, and the event log's too, since a listing read a page at a time can
	// miss an issue whose status or rank changed between two pages.
	rest := map[string]bool{}
	gone := c.goneKeys()
	for _, key := range slices.Concat(c.discovered.Listed, c.discovered.Logged) {
		if _, held := c.issues[key]; !held && !gone[key] {
			rest[key] = true
		}
	}
	if err := c.readIssues(ctx, sortedKeys(rest)); err != nil {
		return err
	}
	if err := c.readLinked(ctx); err != nil {
		return err
	}
	if err := c.readAncestors(ctx, slices.Collect(maps.Keys(c.issues))); err != nil {
		return err
	}
	return c.finishIssueReads()
}

// readLinked reads each issue of another project whose events, as Dispatch's event log holds
// them, link a pull request of a repository the issues read so far or the window's lines name:
// the issue such a pull request is linked to, whose priority and board rank the window carries.
// The links are the discovery's (issueDiscovery.Linked), so a resume reads the issues the first
// read of the log named.
func (c *collection) readLinked(ctx context.Context) error {
	if len(c.discovered.Linked) == 0 {
		return nil
	}
	named := map[string]bool{}
	for _, facts := range c.issues {
		named[strings.ToLower(facts.repo)] = true
		for _, moved := range facts.attributions {
			named[strings.ToLower(moved.Repo)] = true
		}
	}
	for _, read := range c.lines.reads {
		named[strings.ToLower(read.repo)] = true
	}
	gone := c.goneKeys()
	var reads []string
	for _, key := range sortedKeys(c.discovered.Linked) {
		if _, held := c.issues[key]; held || gone[key] {
			continue
		}
		if slices.ContainsFunc(c.discovered.Linked[key], func(repo string) bool { return named[repo] }) {
			reads = append(reads, key)
		}
	}
	return c.readIssues(ctx, reads)
}

// linkedRepos is each repository, in lower case, a pull request the event's external_links name
// is of: the payload member the window's reader reads an issue's links from (raw.PullRequestLinks).
func linkedRepos(event json.RawMessage) []string {
	var named struct {
		Payload struct {
			ExternalLinks []json.RawMessage `json:"external_links"`
		} `json:"payload"`
	}
	if json.Unmarshal(event, &named) != nil {
		return nil
	}
	var repos []string
	for repo := range raw.PullRequestLinks(named.Payload.ExternalLinks) {
		repos = append(repos, strings.ToLower(repo))
	}
	return repos
}

// readProjectLog pages Dispatch's whole event log from its first event until a page holds an
// event created at or after the inputs' end or the log ends, and keeps, of the events created
// before that end, the project's settings events, verbatim and in the log's order, the key of
// each issue of the project an event names, and the key of each issue of another project whose
// event links a pull request, with the repositories, in lower case, of the pull requests its
// events link. The settings events before the reach are kept too: they set what holds at its
// start.
func (c *collection) readProjectLog(ctx context.Context) ([]json.RawMessage, []string, map[string][]string, error) {
	settings := []json.RawMessage{}
	keys := map[string]bool{}
	linked := map[string][]string{}
	for after := int64(0); ; {
		query := url.Values{"after": {strconv.FormatInt(after, 10)}, "limit": {strconv.Itoa(eventLogPage)}}
		var page json.RawMessage
		if err := c.dispatch.get(ctx, "/api/v1/events/log?"+query.Encode(), &page); err != nil {
			return nil, nil, nil, fmt.Errorf("collect: read Dispatch's event log after the event %d: %w", after, err)
		}
		events, err := raw.ParseEventLogPage(page)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("collect: Dispatch's event log after the event %d: %w", after, err)
		}
		done := len(events) < eventLogPage
		for _, event := range events {
			after = event.ID
			var head struct {
				IssueKey  *string    `json:"issue_key"`
				CreatedAt *time.Time `json:"created_at"`
			}
			if err := json.Unmarshal(event.Event, &head); err != nil || head.CreatedAt == nil {
				return nil, nil, nil, fmt.Errorf("collect: the event %d of Dispatch's event log carries no created_at", event.ID)
			}
			if !head.CreatedAt.Before(c.end) {
				done = true
				continue
			}
			if event.Project != c.cfg.Project {
				if head.IssueKey != nil && *head.IssueKey != "" {
					for _, repo := range linkedRepos(event.Event) {
						if !slices.Contains(linked[*head.IssueKey], repo) {
							linked[*head.IssueKey] = append(linked[*head.IssueKey], repo)
						}
					}
				}
				continue
			}
			if strings.HasPrefix(event.Type, "settings.") {
				if _, err := raw.ParseSettingsEvent(event.Event); err != nil {
					return nil, nil, nil, fmt.Errorf("collect: %w", err)
				}
				settings = append(settings, event.Event)
			}
			if head.IssueKey != nil && *head.IssueKey != "" {
				keys[*head.IssueKey] = true
			}
		}
		if done {
			for key := range linked {
				slices.Sort(linked[key])
			}
			return settings, sortedKeys(keys), linked, nil
		}
	}
}

// listIssues is the key of every issue of the project, of every status, read from Dispatch's
// listing a page at a time until it has read as many as the listing holds or a page holds none.
func (c *collection) listIssues(ctx context.Context) ([]string, error) {
	keys := map[string]bool{}
	for offset := 0; ; {
		query := url.Values{
			"project": {c.cfg.Project},
			"limit":   {strconv.Itoa(issuesPage)},
			"offset":  {strconv.Itoa(offset)},
		}
		var body json.RawMessage
		if err := c.dispatch.get(ctx, "/api/v1/issues?"+query.Encode(), &body); err != nil {
			return nil, fmt.Errorf("collect: list %s's issues at the offset %d: %w", c.cfg.Project, offset, err)
		}
		page, err := raw.ParseIssuePage(body)
		if err != nil {
			return nil, fmt.Errorf("collect: the page of %s's issues at the offset %d: %w", c.cfg.Project, offset, err)
		}
		for _, issue := range page.Issues {
			keys[issue.Key] = true
		}
		if offset += len(page.Issues); len(page.Issues) == 0 || offset >= page.Total {
			return sortedKeys(keys), nil
		}
	}
}

// readRelated reads one hop of blockers and children named by keys, without reading a held or
// missing issue again. It returns the whole related set, including held inputs, as ancestor
// walk seeds. Related issues do not themselves start another related-issue walk.
func (c *collection) readRelated(ctx context.Context, keys []string) ([]string, error) {
	related := map[string]bool{}
	for _, key := range keys {
		if facts := c.issues[key]; facts != nil {
			for _, key := range facts.related {
				related[key] = true
			}
		}
	}
	gone := c.goneKeys()
	keys = sortedKeys(related)
	var reads []string
	for _, key := range keys {
		if _, held := c.issues[key]; !held && !gone[key] {
			reads = append(reads, key)
		}
	}
	return keys, c.readIssues(ctx, reads)
}

// readIssues reads the detail and the whole event log of each of keys, at most the
// configuration's concurrency at once, writing each issue's events as an input of the raw
// directory. An issue Dispatch does not have is kept as missing, and nothing of it is written.
func (c *collection) readIssues(ctx context.Context, keys []string) error {
	limit := c.cfg.Concurrency
	if limit <= 0 {
		limit = DefaultConcurrency
	}
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(limit)
	for _, key := range keys {
		group.Go(func() error { return c.readIssue(ctx, key) })
	}
	return group.Wait()
}

// readIssue reads one issue's detail and events: its events before the inputs' end are an input
// of the raw directory, and what they name is the collection's to read on from (issueFacts).
func (c *collection) readIssue(ctx context.Context, key string) error {
	name := rawPath(raw.RawEventsDir, key+".jsonl")
	if c.takes(name) {
		read, held := c.keptIssue(key)
		if !held {
			return fmt.Errorf("collect: %s holds no first-read links for the reused issue %s", collectIssuesFile, key)
		}
		return c.reuseIssue(key, read)
	}
	detailName := rawPath(raw.RawIssuesDir, key+".json")
	var body json.RawMessage
	read, completed := c.keptIssue(key)
	if c.takes(detailName) && (!completed || (!read.Missing && read.Events > 0)) {
		// Resume the first read from its retained detail. A positive outcome can
		// be journaled before its events file is published; only completed
		// zero-event or missing outcomes need live detail rediscovery.
		content, _, err := c.held(detailName)
		if err != nil {
			return err
		}
		body = content
	} else {
		// Completed zero-event and missing outcomes still need live rediscovery.
		err := c.dispatch.get(ctx, "/api/v1/issues/"+url.PathEscape(key), &body)
		if errors.Is(err, errNotFound) {
			if err := c.keepIssueRead(issueRead{Key: key, Missing: true}); err != nil {
				return err
			}
			c.gone(key)
			return nil
		}
		if err != nil {
			return fmt.Errorf("collect: read the issue %s from Dispatch: %w", key, err)
		}
	}
	issue, err := raw.ParseIssue(body)
	if err != nil {
		return fmt.Errorf("collect: the issue %s: %w", key, err)
	}
	persistDetail := !c.takes(detailName)
	if persistDetail && c.finished != nil {
		// A later discovery read must not fill creation in an older completed
		// recording. A previously missing issue, however, has no first detail yet.
		_, recordedEvents := c.finished.Files[name]
		read, held := c.keptIssue(key)
		persistDetail = !recordedEvents && (!held || read.Missing)
	}
	if persistDetail {
		if err := c.put(detailName, body); err != nil {
			return err
		}
	}
	facts := &issueFacts{}
	if issue.Parent != "" {
		facts.parents = append(facts.parents, issue.Parent)
	}
	facts.related = append(facts.related, issue.BlockedBy...)

	var events []json.RawMessage
	for after := int64(0); ; {
		query := url.Values{"limit": {strconv.Itoa(eventsPage)}, "after": {strconv.FormatInt(after, 10)}}
		var page []json.RawMessage
		err := c.dispatch.get(ctx, "/api/v1/issues/"+url.PathEscape(key)+"/events?"+query.Encode(), &page)
		if errors.Is(err, errNotFound) {
			if err := c.keepIssueRead(issueRead{Key: key, Missing: true}); err != nil {
				return err
			}
			c.gone(key)
			return nil
		}
		if err != nil {
			return fmt.Errorf("collect: read the events of %s from Dispatch: %w", key, err)
		}
		for _, element := range page {
			event, err := raw.ParseDispatchEvent(element)
			if err != nil {
				return fmt.Errorf("collect: an event of %s: %w", key, err)
			}
			if event.Seq <= after {
				return fmt.Errorf("collect: Dispatch serves the event %d of %s after the event %d", event.Seq, key, after)
			}
			after = event.Seq
			if !event.At.Before(c.end) {
				continue
			}
			events = append(events, element)
			facts.keep(event, element)
		}
		if len(page) < eventsPage {
			break
		}
	}
	if err := c.keepIssueRead(issueRead{
		Key: key, Parent: issue.Parent, BlockedBy: issue.BlockedBy, Events: len(events),
	}); err != nil {
		return err
	}
	if len(events) > 0 {
		if err := c.putLines(name, events, true); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.issues[key] = facts
	return nil
}

// gone keeps an issue Dispatch answered it does not have.
func (c *collection) gone(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Contains(c.missing, key) {
		c.missing = append(c.missing, key)
		slices.Sort(c.missing)
	}
}

// goneKeys is each issue Dispatch has answered it does not have, as a set: a GET of one of
// them would answer 404 again and keep it once more.
func (c *collection) goneKeys() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	gone := make(map[string]bool, len(c.missing))
	for _, key := range c.missing {
		gone[key] = true
	}
	return gone
}

// keep adds what one event of the issue names to its facts: the repository, the issues it names
// beside its own, each parent it shows, and the pull request an attribution moves.
func (f *issueFacts) keep(event raw.DispatchEvent, element json.RawMessage) {
	if event.Attribution != nil {
		f.attributions = append(f.attributions, *event.Attribution)
	}
	if event.Issue != nil {
		if event.Issue.Status == "todo" && (f.lastStatus == "" || raw.OutOfWorkflow(f.lastStatus)) {
			f.todos = append(f.todos, event.At)
		}
		f.lastStatus = event.Issue.Status
		f.related = append(f.related, event.Issue.BlockedBy...)
		if event.Issue.Parent != "" && !slices.Contains(f.parents, event.Issue.Parent) {
			f.parents = append(f.parents, event.Issue.Parent)
		}
	}
	var named struct {
		Payload struct {
			Repo         *string `json:"repo"`
			ResolvedRepo *string `json:"resolved_repo"`
			ChildKey     string  `json:"child_key"`
		} `json:"payload"`
	}
	if json.Unmarshal(element, &named) != nil {
		return
	}
	switch {
	case named.Payload.ResolvedRepo != nil && *named.Payload.ResolvedRepo != "":
		f.repo = *named.Payload.ResolvedRepo
	case f.repo == "" && named.Payload.Repo != nil && *named.Payload.Repo != "":
		f.repo = *named.Payload.Repo
	}
	if named.Payload.ChildKey != "" {
		f.related = append(f.related, named.Payload.ChildKey)
	}
}

// readAncestors reads each parent chain above keys, up to raw.AncestorLevels, and keeps each
// missing ancestor. It reads keys as a set in sorted order, so a caller passes them in any order.
// It walks held ancestors too, without another read, so a finished resume follows new links
// without restarting the depth bound above every held ancestor.
func (c *collection) readAncestors(ctx context.Context, keys []string) error {
	tried := map[string]bool{}
	for _, key := range keys {
		tried[key] = true
	}
	gone := c.goneKeys()
	missing := map[string]bool{}
	level := sortedKeys(tried)
	for depth := 1; depth <= raw.AncestorLevels && len(level) > 0; depth++ {
		parents := map[string]bool{}
		for _, key := range level {
			facts := c.issues[key]
			if facts == nil {
				continue
			}
			for _, parent := range facts.parents {
				switch {
				case gone[parent]:
					missing[parent] = true
				case !tried[parent]:
					parents[parent] = true
				}
			}
		}
		next := sortedKeys(parents)
		var reads []string
		for _, key := range next {
			if _, held := c.issues[key]; !held {
				reads = append(reads, key)
			}
		}
		if err := c.readIssues(ctx, reads); err != nil {
			return err
		}
		for _, key := range c.missing {
			if !gone[key] {
				gone[key], missing[key] = true, true
			}
		}
		level = nil
		for _, key := range next {
			tried[key] = true
			if _, held := c.issues[key]; held {
				level = append(level, key)
			}
		}
	}
	// The window lists each of these among the inputs it lacks: the reader of the raw directory
	// makes that entry itself, from the manifest's own list, with the issues below the ancestor
	// that needed the priority it resolves (raw.Build).
	c.ancestors = sortedKeys(missing)
	return nil
}
