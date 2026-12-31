package writerhold

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/streamset"
)

// PodRestartLimit is how long one hub pod's restart may take, from its eviction until it has
// passed step 4, $JS.API.INFO answers and each present protected stream's group is led with every
// copy current. A pod that has not stops the hold as UNKNOWN, with the row still held: the hold is
// never released early, and the operator decides.
const PodRestartLimit = 10 * time.Minute

// restartPoll is the pause between two readings of a condition the restart waits for: the new
// pod Ready, the proof passed, $JS.API.INFO answered, a stream's group led.
const restartPoll = 250 * time.Millisecond

// streamRead is the limit of one read the restart sends again until it is answered: $JS.API.INFO
// (awaitJetStream), and a protected stream's info while the restart waits for its group
// (awaitStreamLed). nats-server answers the first from the meta leader alone (jsAccountInfoRequest,
// jetstream_api.go) and the second from the stream group's leader alone, and a member whose
// JetStream started under 10 s ago answers neither while that group has no leader (isLeaderless and
// isGroupLeaderless, jetstream_cluster.go), so a read during the group's election after a restart
// draws no answer at all. A read with no answer within streamRead is sent again, rather than waited
// on for streams.RequestWait's 10 s, which an election under load outlasts.
const streamRead = 2 * time.Second

// Restart is step 3, the restart of every declared server, one at a time, each proved by step 4
// before the next is stopped.
type Restart struct {
	// Hub restarts each server through its Host (Host.Restart) and reads it through its ports.
	Hub      Hub
	Declared Declared
	// probe dials url, one server's own client address (Hub.ClientURL), with the probe's
	// credential (natsgrant.HoldProbe's BROKER_NATS_SERVICES entry), closes what it opened, and
	// returns the dial's error: nil when the server admitted the probe, an error wrapping
	// nats.ErrAuthorization when it refused it and that refusal is the hold's, and any other error
	// when the dial reached no decision. It is unexported, and the one Restart this package builds
	// sets it to Operator.Probe, so no caller outside writerhold counts a refusal without Probe's
	// check of the hold's admitted-probe record.
	probe func(ctx context.Context, url string) error
	// Bind is step 4's binding half, the checked binary and configuration (the render's checks):
	// the pod's image digest and revision, its claim's volume, and the server's version and
	// config_digest against step1, its /varz at step 1, and now, its /varz after the restart. It
	// returns a *Refusal or an *Unknown; an *Unknown is read again until the pod's limit.
	Bind func(ctx context.Context, pod string, step1, now Varz) error
	// Limit is each pod's limit, PodRestartLimit when zero.
	Limit time.Duration
	// MissingAccepted are the streams the hold's workflow declares absent (MissingAccepted), which
	// the names can list with no member that has them.
	MissingAccepted []string
}

// Restarted is one declared server step 3 restarted and step 4 proved: its pod, how its old
// container stopped, and its /varz once it passed the proof.
type Restarted struct {
	Pod  string
	Exit Exit
	Varz Varz
}

// Exit is how a restarted pod's old nats container stopped, from the last status the hold read of
// the old pod before it was gone: its terminated state, or its lastState.terminated when that is
// not the one it showed before the eviction.
type Exit struct {
	// Seen is false when the old pod was gone before the hold read its container terminated.
	Seen   bool
	Code   int32
	Signal int32
	Reason string
}

// Forced reports a container killed, by exit 137 or signal 9: nats-server had not exited within
// its grace period, and a write it had not flushed is lost. It is never a graceful flush.
func (e Exit) Forced() bool { return e.Seen && (e.Code == 137 || e.Signal == 9) }

// Graceful reports an exit 0 with no signal: nats-server's own shutdown, its file store flushed.
func (e Exit) Graceful() bool { return e.Seen && e.Code == 0 && e.Signal == 0 }

