package question

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	searchLimit          = 10
	hitsKept             = 6
	targetsKept          = 3
	childThreadsRead     = 4
	hitThreadsRead       = 2
	subjectHits          = 3
	fewLines             = 3
	subjectWordsMax      = 8
	namedIssuesRead      = 10
	subjectsOffered      = 8
	listPage             = 200
	listPages            = 4
	projectsPage         = 200
	projectPages         = 5
	projectPagesAll      = 50
	commentsRead         = 100
	messagesRead         = 50
	asksRead             = 50
	eventsRead           = 100
	projectDocumentsRead = 100
	documentsNamedRead   = 2
	itemChars            = 3000
	suggestedChars       = 500
	planChars            = 6000
	documentChars        = 12000
	fileBytesRead        = 4 << 20
	workIssuesKept       = 12
	sessionWordsChars    = 600
	peoplePage           = 200
	peoplePages          = 5
	rosterPage           = 200
	rosterPages          = 5
	rosterPasses         = 3
)

var issueKey = regexp.MustCompile(`(?i)\b` + keyshape.IssueKeyShape + `\b`)

// meWords are the words a person uses for themselves, which Dispatch answers with their own login.
var meWords = regexp.MustCompile(`(?i)\b(me|my|mine|myself|i|i'm|im|i've)\b`)

type meRead struct {
	Person *string `json:"person"`
}

type userRead struct {
	Login string  `json:"login"`
	Name  *string `json:"name"`
}

// namesMe says whether the question speaks of the person who asks it.
func (a *answer) namesMe() bool { return meWords.MatchString(a.request.Words) }

// readMe reads who is asking, and their name, so that "me" and "my" in a question mean one person
// to the judgments and to the writer.
func (a *answer) readMe(ctx context.Context) error {
	if !a.namesMe() {
		return nil
	}
	var me meRead
	_, found, err := a.get(ctx, "Read who is asking", "/api/v2/me", &me)
	if err != nil {
		return err
	}
	if !found || me.Person == nil || *me.Person == "" {
		a.facts = append(a.facts, `The question says "me", "my" or "I", and Dispatch could not read who is asking: say that it could not, and never answer for somebody else.`)
		return nil
	}
	a.me = strings.ToLower(*me.Person)
	mine := func(rows []userRead) bool {
		return slices.ContainsFunc(rows, func(person userRead) bool { return strings.EqualFold(person.Login, a.me) })
	}
	people, err := readPages(ctx, a.get, pageList[userRead]{label: "Read the people", path: "/api/v2/users", limit: peoplePage, pages: peoplePages,
		key: func(person userRead) string { return strings.ToLower(person.Login) }, enough: mine}, paged[userRead]{})
	if err != nil {
		return err
	}
	for _, person := range people.rows {
		if strings.EqualFold(person.Login, a.me) && person.Name != nil {
			a.meName = strings.TrimSpace(*person.Name)
		}
	}
	a.facts = append(a.facts, fmt.Sprintf(`The person asking is %s. "Me", "my" and "I" in the question mean that person.`, a.person()))
	return nil
}

// person is the words for the person who asks: their name and login where Dispatch holds a name.
func (a *answer) person() string {
	if a.meName != "" {
		return a.meName + " (" + a.me + ")"
	}
	return a.me
}

type projectRead struct {
	Key        string  `json:"key"`
	Name       string  `json:"name"`
	Repository *string `json:"default_repository"`
	OpenAsks   int     `json:"open_asks"`
}

type hit struct {
	Kind  string `json:"kind"`
	Owner struct {
		Kind       string `json:"kind"`
		Key        string `json:"key"`
		Title      string `json:"title"`
		Status     string `json:"status"`
		Project    string `json:"project"`
		Slug       string `json:"slug"`
		ArtifactID string `json:"artifact_id"`
		Name       string `json:"name"`
	} `json:"owner"`
	Artifact *struct {
		Slug string `json:"slug"`
		Name string `json:"name"`
	} `json:"artifact"`
	ID      string `json:"id"`
	Snippet string `json:"snippet"`
	Href    string `json:"href"`
	subject bool
}

type answer struct {
	run          Run
	request      Request
	page         *issueRead
	pageDocument *artifactRead
	projects     []projectRead
	projectsRead paged[projectRead]
	namedFile    bool
	hits         []hit
	look         firstLook
	issues       map[string]issueRead
	cites        []citation
	cited        map[string]int
	facts        []string
	blocks       []going.BlockData
	shaped       bool
	lists        map[string]listed
	roster       []rosterRow
	rosterRead   *paged[rosterRow]
	others       []string
	withs        map[string]issueRead
	said         map[string]spoken
	judged       map[string]string
	workWhole    bool
	about        []string
	listed       bool
	missed       bool
	missedReads  []string
	notes        []string
	counted      string
	none         bool
	answering    []string
	planted      []string
	unjudged     bool
	uncalled     []string
	general      map[string]bool
	claimTitles  map[string]string
	me           string
	meName       string
	catalogued   bool
	made         map[string]Read
	early        map[string]Read
}

func newAnswer(run Run, request Request) *answer {
	return &answer{run: run, request: request, issues: map[string]issueRead{}, cited: map[string]int{}, lists: map[string]listed{}, claimTitles: map[string]string{},
		made: map[string]Read{}, said: map[string]spoken{}, judged: map[string]string{}}
}

func (a *answer) get(ctx context.Context, label, path string, into any) (Read, bool, error) {
	return a.getRead(ctx, label, path, into, false)
}

func (a *answer) getPart(ctx context.Context, label, path string) (Read, bool, error) {
	return a.getRead(ctx, label, path, nil, true)
}

func (a *answer) getRead(ctx context.Context, label, path string, into any, part bool) (Read, bool, error) {
	read, early := a.early[path]
	if early {
		delete(a.early, path)
	} else {
		var err error
		if read, err = a.run.Get(ctx, label, path); err != nil {
			return read, false, err
		}
	}
	a.made[path] = read
	if why := unreadWhy(read); why != "" {
		a.unread(label, why)
		return read, false, nil
	}
	if read.Status == http.StatusNotFound || read.Status == http.StatusGone {
		return read, false, nil
	}
	if read.Cut && !part {
		a.unread(label, "its answer is too large to read")
		return read, false, nil
	}
	if into == nil {
		return read, true, nil
	}
	if err := decode(read.Body, into); err != nil {
		a.unread(label, "its answer did not read as Dispatch's answer")
		return read, false, nil
	}
	return read, true, nil
}

func unreadWhy(read Read) string {
	switch status := read.Status; {
	case read.Unread != "":
		return read.Unread
	case status/100 == 2, status == http.StatusNotFound, status == http.StatusGone:
		return ""
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "you may not read it"
	case status == http.StatusServiceUnavailable || status == http.StatusTooManyRequests:
		return "Dispatch was too busy to answer it"
	case status/100 == 5:
		return "Dispatch could not answer it now"
	}
	return "Dispatch refused it"
}

// unread records a read that did not answer, so that the answer says what it could not read
// and never says that Dispatch holds nothing because of it.
func (a *answer) unread(label, why string) {
	said := fmt.Sprintf("This read did not answer: %q, because %s. Say in a few words that this part was not read, and why, and answer from what the other reads hold. Never say that Dispatch holds nothing about it.", label, why)
	if !slices.Contains(a.facts, said) {
		a.facts = append(a.facts, said)
	}
	if !slices.Contains(a.missedReads, label) {
		a.missedReads = append(a.missedReads, label)
	}
	a.missed = true
}

func (a *answer) cite(item Item, body string) string {
	if at, held := a.cited[item.Href]; held {
		if body != "" && !strings.Contains(a.cites[at].text, body) {
			a.cites[at].text += "\n" + body
		}
		return a.cites[at].ref
	}
	ref := strconv.Itoa(len(a.cites) + 1)
	a.cited[item.Href] = len(a.cites)
	a.cites = append(a.cites, citation{Item: item, ref: ref, text: body})
	return ref
}

func (a *answer) citeIssue(issue issueRead, body string) string {
	if a.withs == nil {
		a.withs = map[string]issueRead{}
	}
	if _, held := a.withs[strings.ToUpper(issue.Key)]; !held {
		a.withs[strings.ToUpper(issue.Key)] = issue
	}
	return a.cite(Item{Kind: "issue", ID: issue.Key, Title: issue.Title, Href: issueHref(issue.Key)}, body)
}

