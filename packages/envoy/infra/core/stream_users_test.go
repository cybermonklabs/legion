package core_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// streamConfigurationCalls are the JetStream API calls that make a stream, change its
// configuration or remove it.
var streamConfigurationCalls = []string{
	"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>", "$JS.API.STREAM.DELETE.>", "$JS.API.STREAM.RESTORE.>",
}

// grantedUser is a keyed user named name holding permissions.
func grantedUser(t *testing.T, name string, permissions core.Permissions) core.User {
	t.Helper()
	pair, err := nkeys.CreateUser()
	require.NoError(t, err)
	key, err := pair.PublicKey()
	require.NoError(t, err)
	publish, subscribe := permissions.Publish, permissions.Subscribe
	return core.User{Name: name, NKey: key, Publish: &publish, Subscribe: &subscribe, HasSeed: true}
}

// sessions is u as the sessions' user, which a client presenting no credential becomes: no seed
// authenticates it.
func sessions(u core.User) core.User {
	u.HasSeed = false
	return u
}

// realGrants is a hub's users as the hub renders them from natsgrant's sets (core's permission
// functions): a listener of its own, Dispatch's user, a host's, the sessions' and a daemon's.
func realGrants(t *testing.T) []core.User {
	t.Helper()
	return []core.User{
		grantedUser(t, "example-listener", core.ListenerHostPermissions("example-hub")),
		grantedUser(t, "example-dispatch-user", core.DispatchPermissions("example-dispatch")),
		grantedUser(t, "example-host", core.HostPermissions("example-host-a")),
		sessions(grantedUser(t, "example-session-user", core.SessionPermissions())),
		grantedUser(t, "example-daemon-user", core.DaemonPermissions()),
	}
}

// renderedPublish is each rendered user's publish allow list, by the name its comment line gives.
func renderedPublish(t *testing.T, text string) map[string][]string {
	t.Helper()
	users := map[string][]string{}
	for name, rules := range renderedPublishRules(t, text) {
		users[name] = rules.Allow
	}
	return users
}

// renderedPublishRules is each rendered user's publish rules, by the name its comment line gives.
func renderedPublishRules(t *testing.T, text string) map[string]core.Rules {
	t.Helper()
	users := map[string]core.Rules{}
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		name, isUser := strings.CutPrefix(line, "    # ")
		if !isUser || index+1 >= len(lines) {
			continue
		}
		var rendered struct {
			Permissions struct {
				Publish core.Rules `json:"publish"`
			} `json:"permissions"`
		}
		require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(lines[index+1])), &rendered), "user %s", name)
		users[name] = rendered.Permissions.Publish
	}
	require.NotEmpty(t, users, "the text renders no user, so the rule below reads nothing")
	return users
}

// streamWriters names each rendered user whose publish rules still allow a stream configuration
// call, with the allow entry that does: an entry that reaches the call (server.SubjectsCollide)
// where no deny entry covers the whole call (server.SubjectMatchesFilter), as nats-server applies a
// deny after the allow list.
func streamWriters(users map[string]core.Rules) []string {
	var writers []string
	for name, rules := range users {
		for _, entry := range rules.Allow {
			if slices.ContainsFunc(streamConfigurationCalls, func(call string) bool {
				return server.SubjectsCollide(entry, call) && !slices.ContainsFunc(rules.Deny, func(deny string) bool { return server.SubjectMatchesFilter(call, deny) })
			}) {
				writers = append(writers, name+": "+entry)
			}
		}
	}
	slices.Sort(writers)
	return writers
}

// operatorMade is withCallout on a hub whose streamsOperatorMade input is true: every program
// beside it reads its streams and makes none, so its static users are narrowed
// (core.Authorization.StreamsOperatorMade).
func operatorMade() core.Authorization {
	a := withCallout()
	a.StreamsOperatorMade = true
	return a
}

