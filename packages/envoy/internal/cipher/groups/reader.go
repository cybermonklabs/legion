// Package groups reads the members of the Google groups the broker's policy names, so a member of
// a group that owns a secret decides its requests, and a group entry in a secret's requesters
// admits its members' sessions. It reads each group once an hour with the Directory API's
// members.list, nested members included, with the token of a reader account the deployment names
// (token.go), and keeps the last good members; a group whose last good read is more than two
// hours old, or that was never read, admits nobody.
package groups

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

const (
	// ReadEvery is how often Run reads every wanted group.
	ReadEvery = time.Hour
	// StaleAfter is how old a group's last good read may be and the group still admit its
	// members: two hourly reads, so one failed read keeps the members and the second admits
	// nobody.
	StaleAfter = 2 * time.Hour
	// ReadMessage is the log line each group's read writes, with the group, the members the
	// reader holds for it after the read, and the result: ok, or what refused the read.
	ReadMessage = "group members read"
	// Scope is the one scope of the directory token: it reads a group's members and nothing else.
	Scope = "https://www.googleapis.com/auth/admin.directory.group.member.readonly"
	// PersonsScope is separate so ordinary group reads do not need permission to list users.
	PersonsScope = "https://www.googleapis.com/auth/admin.directory.user.readonly"
)

// googleDirectoryURL is Google's Directory API, the base URL a Reader reads when BaseURL is empty.
const googleDirectoryURL = "https://admin.googleapis.com"

// pageSize is the members a read asks for in each page, the most members.list answers.
const pageSize = "200"

// readTimeout bounds one group's read, every page of it, so a Directory that never answers ends
// that read and leaves the group to the next one.
const readTimeout = time.Minute

// Reader reads the members of each wanted group and answers who is a member.
//
// BaseURL is the Directory API's (BROKER_DIRECTORY_URL), Google's when empty; HTTP its client,
// http.DefaultClient when nil, which follows no redirect; Source the directory token
// (NewTokenSource); Now the clock that dates each read, time.Now when nil; Log where each read's
// line goes, slog.Default() when nil. Start gives it the broker's serving context. Every method may
// be called from any goroutine.
type Reader struct {
	BaseURL       string
	HTTP          *http.Client
	Source        oauth2.TokenSource
	Now           func() time.Time
	Log           *slog.Logger
	Domain        string
	PersonsSource oauth2.TokenSource

	mu sync.Mutex
	// ctx is the serving context Start was given, which every read Want starts runs on, and nil
	// before Start.
	ctx context.Context
	// wanted is each group the last Want named, by its bare address.
	wanted map[string]*group
	// running counts the reads Want started that have not ended, and idle is closed while it is
	// zero: a read that starts from zero makes a new idle, and the last read to end closes it, so
	// WaitReads waits on the idle of the moment it looks, and no Add ever meets a Wait.
	running int
	idle    chan struct{}
	// every and readTimeout are ReadEvery and readTimeout unless a test sets them.
	every, readTimeout time.Duration
}

// group is one wanted group: the members its last good read kept, when that read was, and
// whether a read of it is under way, so two never run at once.
type group struct {
	members map[string]struct{}
	readAt  time.Time
	reading bool
}

// Start runs the hourly read (Run) on ctx, the broker's serving context, and makes ctx the context
// of every read Want starts from then on, so each ends when the broker stops serving. It is called
// once, before the first Want; a read Want starts before it runs on context.Background().
func (r *Reader) Start(ctx context.Context) {
	r.mu.Lock()
	r.ctx = ctx
	r.mu.Unlock()
	go r.Run(ctx)
}

