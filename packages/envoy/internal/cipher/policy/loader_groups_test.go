package policy_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/testwait"
)

// directoryStand is a stand-in of the Directory API's members.list for a real groups.Reader: one
// page of each group's people, a 503 to every request while it is down, and a count of the
// requests for each group.
type directoryStand struct {
	server   *httptest.Server
	mu       sync.Mutex
	members  map[string][]string
	down     bool
	requests map[string]int
}

var membersListPath = regexp.MustCompile(`^/admin/directory/v1/groups/([^/]+)/members$`)

func newDirectoryStand(t *testing.T, members map[string][]string) *directoryStand {
	t.Helper()
	d := &directoryStand{members: members, requests: map[string]int{}}
	d.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		match := membersListPath.FindStringSubmatch(r.URL.Path)
		if r.Method != http.MethodGet || match == nil {
			http.NotFound(w, r)
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.requests[match[1]]++
		if d.down {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":503,"status":"UNAVAILABLE"}}`)
			return
		}
		type member struct {
			Email string `json:"email"`
			Type  string `json:"type"`
		}
		var page struct {
			Members []member `json:"members"`
		}
		for _, email := range d.members[match[1]] {
			page.Members = append(page.Members, member{Email: email, Type: "USER"})
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	t.Cleanup(d.server.Close)
	return d
}

// reader is a real group reader over the stand, on the stand's own client, with a token the stand
// does not check, logging nowhere. t's end waits for every read it started.
func (d *directoryStand) reader(t *testing.T) *groups.Reader {
	t.Helper()
	reader := &groups.Reader{
		BaseURL: d.server.URL,
		HTTP:    d.server.Client(),
		Source:  oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "directory-token-not-a-secret"}),
		Log:     slog.New(slog.DiscardHandler),
	}
	t.Cleanup(func() { reader.WaitReads(context.Background()) })
	return reader
}

func (d *directoryStand) setDown(down bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.down = down
}

// calls is how many requests the stand received for group.
func (d *directoryStand) calls(group string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.requests[group]
}

// followOnce wakes rep's head follower with wake, waits until that attempt has read the head and
// ended, and then waits until every group read the attempt started has ended.
func followOnce(t *testing.T, rep *replica, reader *groups.Reader, wake func()) {
	t.Helper()
	identities := rep.revisions.identities.Load()
	wake()
	testwait.Until(t, "the follower's head read", func() (int64, bool) {
		got := rep.revisions.identities.Load()
		return got, got > identities
	})
	rep.awaitFollowed(t)
	reader.WaitReads(testwait.Context(t))
}

// requireHead fails t unless got is want's revision at want's validation pair.
func requireHead(t *testing.T, what string, got, want policyrev.Head) {
	t.Helper()
	if got.Revision != want.Revision || got.ValidatedRevision != want.ValidatedRevision || !got.ValidatedAt.Equal(want.ValidatedAt) {
		t.Fatalf("%s is revision %d validated %d at %s; want revision %d validated %d at %s",
			what, got.Revision, got.ValidatedRevision, got.ValidatedAt, want.Revision, want.ValidatedRevision, want.ValidatedAt)
	}
}

// requireOutcome fails t unless rep's live set answers the session of login's ask for KEY, an
// agent-tier secret approversGroup owns, with outcome.
func requireOutcome(t *testing.T, rep *replica, login, outcome string) {
	t.Helper()
	d, err := rep.Get().Evaluate("KEY", policy.Requester{Operator: login})
	if err != nil || d.Outcome != outcome {
		t.Fatalf("Evaluate(KEY) for %s = %+v, %v; want %s", login, d, err, outcome)
	}
}