func (e Exit) String() string {
	switch {
	case !e.Seen:
		return "exit not seen: the old pod was gone before its container's terminated state was read"
	case e.Forced():
		return fmt.Sprintf("exit %d (%s), forced: the container was killed, so a write nats-server had not flushed is lost and never lands", e.Code, e.Reason)
	case e.Graceful():
		return fmt.Sprintf("exit 0 (%s), graceful", e.Reason)
	}
	return fmt.Sprintf("exit %d (%s, signal %d), not graceful", e.Code, e.Reason, e.Signal)
}

// Run restarts every declared server in turn, as Restart says, on nc, the operator's connection,
// which asks $JS.API.INFO after each and reads each protected stream's info. Before the first
// restart it reads which protected streams are present, each once led with every copy current.
// Each server is restarted by the Hub's Host, which returns once a new process of it is up
// (KubeHub: the pod evicted through the Eviction API under the disruption budget, its old
// container's exit recorded as it goes, the new pod awaited Ready); then step 4 proves the server,
// $JS.API.INFO must answer, and each present protected stream's group must name a leader with every
// copy current (awaitStreamLed), all within the pod's limit, before the next server is restarted:
// so no restart takes a group's quorum, and the held command's first read after the last restart
// is answered. A pod past its limit is UNKNOWN, with the row still held. It returns the servers
// restarted so far, with the error that stopped it.
func (r Restart) Run(ctx context.Context, nc *nats.Conn) ([]Restarted, error) {
	switch {
	case len(r.Declared) == 0:
		return nil, unknownf(StepRestart, nil, "the restart names no declared server")
	case r.Hub.Host == nil:
		return nil, noHost(StepRestart)
	case r.probe == nil:
		return nil, unknownf(StepRestart, nil, "the restart has no probe, so step 4 cannot show a server refuses it: a Restart is run through RestartProveAndBarrier, which sets it")
	case r.Bind == nil:
		return nil, unknownf(StepRestart, nil, "the restart has no binding check, so step 4 cannot show a server runs the checked binary and configuration")
	case nc == nil:
		return nil, unknownf(StepRestart, nil, "the restart has no operator connection to ask $JS.API.INFO on")
	}
	js, err := jetstream.New(nc)
	if err != nil {
		return nil, unknownf(StepRestart, err, "the operator's JetStream context")
	}
	present, err := r.presentStreams(ctx, nc)
	if err != nil {
		return nil, err
	}
	before := map[string]string{}
	var restarted []Restarted
	for _, server := range r.Declared {
		before[server.Varz.ServerID] = server.Pod
		one, err := r.restart(ctx, nc, js, server, before, present)
		if err != nil {
			return restarted, err
		}
		restarted = append(restarted, one)
	}
	return restarted, nil
}

// limit is each pod's limit: Limit, or PodRestartLimit when zero (PlacementBound).
func (r Restart) limit() time.Duration { return PlacementBound(r.Limit) }

// presentStreams are the protected streams present before the first eviction, in
// streamset.HoldStreams' order, each read until its group is led with every copy current, within
// one pod's limit; one that STREAM.NAMES does not list is absent and left out. The names decide,
// not `stream not found`: while a stream's group has no leader, a member without a copy answers
// that of a stream that is there (nats-server jetstream_api.go:2165-2178). A listed stream of
// MissingAccepted is absent too when each reply to its STREAM.INFO in 10 s is `stream not found`:
// it is a dead restore's assignment, which never gets a leader to wait for.
func (r Restart) presentStreams(ctx context.Context, nc *nats.Conn) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, r.limit())
	defer cancel()
	listed, err := awaitStreamNames(ctx, nc)
	if err != nil {
		return nil, err
	}
	var present []string
	for _, name := range streamset.HoldStreams() {
		if !slices.Contains(listed, name) {
			continue
		}
		if slices.Contains(r.MissingAccepted, name) {
			replies, err := streamInfoReplies(ctx, nc, name, streams.RequestWait)
			if err != nil {
				return nil, unknownf(StepRestart, err, "whether a member has %s, which the hold's workflow declares absent, before the first eviction; the row stays held", name)
			}
			if replies.Found == 0 && replies.Other == nil && replies.NotFound > 0 {
				continue
			}
		}
		if err := awaitStreamLed(ctx, nc, "before the first eviction", name, streamRead); err != nil {
			return nil, err
		}
		present = append(present, name)
	}
	return present, nil
}