// Want sets the groups to read to names, the groups a policy load names: a group no read has
// succeeded for yet, one named for the first time or one whose reads so far failed, is read at
// once, in a goroutine of its own, so a failed first read is tried again at the next load and not
// an hour later; a group read once is left to the hourly read. A group names leaves out is no
// longer read, and admits nobody. A name given twice is one group.
func (r *Reader) Want(names []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	next := make(map[string]*group, len(names))
	for _, name := range names {
		if _, ok := next[name]; ok {
			continue
		}
		g, ok := r.wanted[name]
		if !ok {
			g = &group{}
		}
		next[name] = g
		if !g.readAt.IsZero() || g.reading {
			continue
		}
		if r.running == 0 {
			r.idle = make(chan struct{})
		}
		r.running++
		go func() {
			defer r.readEnded()
			r.read(ctx, name)
		}()
	}
	r.wanted = next
}

// readEnded counts one read Want started as ended, and closes idle when it was the last.
func (r *Reader) readEnded() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running--; r.running == 0 {
		close(r.idle)
	}
}

// WaitReads returns once every read Want started has ended, or once ctx ends, whichever is
// first: the broker waits a bounded time for its first reads before it serves, so a pod that
// comes up does not answer for a group it has not read yet when the read would have taken a
// moment.
func (r *Reader) WaitReads(ctx context.Context) {
	r.mu.Lock()
	idle := r.idle
	running := r.running
	r.mu.Unlock()
	if running == 0 {
		return
	}
	select {
	case <-idle:
	case <-ctx.Done():
	}
}

// ReadAll reads every wanted group once, one after another, but a group whose read is already
// under way.
func (r *Reader) ReadAll(ctx context.Context) {
	r.mu.Lock()
	names := slices.Sorted(maps.Keys(r.wanted))
	r.mu.Unlock()
	for _, name := range names {
		r.read(ctx, name)
	}
}

// Run calls ReadAll every ReadEvery until ctx ends. A group's first read is Want's, so Run reads
// nothing when it starts.
func (r *Reader) Run(ctx context.Context) {
	ticker := time.NewTicker(cmp.Or(r.every, ReadEvery))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.ReadAll(ctx)
		}
	}
}

// Membership answers, from one look at group under the reader's lock, whether its last good read
// listed login, whatever that read's age, and whether that read is fresh: StaleAfter old or newer.
// A group no load names, or never read, answers false and false. The two answers come from one
// look so a read landing between two calls cannot pair one read's members with another's age.
// Both logins are compared as record.CanonicalLogin forms.
func (r *Reader) Membership(group, login string) (listed, fresh bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	g, ok := r.wanted[group]
	if !ok {
		return false, false
	}
	_, listed = g.members[record.CanonicalLogin(login)]
	return listed, r.fresh(g)
}

// Members returns a snapshot of a bare group address's members, with a separate freshness result
// so a successful empty read is distinguishable from a missing or stale read.
func (r *Reader) Members(group string) ([]string, bool) {
	r.mu.Lock()
	g := r.wanted[group]
	if g == nil || !r.fresh(g) {
		r.mu.Unlock()
		return nil, false
	}
	// A refresh replaces the map; it never changes the published snapshot.
	members := g.members
	r.mu.Unlock()
	return slices.Sorted(maps.Keys(members)), true
}

// GroupsOf answers every wanted group whose last good read lists login and is fresh, sorted.
func (r *Reader) GroupsOf(login string) []string { return r.groupsListing(login, true) }

// GroupsListing answers every wanted group whose last good read lists login, whatever that read's
// age, sorted.
func (r *Reader) GroupsListing(login string) []string { return r.groupsListing(login, false) }

