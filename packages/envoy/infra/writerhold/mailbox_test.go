package writerhold

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/operatorname"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// mailboxTestRow uses the production fixed settings with only fixture capacity and copies.
func mailboxTestRow() streamset.Stream {
	store := topology.MailboxFixedSettings()
	store.Stream.MaxBytes = 1 << 20
	return streamset.Row(store, streamset.Settings{Replicas: 1})
}

// mailboxTestContext carries the build's declared set and mailboxTestRow on this test's own
// context (declaredStreamsKey), the one way a test declares the row: no global changes, so the
// tests beside it keep the build's declarations.
func mailboxTestContext(t *testing.T) context.Context {
	t.Helper()
	return context.WithValue(t.Context(), declaredStreamsKey{}, append(streamset.Declared(streamset.Settings{}), mailboxTestRow()))
}

// mailboxTestGrant is what this fixture's operator users hold beside natsgrant.Operator(phase):
// the mailbox's info, the complete listings the preflight's inventory reads, and a publish on the
// mailbox's subjects. The production grants are unchanged; they hold none of the mailbox's calls.
func mailboxTestGrant() natsgrant.Permissions {
	return natsgrant.Permissions{
		Publish: []string{"$JS.API.STREAM.INFO." + streamset.MailboxStream, "$JS.API.STREAM.LIST", "$JS.API.STREAM.NAMES", "notifications.envoy.mailbox.>"},
	}
}

// seedMailbox makes row's stream on nc, its allow_atomic included.
func seedMailbox(t *testing.T, nc *nats.Conn, row streamset.Stream) {
	t.Helper()
	require.NoError(t, streams.Request(t.Context(), nc, "$JS.API.STREAM.CREATE."+row.Name, row.CreateConfig(), nil))
}

// mailboxCrafted is a server with no JetStream whose responders answer every protected stream's
// STREAM.INFO and the account's STREAM.LIST, STREAM.NAMES and CONSUMER.LIST from ctx's declared
// rows, with edit applied to the mailbox's configuration: the readings a real server never sends,
// such as a mailbox whose own subjects meet its republish's destination (nats-server refuses that
// configuration itself), or an inventory that is not whole.
func mailboxCrafted(t *testing.T, ctx context.Context, edit func(*nats.StreamConfig)) (string, *listResponder) {
	t.Helper()
	_, url := testnats.StartConfig(t, "", nil, true)
	infos := newInfoResponder(t, url)
	lists := newListResponder(t, url)
	created := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	lists.mu.Lock()
	defer lists.mu.Unlock()
	for _, name := range protectedStreamNames(ctx) {
		row, ok := streamset.Find(streamDeclarations(ctx), name)
		require.True(t, ok, "%s has no declared row", name)
		config := row.Config
		if name == streamset.MailboxStream && edit != nil {
			edit(&config)
		}
		body, err := json.Marshal(nats.StreamInfo{Config: config, Created: created})
		require.NoError(t, err)
		infos.answer(name, string(body))
		var listed jetstream.StreamInfo
		require.NoError(t, json.Unmarshal(body, &listed))
		lists.streams = append(lists.streams, listed)
	}
	return url, lists
}

// mailboxCraftedReadings are step 1's readings of every stream mailboxCrafted answers.
func mailboxCraftedReadings(ctx context.Context) []StreamReading {
	var readings []StreamReading
	for _, name := range protectedStreamNames(ctx) {
		readings = append(readings, StreamReading{Name: name, Created: time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)})
	}
	return readings
}

