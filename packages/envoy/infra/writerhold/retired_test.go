package writerhold

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// gone is the retired list the held route's tests run with: one stream, on its own subjects.
var gone = []topology.RetiredStream{{Name: "GONE", Consumers: []string{"gone-reader"}, MaxBytes: 1 << 20, Replicas: 3}}

// retiredStack is a stack whose hub admits an admin beside the auth service's clients, since no
// client of the stack may make a stream that no row declares, and whose streams words take gone.
type retiredStack struct {
	*heldStack
	admin nats.JetStreamContext
	asked *nats.Subscription
}

func newRetiredStack(t *testing.T) *retiredStack {
	t.Helper()
	seed, key := testnats.User(t)
	everything := []string{">"}
	h := newHeldStackWith(t, holdtest.Options{StaticUsers: []testnats.StaticUser{{NKey: key, Publish: everything, Subscribe: everything}}})
	h.d.Retired = gone
	nc := dialSeed(t, h.s.Cluster.URL(), seed)
	js, err := nc.JetStream(nats.MaxWait(30 * time.Second))
	require.NoError(t, err)
	asked, err := nc.SubscribeSync("$JS.API.STREAM.>")
	require.NoError(t, err)
	require.NoError(t, nc.Flush())
	return &retiredStack{heldStack: h, admin: js, asked: asked}
}

// makeGone makes the stream of gone with its durable and three messages.
func (r *retiredStack) makeGone() *nats.StreamInfo {
	r.t.Helper()
	info, err := r.admin.AddStream(&nats.StreamConfig{Name: gone[0].Name, Subjects: []string{"gone.>"}, Retention: nats.InterestPolicy, Replicas: gone[0].Replicas, MaxBytes: gone[0].MaxBytes})
	require.NoError(r.t, err)
	testnats.AwaitStreamCopies(r.t, r.admin, gone[0].Name, gone[0].Replicas)
	_, err = r.admin.AddConsumer(gone[0].Name, &nats.ConsumerConfig{Durable: gone[0].Consumers[0], AckPolicy: nats.AckExplicitPolicy})
	require.NoError(r.t, err)
	for range 3 {
		_, err := r.admin.Publish("gone.message", []byte("kept for its reader"))
		require.NoError(r.t, err)
	}
	r.requests()
	return info
}

// requests are the stream requests the hub was sent since the last call, in their order.
func (r *retiredStack) requests() []string {
	r.t.Helper()
	var subjects []string
	for {
		msg, err := r.asked.NextMsg(200 * time.Millisecond)
		if err != nil {
			require.ErrorIs(r.t, err, nats.ErrTimeout)
			return subjects
		}
		subjects = append(subjects, msg.Subject)
	}
}

func (r *retiredStack) held(w holdrecord.Workflow) string {
	r.t.Helper()
	id := r.s.Prepare(r.t, w)
	r.s.HoldWithoutTheSteps(r.t, id)
	return id
}

func (r *retiredStack) requireGone() {
	r.t.Helper()
	_, err := r.admin.StreamInfo(gone[0].Name)
	require.ErrorIs(r.t, err, nats.ErrStreamNotFound)
}

// states are every stream of the hub, by name, with what a delete of another changes in none.
func (r *retiredStack) states() map[string]nats.StreamInfo {
	r.t.Helper()
	states := map[string]nats.StreamInfo{}
	for info := range r.admin.Streams() {
		states[info.Config.Name] = nats.StreamInfo{Config: info.Config, Created: info.Created, State: nats.StreamState{Msgs: info.State.Msgs, Consumers: info.State.Consumers}}
	}
	return states
}

const deleteGone = "$JS.API.STREAM.DELETE.GONE"