// groupsListing is GroupsOf when freshOnly is true, and GroupsListing otherwise.
func (r *Reader) groupsListing(login string, freshOnly bool) []string {
	login = record.CanonicalLogin(login)
	r.mu.Lock()
	defer r.mu.Unlock()
	var names []string
	for name, g := range r.wanted {
		if _, ok := g.members[login]; ok && login != "" && (!freshOnly || r.fresh(g)) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// fresh reports whether g's last good read is StaleAfter old or newer; r.mu is held.
func (r *Reader) fresh(g *group) bool {
	return !g.readAt.IsZero() && !r.now().After(g.readAt.Add(StaleAfter))
}

func (r *Reader) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

// read reads name's members, keeps them when every page was read, and logs the read. A name no
// longer wanted, or one whose read is under way, is not read.
func (r *Reader) read(ctx context.Context, name string) {
	r.mu.Lock()
	g, ok := r.wanted[name]
	if !ok || g.reading {
		r.mu.Unlock()
		return
	}
	g.reading = true
	r.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, cmp.Or(r.readTimeout, readTimeout))
	members, err := r.list(ctx, name)
	cancel()

	r.mu.Lock()
	g.reading = false
	if err == nil {
		g.members, g.readAt = members, r.now()
	}
	kept := len(g.members)
	r.mu.Unlock()

	log := cmp.Or(r.Log, slog.Default())
	if err != nil {
		log.Warn(ReadMessage, "group", name, "members", kept, "result", err.Error())
		return
	}
	log.Info(ReadMessage, "group", name, "members", kept, "result", "ok")
}

// list reads every page of name's members.list, derived members included, and answers the
// people among them by their record.CanonicalLogin form. A failed page fails the whole read.
func (r *Reader) list(ctx context.Context, name string) (map[string]struct{}, error) {
	token, err := r.Source.Token()
	if err != nil {
		return nil, err
	}
	// The calls go through call (token.go), which follows no redirect: they carry a token.
	client := cmp.Or(r.HTTP, http.DefaultClient)
	endpoint := cmp.Or(r.BaseURL, googleDirectoryURL) + "/admin/directory/v1/groups/" + url.PathEscape(name) + "/members"
	members := map[string]struct{}{}
	query := url.Values{"includeDerivedMembership": {"true"}, "maxResults": {pageSize}}
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+query.Encode(), nil)
		if err != nil {
			return nil, err
		}
		token.SetAuthHeader(request)
		payload, err := call(client, request, "the Directory")
		if err != nil {
			return nil, err
		}
		var page struct {
			Members []struct {
				Email string `json:"email"`
				Type  string `json:"type"`
			} `json:"members"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(payload, &page); err != nil {
			return nil, errDirectoryAnswer
		}
		for _, m := range page.Members {
			if m.Type == "USER" && m.Email != "" {
				members[record.CanonicalLogin(m.Email)] = struct{}{}
			}
		}
		if page.NextPageToken == "" {
			return members, nil
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

// Persons uses its own token source so the production group reader need not carry the users scope.
func (r *Reader) Persons(ctx context.Context) ([]string, error) {
	if r.Domain == "" {
		return nil, errors.New("no sign-in domain")
	}
	if r.PersonsSource == nil {
		return nil, ErrNoDirectoryAccount
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(r.readTimeout, readTimeout))
	defer cancel()
	token, err := r.PersonsSource.Token()
	if err != nil {
		return nil, err
	}
	client := cmp.Or(r.HTTP, http.DefaultClient)
	endpoint := cmp.Or(r.BaseURL, googleDirectoryURL) + "/admin/directory/v1/users"
	query := url.Values{"domain": {r.Domain}, "projection": {"basic"}}
	persons := map[string]struct{}{}
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+query.Encode(), nil)
		if err != nil {
			return nil, err
		}
		token.SetAuthHeader(request)
		payload, err := call(client, request, "the Directory")
		if err != nil {
			return nil, err
		}
		var page struct {
			Users []struct {
				PrimaryEmail string `json:"primaryEmail"`
				Suspended    bool   `json:"suspended"`
			} `json:"users"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(payload, &page); err != nil {
			return nil, errors.New("the Directory answered no page of users")
		}
		for _, user := range page.Users {
			if login := record.CanonicalLogin(user.PrimaryEmail); login != "" && !user.Suspended {
				persons[login] = struct{}{}
			}
		}
		if page.NextPageToken == "" {
			return slices.Sorted(maps.Keys(persons)), nil
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

// errDirectoryAnswer is a members.list answer that is no page of members.
var errDirectoryAnswer = errors.New("the Directory answered no page of members")