func (a *answer) gather(ctx context.Context) error {
	settled := a.lookAtSubject(ctx)
	a.run.Hold()
	read := a.readFirst(ctx)
	found, err := settled()
	if err != nil {
		return err
	}
	if read != nil {
		return read
	}
	if !found.Answers {
		if err := a.run.Release(ctx, false); err != nil {
			return err
		}
		return ErrUnasked
	}
	a.request.ThenPlan = a.request.ThenPlan || found.ThenPlan
	if a.look.generalOnly() && !a.look.web && (a.searchMatches() || a.hitsHold(ctx)) {
		a.look.records = true
	}
	if a.look.generalOnly() {
		look := a.look
		*a = *newAnswer(a.run, a.request)
		a.look = look
		if err := a.run.Release(ctx, false); err != nil || !look.web {
			return err
		}
		return a.searchWeb(ctx, a.chosenSearchWords())
	}
	if err := a.run.Release(ctx, true); err != nil {
		return err
	}
	if a.look.web {
		if err := a.searchWeb(ctx, a.chosenSearchWords()); err != nil {
			return err
		}
	}
	if err := a.readProjects(ctx, projectPages); err != nil {
		return err
	}
	if err := a.readMe(ctx); err != nil {
		return err
	}
	if err := a.judgeFirst(ctx); err != nil {
		return err
	}
	targets := a.targets()
	a.about = targets
	for at, key := range targets {
		if err := a.readIssue(ctx, key, len(targets) == 1, at < targetsKept); err != nil {
			return err
		}
	}
	if len(targets) > targetsKept {
		a.facts = append(a.facts, fmt.Sprintf("Of %s, Dispatch read the record alone, with its status, owner and claim, and none of its comments, asks, messages or documents.",
			strings.Join(targets[targetsKept:], ", ")))
	}
	if len(targets) == 1 {
		if err := a.searchSubject(ctx, targets[0]); err != nil {
			return err
		}
	}
	if len(targets) > 0 || !a.wantsListing(targets) {
		if err := a.readHits(ctx, targets); err != nil {
			return err
		}
	}
	if a.look.work && len(targets) == 0 && !a.wantsListing(targets) {
		if err := a.readWork(ctx); err != nil {
			return err
		}
	}
	if a.look.work {
		if err := a.readRoster(ctx); err != nil {
			return err
		}
	}
	if a.wantsListing(targets) {
		if err := a.list(ctx, targets); err != nil {
			return err
		}
	}
	if err := a.readProjectDocuments(ctx); err != nil {
		return err
	}
	if err := a.readCatalogue(ctx); err != nil {
		return err
	}
	if err := a.readScopeAsks(ctx); err != nil {
		return err
	}
	a.citeSessions()
	if a.look.work && len(targets) == 0 {
		a.sayAgentsWork()
	}
	return a.readOutside(ctx)
}

func (a *answer) readScopeAsks(ctx context.Context) error {
	scope := a.scope()
	at := slices.IndexFunc(a.projects, func(p projectRead) bool { return p.Key == scope })
	if scope == "" || at < 0 || a.projects[at].OpenAsks == 0 {
		return nil
	}
	asks, err := a.listAll(ctx, openAsks, scope)
	if err != nil || len(asks.steps) == 0 {
		return err
	}
	a.sayPart(asks)
	a.citeRows(asks.rows, true)
	return nil
}

// readFirst reads what every question about Dispatch needs first: the issue of the page it was
// asked on, and a search for its words.
func (a *answer) readFirst(ctx context.Context) error {
	if a.request.Issue != "" {
		var page issueRead
		if _, found, err := a.get(ctx, "Read "+a.request.Issue, "/api/v2/issues/"+escapedPath(a.request.Issue), &page); err != nil {
			return err
		} else if found {
			a.page = &page
			a.issues[page.Key] = page
		}
	}
	if err := a.readPageDocument(ctx); err != nil {
		return err
	}
	var found list[hit]
	if searched, _ := text.HeadUnits16(strings.TrimSpace(a.request.Words), contracts.SearchQueryMax); len([]rune(searched)) >= 2 {
		if _, _, err := a.get(ctx, fmt.Sprintf("Searched Dispatch for “%s”", a.request.Words),
			"/api/v2/search-results?"+query(map[string]string{"q": searched, "limit": strconv.Itoa(searchLimit)}), &found); err != nil {
			return err
		}
	}
	a.hits = found.Items
	return nil
}

// searchSubject searches Dispatch for the title of the one issue the question is about, where the
// question's words do not hold it, so that what other issues say of its subject reaches the answer.
// The hits on other issues come before those of the question's own words, and take none of their
// places: readHits keeps and ranks the hits of each search on their own.
func (a *answer) searchSubject(ctx context.Context, key string) error {
	label, path, wanted := a.subjectSearch(key)
	if !wanted {
		return nil
	}
	var found list[hit]
	if _, read, err := a.get(ctx, label, path, &found); err != nil || !read {
		return err
	}
	seen := map[string]bool{}
	for _, earlier := range a.hits {
		seen[earlier.Kind+" "+earlier.ID] = true
	}
	var first []hit
	for _, found := range found.Items {
		if owner := found.issue(); owner != "" && owner != key && !seen[found.Kind+" "+found.ID] && len(first) < subjectHits {
			found.subject = true
			first = append(first, found)
		}
	}
	a.hits = append(first, a.hits...)
	return nil
}

// subjectSearch is the search for the title of the issue key that searchSubject makes, where the
// question's words do not hold its title.
func (a *answer) subjectSearch(key string) (label, path string, wanted bool) {
	issue, held := a.issues[key]
	if !held {
		return "", "", false
	}
	words, asked := subjectWords(issue.Title), contentWords(a.request.Words)
	if !slices.ContainsFunc(words, func(word string) bool { return !asked[singular(word)] }) {
		return "", "", false
	}
	searched := strings.Join(words, " ")
	return fmt.Sprintf("Searched Dispatch for “%s”, the subject of %s", searched, key),
		"/api/v2/search-results?" + query(map[string]string{"q": searched, "limit": strconv.Itoa(searchLimit)}), true
}

// readAhead makes side by side the reads that a question about one issue makes of it in any case:
// the first pages of its threads, its sub-issues, its documents, the issues it blocks, and the
// search for its subject, so that none of them waits for another. Each get of one of their paths
// that follows takes its read.
func (a *answer) readAhead(ctx context.Context, issue issueRead, path string) error {
	childrenLabel, childrenPath := childrenOf(issue.Key)
	blocksLabel, blocksPath := blocksOf(issue.Key)
	labels := []string{threadLabel("comments", issue.Key), threadLabel("asks", issue.Key), threadLabel("messages", issue.Key),
		childrenLabel, documentsLabel(issue.Key), blocksLabel}
	paths := []string{threadPage(path+"/comments", commentsRead), threadPage(path+"/asks", asksRead), threadPage(path+"/messages", messagesRead),
		childrenPath, path + "/artifacts", blocksPath}
	if label, searched, wanted := a.subjectSearch(issue.Key); wanted {
		labels, paths = append([]string{label}, labels...), append([]string{searched}, paths...)
	}
	reads, err := a.run.GetEach(ctx, labels, paths)
	if err != nil {
		return err
	}
	if a.early == nil {
		a.early = map[string]Read{}
	}
	for at, read := range reads {
		a.early[paths[at]] = read
	}
	return nil
}

func threadLabel(noun, key string) string { return "Read the " + noun + " of " + key }

func documentsLabel(key string) string { return "Read the documents of " + key }

func documentLabel(called string) string {
	switch {
	case called == "":
		return "Read one document"
	case strings.HasPrefix(called, "the "):
		return "Read " + called
	}
	return "Read the document " + called
}

func childrenOf(key string) (label, path string) {
	return "Read the sub-issues of " + key, "/api/v2/issues?" + query(map[string]string{"parent": key, "limit": strconv.Itoa(childrenRead)})
}

func blocksOf(key string) (label, path string) {
	return "Read the issues that " + key + " blocks", "/api/v2/issues/" + escapedPath(key) + "?include=blocks"
}

// threadPage is the first page of a thread, which newestOf reads first.
func threadPage(path string, limit int) string {
	return path + "?" + url.Values{"limit": {strconv.Itoa(limit)}}.Encode()
}

var pictureMark = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)

// subjectWords are the words of an issue's title that name its subject, in their order, without its
// pictures and web addresses.
func subjectWords(title string) []string {
	var words []string
	for _, word := range titleWord.FindAllString(strings.ToLower(webAddressIn.ReplaceAllString(pictureMark.ReplaceAllString(title, " "), " ")), -1) {
		if len([]rune(word)) >= 2 && !plainWords[word] && !slices.Contains(words, word) && len(words) < subjectWordsMax {
			words = append(words, word)
		}
	}
	return words
}

func (a *answer) readPageDocument(ctx context.Context) error {
	project, slug, held := documentPage(a.request.Path)
	if !held {
		return nil
	}
	var found list[artifactRead]
	path := "/api/v2/projects/" + escapedPath(project) + "/artifacts?" + query(map[string]string{"issue": "none", "slug": slug, "include": "text"})
	if _, read, err := a.get(ctx, "Read the document of this page", path, &found); err != nil || !read || len(found.Items) == 0 {
		return err
	}
	a.pageDocument = &found.Items[0]
	return a.readArtifact(ctx, found.Items[0])
}