// A held run deletes a stream of the table's retired list that it finds, with its durable and its
// messages: once its command's intent names the delete, and before anything else it reads or changes
// on the hub, the census's listing among them. It changes no other stream, and its done entry
// records the delete. Where a row has the stream's name, or a subject that overlaps one of its own,
// the run deletes nothing, says which row keeps it, and its census leaves the stream alone and is
// clean. A run that finds none asks for no delete and journals none.
//
// Controls: a run that sends the delete before its admission; one that deletes after its command;
// one that reads no row before its delete.
func TestHeldRouteDeletesOnlyARetiredStream(t *testing.T) {
	r := newRetiredStack(t)
	r.seedProtectedStreams()
	made := r.makeGone()
	readers := CensusReaders{
		Recorded:   func(context.Context, *nats.Conn) ([]streams.ConsumerShape, error) { return nil, nil },
		FreshNames: noFreshNames, Stores: noStores,
	}
	census := func() (id, stdout string) {
		t.Helper()
		id = r.held(holdrecord.WorkflowStreamsCensus)
		_, err := r.s.Records.PutCutover(t.Context(), "session", "done", id)
		require.NoError(t, err)
		code, stdout, stderr := r.streamsRunReaders(readers, "census", "--hold", id)
		require.Zero(t, code, "%s%s", stdout, stderr)
		r.s.Release(t, id)
		return id, stdout
	}
	entry := func(id, state string) map[string]string {
		t.Helper()
		found, ok := r.journal(id).Latest(CommandStreamsCensus, state)
		require.True(t, ok)
		if state == holdrecord.StateIntent {
			return found.Inputs
		}
		return found.Outputs
	}

	for _, row := range []topology.Store{
		{Stream: &nats.StreamConfig{Name: gone[0].Name, Subjects: []string{"elsewhere.>"}, Replicas: 3, MaxBytes: 1 << 20}},
		{Stream: &nats.StreamConfig{Name: "SUCCESSOR", Subjects: []string{"gone.message"}, Replicas: 3, MaxBytes: 1 << 20}},
	} {
		r.d.Table = func(inputs topology.Inputs) []topology.Store { return append(topology.DeclaredFor(inputs), row) }
		id, stdout := census()
		require.NotContains(t, r.requests(), deleteGone)
		require.Contains(t, stdout, "KEPT the retired stream GONE: the table declares "+row.Name())
		require.Contains(t, stdout, "LEFT GONE: retired")
		require.NotContains(t, entry(id, holdrecord.StateIntent), "retired.GONE")
		kept, err := r.admin.StreamInfo(gone[0].Name)
		require.NoError(t, err)
		require.Equal(t, made.Created, kept.Created)
		require.EqualValues(t, 3, kept.State.Msgs)
		require.Equal(t, 1, kept.State.Consumers)
	}

	r.d.Table = nil
	before := r.states()
	atIntent := false
	r.s.Broker.Intercept(func(_ http.ResponseWriter, req *http.Request) bool {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			panic(err)
		}
		req.Body = io.NopCloser(strings.NewReader(string(body)))
		if journalWrite(CommandStreamsCensus, holdrecord.StateIntent)(req, body) {
			_, err := r.admin.StreamInfo(gone[0].Name)
			atIntent = err == nil && strings.Contains(string(body), "retired.GONE")
		}
		return false
	})
	id, stdout := census()
	r.s.Broker.Intercept(nil)
	require.True(t, atIntent, "the stream was gone before the journal named its delete")
	requests := r.requests()
	at := slices.Index(requests, deleteGone)
	require.GreaterOrEqual(t, at, 0)
	require.NotContains(t, requests[:at], "$JS.API.STREAM.CREATE."+natsgrant.HoldBarrierStream, "the census began before the delete: %v", requests)
	require.Contains(t, requests[at:], "$JS.API.STREAM.LIST", "the census listed nothing after the delete: %v", requests)
	require.Contains(t, stdout, "DELETED the retired stream GONE: 3 messages")
	require.NotContains(t, stdout, "LEFT GONE")
	require.Contains(t, entry(id, holdrecord.StateIntent)["retired.GONE"], "delete: 3 messages")
	require.Contains(t, entry(id, holdrecord.StateIntent)["retired.GONE"], "gone-reader")
	require.Contains(t, entry(id, holdrecord.StateDone)["retired.GONE"], "deleted: 3 messages")
	r.requireGone()
	after := r.states()
	delete(before, gone[0].Name)
	require.Equal(t, before, after, "the run changed another stream")

	id, _ = census()
	require.NotContains(t, r.requests(), deleteGone)
	require.NotContains(t, entry(id, holdrecord.StateIntent), "retired.GONE")
}

// A run killed between the journal entry that names the delete and the delete, and one killed
// between the delete and its done entry, each leave their intent pending, and the rerun ends right:
// it deletes the stream it still finds, or finds none and sends no delete, and its done entry records
// the delete either way. A command that fails
// after the delete names it in its stop, so the hold ends by abort and no release calls it
// unchanged. A run in a hold that does not stand deletes nothing.
//
// Control: a stop that records only what the command itself left.
func TestHoldARetiredStreamsDeleteCutShortEndsOnTheRerun(t *testing.T) {
	r := newRetiredStack(t)
	command := func(id string, change error) HeldCommand {
		return HeldCommand{
			Workflow: holdrecord.WorkflowStreamsUpdate, Command: CommandStreamsUpdate, HoldID: id, Reason: "a retired stream", Absent: streamset.HoldStreams(),
			Change: func(context.Context, *nats.Conn, string) (map[string]Change, map[string]string, error) {
				return nil, nil, change
			},
			retired: gone,
		}
	}
	run := func(id string, change error) error {
		t.Helper()
		_, err := RunHeld(t.Context(), r.s.Records, r.op, command(id, change), io.Discard)
		return err
	}

	for _, deleted := range []bool{false, true} {
		r.makeGone()
		id := r.held(holdrecord.WorkflowStreamsUpdate)
		nc := r.heldOperatorConn()
		due, _, err := command(id, nil).findRetired(t.Context(), nc, r.journal(id), io.Discard)
		require.NoError(t, err)
		require.Len(t, due, 1)
		_, err = r.s.Records.Admit(t.Context(), id, holdrecord.Request{Command: CommandStreamsUpdate}, withRetired(nil, "delete", due))
		require.NoError(t, err)
		if deleted {
			_, err := deleteRetired(t.Context(), nc, due, io.Discard)
			require.NoError(t, err)
			r.requireGone()
		}
		nc.Close()
		r.requests()

		require.NoError(t, run(id, nil), "the rerun, the delete sent before it: %t", deleted)
		require.Equal(t, !deleted, slices.Contains(r.requests(), deleteGone))
		r.requireGone()
		done := r.lastEntry(id)
		require.Equal(t, holdrecord.StateDone, done.State)
		require.Contains(t, done.Outputs["retired.GONE"], "deleted: ", "the rerun's done entry records no delete")
		r.s.Release(t, id)
	}

	r.makeGone()
	id := r.held(holdrecord.WorkflowStreamsUpdate)
	require.ErrorContains(t, run(id, errors.New("the change fails")), "the change fails")
	r.requireGone()
	require.Contains(t, r.lastEntry(id).Outputs["left"], "deleted the retired stream GONE")
	code, _, _ := r.run(actionRelease, "--hold", id, "--reason", "over a delete")
	require.Equal(t, 1, code)
	code, _, _ = r.run(actionAbort, "--hold", id, "--reason", "the way out")
	require.Zero(t, code)

	r.makeGone()
	require.ErrorIs(t, run(id, nil), holdrecord.ErrNotHeld)
	require.NotContains(t, r.requests(), deleteGone)
	_, err := r.admin.StreamInfo(gone[0].Name)
	require.NoError(t, err)
}