// TestMailboxRepublishHoldContract is the hold side of the ENVOY_MAILBOXES exception, on the
// server this binary links: writerhold_test links nats-server 2.15.3, and run_2151_race.sh runs the
// same package linked to 2.15.1. Any other linked version fails rather than skips. The production
// fixed declaration reaches the test through mailboxTestContext, with fixture capacity and copies. Rows:
//
//   - the exact declared republish passes the preflight, the census and the postcheck; a held
//     operator's publish on a mailbox subject, its Nats-TTL taken through the declared
//     allow_msg_ttl, emits the live frame, and no listed stream but the mailbox stores anything;
//   - a destination that meets a protected subject, another stream's subject or the mailbox's own
//     subject is refused at the preflight, the census and the postcheck;
//   - the same republish with no declaration (the build's own set) is refused;
//   - every other republish, sources, a mirror, a subject transform, message schedules,
//     subject_delete_marker_ttl, a sealed mailbox and an undeclared allow_msg_ttl are refused at
//     all three readings;
//   - an inventory that is absent, unreadable or not whole stops a held command before its change
//     runs, and at its postcheck refuses it with the hold still held and release refused;
//   - on the row model's test declaration of a consumer source (testnats.SourceRows), the exact
//     source passes the preflight, the census, the drain proof before the callback and the
//     postcheck; another origin, consumer, filter, transform, start, a second source, a mirror and
//     schedules are refused at all three readings; a destination language that meets a protected
//     or listed subject is refused at all three; lag above zero, unreadable lag, an unproved
//     boundary, a missing earlier copy, a source error, an inactive source, copies of another
//     incarnation or epoch, and a step-1 reading of the destination whose created time,
//     last_seq or message count is not the drain proof's are refused before the callback;
//   - a head write and a sync write to the origin during the change, each copied, are counted as
//     the destination's writes when step 1 is readBeforeChange's reading, which carries the drain
//     proof's baseline, and stay unaccounted writes when step 1 is the preflight's, which carries
//     none; at the postcheck, a copy whose Nats-Stream-Source names another epoch or another
//     origin incarnation, whose payload differs from its origin record or whose original subject
//     does not map to its subject is refused, and a record with no Nats-Stream-Source is no copy;
//   - an epoch switch between step 1 and the postcheck, with no new origin record, and an origin
//     whose envoy_stream_id moved since the drain proof are refused at the postcheck.
//
// The runtime-exclusion proofs and every other planted republish refusal keep their own rows.
func TestMailboxRepublishHoldContract(t *testing.T) {
	require.Contains(t, []string{"2.15.1", "2.15.3"}, natsserver.VERSION, "the mailbox contract runs on a deployed server pin")
	t.Run("nats-server-"+natsserver.VERSION, func(t *testing.T) {
		t.Run("exact declaration and live frame without a destination store", mailboxLiveFrame)
		for _, collision := range []string{"protected", "other"} {
			t.Run(collision+" destination collision at every reading", func(t *testing.T) { mailboxCollision(t, collision) })
		}
		t.Run("self destination collision at every reading", mailboxSelfCollision)
		t.Run("an undeclared mailbox is refused whatever the server holds", mailboxUndeclared)
		t.Run("refused settings at preflight census and postcheck", mailboxRefusedSettings)
		t.Run("inventory failure prevents callback and keeps postcheck held", mailboxInventoryFailures)
		t.Run("exact declared source at every reading", sourceHoldExact)
		for _, change := range []string{"origin", "consumer", "filter", "transform", "second source", "start", "mirror", "schedule"} {
			t.Run("another source "+change+" at every reading", func(t *testing.T) { sourceHoldMismatch(t, change) })
		}
		for _, collision := range []string{"protected", "other"} {
			t.Run("source "+collision+" destination collision at every reading", func(t *testing.T) { sourceHoldCollision(t, collision) })
		}
		for _, fault := range []string{"lag above zero", "unreadable lag", "unproved boundary", "missing earlier copy", "source error", "inactive source", "wrong incarnation", "wrong epoch"} {
			t.Run("source "+fault+" before callback", func(t *testing.T) { sourceHoldDrainFailure(t, fault) })
		}
		for _, field := range []string{"created", "last_seq", "messages"} {
			t.Run("source step 1 "+field+" other than the drain proof's before callback", func(t *testing.T) { sourceHoldUnboundReading(t, field) })
		}
		t.Run("source copies during change accounted from the drain proof", func(t *testing.T) { sourceHoldCopies(t, true) })
		t.Run("source copies during change unaccounted from the preflight", func(t *testing.T) { sourceHoldCopies(t, false) })
		for _, fault := range []string{"wrong epoch", "wrong incarnation", "different payload", "unmapped original subject", "no source header"} {
			t.Run("source copy "+fault+" at postcheck", func(t *testing.T) { sourceHoldCopyFailure(t, fault) })
		}
		t.Run("source epoch switch with no new record at postcheck", sourceHoldEpochSwitch)
		t.Run("source origin incarnation moved at postcheck", sourceHoldOriginChanged)
	})
}