func documentPage(path string) (string, string, bool) {
	asked, err := url.Parse(path)
	if err != nil {
		return "", "", false
	}
	parts := strings.Split(strings.Trim(asked.Path, "/"), "/")
	if len(parts) != 4 || parts[0] != "projects" || parts[2] != "documents" || parts[1] == "" || parts[3] == "" {
		return "", "", false
	}
	return parts[1], parts[3], true
}

func (a *answer) readProjects(ctx context.Context, pages int) error {
	read, err := readPages(ctx, a.get, pageList[projectRead]{label: "Read the projects", path: "/api/v2/projects", limit: projectsPage, pages: pages,
		key: func(project projectRead) string { return project.Key }}, a.projectsRead)
	if err != nil {
		return err
	}
	a.projectsRead, a.projects = read, read.rows
	return nil
}

func (a *answer) citeSessions() {
	titles := map[string]string{}
	for _, row := range a.roster {
		titles[row.SessionID] = row.Title
	}
	for _, key := range slices.Sorted(maps.Keys(a.issues)) {
		claim := a.issues[key].Claim
		if claim == nil || claim.Actor.Kind != "session" || claim.Actor.Origin == nil {
			continue
		}
		if _, held := titles[claim.Actor.ID]; !held {
			titles[claim.Actor.ID] = claim.Actor.Origin.SessionTitle
		}
	}
	for _, id := range slices.Sorted(maps.Keys(titles)) {
		title := titles[id]
		if strings.TrimSpace(title) == "" || strings.ContainsAny(title, "[]()\n") {
			continue
		}
		named := fmt.Sprintf("agent session %q (%s)", title, id)
		if !a.rosterLists(id) {
			named = fmt.Sprintf("agent session %s, titled %q", id, title)
		}
		a.cite(Item{Kind: "session", ID: id, Title: title, Href: "/agents/" + url.PathEscape(id) + "/live"}, named+a.sessionWhole(id))
	}
}

// spoken is what a session wrote last among the comments and messages the answer read.
type spoken struct {
	kind  string
	owner string
	at    string
	body  string
}

func (a *answer) heard(author actorRead, words spoken) {
	at, err := time.Parse(time.RFC3339Nano, words.at)
	if author.Kind != "session" || err != nil {
		return
	}
	if kept, held := a.said[author.ID]; held {
		if before, err := time.Parse(time.RFC3339Nano, kept.at); err == nil && !at.After(before) {
			return
		}
	}
	a.said[author.ID] = words
}

// hearSessions reads the comments of an issue an agent session works on for what the sessions
// wrote last, which the Agents page shows as each one's newest activity; it cites no comment.
func (a *answer) hearSessions(ctx context.Context, issue issueRead, path string) error {
	comments, err := newestOf[commentRead](ctx, a, threadLabel("comments", issue.Key), path+"/comments", "comments", issue.Key, commentsRead)
	if err != nil {
		return err
	}
	for _, comment := range comments {
		if comment.DeletedAt == nil {
			a.heard(comment.Author, spoken{kind: "comment", owner: issue.Key, at: comment.CreatedAt, body: comment.Body})
		}
	}
	return nil
}

// rosterLists says whether the roster the answer read lists the session; one it does not list, which
// may no longer run, is named by its id, as its claims name it.
func (a *answer) rosterLists(id string) bool {
	return a.rosterRead == nil || slices.ContainsFunc(a.roster, func(row rosterRow) bool { return row.SessionID == id })
}

// sessionWork gives the open issues read whose claim the session holds and those whose route sends
// their updates to it.
func (a *answer) sessionWork(id string) (held, routed []string) {
	for _, key := range slices.Sorted(maps.Keys(a.issues)) {
		issue := a.issues[key]
		if issue.ClosedAt != nil {
			continue
		}
		if issue.Claim != nil && issue.Claim.Actor.Kind == "session" && issue.Claim.Actor.ID == id {
			held = append(held, key)
		}
		if issue.Route != nil && strings.TrimPrefix(*issue.Route, sessionRoute) == id {
			routed = append(routed, key)
		}
	}
	return held, routed
}

// sayAgentsWork gives, for a question about what agents work on, which session holds which claim
// and where each route sends updates, in one fact the answer cannot leave in the items.
func (a *answer) sayAgentsWork() {
	var said []string
	for _, cited := range a.cites {
		item := cited.Item
		if item.Kind != "session" {
			continue
		}
		held, routed := a.sessionWork(item.ID)
		if len(held) == 0 && len(routed) == 0 {
			continue
		}
		line := fmt.Sprintf("%q (%s)", item.Title, item.ID)
		if !a.rosterLists(item.ID) {
			line = fmt.Sprintf("%s (titled %q)", item.ID, item.Title)
		}
		switch {
		case len(held) > 0:
			line += " holds " + claimsOf(held)
		case a.workWhole:
			line += " holds no claim"
		}
		if len(routed) > 0 {
			if len(held) > 0 || a.workWhole {
				line += ", and"
			}
			line += " the updates of " + joinWords(routed) + " go to it"
		}
		said = append(said, line)
	}
	if len(said) > 0 {
		a.facts = append(a.facts, "The claims and routes of the agent sessions: "+strings.Join(said, "; ")+": say for each session the claims it holds and the issues whose updates go to it.")
	}
}

// sessionWhole gives, on the line of a session, what the Agents page shows of it: its state, the
// claims it holds, the issues whose updates go to it, and its newest words.
func (a *answer) sessionWhole(id string) string {
	var parts []string
	if at := slices.IndexFunc(a.roster, func(row rosterRow) bool { return row.SessionID == id }); at >= 0 {
		row := a.roster[at]
		state := row.State + ", last seen " + seenAt(row.LastSeen, a.request.Now)
		if row.LastActivity != nil && *row.LastActivity != "" {
			state += ", last active " + when(*row.LastActivity, a.request.Now)
		}
		parts = append(parts, state)
	} else if judged, held := a.judged[id]; held {
		parts = append(parts, judged)
	}
	held, routed := a.sessionWork(id)
	if len(held) > 0 {
		parts = append(parts, "holds "+claimsOf(held))
	}
	if len(routed) > 0 {
		parts = append(parts, "updates of "+joinWords(routed)+" go to it")
	}
	if words, held := a.said[id]; held {
		parts = append(parts, fmt.Sprintf("its newest words, a %s on %s at %s: %q", words.kind, words.owner, when(words.at, a.request.Now), cut(strings.Join(strings.Fields(words.body), " "), sessionWordsChars)))
	}
	if len(parts) == 0 {
		return ""
	}
	return " · " + strings.Join(parts, " · ")
}

type rosterRow struct {
	SessionID    string  `json:"session_id"`
	Title        string  `json:"title"`
	State        string  `json:"state"`
	LastSeen     int64   `json:"last_seen"`
	OpenAsks     int     `json:"open_asks"`
	LastActivity *string `json:"last_activity"`
}

// rosterList reads the roster in the order of session_id, each page after the last session it holds,
// since a heartbeat moves a session in the roster's own order and a reader of pages could miss it.
func rosterList() pageList[rosterRow] {
	return pageList[rosterRow]{label: "Read the agent roster", path: "/api/v2/agents", limit: rosterPage, pages: rosterPages,
		values: url.Values{"sort": {"session_id"}}, after: "after", key: func(row rosterRow) string { return row.SessionID }}
}

// rosterPages reads the agent roster once, for the sessions an answer names and for their titles.
func (a *answer) rosterPages(ctx context.Context) (paged[rosterRow], error) {
	if a.rosterRead != nil {
		return *a.rosterRead, nil
	}
	read, err := readPages(ctx, a.get, rosterList(), paged[rosterRow]{})
	if err != nil {
		return read, err
	}
	a.rosterRead, a.roster = &read, read.rows
	return read, nil
}

// routeWords says where an issue's route sends its updates, by the title of the session when the
// roster gives it.
func (a *answer) routeWords(issue issueRead) string {
	if issue.Route == nil || *issue.Route == "" {
		return "none, so updates go to no agent session"
	}
	return "updates go to " + a.sessionNamed(strings.TrimPrefix(*issue.Route, sessionRoute))
}

// readRouteTitles reads the roster when a route of the issues names a session whose title the
// answer does not know yet.
func (a *answer) readRouteTitles(ctx context.Context, issues ...issueRead) error {
	for _, issue := range issues {
		if issue.Route == nil || *issue.Route == "" || a.rosterRead != nil {
			continue
		}
		if session := strings.TrimPrefix(*issue.Route, sessionRoute); a.sessionTitle(session) == "the agent session "+session {
			_, err := a.rosterPages(ctx)
			return err
		}
	}
	return nil
}