// Beside a callout, once the hub's streamsOperatorMade input is true, no rendered static user can
// make, change or remove a stream: the auth service whose broker's BROKER_NATS_STREAMS_OPERATOR_MADE
// is true answers no client but the operator with one (natsgrant.ForCallout), and a static user
// beside it is narrowed the same way, so the callout golden's placeholder users and a hub's users
// built from natsgrant's sets each render no stream create, update, delete or restore, every other
// entry kept. Control: renderedPublish narrowing no user; the first assertion fails naming
// example-dispatch's $JS.API.>.
func TestNoRenderedStaticUserCreatesOrChangesAStream(t *testing.T) {
	t.Parallel()
	text, err := operatorMade().Render(hubHeader)
	require.NoError(t, err)
	placeholders := renderedPublishRules(t, text)
	require.Empty(t, streamWriters(placeholders), "a static user rendered beside a callout may make, change or remove a stream")
	require.Equal(t, core.Rules{
		Allow: []string{"notifications.dispatch.>", "$JS.API.>"},
		Deny:  []string{"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>", "$JS.API.STREAM.DELETE.>", "$JS.API.STREAM.RESTORE.>"},
	}, placeholders["example-dispatch"], "a wide entry beside a callout is kept beside a deny of each stream call")

	real := operatorMade()
	real.Users = append(realGrants(t), authService())
	real.NoAuthUser = "example-session-user"
	text, err = real.Render(hubHeader)
	require.NoError(t, err)
	require.Empty(t, streamWriters(renderedPublishRules(t, text)), "a static user rendered beside a callout may make, change or remove a stream")
	users := renderedPublish(t, text)
	require.Equal(t, natsgrant.ForCallout(natsgrant.ListenerHost("example-hub")).Publish, users["example-listener"],
		"the listener's rendered list beside a callout is not its answer from the auth service")
	require.Equal(t, []string{"$SYS._INBOX.>"}, users["example-auth"], "the auth service's own user was changed")
}

// A static user that would hold nothing to publish once narrowed is refused, naming it: nats-server
// reads an empty allow list as every subject. With streamsOperatorMade unset no user is narrowed,
// so the same user renders the rules it holds and is not refused. Control: the narrowing applied
// whenever a callout is present; the subtest fails on the refusal.
func TestAStaticUserThatHoldsOnlyStreamWritesIsRefusedBesideACallout(t *testing.T) {
	t.Parallel()
	mover := grantedUser(t, "example-mover", core.Permissions{
		Publish:   core.Rules{Allow: []string{"$JS.API.STREAM.UPDATE.*", "$JS.API.STREAM.DELETE.*"}},
		Subscribe: core.Rules{Allow: []string{"_INBOX.>"}},
	})
	a := operatorMade()
	a.Users = append(a.Users, mover)
	_, err := a.Render(hubHeader)
	require.ErrorContains(t, err, "example-mover")

	t.Run("with streamsOperatorMade unset it renders unchanged", func(t *testing.T) {
		a := withCallout()
		a.Users = append(a.Users, mover)
		text, err := a.Render(hubHeader)
		require.NoError(t, err, "a static user beside a callout was refused with streamsOperatorMade unset")
		require.Equal(t, *mover.Publish, renderedPublishRules(t, text)["example-mover"])
	})
}

// mergeBaseGrants is natsgrant's record of every static set as the hub rendered it before the sets
// moved there (natsgrant/testdata/merge-base-grants.json, written once and never regenerated), for
// each machine id it names.
type mergeBaseGrants struct {
	MachineIDs   []string               `json:"machine_ids"`
	Listener     map[string]recordedSet `json:"listener"`
	ListenerHost map[string]recordedSet `json:"listener_host"`
	Dispatch     map[string]recordedSet `json:"dispatch"`
	Host         map[string]recordedSet `json:"host"`
	Daemon       recordedSet            `json:"daemon"`
}

type recordedSet struct {
	Publish   []string `json:"publish"`
	Subscribe []string `json:"subscribe"`
}