func mailboxLiveFrame(t *testing.T) {
	ctx := mailboxTestContext(t)
	hub := startGrantHub(t, mailboxTestGrant())
	admin, _, legacy := hub.admin(t)
	require.Equal(t, natsserver.VERSION, admin.ConnectedServerVersion(), "the row's server is not the linked one")
	seedProtected(t, legacy)
	seedMailbox(t, admin, mailboxTestRow())
	prepare := hub.operator(t, natsgrant.OperatorPhasePrepare)
	before, err := ReadProtectedStreams(ctx, prepare, nil)
	require.NoError(t, err, "the preflight refused the exact declared republish")
	held := hub.operator(t, natsgrant.OperatorPhaseHeld, nats.Name(operatorname.Name()))
	inventory, err := TakeCensus(ctx, held, presentStreams(before), nil)
	require.NoError(t, err, "the census refused the exact declared republish")

	live, err := admin.SubscribeSync("envoy.live.session.>")
	require.NoError(t, err)
	t.Cleanup(func() { _ = live.Unsubscribe() })
	require.NoError(t, admin.Flush())
	js, err := held.JetStream()
	require.NoError(t, err)
	message := nats.NewMsg("notifications.envoy.mailbox.session.ses_a.deep.tail")
	message.Header.Set("Nats-TTL", "never")
	message.Data = []byte("held operator mailbox write")
	_, err = js.PublishMsg(message, nats.Context(ctx))
	require.NoError(t, err, "the mailbox refused a Nats-TTL its declaration allows")
	frame, err := live.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err, "the held operator's mailbox write emitted no live frame")
	require.Equal(t, "envoy.live.session.ses_a.deep.tail", frame.Subject)
	require.Equal(t, message.Data, frame.Data)

	// Role mail is outside the republished session lane but inside the same production stream.
	role := nats.NewMsg("notifications.envoy.mailbox.role.role_a")
	role.Header.Set("Nats-TTL", "never")
	role.Data = []byte("held operator role-mail write")
	_, err = js.PublishMsg(role, nats.Context(ctx))
	require.NoError(t, err, "the mailbox does not capture the full declared subject family")
	var purgeRefusal *nats.APIError
	err = legacy.PurgeStream(streamset.MailboxStream, nats.Context(ctx))
	require.ErrorAs(t, err, &purgeRefusal, "the admin's purge must reach the stream and be refused")
	require.ErrorContains(t, err, "purge")

	_, err = Postcheck(ctx, held, before, map[string]Change{streamset.MailboxStream: {Kind: ChangeKept, Writes: 2}})
	require.NoError(t, err, "the postcheck refused the exact declared republish")
	for _, was := range inventory.Streams {
		now, found, err := StreamInfo(ctx, held, was.Config.Name)
		require.NoError(t, err)
		require.True(t, found, "%s is gone", was.Config.Name)
		writes := uint64(0)
		if was.Config.Name == streamset.MailboxStream {
			writes = 2
			want := topology.MailboxFixedSettings().CreateConfig()
			require.Equal(t, want.Subjects, now.Config.Subjects)
			require.Equal(t, want.Retention, now.Config.Retention)
			require.Equal(t, want.Discard, now.Config.Discard)
			require.Equal(t, want.Storage, now.Config.Storage)
			require.Equal(t, 1, now.Config.Replicas)
			require.Equal(t, want.RePublish, now.Config.RePublish)
			require.Equal(t, want.AllowMsgTTL, now.Config.AllowMsgTTL)
			require.Equal(t, want.AllowAtomicPublish, now.AllowAtomicPublish)
			require.Equal(t, want.MaxAge, now.Config.MaxAge)
			require.Equal(t, want.Duplicates, now.Config.Duplicates)
			require.Equal(t, want.AllowRollup, now.Config.AllowRollup)
			require.Equal(t, want.AllowDirect, now.Config.AllowDirect)
			require.Equal(t, want.DenyPurge, now.Config.DenyPurge)
			require.Equal(t, want.DenyDelete, now.Config.DenyDelete)
			require.Equal(t, want.SubjectDeleteMarkerTTL, now.Config.SubjectDeleteMarkerTTL)
		}
		require.Equal(t, was.State.Msgs+writes, now.State.Msgs, "%s stored a copy of the live frame", was.Config.Name)
		require.Equal(t, was.State.LastSeq+writes, now.State.LastSeq, "%s took a stored write nothing accounts for", was.Config.Name)
	}
}