func (a *answer) readRoster(ctx context.Context) error {
	read, err := a.rosterPages(ctx)
	if err != nil {
		return err
	}
	switch {
	case read.unread && len(read.rows) == 0:
		a.facts = append(a.facts, "Dispatch could not read whether a session is live, unresponsive or gone. When the question is about an agent, say so in a few words and answer from the records.")
	case !read.whole:
		a.facts = append(a.facts, "Dispatch could not read the whole agent roster, as sessions started or ended while it read it or it holds more sessions than Dispatch reads. The sessions below are live or unresponsive as said, "+
			"but the roster may miss some: never say from it that a session is gone, and say in a few words that the roster may be incomplete when the question is about an agent.")
	}
	a.roster = read.rows
	for _, row := range read.rows {
		line := fmt.Sprintf("The agent session %q (%s) is %s, last seen %s", row.Title, row.SessionID, row.State, seenAt(row.LastSeen, a.request.Now))
		if row.LastActivity != nil && *row.LastActivity != "" {
			line += ", last active " + when(*row.LastActivity, a.request.Now)
		}
		a.facts = append(a.facts, line+".")
	}
	return a.readClaimants(ctx)
}

func (a *answer) readClaimants(ctx context.Context) error {
	listed := map[string]bool{}
	for _, row := range a.roster {
		listed[row.SessionID] = true
	}
	held, holders := map[string][]string{}, map[string][]string{}
	for _, key := range slices.Sorted(maps.Keys(a.issues)) {
		switch claim := a.issues[key].Claim; {
		case claim == nil || claim.Actor.Kind != "session":
		case listed[claim.Actor.ID]:
			holders[claim.Actor.ID] = append(holders[claim.Actor.ID], key)
		default:
			held[claim.Actor.ID] = append(held[claim.Actor.ID], key)
		}
	}
	for _, row := range a.roster {
		if keys := holders[row.SessionID]; len(keys) > 0 {
			a.facts = append(a.facts, fmt.Sprintf("The agent session %q (%s) holds %s.", row.Title, row.SessionID, claimsOf(keys)))
		}
	}
	for batch := range slices.Chunk(slices.Sorted(maps.Keys(held)), contracts.KnownSessionsMax) {
		var states list[rosterRow]
		_, found, err := a.get(ctx, "Read the state of the agent session "+strings.Join(batch, ", "), "/api/v2/agents/states?"+url.Values{"id": batch}.Encode(), &states)
		if err != nil {
			return err
		}
		for _, row := range states.Items {
			keys, claims := held[row.SessionID]
			if !found || !claims {
				continue
			}
			a.roster = append(a.roster, row)
			a.facts = append(a.facts, fmt.Sprintf("The agent session %q (%s), which holds %s, is %s, last seen %s.", row.Title, row.SessionID, claimsOf(keys), row.State, seenAt(row.LastSeen, a.request.Now)))
			delete(held, row.SessionID)
		}
	}
	for _, session := range slices.Sorted(maps.Keys(held)) {
		if err := a.judgeClaimant(ctx, session, held[session]); err != nil {
			return err
		}
	}
	return nil
}

func (a *answer) judgeClaimant(ctx context.Context, session string, keys []string) error {
	var issue struct {
		Claim *claimRead `json:"claim"`
		Reach *struct {
			HolderState string  `json:"holder_state"`
			LastSeen    *string `json:"last_seen"`
		} `json:"reach"`
	}
	key := keys[0]
	_, found, err := a.get(ctx, "Read whether the agent session that holds the claim of "+key+" still runs", "/api/v2/issues/"+escapedPath(key)+"?include=reach", &issue)
	if err != nil {
		return err
	}
	state := ""
	if found && issue.Claim != nil && issue.Claim.Actor.Kind == "session" && issue.Claim.Actor.ID == session && issue.Reach != nil {
		state = issue.Reach.HolderState
	}
	switch state {
	case "gone":
		a.judged[session] = "gone, so it no longer runs"
		a.facts = append(a.facts, fmt.Sprintf("The agent session %s holds %s, but Dispatch judges it gone: it is not in Dispatch's own copy of the Envoy listener's sessions, so it no longer runs.", session, claimsOf(keys)))
	case "live", "unresponsive":
		judged := fmt.Sprintf("%s as Dispatch judged it when it read %s", state, key)
		if issue.Reach.LastSeen != nil {
			judged += ", last seen " + when(*issue.Reach.LastSeen, a.request.Now)
		}
		a.judged[session] = judged
		a.facts = append(a.facts, fmt.Sprintf("The agent session %s, which holds %s, is %s.", session, claimsOf(keys), judged))
	default:
		a.judged[session] = "whether it still runs is not confirmed"
		a.facts = append(a.facts, fmt.Sprintf("Dispatch could not confirm whether the agent session %s, which holds %s, still runs: never say that it is gone or that it still runs.", session, claimsOf(keys)))
	}
	return nil
}

func claimsOf(keys []string) string {
	if len(keys) == 1 {
		return "the claim of " + keys[0]
	}
	return "the claims of " + strings.Join(keys, " and ")
}

func seenAt(at int64, now time.Time) string {
	if at > 1e12 {
		return when(time.UnixMilli(at).UTC().Format(time.RFC3339), now)
	}
	return when(time.Unix(at, 0).UTC().Format(time.RFC3339), now)
}

func (a *answer) judgeFirst(ctx context.Context) error {
	subjects := a.subjects()
	questions := a.firstQuestions(subjects)
	state, err := json.Marshal(a.state())
	if err != nil {
		return err
	}
	found, err := a.decideRead(ctx, state, questions, doChoose)
	if errors.Is(err, errNoCall) {
		return nil
	}
	if err != nil {
		return err
	}
	if missed := misanswered(questions, found); missed != "" {
		return fmt.Errorf("question: the decision model answered no %s", missed)
	}
	look := readFirstLook(found)
	look.general, look.records, look.web, look.search = a.look.general, a.look.records, a.look.web, a.look.search
	look.readGroup = found[pickReadGroup]
	a.look = look
	return nil
}

type judgeState struct {
	Request     string   `json:"request"`
	ThisIssue   string   `json:"this_issue,omitempty"`
	ThisDoc     string   `json:"this_document,omitempty"`
	ThisProject string   `json:"this_project,omitempty"`
	Page        string   `json:"page,omitempty"`
	You         string   `json:"you,omitempty"`
	Earlier     []Turn   `json:"earlier,omitempty"`
	Found       []string `json:"found_by_search,omitempty"`
	Items       []string `json:"items,omitempty"`
}

func (a *answer) state() judgeState {
	state := judgeState{Request: a.request.Words, ThisProject: a.pageProject(), Page: a.request.Path, Earlier: a.request.Earlier}
	if a.me != "" {
		state.You = a.person()
	}
	if a.page != nil {
		state.ThisIssue = a.page.Key + ": " + a.page.Title
	}
	if a.pageDocument != nil {
		state.ThisDoc = a.pageDocument.about()
	}
	for _, found := range a.hits[:min(len(a.hits), hitsKept)] {
		state.Found = append(state.Found, found.line())
	}
	return state
}

func (a *answer) pageProject() string {
	if a.page != nil {
		return projectOf(a.page.Key)
	}
	return a.request.Project
}

func projectOf(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return project
}

func (h hit) issue() string {
	if h.Owner.Kind == "issue" {
		return h.Owner.Key
	}
	return ""
}

func (h hit) line() string {
	snippet := snippetWords(h.Snippet)
	switch {
	case h.Kind == "issue":
		return fmt.Sprintf("issue %s: %s", h.Owner.Key, h.Owner.Title)
	case h.Owner.Kind == "issue":
		return fmt.Sprintf("%s on %s (%s): %s", h.Kind, h.Owner.Key, h.Owner.Title, cut(snippet, 200))
	}
	return fmt.Sprintf("%s %s of %s: %s", h.Kind, h.Owner.Name, h.Owner.Project, cut(snippet, 200))
}