// The entries the sets gained after the record was written, around which sinceRecord adds them.
const (
	accountInfo       = "$JS.API.INFO"
	streamNames       = "$JS.API.STREAM.NAMES"
	interestPurge     = "$JS.API.STREAM.PURGE.KV_envoy_interests"
	knownSessionPurge = "$JS.API.STREAM.PURGE.KV_envoy_known_sessions"
	deliveryJobsAck   = "$JS.ACK.ENVOY_NOTIFICATIONS.delivery-jobs.>"
)

// streamWritesCut are the stream creates and updates the record's sets hold and no set built on
// natsgrant's listener grant holds since the cut: the notification stream's, each bucket's of
// bus.ListenerBuckets, and in Dispatch's set (dispatch) the webhook redelivery bucket's too.
func streamWritesCut(dispatch bool) []string {
	buckets := bus.ListenerBuckets()
	if dispatch {
		buckets = slices.Concat(buckets, []string{bus.WebhookRedeliveryBucket})
	}
	cut := []string{"$JS.API.STREAM.CREATE." + bus.Stream, "$JS.API.STREAM.UPDATE." + bus.Stream}
	for _, bucket := range buckets {
		cut = append(cut, "$JS.API.STREAM.CREATE.KV_"+bucket, "$JS.API.STREAM.UPDATE.KV_"+bucket)
	}
	return cut
}

// sinceRecord is a publish list of the record with what its set gained and lost after the record
// was written, as natsgrant's TestEachGrantMatchesTheSetItReplaces adds and removes it, so the list
// is still compared element for element: every set built on natsgrant's listener grant gained
// JetStream's stream names right after the account info, which the record must hold and must not
// hold the names already, the listener state and last-seen buckets' subjects
// (natsgrant.ListenerState, natsgrant.LastSeen) just before the interest bucket's purge and the
// known-session bucket's purge just after it, and lost every stream create and update the record
// holds (streamWritesCut), each of which the record must hold; the listener's two sets (selection)
// end with the session consumers' selection bucket's leader read and key writes
// (selectionBucketPublish, spelled out, so a narrowing of natsgrant.KVRecordStore fails here), and
// Dispatch's publish set (dispatch) gained the Legion state intake's durable, legion-state-events,
// after delivery-jobs' acknowledgement, then dispatch.rooms.> at its end.
func sinceRecord(t *testing.T, recorded []string, machineID string, selection, dispatch bool) []string {
	t.Helper()
	cut := streamWritesCut(dispatch)
	for _, entry := range cut {
		require.Contains(t, recorded, entry, "the record's set holds no %s for the cut to remove", entry)
	}
	recorded = slices.DeleteFunc(slices.Clone(recorded), func(entry string) bool { return slices.Contains(cut, entry) })
	infoAt := slices.Index(recorded, accountInfo)
	require.NotEqual(t, -1, infoAt, "the record's set holds no %s to add %s after", accountInfo, streamNames)
	require.NotContains(t, recorded, streamNames, "the record's set already holds %s", streamNames)
	recorded = slices.Insert(recorded, infoAt+1, streamNames)
	at := slices.Index(recorded, interestPurge)
	require.NotEqual(t, -1, at, "the record's set holds no %s", interestPurge)
	publish := slices.Concat(recorded[:at], natsgrant.ListenerState(machineID), natsgrant.LastSeen(),
		recorded[at:at+1], []string{knownSessionPurge}, recorded[at+1:])
	if selection {
		publish = slices.Concat(publish, selectionBucketPublish)
	}
	if !dispatch {
		return publish
	}
	after := slices.Index(publish, deliveryJobsAck)
	require.NotEqual(t, -1, after, "the record's Dispatch set holds no %s", deliveryJobsAck)
	publish = slices.Insert(publish, after+1,
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-state-events",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-state-events.>",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-state-events",
		"$JS.ACK.ENVOY_NOTIFICATIONS.legion-state-events.>",
	)
	return append(publish, "dispatch.rooms.>")
}