// collisionSubject is a subject inside the admitted destination language that no literal
// destination check would see: a wildcard below envoy.live.session.
const collisionSubject = "envoy.live.session.*.deep.>"

func mailboxCollision(t *testing.T, collision string) {
	ctx := mailboxTestContext(t)
	hub := startGrantHub(t, mailboxTestGrant())
	admin, _, legacy := hub.admin(t)
	seedProtected(t, legacy)
	seedMailbox(t, admin, mailboxTestRow())
	before, err := ReadProtectedStreams(ctx, admin, nil)
	require.NoError(t, err, "the control: the exact republish passes before the collision")
	switch collision {
	case "protected":
		info, found, err := StreamInfo(ctx, admin, bus.Stream)
		require.NoError(t, err)
		require.True(t, found)
		info.Config.Subjects = append(slices.Clone(info.Config.Subjects), collisionSubject)
		require.NoError(t, streams.Request(ctx, admin, "$JS.API.STREAM.UPDATE."+bus.Stream, info.Config, nil))
	case "other":
		_, err := legacy.AddStream(&nats.StreamConfig{Name: "OTHER", Subjects: []string{collisionSubject}, Storage: nats.MemoryStorage})
		require.NoError(t, err)
	}
	_, err = ReadProtectedStreams(ctx, admin, nil)
	requireRefusal(t, err, StepPreflight, streamset.MailboxStream, "overlaps", collisionSubject)
	_, err = TakeCensus(ctx, admin, presentStreams(before), nil)
	requireRefusal(t, err, StepCensus, streamset.MailboxStream, "overlaps", collisionSubject)
	_, err = Postcheck(ctx, admin, before, nil)
	requireRefusal(t, err, StepPostcheck, streamset.MailboxStream, "overlaps", collisionSubject)
}