func (a *answer) named() []string {
	var keys []string
	for _, key := range issueKey.FindAllString(a.request.Words, -1) {
		if key = strings.ToUpper(key); !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

func (a *answer) subjects() map[string]string {
	subjects := map[string]string{"none": "no single issue: the request names none, or asks about many"}
	add := func(key, about string) {
		if _, held := subjects[key]; !held && len(subjects) <= subjectsOffered {
			subjects[key] = about
		}
	}
	if a.page != nil {
		add(a.page.Key, "this_issue, "+a.page.Title)
	}
	for _, key := range a.named() {
		add(key, "named in the request")
	}
	for at := len(a.request.Earlier) - 1; at >= 0; at-- {
		for _, key := range issueKey.FindAllString(a.request.Earlier[at].Answer+" "+a.request.Earlier[at].Words, -1) {
			add(strings.ToUpper(key), "named in an earlier turn")
		}
	}
	for _, found := range a.hits {
		if key := found.issue(); key != "" {
			add(key, found.Owner.Title)
		}
	}
	return subjects
}

func (a *answer) targets() []string {
	targets := a.named()
	if subject := a.look.subject; subject != "" && subject != "none" && !slices.Contains(targets, subject) {
		targets = append(targets, subject)
	}
	if len(targets) == 0 && a.look.this && a.page != nil {
		targets = append(targets, a.page.Key)
	}
	if a.look.listing && len(a.named()) == 0 && !a.look.children && !a.look.blockers {
		return nil
	}
	if len(targets) > namedIssuesRead {
		a.facts = append(a.facts, fmt.Sprintf("The question names %d issues. Dispatch looked at %s, and it did not look at %s: say that it did not look at them, and never that they could not be read.",
			len(targets), strings.Join(targets[:namedIssuesRead], ", "), strings.Join(targets[namedIssuesRead:], ", ")))
	}
	return targets[:min(len(targets), namedIssuesRead)]
}

func (a *answer) issue(ctx context.Context, key string) (issueRead, bool, error) {
	if issue, held := a.issues[key]; held {
		return issue, true, nil
	}
	var issue issueRead
	_, found, err := a.get(ctx, "Read "+key, "/api/v2/issues/"+escapedPath(key), &issue)
	if found {
		a.issues[key] = issue
	}
	return issue, found, err
}

func (a *answer) readIssue(ctx context.Context, key string, deep, whole bool) error {
	issue, found, err := a.issue(ctx, key)
	if err != nil || !found {
		return err
	}
	if err := a.readRouteTitles(ctx, issue); err != nil {
		return err
	}
	a.citeIssue(issue, issue.whole(a.request.Now, a.routeWords(issue)))
	if deep && issue.Route != nil && *issue.Route != "" {
		a.facts = append(a.facts, fmt.Sprintf("The updates of %s go to %s, by its route: say so.", issue.Key, a.sessionNamed(strings.TrimPrefix(*issue.Route, sessionRoute))))
	}
	if !whole {
		return nil
	}
	path := "/api/v2/issues/" + escapedPath(key)
	if deep {
		if err := a.readAhead(ctx, issue, path); err != nil {
			return err
		}
	}
	look := a.look
	general := !look.children && !look.discussion && !look.document && !look.asks && !look.history && !look.blockers && !look.work
	if deep || look.discussion || general {
		if err := a.readComments(ctx, issue, path); err != nil {
			return err
		}
	}
	if deep || look.asks || look.discussion || look.work || general {
		if err := a.readAsks(ctx, issue, path); err != nil {
			return err
		}
	}
	if deep || look.work || look.discussion || general {
		if err := a.readMessages(ctx, issue, path); err != nil {
			return err
		}
	}
	if look.work {
		var handoffs list[json.RawMessage]
		if _, found, err := a.get(ctx, "Read the handoffs of "+key, path+"/handoffs", &handoffs); err != nil {
			return err
		} else if found && len(handoffs.Items) > 0 {
			for _, handoff := range handoffs.Items {
				a.citeIssue(issue, "handoff on "+key+": "+cut(string(handoff), itemChars))
			}
			a.sayCut(key, "handoffs", handoffs.Total, len(handoffs.Items))
		}
	}
	if deep || look.children || general {
		if err := a.readChildren(ctx, issue, deep); err != nil {
			return err
		}
	}
	if deep || look.document || general {
		if err := a.readDocuments(ctx, issue, path); err != nil {
			return err
		}
	}
	if look.history {
		if err := a.readEvents(ctx, issue, path); err != nil {
			return err
		}
	}
	if look.blockers || deep {
		if err := a.readBlockers(ctx, issue); err != nil {
			return err
		}
	}
	return nil
}

// newestOf reads a thread that a route answers oldest first. It reads the first page, and, when
// more rows follow it, the last page as well, so that the newest rows are the ones the answer
// holds. It says how many rows it left out.
func newestOf[T any](ctx context.Context, a *answer, label, path, noun, owner string, limit int) ([]T, error) {
	var first list[T]
	_, found, err := a.get(ctx, label, threadPage(path, limit), &first)
	if err != nil || !found {
		return nil, err
	}
	if first.Total <= len(first.Items) || len(first.Items) == 0 {
		return first.Items, nil
	}
	values := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(first.Total - limit)}}
	var last list[T]
	if _, found, err := a.get(ctx, label+", the newest of them", path+"?"+values.Encode(), &last); err != nil {
		return nil, err
	} else if !found || len(last.Items) == 0 {
		a.facts = append(a.facts, fmt.Sprintf("%s has %d %s, and Dispatch read the oldest %d of them. The newer ones are not below.", owner, first.Total, noun, len(first.Items)))
		return first.Items, nil
	}
	a.facts = append(a.facts, fmt.Sprintf("%s has %d %s. Dispatch read the newest %d of them; the %d older ones are not below. Say so where the answer may miss something.",
		owner, first.Total, noun, len(last.Items), first.Total-len(last.Items)))
	return last.Items, nil
}

func (a *answer) readThread(ctx context.Context, kind string, issue issueRead) error {
	path := "/api/v2/issues/" + escapedPath(issue.Key)
	switch kind {
	case "comment":
		return a.readComments(ctx, issue, path)
	case "ask":
		return a.readAsks(ctx, issue, path)
	}
	return a.readMessages(ctx, issue, path)
}

// readComments gives the comments of an issue newest first, so that what its thread says now comes
// before what it said earlier, and is among the items that the answer checks first.
func (a *answer) readComments(ctx context.Context, issue issueRead, path string) error {
	comments, err := newestOf[commentRead](ctx, a, threadLabel("comments", issue.Key), path+"/comments", "comments", issue.Key, commentsRead)
	if err != nil {
		return err
	}
	comments = slices.DeleteFunc(comments, func(comment commentRead) bool { return comment.DeletedAt != nil })
	slices.SortStableFunc(comments, func(x, y commentRead) int { return madeAt(y.CreatedAt).Compare(madeAt(x.CreatedAt)) })
	for at, comment := range comments {
		text := comment.whole(issue.Key, a.authorNamed(comment.Author), a.request.Now)
		switch {
		case len(comments) < 2:
		case at == 0:
			text = strings.Replace(text, ":\n", " · the newest comment on "+issue.Key+" that Dispatch read:\n", 1)
		default:
			text = strings.Replace(text, ":\n", " · older than the newest comment on "+issue.Key+", of "+when(comments[0].CreatedAt, a.request.Now)+":\n", 1)
		}
		a.heard(comment.Author, spoken{kind: "comment", owner: issue.Key, at: comment.CreatedAt, body: comment.Body})
		a.cite(Item{Kind: "comment", ID: comment.ID, Title: "a comment on " + issue.Key,
			Href: "dispatch://" + issue.Key + "/comment/" + comment.ID}, cut(text, itemChars))
	}
	return nil
}

func madeAt(stamp string) time.Time {
	at, _ := time.Parse(time.RFC3339Nano, stamp)
	return at
}

func (a *answer) readAsks(ctx context.Context, issue issueRead, path string) error {
	asks, err := newestOf[askRead](ctx, a, threadLabel("asks", issue.Key), path+"/asks", "asks", issue.Key, asksRead)
	if err != nil {
		return err
	}
	for _, ask := range asks {
		a.cite(Item{Kind: "ask", ID: ask.ID, Title: "an ask on " + issue.Key,
			Href: "dispatch://" + issue.Key + "/ask/" + ask.ID}, cut(ask.whole(issue.Key, a.authorNamed(ask.Author), a.request.Now), itemChars))
	}
	return nil
}

func (a *answer) readMessages(ctx context.Context, issue issueRead, path string) error {
	messages, err := newestOf[messageRead](ctx, a, threadLabel("messages", issue.Key), path+"/messages", "messages", issue.Key, messagesRead)
	if err != nil {
		return err
	}
	for _, message := range messages {
		a.citeMessage(issue.Key, message)
	}
	return nil
}

func (a *answer) citeMessage(key string, message messageRead) {
	a.heard(message.Author, spoken{kind: "message", owner: key, at: message.CreatedAt, body: message.Body})
	a.cite(Item{Kind: "message", ID: message.ID, Title: "a message on " + key,
		Href: "dispatch://" + key + "/message/" + message.ID}, cut(message.whole(key, a.authorNamed(message.Author), a.request.Now), itemChars))
	for _, reply := range message.Replies {
		a.citeMessage(key, reply)
	}
}

func (a *answer) readChildren(ctx context.Context, issue issueRead, deep bool) error {
	var children struct {
		Items []issueRead `json:"items"`
		Total int         `json:"total"`
	}
	label, path := childrenOf(issue.Key)
	_, found, err := a.get(ctx, label, path, &children)
	if err != nil || !found || len(children.Items) == 0 {
		return err
	}
	done, open := 0, []issueRead{}
	for _, child := range children.Items {
		if child.ClosedAt != nil {
			done++
		} else {
			open = append(open, child)
		}
		line := child.line()
		if child.Claim != nil {
			line += " · claim held by " + child.Claim.Actor.named()
			if _, held := a.issues[child.Key]; !held && child.Claim.Actor.Kind == "session" {
				a.issues[child.Key] = child
			}
		}
		a.citeIssue(child, "sub-issue of "+issue.Key+": "+line)
	}
	if len(children.Items) < children.Total {
		a.facts = append(a.facts, fmt.Sprintf("%s has %d sub-issues. Dispatch read the first %d of them, of which %d are closed and %d open.",
			issue.Key, children.Total, len(children.Items), done, len(children.Items)-done))
	} else {
		a.facts = append(a.facts, a.childrenFact(issue.Key, max(children.Total, len(children.Items)), children.Items))
	}
	if !deep || !a.look.work && !a.look.blockers {
		return nil
	}
	slices.SortStableFunc(open, func(one, other issueRead) int { return cmp.Compare(waits(one), waits(other)) })
	for _, child := range open[:min(len(open), childThreadsRead)] {
		path := "/api/v2/issues/" + escapedPath(child.Key)
		if err := a.readComments(ctx, child, path); err != nil {
			return err
		}
		if err := a.readMessages(ctx, child, path); err != nil {
			return err
		}
	}
	return nil
}

