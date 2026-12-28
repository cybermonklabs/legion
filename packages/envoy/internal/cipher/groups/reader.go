package groups

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	ReadEvery   = time.Hour
	StaleAfter  = 2 * time.Hour
	ReadMessage = "group members read"
	Scope       = "https://www.googleapis.com/auth/admin.directory.group.member.readonly"
)

const googleDirectoryURL = "https://admin.googleapis.com"

const pageSize = "200"

const readTimeout = time.Minute

// Reader reads the members of each wanted group and answers who is a member.
//
// BaseURL is the Directory API's (BROKER_DIRECTORY_URL), Google's when empty; HTTP its client,
// http.DefaultClient when nil, which follows no redirect; Source the directory token
// (NewTokenSource); Now the clock that dates each read, time.Now when nil; Log where each read's
// line goes, slog.Default() when nil. Start gives it the broker's serving context. Every method may
// be called from any goroutine.
type Reader struct {
	BaseURL string
	HTTP    *http.Client
	Source  oauth2.TokenSource
	Now     func() time.Time
	Log     *slog.Logger

	mu                 sync.Mutex
	ctx                context.Context
	wanted             map[string]*group
	named              map[string]struct{}
	running            int
	idle               chan struct{}
	every, readTimeout time.Duration
}

type group struct {
	members map[string]struct{}
	readAt  time.Time
	reading bool
}

func (r *Reader) Start(ctx context.Context) {
	r.mu.Lock()
	r.ctx = ctx
	r.mu.Unlock()
	go r.Run(ctx)
}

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
	// A group a caller named through ReadNamed stays wanted: nothing lists it in a tag, a policy
	// or a roster, so this list would drop it and the next read of its members would answer that
	// nobody is one.
	for name := range r.named {
		if g, ok := r.wanted[name]; ok && next[name] == nil {
			next[name] = g
		}
	}
	r.wanted = next
}

func (r *Reader) readEnded() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running--; r.running == 0 {
		close(r.idle)
	}
}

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

func (r *Reader) ReadAll(ctx context.Context) {
	r.mu.Lock()
	names := slices.Sorted(maps.Keys(r.wanted))
	r.mu.Unlock()
	for _, name := range names {
		r.read(ctx, name)
	}
}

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

func (r *Reader) GroupsOf(login string) []string { return r.groupsListing(login, true) }

func (r *Reader) GroupsListing(login string) []string { return r.groupsListing(login, false) }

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

func (r *Reader) fresh(g *group) bool {
	return !g.readAt.IsZero() && !r.now().After(g.readAt.Add(StaleAfter))
}

func (r *Reader) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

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

func (r *Reader) list(ctx context.Context, name string) (map[string]struct{}, error) {
	token, err := r.Source.Token()
	if err != nil {
		return nil, err
	}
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

var errDirectoryAnswer = errors.New("the Directory answered no page of members")

// ReadNamed reads the members of one group that the wanted list need not hold, keeps it wanted
// from then on, and answers only when that read has finished. Want replaces the wanted list, so a
// caller with one group to read calls this and not Want.
//
// A read that fails answers its error, and a caller must refuse on it. It never answers that
// nobody is a member: a group nobody could read is unknown, not empty. A group read within
// StaleAfter is answered from what was read then.
func (r *Reader) ReadNamed(ctx context.Context, name string) error {
	if name == "" {
		return errors.New("read the members of a group with no name")
	}
	r.mu.Lock()
	if r.wanted == nil {
		r.wanted = map[string]*group{}
	}
	if r.named == nil {
		r.named = map[string]struct{}{}
	}
	r.named[name] = struct{}{}
	g, ok := r.wanted[name]
	if !ok {
		g = &group{}
		r.wanted[name] = g
	}
	fresh := r.fresh(g)
	r.mu.Unlock()
	if fresh {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(r.readTimeout, readTimeout))
	defer cancel()
	members, err := r.list(ctx, name)
	if err != nil {
		cmp.Or(r.Log, slog.Default()).Warn(ReadMessage, "group", name, "members", 0, "result", err.Error())
		return fmt.Errorf("read the members of the group %s: %w", name, err)
	}
	r.mu.Lock()
	g.members, g.readAt = members, r.now()
	kept := len(members)
	r.mu.Unlock()
	cmp.Or(r.Log, slog.Default()).Info(ReadMessage, "group", name, "members", kept, "result", "ok")
	return nil
}