// Without a callout every static user's grant set is the one the hub rendered before this
// package's narrowing existed, but for the cut, which takes every stream create and update out of
// the sets built on natsgrant's listener grant whatever renders them, element for element, and
// the static goldens render byte for byte: the topology's provisioning makes every stream and
// bucket, on a hub with no auth service too. The record is fixed, with only what main added to and
// took out of the sets since (sinceRecord), so a narrowing written into natsgrant's sets themselves
// fails here, which a comparison with natsgrant's own functions could not see.
//
// A hub beside a callout whose streamsOperatorMade input is unset renders main's users byte for
// byte too: the same users hold the same publish rules as without the callout, and the callout
// golden is main's. Control: the narrowing applied whenever a callout is present; the callout case
// fails on example-listener's rules.
func TestTheStaticGrantSetsAreUnchanged(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "natsgrant", "testdata", "merge-base-grants.json"))
	require.NoError(t, err)
	var base mergeBaseGrants
	require.NoError(t, json.Unmarshal(raw, &base))
	require.NotEmpty(t, base.MachineIDs, "the record names no machine id, so the sets below are checked against nothing")
	for _, id := range base.MachineIDs {
		for name, pair := range map[string]struct {
			got       core.Permissions
			want      recordedSet
			selection bool
			dispatch  bool
		}{
			"ListenerPermissions":     {core.ListenerPermissions(id), base.Listener[id], true, false},
			"ListenerHostPermissions": {core.ListenerHostPermissions(id), base.ListenerHost[id], true, false},
			"DispatchPermissions":     {core.DispatchPermissions(id), base.Dispatch[id], false, true},
			"HostPermissions":         {core.HostPermissions(id), base.Host[id], false, false},
		} {
			require.NotEmpty(t, pair.want.Publish, "%s(%s): the record holds no set", name, id)
			require.Equal(t, sinceRecord(t, pair.want.Publish, id, pair.selection, pair.dispatch), pair.got.Publish.Allow, "%s(%s) publish", name, id)
			subscribe := pair.want.Subscribe
			if pair.dispatch {
				subscribe = slices.Concat(subscribe, []string{"dispatch.rooms.>"})
			}
			require.Equal(t, subscribe, pair.got.Subscribe.Allow, "%s(%s) subscribe", name, id)
		}
	}
	require.Equal(t, base.Daemon.Publish, core.DaemonPermissions().Publish.Allow, "DaemonPermissions publish")

	grants := realGrants(t)
	static := core.Authorization{Users: grants, NoAuthUser: "example-session-user"}
	text, err := static.Render(hubHeader)
	require.NoError(t, err)
	want := renderedPublishRules(t, text)
	require.Equal(t, natsgrant.ListenerHost("example-hub").Publish, want["example-listener"].Allow, "a static listener was narrowed with no callout")

	beside := withCallout()
	beside.Users = append(slices.Clone(grants), authService())
	beside.NoAuthUser = "example-session-user"
	text, err = beside.Render(hubHeader)
	require.NoError(t, err)
	got := renderedPublishRules(t, text)
	require.Equal(t, natsgrant.ListenerHost("example-hub").Publish, got["example-listener"].Allow,
		"a static listener beside a callout was narrowed with streamsOperatorMade unset")
	want["example-auth"] = *authService().Publish
	require.Equal(t, want, got, "a static user beside a callout renders other rules than without one, with streamsOperatorMade unset")

	text, err = placeholder().Render(header)
	require.NoError(t, err)
	requireSameText(t, golden(t, "authorization.golden"), text)
	text, err = hubShaped().Render(hubHeader)
	require.NoError(t, err)
	requireSameText(t, golden(t, "authorization-before.golden"), text)
	text, err = withCallout().Render(hubHeader)
	require.NoError(t, err)
	requireSameText(t, golden(t, "authorization-callout.golden"), text)
}