// waits is 0 for an issue someone works on: it is claimed, or in progress, in testing or in review.
func waits(issue issueRead) int {
	if issue.Claim != nil || slices.Contains([]string{"in_progress", "testing", "needs_review"}, issue.Status) {
		return 0
	}
	return 1
}

// childrenFact counts the sub-issues of a parent that are done and open, and names those of a kind
// that are few. When the question is about the sub-issues, the check of the draft asks for them.
func (a *answer) childrenFact(parent string, total int, children []issueRead) string {
	var done, open, doneKeys, openKeys []string
	for _, child := range children {
		if child.ClosedAt != nil {
			done, doneKeys = append(done, child.Key), append(doneKeys, strings.ToUpper(child.Key))
		} else {
			open, openKeys = append(open, fmt.Sprintf("%s (%s)", child.Key, statusWords(child.Status))), append(openKeys, strings.ToUpper(child.Key))
		}
	}
	part := func(word string, named, keys []string) string {
		if len(named) == 0 || len(named) > othersNamed {
			return fmt.Sprintf("%d %s", len(named), word)
		}
		if a.look.children {
			a.others = append(a.others, keys...)
		}
		return fmt.Sprintf("%d %s, %s", len(named), word, strings.Join(named, ", "))
	}
	return fmt.Sprintf("%s has %d sub-issues: %s, and %s.", parent, total, part(statusWords("done"), done, doneKeys), part("open", open, openKeys))
}

func (a *answer) readDocuments(ctx context.Context, issue issueRead, path string) error {
	var artifacts list[artifactRead]
	_, found, err := a.get(ctx, documentsLabel(issue.Key), path+"/artifacts", &artifacts)
	if err != nil || !found {
		return err
	}
	if len(artifacts.Items) == 0 && artifacts.Total == 0 {
		a.citeIssue(issue, issue.Key+" holds no spec and no file.")
	}
	asked := contentWords(a.request.Words)
	for _, artifact := range artifacts.Items {
		a.namedFile = a.namedFile || heldCount(asked, contentWords(artifact.Name)) > 0
		if err := a.readArtifact(ctx, artifact); err != nil {
			return err
		}
	}
	a.sayCut(issue.Key, "documents", artifacts.Total, len(artifacts.Items))
	return nil
}

func (a *answer) readProjectDocuments(ctx context.Context) error {
	project := cmp.Or(a.scope(), a.pageProject())
	if !a.look.document || project == "" || a.pageDocument != nil || a.namedFile {
		return nil
	}
	var artifacts list[artifactRead]
	path := "/api/v2/projects/" + escapedPath(project) + "/artifacts?" + query(map[string]string{"limit": strconv.Itoa(projectDocumentsRead)})
	if _, found, err := a.get(ctx, "Read the documents and files of "+project, path, &artifacts); err != nil || !found || len(artifacts.Items) == 0 {
		return err
	}
	asked := contentWords(a.request.Words)
	most := 0
	for _, artifact := range artifacts.Items {
		most = max(most, heldCount(asked, contentWords(artifact.Name)))
	}
	named := 0
	for _, artifact := range artifacts.Items {
		if most > 0 && named < documentsNamedRead && heldCount(asked, contentWords(artifact.Name)) == most {
			named++
			if err := a.readArtifact(ctx, artifact); err != nil {
				return err
			}
		}
		if _, held := a.cited[artifact.href()]; !held {
			a.cite(Item{Kind: "document", ID: artifact.Slug, Title: artifact.title(), Href: artifact.href()},
				artifact.about()+", listed among the documents and files of "+project+"; Dispatch did not read its text.")
		}
	}
	a.sayCut(project, "documents and files", artifacts.Total, len(artifacts.Items))
	return nil
}

func (a *answer) sayCut(owner, noun string, total, read int) {
	if total <= read {
		return
	}
	a.facts = append(a.facts, fmt.Sprintf("%s has %d %s, and Dispatch read %d of them. The %d others are not below. Say so where the answer may miss something.",
		owner, total, noun, read, total-read))
}

func (a *answer) readArtifact(ctx context.Context, artifact artifactRead) error {
	item := Item{Kind: "document", ID: artifact.Slug, Title: artifact.title(), Href: artifact.href()}
	if _, held := a.cited[item.Href]; held && artifact.Markdown == "" {
		return nil
	}
	label := "Read " + artifact.title()
	if artifact.Kind == "doc" && artifact.Markdown == "" {
		var whole artifactRead
		_, found, err := a.get(ctx, label, "/api/v2/artifacts/"+escapedPath(artifact.ID)+"?include=text", &whole)
		if err != nil || !found {
			return err
		}
		if whole.Kind != "" && whole.Kind != "doc" {
			artifact.Kind, artifact.Size, artifact.Version = whole.Kind, whole.Size, whole.Version
		}
		artifact.Markdown = whole.Markdown
	}
	about := artifact.about()
	if why, skipped := skipFile(artifact); skipped {
		a.cite(item, about+" "+why)
		return nil
	}
	content, unknown := artifact.Markdown, false
	if artifact.Kind != "doc" {
		path := "/api/v2/artifacts/" + escapedPath(artifact.ID) + "/versions/" + strconv.Itoa(max(artifact.Version, 1))
		read, found, err := a.getPart(ctx, label, path)
		if err != nil || !found {
			return err
		}
		body := read.Body
		for unknown = read.Cut; unknown && len(body) < fileBytesRead; unknown = read.Cut {
			if read, err = a.run.Get(ctx, "Read more of "+artifact.title(), path+"?from_byte="+strconv.Itoa(len(body))); err != nil {
				return err
			}
			if read.Unread != "" || read.Status != http.StatusOK || len(read.Body) == 0 {
				break
			}
			body = append(body, read.Body...)
		}
		content = string(body)
	}
	if strings.ContainsRune(content, 0) {
		a.cite(item, about+" is not text, so Dispatch did not read it.")
		return nil
	}
	if strings.TrimSpace(content) == "" {
		a.cite(item, about+" is empty.")
		return nil
	}
	if artifact.Kind != "doc" && (artifact.Size > len(content) || unknown || len(content) > documentChars) {
		a.cite(item, fmt.Sprintf("%s holds %d bytes, and this is its first part, the first %d characters:\n%s%s",
			about, max(artifact.Size, len(content)), min(utf8.RuneCountInString(content), documentChars), cut(content, documentChars),
			linesOf(content, artifact.Size > len(content) || unknown)))
		return nil
	}
	if len(content) > documentChars {
		a.cite(item, fmt.Sprintf("%s holds %d characters, and Dispatch read its first %d:\n%s", about, len(content), documentChars, cut(content, documentChars)))
		return nil
	}
	a.cite(item, about+":\n"+content)
	return nil
}

var fileText = []string{".md", ".txt", ".csv", ".tsv", ".json", ".yaml", ".yml", ".toml", ".log", ".sql", ".go", ".ts", ".tsx", ".js", ".py", ".sh", ".html", ".css", ".xml", ".ini", ".conf", ".rs", ".proto"}

// linesOf says what the whole lines of a file's read part are: how many there are, and the few
// different lines they are, or the first and the last of them. It says whether Dispatch read the
// whole file, and where it read only a part of it, that the rest was not read.
func linesOf(content string, cut bool) string {
	lines := strings.Split(strings.TrimRight(content, "\n"), "\n")
	if cut && !strings.HasSuffix(content, "\n") {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return ""
	}
	counts := map[string]int{}
	var order []string
	for _, line := range lines {
		if counts[line] == 0 {
			order = append(order, line)
		}
		counts[line]++
	}
	read := fmt.Sprintf("Dispatch read all %d bytes of it", len(content))
	if cut {
		read = fmt.Sprintf("Dispatch read %d bytes of it", len(content))
	}
	said := fmt.Sprintf("\n%s, %d whole lines: the first is %q, and the last is %q.", read, len(lines), lines[0], lines[len(lines)-1])
	if len(order) <= fewLines && len(order) < len(lines) {
		each := make([]string, len(order))
		for at, line := range order {
			each[at] = fmt.Sprintf("%q (%d times)", line, counts[line])
		}
		said = fmt.Sprintf("\n%s, %d whole lines, and they are only these %d different lines: %s.", read, len(lines), len(order), strings.Join(each, ", "))
	}
	if cut {
		said += " The rest of the file was not read, so what it holds is not known: never say what the whole file holds."
	}
	return said
}