// awaitStreamNames is STREAM.NAMES on nc, asked again restartPoll after a failed read until ctx
// ends, which is UNKNOWN, as the hub's refusal of it is at once.
func awaitStreamNames(ctx context.Context, nc *nats.Conn) ([]string, error) {
	for {
		names, err := streams.ListStreamNames(ctx, deniable{nc})
		if err == nil {
			return names, nil
		}
		if !loginDenied(err) {
			select {
			case <-ctx.Done():
			case <-time.After(restartPoll):
				continue
			}
		}
		return nil, unknownf(StepRestart, err, "which protected streams are present before the first eviction; the row stays held")
	}
}

// awaitStreamLed reads stream name's info on nc until its group names a leader and every copy is
// current and online (unled), each read limited to read and the next sent restartPoll later. A read
// with no answer, with an error or with `stream not found` is read again, since the stream is
// listed: the group may be electing. The end of ctx is UNKNOWN, naming the stream, when (after) and
// its last reading. A read the hub refuses nc's login the right to send is UNKNOWN at once, naming
// the same and the refusal: a login keeps the grant it was admitted with, so no later read on it is
// answered either.
func awaitStreamLed(ctx context.Context, nc *nats.Conn, after, name string, read time.Duration) error {
	behind := "no read of it answered"
	for {
		attempt, cancel := context.WithTimeout(ctx, read)
		info, found, err := streams.StreamInfo(attempt, deniable{nc}, name)
		cancel()
		switch {
		case loginDenied(err):
			return unknownf(StepRestart, err, "%s's group was not seen led with every copy current %s, since the hub refused the read of it; the row stays held", name, after)
		case err != nil:
			behind = "its last read: " + err.Error()
		case !found:
			behind = "it reads stream not found"
		default:
			if behind = unled(info); behind == "" {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return unknownf(StepRestart, ctx.Err(), "%s's group was not led with every copy current %s within its limit: %s; the row stays held", name, after, behind)
		case <-time.After(restartPoll):
		}
	}
}

// unled is what keeps info's group from serving and from keeping its quorum through the next
// eviction: no leader, or a copy offline or not current, named; empty when the group is led with
// every copy current. A stream of one copy needs no election.
func unled(info streamset.Info) string {
	if info.Config.Replicas <= 1 {
		return ""
	}
	if info.Cluster == nil || info.Cluster.Leader == "" {
		return "it has no leader yet"
	}
	for _, peer := range info.Cluster.Replicas {
		switch {
		case peer == nil:
		case peer.Offline:
			return fmt.Sprintf("its copy on %s is offline", peer.Name)
		case !peer.Current:
			return fmt.Sprintf("its copy on %s is not current, %d behind", peer.Name, peer.Lag)
		}
	}
	return ""
}

// restart is one server's restart through the Hub's Host, then its proof, $JS.API.INFO and the
// present streams' groups, within its limit. before maps the step-1 id of every server restarted so
// far, this one's included, to its pod.
func (r Restart) restart(ctx context.Context, nc *nats.Conn, js jetstream.JetStream, server DeclaredServer, before map[string]string, present []string) (Restarted, error) {
	limit := r.limit()
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	pod := server.Pod
	exit, err := r.Hub.Host.Restart(ctx, pod, limit)
	if err != nil {
		return Restarted{}, hostUnknown(StepRestart, err, "restart %s within its limit, %s; the row stays held", pod, limit)
	}
	varz, err := r.prove(ctx, server, before, limit)
	if err != nil {
		return Restarted{}, err
	}
	if err := awaitJetStream(ctx, js, pod, limit); err != nil {
		return Restarted{}, err
	}
	for _, name := range present {
		if err := awaitStreamLed(ctx, nc, "after pod "+pod+"'s restart", name, streamRead); err != nil {
			return Restarted{}, err
		}
	}
	return Restarted{Pod: pod, Exit: exit, Varz: varz}, nil
}

// prove runs step 4 on the restarted server until it passes, a check refuses, or the pod's limit
// ends, which is UNKNOWN naming the last reading that did not pass.
func (r Restart) prove(ctx context.Context, server DeclaredServer, before map[string]string, limit time.Duration) (Varz, error) {
	for {
		varz, err := r.proveOnce(ctx, server, before)
		if err == nil {
			return varz, nil
		}
		var refusal *Refusal
		if errors.As(err, &refusal) {
			return Varz{}, err
		}
		select {
		case <-ctx.Done():
			return Varz{}, unknownf(StepProof, err, "pod %s did not pass step 4 within its limit, %s; the row stays held", server.Pod, limit)
		case <-time.After(restartPoll):
		}
	}
}

// proveOnce is one reading of step 4's NATS half, then the binding half (Bind):
//
//   - the server's /varz server_id differs from its step-1 id (a server's id is new at each start),
//     so a server that keeps its id stops the hold;
//   - every declared server's routes, leafnodes and gateways pass step 1's checks again, against
//     the servers' ids now: a route still listed to a restarted server's old id is UNKNOWN until
//     it is gone;
//   - the probe, dialled to the server's own client address alone, is refused.
func (r Restart) proveOnce(ctx context.Context, server DeclaredServer, before map[string]string) (Varz, error) {
	reading, err := readServers(ctx, StepProof, r.Hub.Monitor, r.Declared.pods())
	if err != nil {
		return Varz{}, err
	}
	defer reading.close()
	now := reading.varz[server.Pod]
	if now.ServerID == server.Varz.ServerID {
		return Varz{}, refusef(StepProof, "%s kept its step-1 id across its pod's restart: its nats-server did not restart", describeServer(server.Pod, now))
	}
	if err := reading.checkTopology(ctx, StepProof, r.Declared.names(), before); err != nil {
		return Varz{}, err
	}
	url, stop, err := r.Hub.ClientURL(ctx, server.Pod)
	if err != nil {
		return Varz{}, unknownf(StepProof, err, "%s's own client address", describeServer(server.Pod, now))
	}
	err = r.probe(ctx, url)
	stop()
	switch {
	case err == nil:
		return Varz{}, refusef(StepProof, "%s admitted the probe on its own client address", describeServer(server.Pod, now))
	case !errors.Is(err, nats.ErrAuthorization):
		return Varz{}, unknownf(StepProof, err, "the probe on %s's own client address reached no decision", describeServer(server.Pod, now))
	}
	if err := r.Bind(ctx, server.Pod, server.Varz, now); err != nil {
		return Varz{}, err
	}
	return now, nil
}

// awaitJetStream waits for $JS.API.INFO to answer on the operator's connection after pod's restart,
// each request of it given up on after streamRead and sent again. A request the hub refuses the
// login the right to send ends the wait at once, as in awaitStreamLed.
func awaitJetStream(ctx context.Context, js jetstream.JetStream, pod string, limit time.Duration) error {
	for {
		attempt, cancel := context.WithTimeout(ctx, streamRead)
		err := untilDenied(attempt, js.Conn(), natsserver.JSApiAccountInfo, func(ctx context.Context) error {
			_, err := js.AccountInfo(ctx)
			return err
		})
		cancel()
		if err == nil {
			return nil
		}
		if loginDenied(err) {
			return unknownf(StepRestart, err, "the hub refused $JS.API.INFO after pod %s's restart; the row stays held", pod)
		}
		select {
		case <-ctx.Done():
			return unknownf(StepRestart, err, "$JS.API.INFO did not answer after pod %s's restart within its limit, %s; the row stays held", pod, limit)
		case <-time.After(restartPoll):
		}
	}
}