// TestAFollowerNamesItsGroupsAtEachPeriodicCheck: a process that lists nothing in a period another
// process serves still names its own policy's groups to a real group reader at its periodic head
// check, as its own full load would have. With no listing, load, commit or change of the head, its
// validation or the revisions:
//
//   - adoption: KEY is retagged to a group, and the follower's reread of it names no group, so a
//     member's session waits for the group's approval. Another process's scheduled load validates
//     the reread's revision, and the follower's periodic check adopts it, reads the group, and
//     gives the member's session KEY at once.
//   - same_head: the first read of KEY's group fails. A hint that finds the published head reads
//     nothing again. The periodic check, which finds that same head under another process's live
//     claim, reads the group again and gives the member's session KEY at once.
//
// Control: a follower that names groups only at a full load leaves both groups unread.
func TestAFollowerNamesItsGroupsAtEachPeriodicCheck(t *testing.T) {
	t.Parallel()
	t.Run("adoption", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		stand := newDirectoryStand(t, map[string][]string{approversGroup: {groupMember}})
		reader := stand.reader(t)
		writer := r.replica(r.before())
		follower := r.replica(r.before(), func(l *policy.Loader) { l.Groups = reader })
		r.retag("KEY", policy.TagOwner, approversOwner)
		mustReread(t, follower.Current, "KEY")
		partial := r.head()
		if partial.ValidatedRevision == partial.Revision || follower.Get().Head.Revision != partial.Revision || follower.Get().Secrets["KEY"].Owner != approversOwner {
			t.Fatalf("the follower's reread left the head %+v and serves KEY %+v; want its own revision, not validated, with KEY owned by %s", partial, follower.Get().Secrets["KEY"], approversOwner)
		}
		reader.WaitReads(testwait.Context(t))
		if got := stand.calls(approversGroup); got != 0 {
			t.Fatalf("the reread read %s %d times; want none, since a reread names no group", approversGroup, got)
		}
		requireOutcome(t, follower, groupMember, policy.Approval)
		r.tick(t, writer, r.start)
		validated := r.head()
		if validated.Revision != partial.Revision || validated.ValidatedRevision != partial.Revision {
			t.Fatalf("the writer's scheduled load left the head %+v; want the follower's revision %d, validated", validated, partial.Revision)
		}
		before, commits := follower.evidence(t), follower.revisions.commits.Load()
		revisions, rows := r.counts()
		followOnce(t, follower, reader, func() { r.tick(t, follower, r.start) })
		requireEvidence(t, follower, before, nil)
		if got := follower.revisions.commits.Load() - commits; got != 0 {
			t.Fatalf("the follower committed %d times at its periodic check; want none", got)
		}
		requireHead(t, "the head after the follower's check", r.head(), validated)
		requireCounts(t, r.revisionRig, revisions, rows)
		requireHead(t, "the follower's published head", follower.Get().Head, validated)
		if got := stand.calls(approversGroup); got != 1 {
			t.Fatalf("the periodic check left %s read %d times; want once", approversGroup, got)
		}
		if listed, fresh := reader.Membership(approversGroup, groupMember); !listed || !fresh {
			t.Fatalf("after the periodic check the reader answers %s listed %v, fresh %v; want both", groupMember, listed, fresh)
		}
		requireOutcome(t, follower, groupMember, policy.Automatic)
		requireOutcome(t, follower, groupOutsider, policy.Approval)
	})
	t.Run("same_head", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		stand := newDirectoryStand(t, map[string][]string{approversGroup: {groupMember}})
		stand.setDown(true)
		reader := stand.reader(t)
		r.retag("KEY", policy.TagOwner, approversOwner)
		claimant := r.replica(r.before())
		follower := r.replica(r.before(), func(l *policy.Loader) { l.Groups = reader })
		reader.WaitReads(testwait.Context(t))
		if got := stand.calls(approversGroup); got != 1 {
			t.Fatalf("the follower's first load read %s %d times; want once", approversGroup, got)
		}
		if _, fresh := reader.Membership(approversGroup, groupMember); fresh {
			t.Fatalf("%s is fresh after its only read failed", approversGroup)
		}
		requireOutcome(t, follower, groupMember, policy.Approval)
		stand.setDown(false)
		head := r.head()
		requireHead(t, "the follower's published head", follower.Get().Head, head)
		published, before, commits := follower.Get(), follower.evidence(t), follower.revisions.commits.Load()
		revisions, rows := r.counts()
		followOnce(t, follower, reader, follower.HeadChanged)
		if got := stand.calls(approversGroup); got != 1 {
			t.Fatalf("a hint at the published head left %s read %d times; want its failed first read alone", approversGroup, got)
		}
		// Another process holds the period's live claim, its listing held, so the follower's
		// boundary finds the head it publishes.
		hold := claimant.view.holdNext(false)
		t.Cleanup(func() { close(hold.release) })
		r.fire(t, claimant, r.start)
		testwait.Receive(t, "the claimant's scheduled listing to be held", hold.entered)
		followOnce(t, follower, reader, func() { r.tick(t, follower, r.start) })
		requireEvidence(t, follower, before, nil)
		if got := follower.revisions.commits.Load() - commits; got != 0 {
			t.Fatalf("the follower committed %d times at its hint and periodic check; want none", got)
		}
		requireHead(t, "the head after the follower's check", r.head(), head)
		requireCounts(t, r.revisionRig, revisions, rows)
		if follower.Get() != published {
			t.Fatal("the follower published a set at its same-head check")
		}
		if got := stand.calls(approversGroup); got != 2 {
			t.Fatalf("the periodic check left %s read %d times; want twice, its failed first read and the retry", approversGroup, got)
		}
		if listed, fresh := reader.Membership(approversGroup, groupMember); !listed || !fresh {
			t.Fatalf("after the periodic check the reader answers %s listed %v, fresh %v; want both", groupMember, listed, fresh)
		}
		requireOutcome(t, follower, groupMember, policy.Automatic)
		requireOutcome(t, follower, groupOutsider, policy.Approval)
	})
}