// skipFile says why a file is not read as text: a picture, a name that is no text file,
// or a body too large for the answer.
func skipFile(artifact artifactRead) (string, bool) {
	if artifact.Kind == "doc" {
		return "", false
	}
	if artifact.Kind == "image" {
		return "is a picture, so Dispatch did not read it as text.", true
	}
	name := strings.ToLower(artifact.Name)
	if !slices.ContainsFunc(fileText, func(end string) bool { return strings.HasSuffix(name, end) }) {
		return "is no text file by its name, so Dispatch did not read it.", true
	}
	return "", false
}

func (a *answer) readEvents(ctx context.Context, issue issueRead, path string) error {
	events, err := newestOf[eventRead](ctx, a, "Read the history of "+issue.Key, path+"/events", "events in its history", issue.Key, eventsRead)
	if err != nil {
		return err
	}
	lines := make([]string, 0, len(events))
	for _, event := range events {
		lines = append(lines, event.whole(a.request.Now))
	}
	if len(lines) > 0 {
		a.citeIssue(issue, "history of "+issue.Key+":\n"+strings.Join(lines, "\n"))
	}
	return nil
}

func (a *answer) readBlockers(ctx context.Context, issue issueRead) error {
	for _, key := range issue.BlockedBy {
		blocker, found, err := a.issue(ctx, key)
		if err != nil {
			return err
		}
		if found {
			a.citeIssue(blocker, "blocks "+issue.Key+": "+blocker.line())
		}
	}
	var held struct {
		Blocks []string `json:"blocks"`
	}
	label, path := blocksOf(issue.Key)
	if _, found, err := a.get(ctx, label, path, &held); err != nil || !found {
		return err
	}
	if len(held.Blocks) == 0 {
		a.facts = append(a.facts, fmt.Sprintf("No issue that the person can see is blocked by %s.", issue.Key))
		return nil
	}
	a.facts = append(a.facts, fmt.Sprintf("%s blocks %d issues that the person can see: %s.", issue.Key, len(held.Blocks), strings.Join(held.Blocks, ", ")))
	for batch := range slices.Chunk(held.Blocks, contracts.MaxIssuePageLimit) {
		var blocked list[issueRead]
		values := url.Values{"key": batch, "limit": {strconv.Itoa(len(batch))}}
		if _, found, err := a.get(ctx, "Read the issues blocked by "+issue.Key, "/api/v2/issues?"+values.Encode(), &blocked); err != nil {
			return err
		} else if !found {
			continue
		}
		for _, other := range blocked.Items {
			a.citeIssue(other, other.Key+" is blocked by "+issue.Key+": "+other.line())
		}
	}
	return nil
}

func remarshal(from any, into any) error {
	encoded, err := json.Marshal(from)
	if err != nil {
		return err
	}
	return decode(encoded, into)
}

func (a *answer) readHits(ctx context.Context, targets []string) error {
	issues, err := a.hitIssues(ctx, targets)
	if err != nil {
		return err
	}
	kept, threadsOf, threads := map[bool]int{}, map[bool]int{}, map[string]bool{}
	for _, found := range a.hits {
		if kept[found.subject] == hitsKept {
			continue
		}
		owner := found.issue()
		snippet := snippetWords(found.Snippet)
		if owner != "" && slices.Contains(targets, owner) && (found.Kind == "issue" || a.holds(snippet)) {
			continue
		}
		kept[found.subject]++
		switch {
		case found.Kind == "issue" && issues[owner].Key != "":
			a.citeIssue(issues[owner], "issue "+issues[owner].line())
		case found.Kind == "issue":
			a.cite(Item{Kind: "issue", ID: owner, Title: found.Owner.Title, Href: issueHref(owner)},
				fmt.Sprintf("issue %s · %s · %s", owner, statusWords(found.Owner.Status), found.Owner.Title))
		case found.Kind == "comment" || found.Kind == "ask" || found.Kind == "message":
			thread := owner + " " + found.Kind
			if owner != "" && !slices.Contains(targets, owner) && !threads[thread] && threadsOf[found.subject] < hitThreadsRead {
				threads[thread] = true
				threadsOf[found.subject]++
				if err := a.readThread(ctx, found.Kind, issueRead{Key: owner, Title: found.Owner.Title}); err != nil {
					return err
				}
			}
			href := "dispatch://" + owner + "/" + found.Kind + "/" + found.ID
			if _, read := a.cited[href]; !read {
				a.cite(Item{Kind: found.Kind, ID: found.ID, Title: "a " + found.Kind + " on " + owner, Href: href},
					fmt.Sprintf("%s on %s (%s), in part: %s", found.Kind, owner, found.Owner.Title, cut(snippet, itemChars)))
			}
		case found.Kind == "document":
			if err := a.readHitDocument(ctx, found, snippet, kept[found.subject] <= 2 || a.hitAnswers(found)); err != nil {
				return err
			}
		}
	}
	return nil
}

// hitIssues reads in one call the issues that search found, so that their items say who each is
// with, as the items of every other read do.
func (a *answer) hitIssues(ctx context.Context, targets []string) (map[string]issueRead, error) {
	var keys []string
	for _, found := range a.hits {
		if owner := found.issue(); found.Kind == "issue" && owner != "" && !slices.Contains(targets, owner) && !slices.Contains(keys, owner) && len(keys) < hitsKept+subjectHits {
			keys = append(keys, owner)
		}
	}
	issues := map[string]issueRead{}
	if len(keys) == 0 {
		return issues, nil
	}
	var read struct {
		Items []issueRead `json:"items"`
	}
	values := url.Values{"key": keys, "limit": {strconv.Itoa(len(keys))}}
	if _, found, err := a.get(ctx, "Read the issues search found", "/api/v2/issues?"+values.Encode(), &read); err != nil || !found {
		return issues, err
	}
	for _, issue := range read.Items {
		issues[issue.Key] = issue
	}
	return issues, nil
}

func snippetWords(snippet string) string {
	return html.UnescapeString(strings.NewReplacer("<mark>", "", "</mark>", "").Replace(snippet))
}

func (a *answer) holds(words string) bool {
	words = strings.Join(strings.Fields(words), " ")
	return slices.ContainsFunc(a.cites, func(cited citation) bool {
		return strings.Contains(strings.Join(strings.Fields(cited.text), " "), words)
	})
}

func (a *answer) readHitDocument(ctx context.Context, found hit, snippet string, asked bool) error {
	artifact := artifactRead{ID: found.ID, Kind: "doc", Version: 1}
	switch {
	case found.Owner.Kind == "issue" && found.Artifact != nil:
		key := found.Owner.Key
		artifact.IssueKey, artifact.Slug, artifact.Name = &key, found.Artifact.Slug, found.Artifact.Name
		artifact.Primary = found.Artifact.Slug == "spec"
		artifact.Project = projectOf(key)
	case found.Owner.Kind == "document":
		artifact.Project, artifact.Slug, artifact.Name = found.Owner.Project, found.Owner.Slug, found.Owner.Name
		artifact.ID = found.Owner.ArtifactID
	default:
		return nil
	}
	if a.look.document || asked {
		if err := a.readArtifact(ctx, artifact); err != nil || a.holds(snippet) {
			return err
		}
	}
	a.cite(Item{Kind: "document", ID: artifact.Slug, Title: artifact.title(), Href: artifact.href()},
		fmt.Sprintf("document %q of %s, in part: %s", artifact.Name, artifact.owner(), cut(snippet, itemChars)))
	return nil
}

func (a *answer) readWork(ctx context.Context) error {
	if found, err := a.sayScope(ctx); err != nil || !found {
		return err
	}
	scope := a.scope()
	read, err := a.listAll(ctx, "issues", scope)
	if err != nil || len(read.steps) == 0 {
		return err
	}
	a.sayPart(read)
	a.workWhole = read.whole
	work := map[string]bool{}
	for _, row := range read.rows {
		var issue issueRead
		if remarshal(row, &issue) != nil || issue.ClosedAt != nil {
			continue
		}
		if issue.Claim == nil && (issue.Route == nil || *issue.Route == "") {
			continue
		}
		if _, held := a.issues[issue.Key]; !held {
			a.issues[issue.Key] = issue
		}
		if err := a.readRouteTitles(ctx, issue); err != nil {
			return err
		}
		a.citeIssue(issue, issue.whole(a.request.Now, a.routeWords(issue)))
		if work[issue.Key] = true; len(work) <= workIssuesKept {
			path := "/api/v2/issues/" + escapedPath(issue.Key)
			if err := a.readMessages(ctx, issue, path); err != nil {
				return err
			}
			if err := a.hearSessions(ctx, issue, path); err != nil {
				return err
			}
		}
	}
	if len(work) == 0 && read.whole {
		return a.sayNoWork(ctx, scope)
	}
	if len(work) == 0 {
		a.facts = append(a.facts, fmt.Sprintf("Of the %d issues %s that Dispatch read, which are not all%s of them, none that is open has a claim or a route to an agent session.",
			len(read.rows), scopeWords(scope), ofAll(read.counted, read.total)))
		return nil
	}
	asks, err := a.listAll(ctx, "asks", scope)
	if err != nil {
		return err
	}
	a.sayPart(asks)
	for _, row := range asks.rows {
		var ask askRead
		if remarshal(row, &ask) != nil || ask.IssueKey == nil || ask.State != "open" || !work[*ask.IssueKey] {
			continue
		}
		a.cite(Item{Kind: "ask", ID: ask.ID, Title: "an ask on " + *ask.IssueKey, Href: "dispatch://" + *ask.IssueKey + "/ask/" + ask.ID},
			cut(ask.whole(*ask.IssueKey, a.authorNamed(ask.Author), a.request.Now), itemChars))
	}
	return nil
}

