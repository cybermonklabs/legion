package core_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// grantSnapshotVariable names the file of a snapshot the tester took read-only of every applied
// hub stack; without it the harness reads the fixture testdata/grant-snapshot.json, written apart
// from the builders with placeholder identities only.
const grantSnapshotVariable = "LAYOUTLIVE_GRANT_SNAPSHOT"

// reviewedKindOf is the reviewed kind whose operations a snapshot user of kind runs: a host's, a
// listener's own and a listener's host user run the listener's, the webhook listener's host user
// the webhook listener's; "" for a kind with no reviewed operations, explicit permissions and the
// session user among them.
func reviewedKindOf(kind core.UserKind, githubWebhook bool) string {
	switch {
	case kind == core.KindListenerHost && githubWebhook:
		return natsgrant.KindWebhookListener
	case kind == core.KindHost, kind == core.KindListenerHost, kind == core.KindListener:
		return natsgrant.KindListener
	case kind == core.KindDispatch:
		return natsgrant.KindDispatch
	case kind == core.KindDaemon:
		return natsgrant.KindDaemon
	}
	return ""
}

// The barrier deny holds on a snapshot of every applied hub stack: the static comparison of each
// stack (compareSnapshotStack) runs before any server starts, so a stack left unread or a deployed
// static user that admits a protected subject is refused even where no server could start, and
// each that admits a role-lease key is logged and refused not; then,
// for each stack, a server started with this merge's grants for its users and kinds, its own
// listener and session user, and the callout kinds it lists, refuses both barriers to every
// identity but the held operator, which stores them, and each identity's first reviewed request
// is still answered.
func TestTheBarrierDenyHoldsOnASnapshot(t *testing.T) {
	t.Parallel()
	path := os.Getenv(grantSnapshotVariable)
	if path == "" {
		path = filepath.Join("testdata", "grant-snapshot.json")
	}
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var snapshot grantSnapshot
	require.NoError(t, json.Unmarshal(raw, &snapshot))
	require.NotEmpty(t, snapshot.Stacks, "the snapshot lists no stack")
	var refusals, reports []string
	for i, stack := range snapshot.Stacks {
		refused, stackReports := compareSnapshotStack(i, stack)
		refusals = append(refusals, refused...)
		reports = append(reports, stackReports...)
	}
	if len(reports) == 0 {
		t.Log("role-lease key reports: none")
	}
	for _, report := range reports {
		t.Log("role-lease key report: " + report)
	}
	require.Empty(t, refusals, "the snapshot's static users")

	for i, stack := range snapshot.Stacks {
		t.Run(fmt.Sprintf("stacks[%d]", i), func(t *testing.T) {
			t.Parallel()
			judgeSnapshotStack(t, stack)
		})
	}
}

// snapshotIdentity is one static user a stack's server renders with this merge's grant, its seed,
// and the reviewed kind whose operations it runs.
type snapshotIdentity struct {
	name, seed, reviewedKind string
}

// judgeSnapshotStack starts stack's server and judges every identity of it.
func judgeSnapshotStack(t *testing.T, stack snapshotStack) {
	t.Helper()
	h := newRigHub(t, natslayout.StepNone)
	var identities []snapshotIdentity
	auth := h.auth
	auth.Users = nil
	auth.NoAuthUser = ""
	keyed := func(label string, kind core.UserKind, machineID string, webhook bool, explicit *core.Permissions) {
		seed, key := testnats.User(t)
		grant := core.Permissions{}
		if explicit != nil {
			grant = *explicit
		} else {
			var ok bool
			grant, ok = core.KindGrant(kind, machineID, webhook)
			require.True(t, ok, "%s's kind %s has no grant", label, kind)
		}
		auth.Users = append(auth.Users, core.User{Name: label, NKey: key, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: kind != core.KindSession, Kind: kind})
		identities = append(identities, snapshotIdentity{name: label, seed: seed, reviewedKind: reviewedKindOf(kind, webhook)})
	}
	for i, u := range stack.Users {
		kind, machineID, ok := u.kindOf()
		require.True(t, ok, "users[%d] names no kind", i)
		var explicit *core.Permissions
		if u.Permissions != nil {
			explicit = &core.Permissions{Publish: u.Permissions.Publish, Subscribe: u.Permissions.Subscribe}
		}
		keyed(fmt.Sprintf("snapshot-user-%d", i), kind, machineID, u.GitHubWebhook, explicit)
	}
	if stack.Listener != nil {
		keyed("snapshot-listener", core.KindListener, "snapshot-listener", false, nil)
	}
	if stack.SessionUser != nil {
		keyed("snapshot-sessions", core.KindSession, "", false, nil)
		auth.NoAuthUser = "snapshot-sessions"
	}
	for _, u := range h.auth.Users {
		if u.Name == rigAuth {
			auth.Users = append(auth.Users, u)
		}
	}
	text, err := auth.Render(nil)
	require.NoError(t, err)
	admin := adminIn("")
	s := startRigServer(t, "layout-snapshot", "", withStatic(t, text, admin))
	store := static(t, s.url, admin.name, admin.seed)
	barriers := []string{bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier}
	stream, err := rigJetStream(t, store.Conn).CreateStream(rigContext(t), jetstream.StreamConfig{Name: "LAYOUT_BARRIERS", Subjects: barriers, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)

	refusedBoth := func(t *testing.T, c *rigClient) {
		t.Helper()
		for _, barrier := range barriers {
			require.NoError(t, c.Publish(barrier, []byte("not a barrier")))
			c.errs.requireViolation(t, "Publish", barrier)
		}
	}
	for _, id := range identities {
		t.Run(id.name, func(t *testing.T) {
			c := static(t, s.url, id.name, id.seed)
			if id.name == "snapshot-sessions" {
				c = mustConnect(t, s.url, id.name)
			}
			refusedBoth(t, c)
			if id.reviewedKind != "" {
				requireAnswered(t, c.Conn, firstRequestOf(t, id.reviewedKind))
			}
		})
	}
	if stack.Callout == nil {
		return
	}
	callout := h.startCallout(t, []string{s.url}, "held")
	for _, entry := range stack.Callout.Services {
		kind, _, _ := strings.Cut(entry, "/")
		require.True(t, slices.ContainsFunc(rigServices, func(s rigServiceEntry) bool { return s.kind == kind }), "the harness admits no %s", kind)
		t.Run(kind, func(t *testing.T) {
			c, err := service(t, s.url, kind, "", "")
			require.NoError(t, err)
			if kind == natsgrant.KindOperator {
				for _, barrier := range barriers {
					storeOn(t, c.Conn, barrier, "barrier")
				}
				return
			}
			refusedBoth(t, c)
			if kind != natsgrant.KindProbe {
				requireAnswered(t, c.Conn, firstRequestOf(t, kind))
			}
		})
	}
	if stack.Callout.ClickHouse {
		t.Run(natsgrant.KindClickHouse, func(t *testing.T) {
			c, err := callout.clickHouseClient(t, s.url)
			require.NoError(t, err)
			refusedBoth(t, c)
			requireAnswered(t, c.Conn, firstRequestOf(t, natsgrant.KindClickHouse))
		})
	}
	info, err := stream.Info(rigContext(t))
	require.NoError(t, err)
	require.LessOrEqual(t, info.State.Msgs, uint64(len(barriers)), "a barrier publish other than the held operator's was stored")
}