func mailboxSelfCollision(t *testing.T) {
	ctx := mailboxTestContext(t)
	url, _ := mailboxCrafted(t, ctx, func(config *nats.StreamConfig) {
		config.Subjects = append(slices.Clone(config.Subjects), collisionSubject)
	})
	nc, err := testnats.ConnectSeed(t, url, "", nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	_, err = ReadProtectedStreams(ctx, nc, nil)
	requireRefusal(t, err, StepPreflight, streamset.MailboxStream, "overlaps", collisionSubject)
	_, err = TakeCensus(ctx, nc, protectedStreamNames(ctx), nil)
	requireRefusal(t, err, StepCensus, streamset.MailboxStream, "overlaps", collisionSubject)
	_, err = Postcheck(ctx, nc, mailboxCraftedReadings(ctx), nil)
	requireRefusal(t, err, StepPostcheck, streamset.MailboxStream, "overlaps", collisionSubject)
}

func mailboxUndeclared(t *testing.T) {
	hub := startGrantHub(t, mailboxTestGrant())
	admin, _, legacy := hub.admin(t)
	seedProtected(t, legacy)
	seedMailbox(t, admin, mailboxTestRow())
	held := hub.operator(t, natsgrant.OperatorPhaseHeld)
	require.True(t, isProtectedStream(t.Context(), streamset.MailboxStream), "the mailbox left the protected inventory")
	_, err := TakeCensus(t.Context(), held, streamset.HoldStreams(), nil)
	requireRefusal(t, err, StepCensus, streamset.MailboxStream, "no mailbox declaration")
	info, found, err := StreamInfo(t.Context(), held, streamset.MailboxStream)
	require.NoError(t, err)
	require.True(t, found)
	requireRefusal(t, serverWriters(t.Context(), held, StepPostcheck, info, nil), StepPostcheck, streamset.MailboxStream, "no mailbox declaration")
}

func mailboxRefusedSettings(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*streamset.Info)
	}{
		{"broader source", func(i *streamset.Info) { i.Config.RePublish.Source = "notifications.envoy.mailbox.>" }},
		{"broader destination", func(i *streamset.Info) { i.Config.RePublish.Destination = "envoy.live.>" }},
		{"alternate prefix", func(i *streamset.Info) { i.Config.RePublish.Destination = "other.live.session.>" }},
		{"placeholder", func(i *streamset.Info) { i.Config.RePublish.Destination = "envoy.live.session.$1" }},
		{"function", func(i *streamset.Info) { i.Config.RePublish.Destination = "envoy.live.session.{{wildcard(1)}}" }},
		{"headers only", func(i *streamset.Info) { i.Config.RePublish.HeadersOnly = true }},
		{"missing republish", func(i *streamset.Info) { i.Config.RePublish = nil }},
		{"sources", func(i *streamset.Info) { i.Config.Sources = []*nats.StreamSource{{Name: "OTHER"}} }},
		{"mirror", func(i *streamset.Info) { i.Config.Mirror = &nats.StreamSource{Name: "OTHER"} }},
		{"subject transform", func(i *streamset.Info) {
			i.Config.SubjectTransform = &nats.SubjectTransformConfig{Source: ">", Destination: "mapped.>"}
		}},
		{"schedules", func(i *streamset.Info) { i.AllowMsgSchedules = true }},
		{"marker TTL", func(i *streamset.Info) { i.Config.SubjectDeleteMarkerTTL = time.Second }},
		{"sealed", func(i *streamset.Info) { i.Config.Sealed = true }},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := mailboxTestContext(t)
			info := streamset.Info{StreamInfo: nats.StreamInfo{Config: mailboxTestRow().Config}}
			row.edit(&info)
			// The responder answers the exact reading, a setting nats-server would refuse to
			// combine in one create among them.
			_, url := testnats.StartConfig(t, "", nil, true)
			responder := newInfoResponder(t, url)
			body, err := json.Marshal(map[string]any{"config": struct {
				nats.StreamConfig
				AllowMsgSchedules bool `json:"allow_msg_schedules"`
			}{info.Config, info.AllowMsgSchedules}})
			require.NoError(t, err)
			responder.answer(streamset.MailboxStream, string(body))
			// The server runs no JetStream (the responder answers it), so the connection waits
			// for none, as TestHoldPreflightQuotesAServerWritesValue's does.
			nc, err := testnats.ConnectSeed(t, url, "")
			require.NoError(t, err)
			t.Cleanup(nc.Close)
			_, err = ReadProtectedStreams(ctx, nc, nil)
			requireRefusal(t, err, StepPreflight, streamset.MailboxStream)
			requireRefusal(t, writersInside(ctx, StepCensus, &Census{Streams: []streamset.Info{info}}), StepCensus, streamset.MailboxStream)
			requireRefusal(t, serverWriters(ctx, nil, StepPostcheck, info, nil), StepPostcheck, streamset.MailboxStream)
		})
	}
	t.Run("an undeclared allow_msg_ttl", func(t *testing.T) {
		declared := append(streamset.Declared(streamset.Settings{}), mailboxTestRow())
		declared[len(declared)-1].Config.AllowMsgTTL = false
		ctx := context.WithValue(t.Context(), declaredStreamsKey{}, declared)
		info := streamset.Info{StreamInfo: nats.StreamInfo{Config: mailboxTestRow().Config}}
		requireRefusal(t, serverWriters(ctx, nil, StepPreflight, info, nil), StepPreflight, "allow_msg_ttl")
		requireRefusal(t, writersInside(ctx, StepCensus, &Census{Streams: []streamset.Info{info}}), StepCensus, "allow_msg_ttl")
		requireRefusal(t, serverWriters(ctx, nil, StepPostcheck, info, nil), StepPostcheck, "allow_msg_ttl")
	})
}