func (a *answer) sayNoWork(ctx context.Context, scope string) error {
	open := func(name, value string) url.Values {
		values := url.Values{"open": {"true"}}
		if scope != "" {
			values.Set("project", scope)
		}
		if name != "" {
			values.Set(name, value)
		}
		return values
	}
	of := "the open issues " + scopeWords(scope)
	all, counted, err := a.count(ctx, "/api/v2/issues", "Counted "+of, open("", ""))
	if err != nil || !counted {
		return a.unconfirmedWork(scope, err)
	}
	unclaimed, counted, err := a.count(ctx, "/api/v2/issues", "Counted "+of+" that no agent session claims", open("claim", "unclaimed"))
	if err != nil || !counted {
		return a.unconfirmedWork(scope, err)
	}
	routed := 0
	for _, state := range []string{"live", "holder_unresponsive", "no_holder"} {
		held, counted, err := a.count(ctx, "/api/v2/issues", "Counted "+of+" whose route stands "+strings.ReplaceAll(state, "_", " "), open("route_status", state))
		if err != nil || !counted {
			return a.unconfirmedWork(scope, err)
		}
		routed += held
	}
	if all == unclaimed && routed == 0 {
		a.facts = append(a.facts, "No open issue "+scopeWords(scope)+" has a claim or a route to an agent session.")
		return nil
	}
	a.facts = append(a.facts, fmt.Sprintf("Dispatch's own counts say that %d open issues %s have a claim and %d a route to an agent session, but they changed while Dispatch read the issues, so none of them is below. "+
		"Say so in a few words, and never say that no issue has a claim or a route.", max(all-unclaimed, 0), scopeWords(scope), routed))
	return nil
}

func (a *answer) unconfirmedWork(scope string, err error) error {
	if err == nil {
		a.facts = append(a.facts, "Dispatch read every issue "+scopeWords(scope)+" and found none that is open with a claim or a route to an agent session, but it could not confirm that with its own count. "+
			"Say that it found none in what it read, and never say that no issue has a claim or a route.")
	}
	return err
}

func scopeWords(scope string) string {
	if scope == "" {
		return "in any project you can see"
	}
	return "of " + scope
}

func (a *answer) scope() string {
	scope := a.look.scope
	if scope == a.pageProject() || scope == a.request.Project {
		return scope
	}
	at := slices.IndexFunc(a.projects, func(p projectRead) bool { return p.Key == scope })
	if at < 0 || !a.namesProject(a.projects[at]) {
		return ""
	}
	return scope
}

func (a *answer) namesProject(project projectRead) bool {
	return text.NamesProject(a.request.Words, project.Key, project.Name) ||
		slices.ContainsFunc(a.request.Earlier, func(turn Turn) bool { return text.NamesProject(turn.Words, project.Key, project.Name) })
}

var (
	projectNamed   = regexp.MustCompile(`\b[Pp]roject\s+["'“‘]?\p{Lu}|(?i:\b(?:in|of|for|on|from)\s+(?:the\s+)?project\s+["'“‘]?[\p{L}\p{N}])`)
	projectGrouped = regexp.MustCompile(`(?i)\b(?:by|per|each|every|which|what|across|all)\s+(?:the\s+)?projects?\b`)
)

// sayScope tells the writer which project the items are of, where the words do not say it. It
// answers false when the words name a project outright and Dispatch did not find it: nothing else
// answers such a question. The decision model also takes a word such as Terraform or PDF for a
// project, so without the word project before the name the items are those of every project, once
// Dispatch has looked at all of them.
func (a *answer) sayScope(ctx context.Context) (bool, error) {
	grouped := projectGrouped.MatchString(a.request.Words)
	if a.look.scope == pickOther {
		a.look.scope = a.projectOfWords()
	}
	if a.look.scope == pickOther && !grouped && a.projectsPart() {
		if err := a.readProjects(ctx, projectPagesAll); err != nil {
			return false, err
		}
		a.look.scope = a.projectOfWords()
	}
	page := a.pageProject()
	if a.look.scope != pickOther {
		if page != "" && a.scope() == page && !a.namesProject(projectRead{Key: page}) {
			a.facts = append(a.facts, fmt.Sprintf("The items are those of %s, the project of the page the question was asked on: name %s in the answer.", page, page))
		}
		return true, nil
	}
	looked, part := "", a.projectsPart()
	if part {
		looked = fmt.Sprintf(" (it looked at %d of their%s projects)", len(a.projects), ofAll(a.projectsRead.counted, max(a.projectsRead.total, len(a.projects))))
	}
	if projectNamed.MatchString(a.request.Words) || part && !grouped {
		a.facts = append(a.facts, "Dispatch found no project by a name in the question among those the person can see"+looked+". Say so in a few words, and never answer for other projects instead.")
		return false, nil
	}
	if !grouped {
		a.facts = append(a.facts, "The question may name a project that Dispatch did not find among those the person can see, so the items and the numbers are those of every project: say so.")
	}
	return true, nil
}

func (a *answer) projectsPart() bool {
	return len(a.projectsRead.steps) > 0 && !a.projectsRead.whole
}

func (a *answer) projectOfWords() string {
	named := pickOther
	for _, project := range a.projects {
		if !text.NamesProject(a.request.Words, project.Key, project.Name) {
			continue
		}
		if named != pickOther {
			return pickOther
		}
		named = project.Key
	}
	return named
}

type listed struct {
	of      string
	rows    []map[string]any
	steps   []int
	total   int
	counted bool
	whole   bool
}

func (a *answer) sayPart(read listed) {
	said := fmt.Sprintf("Dispatch read the first %d of the%s %s: the rows below are these, and no count of them all.", len(read.rows), ofAll(read.counted, read.total), read.of)
	if !read.whole && len(read.steps) > 0 && !slices.Contains(a.facts, said) {
		a.facts = append(a.facts, said)
	}
}

func (a *answer) listAll(ctx context.Context, what, project string) (listed, error) {
	if held, read := a.lists[what+" "+project]; read {
		return held, nil
	}
	out, err := a.readList(ctx, what, project)
	if err == nil && len(out.steps) > 0 {
		a.lists[what+" "+project] = out
	}
	return out, err
}

func (a *answer) readList(ctx context.Context, what, project string) (listed, error) {
	base, label := "/api/v2/issues", "Read the issues "+scopeWords(project)
	values := url.Values{}
	if project != "" {
		values.Set("project", project)
	}
	switch what {
	case "asks":
		base, label = "/api/v2/asks", "Read the asks "+scopeWords(project)
		values.Set("state", "all")
	case openAsks:
		base, label = "/api/v2/asks", "Read the open asks "+scopeWords(project)
		values.Set("state", "open")
	}
	out := listed{of: what + " " + scopeWords(project)}
	read, err := readPages(ctx, a.get, pageList[map[string]any]{label: label, path: base, values: values, limit: listPage, pages: listPages, key: rowKey}, paged[map[string]any]{})
	if err != nil || len(read.steps) == 0 {
		return out, err
	}
	out.rows, out.steps, out.total, out.counted, out.whole = read.rows, read.steps, max(read.total, len(read.rows)), read.counted, read.whole
	return out, nil
}

func rowKey(row map[string]any) string {
	for _, name := range []string{"key", "id", "session_id", "login", "slug", "number"} {
		switch held := row[name].(type) {
		case string:
			if held != "" {
				return name + " " + held
			}
		case json.Number:
			return name + " " + held.String()
		}
	}
	encoded, _ := json.Marshal(row)
	return string(encoded)
}

// count asks the server how many rows a filtered list holds, with a read of one row.
func (a *answer) count(ctx context.Context, base, label string, values url.Values) (int, bool, error) {
	values.Set("limit", "1")
	values.Set("offset", "0")
	var body struct {
		Total *int `json:"total"`
	}
	_, found, err := a.get(ctx, label, base+"?"+values.Encode(), &body)
	if err != nil || !found || body.Total == nil {
		return 0, false, err
	}
	return *body.Total, true, nil
}