func mailboxInventoryFailures(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := mailboxTestContext(t)
	url, lists := mailboxCrafted(t, ctx, nil)
	op := &Operator{Connect: func(context.Context) (*nats.Conn, error) {
		return testnats.ConnectSeed(t, url, "", nats.Name(operatorname.Name()), nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	}}
	for _, fault := range []struct {
		name string
		edit func(string, int, map[string]any)
	}{
		{"absent inventory", func(subject string, _ int, page map[string]any) {
			if subject == natsserver.JSApiStreamList || subject == natsserver.JSApiStreams {
				page["total"], page["streams"] = 0, []any{}
			}
		}},
		{"unreadable inventory", func(_ string, _ int, page map[string]any) {
			page["error"] = map[string]any{"code": 403, "err_code": 10000, "description": "inventory denied"}
		}},
		{"a listed stream it cannot read", func(subject string, _ int, page map[string]any) {
			if subject == natsserver.JSApiStreamList {
				page["missing"] = []string{"UNREADABLE"}
			}
		}},
		{"incomplete pages", func(subject string, _ int, page map[string]any) {
			if subject == natsserver.JSApiStreamList {
				page["total"] = len(lists.streams) + 1
			}
		}},
		{"LIST and NAMES disagree", func(subject string, _ int, page map[string]any) {
			if subject == natsserver.JSApiStreams {
				page["total"], page["streams"] = 0, []any{}
			}
		}},
	} {
		for _, atPostcheck := range []bool{false, true} {
			stage := "before the change"
			if atPostcheck {
				stage = "at the postcheck"
			}
			t.Run(fault.name+" "+stage, func(t *testing.T) {
				lists.set(nil)
				id := h.prepared(holdrecord.WorkflowStreamsUpdate)
				h.heldWithoutTheSteps(id)
				if !atPostcheck {
					lists.set(fault.edit)
				}
				called := false
				_, err := RunHeld(ctx, h.s.Records, op, HeldCommand{
					HoldID: id, Command: CommandStreamsUpdate,
					Change: func(context.Context, *nats.Conn, string) (map[string]Change, map[string]string, error) {
						called = true
						lists.set(fault.edit)
						return nil, nil, nil
					},
				}, io.Discard)
				require.Error(t, err, "a held command passed with an inventory that is not whole")
				require.Equal(t, atPostcheck, called, "the change ran with an inventory that is not whole")
				require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase)
				journal := h.journal(id)
				require.False(t, journal.Complete)
				require.Equal(t, holdrecord.StateStop, latestState(journal, CommandStreamsUpdate))
				require.False(t, slices.ContainsFunc(journal.Ops, func(entry holdrecord.Operation) bool {
					return entry.Command == CommandStreamsUpdate && entry.State == holdrecord.StateDone
				}), "the command wrote its done entry")
				code, _, _ := h.run(actionRelease, "--hold", id, "--reason", "an inventory that is not whole")
				require.NotZero(t, code, "release followed a stop that read no whole inventory")
				code, _, _ = h.run(actionAbort, "--hold", id, "--reason", "end the row's hold")
				require.Zero(t, code)
			})
		}
	}
}
