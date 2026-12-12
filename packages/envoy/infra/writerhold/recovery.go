package writerhold

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
)

// recoveryInput is the input of `hold set`'s intent that records the recovery mode's recovery id,
// the release its gated servers are released with.
const recoveryInput = "recovery_id"

// RecoveryHost is the capability of a Host that runs the recovery mode's operations, `hold set
// --recovery`: KubeHub. On a Host that is not one the mode is UNKNOWN before it writes anything.
// Like every Host it reads and acts and decides nothing: the mode decides which server runs, which
// is gated, and when a gate is released.
type RecoveryHost interface {
	// GateState reads server's start gate now: whether the gate holds the server (its own
	// process runs, so nats-server has not started), and the releases that would pass it. A
	// state it cannot read is its error.
	GateState(ctx context.Context, server string) (GateState, error)
	// DeletePod restarts server by deleting its pod, never by an eviction, and returns once a new
	// pod of it exists, within limit (ctx's deadline), with how the old one exited. It does not
	// wait for the new pod to be Ready: the mode reads the new nats-server's /varz instead.
	DeletePod(ctx context.Context, server string, limit time.Duration) (Exit, error)
	// ReleaseGate releases server's start gate with recoveryID, its own release; the gate passes
	// once it reads it.
	ReleaseGate(ctx context.Context, server, recoveryID string) error
}

// GateState is a declared server's start gate as its RecoveryHost read it. Running is true while
// the gate's own process runs (KubeHub: its init container start-gate is running), so the server's
// nats-server has not started. Release is the server's own release (KubeHub: its pod's
// envoy-start-gate-release annotation) and Bootstrap the hub's bootstrap release (KubeHub: its
// ConfigMap's bootstrap-release key), each "" for none. Found is what the Host found, for a finding
// and the journal.
type GateState struct {
	Running   bool
	Release   string
	Bootstrap string
	Found     string
}

// Gated reports whether the state proves the server waits at its gate with nothing to pass it: the
// gate runs, and neither the server's own release nor the hub's bootstrap release names a recovery
// id. Such a server's nats-server has not started, so it holds no connection, and it starts only
// once a release is given.
func (g GateState) Gated() bool { return g.Running && g.Release == "" && g.Bootstrap == "" }

// String is the state as a finding and the journal name it.
func (g GateState) String() string {
	release := "no release of its own"
	if g.Release != "" {
		release = fmt.Sprintf("its own release %q", g.Release)
	}
	bootstrap := "no bootstrap release"
	if g.Bootstrap != "" {
		bootstrap = fmt.Sprintf("the bootstrap release %q", g.Bootstrap)
	}
	return g.Found + "; " + release + "; " + bootstrap
}

// recoveryIDProblem is why id is no recovery id `hold set --recovery` takes, or "": an id is one
// word of characters that print, which the start gate reads back as written (it drops line breaks
// and trims blanks at both ends of its release file) and the journal records as the release.
func recoveryIDProblem(id string) string {
	if id == "" {
		return "--recovery names no recovery id"
	}
	for _, r := range id {
		if unicode.IsSpace(r) || !unicode.IsGraphic(r) {
			return fmt.Sprintf("--recovery %q is no recovery id: it holds white space or a character that does not print, which the start gate would not read back as written", id)
		}
	}
	return ""
}

// recoveryServer is one declared server as the recovery mode's preflight read it: one whose
// nats-server runs, with the /varz it answered, or one its start gate holds, with the gate's state.
type recoveryServer struct {
	Pod  string
	Varz Varz
	Gate GateState
}

func (s recoveryServer) running() bool { return s.Varz.ServerID != "" }

// recoveryReading is what the recovery mode did, its report: the recovery id, why the hub was not
// healthy, each server it restarted by a pod delete, each it recorded gated and released, and the
// connections it read on the running servers before the release.
type recoveryReading struct {
	RecoveryID  string
	NotHealthy  string
	Restarted   []Restarted
	Gated       []recoveryServer
	Connections *ReportReading
}

// setRecovery is `hold set --recovery <recovery id>`, the recovery mode's one way in: with no
// --hold it prepares a store-recovery hold (startHold); with --hold it sets that prepared hold,
// refusing what Set would refuse anyway before anything reaches the hub (settable). Then the mode
// (runRecovery), with the serving broker's read last before its intent, and its report.
func setRecovery(ctx context.Context, records *holdrecord.Client, op *Operator, o options,
	servingBroker func(context.Context, BrokerSelection) (BrokerReading, error), stdout io.Writer) error {
	id := o.holdID
	if id == "" {
		var err error
		if id, err = startHold(ctx, records, op, holdrecord.WorkflowStoreRecovery, o.reason); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "prepared hold %s (%s)\n", id, holdrecord.WorkflowStoreRecovery)
	} else if err := settable(ctx, records, id); err != nil {
		return err
	}
	reading, err := runRecovery(ctx, records, op, id, o.reason, o.recovery, brokerRead(servingBroker, o.broker, stdout))
	if err != nil {
		return err
	}
	printRecovery(stdout, id, reading)
	return nil
}

// runRecovery is the recovery mode on the hold holdID, prepared already in the store-recovery
// workflow: the set of a hub that lost its quorum, its store or its region, on which `hold set`'s
// own steps cannot run, since they need every server's /varz, a meta leader and led groups. Its
// steps, each a reading of the hub itself:
//
//  1. The preflight, which writes nothing: the render (Precondition), then each declared server
//     classified (classifyServers): running when its nats-server answers /varz through its
//     monitoring port, whatever its pod's Ready condition says (a restarted survivor with no meta
//     leader fails the chart's /healthz startup probe until the release), else gated when its
//     start gate's state proves it, and UNKNOWN when it is neither. The running servers' /jsz
//     (readHealth): a hub with a meta leader whose every protected stream exists and has a leader
//     is refused, since a healthy hub takes `hold set` without --recovery, with its evictions;
//     an absent protected stream reads as one with no leader, so a new hub or one whose stores
//     are all lost is held. Last, the serving broker's read (broker), as `hold set`'s.
//  2. Its intent, recording the recovery id (recovery_id), and the row moved to held, so the auth
//     service refuses every client but the operator; then one authorization timeout, as step 2 of
//     `hold set` waits, so a decision the auth service began under the earlier row has ended.
//  3. Each declared server in order: a running one restarted by a pod delete through its
//     RecoveryHost, never an eviction, and read until its new nats-server answers /varz with a new
//     server_id and the running servers' routes pass (restartByDelete); a gated one recorded
//     gated, its gate's state read again in place of the restart, since a server that waits at
//     its gate after the row is held starts only under the held row. It takes no probe, no led
//     group, no writer census and no meta barrier: each needs a meta leader.
//  4. Every running server's connection list (recoveryConnections), until no connection but the
//     auth service's remains; another client listed at two readings refuses the mode, and no
//     gated server is released.
//  5. Each gated server released with the recovery id (RecoveryHost.ReleaseGate), then its done
//     entry: each restarted server's new id and old exit, and each gated server's gate state and
//     release.
//
// Unless its own intent is pending, a refusal before its intent writes nothing, and every exit
// after its intent writes `hold set`'s stop, as Set's do, so its rerun, `hold abort` or `hold
// release` with nothing changed is admitted. A rerun with set's intent pending must name the
// recovery id that intent recorded. It holds no connection to the hub of its own: a hub whose
// servers are gated, or whose survivor is not Ready, has no pod behind its Service to dial.
func runRecovery(ctx context.Context, records *holdrecord.Client, op *Operator, holdID, reason, recoveryID string, broker func(context.Context) error) (*recoveryReading, error) {
	row, err := records.Row(ctx)
	if err != nil {
		return nil, err
	}
	// heldAt is when the row was known held: at this read on a rerun that finds it held, else
	// right after this run's move. Step 2's wait is timed from it.
	var heldAt time.Time
	if row.Phase == natsgrant.OperatorPhaseHeld {
		heldAt = time.Now()
	}
	if err := settableRow(row, holdID); err != nil {
		return nil, err
	}
	d, _, err := records.Journal(ctx, holdID)
	if err != nil {
		return nil, err
	}
	pending := latestIs(d, holdrecord.CommandSet, holdrecord.StateIntent)
	stop := func(cause error) error {
		if !pending {
			return cause
		}
		return appendStop(ctx, records, holdID, holdrecord.CommandSet, cause)
	}
	if d.Workflow != holdrecord.WorkflowStoreRecovery {
		return nil, stop(refusef(StepPreflight, "hold %s is a %s hold: the recovery mode sets only a %s hold", holdID, d.Workflow, holdrecord.WorkflowStoreRecovery))
	}
	if intent, _ := d.Latest(holdrecord.CommandSet); pending && intent.Inputs[recoveryInput] != recoveryID {
		return nil, stop(refusef(StepPreflight, "hold %s's pending %s intent records recovery id %q, not %q: a recovery runs again under the id it chose", holdID, holdrecord.CommandSet, intent.Inputs[recoveryInput], recoveryID))
	}
	if op.Hub.Host == nil {
		return nil, stop(noHost(StepPreflight))
	}
	host, ok := op.Hub.Host.(RecoveryHost)
	if !ok {
		return nil, stop(unknownf(StepPreflight, nil, "the hub's host has no recovery-mode operations (RecoveryHost): it cannot read a server's start gate, restart a server by a pod delete or release a gate"))
	}

	// Step 1, mutating nothing.
	render, err := Precondition(ctx, op.Hub.Host)
	if err != nil {
		return nil, stop(err)
	}
	servers, err := classifyServers(ctx, op.Hub, host)
	if err != nil {
		return nil, stop(err)
	}
	var running Declared
	for _, server := range servers {
		if server.running() {
			running = append(running, DeclaredServer{Pod: server.Pod, Varz: server.Varz})
		}
	}
	health, err := readHealth(ctx, op.Hub, running)
	if err != nil {
		return nil, stop(err)
	}
	notHealthy := health.notHealthy()
	if notHealthy == "" {
		return nil, stop(refusef(StepPreflight, "the hub has a JetStream meta leader, %s, and every protected stream exists and has a leader: a healthy hub is held by hold set without --recovery (hold set --hold %s), which evicts each server under the disruption budget and proves it, or the hold is ended by hold abort --hold %s",
			health.MetaLeader, holdID, holdID))
	}
	if broker != nil {
		if err := broker(ctx); err != nil {
			return nil, stop(err)
		}
	}

	// Step 2: the intent, then the row held.
	if !pending {
		if _, err := records.Admit(ctx, holdID, holdrecord.Request{Command: holdrecord.CommandSet}, map[string]string{recoveryInput: recoveryID}); err != nil {
			return nil, err
		}
		pending = true
	}
	if row.Phase == natsgrant.OperatorPhasePrepare {
		if _, err := records.MoveRow(ctx, row.Gen, natsgrant.OperatorPhaseHeld, holdID, reason); err != nil {
			return nil, stop(err)
		}
		heldAt = time.Now()
	}
	if left := running.AuthTimeout() - time.Since(heldAt); left > 0 {
		if err := op.wait(ctx, left); err != nil {
			return nil, stop(err)
		}
	}

	// Step 3: each running server restarted by a pod delete, each gated one proved by its gate.
	reading := &recoveryReading{RecoveryID: recoveryID, NotHealthy: notHealthy}
	limit := PlacementBound(op.RestartLimit)
	before := map[string]string{}
	for _, server := range servers {
		if !server.running() {
			gate, err := host.GateState(ctx, server.Pod)
			if err != nil {
				return nil, stop(hostUnknown(StepGate, err, "read gated server %s's start gate again once the row was held; the row stays held", server.Pod))
			}
			if !gate.Gated() {
				return nil, stop(unknownf(StepGate, nil, "server %s was gated at the preflight and its start gate now reads %s: its nats-server may have started before the row was held, so it is neither restarted nor released; the row stays held, and hold set --recovery run again restarts it if it runs",
					server.Pod, gate))
			}
			reading.Gated = append(reading.Gated, recoveryServer{Pod: server.Pod, Gate: gate})
			continue
		}
		before[server.Varz.ServerID] = server.Pod
		restarted, err := restartByDelete(ctx, op.Hub, host, running, DeclaredServer{Pod: server.Pod, Varz: server.Varz}, before, limit)
		if err != nil {
			return nil, stop(err)
		}
		reading.Restarted = append(reading.Restarted, restarted)
	}

	// Step 4: the connection lists, before any gate is released.
	if reading.Connections, err = recoveryConnections(ctx, op, running, before, render.AuthUser); err != nil {
		return nil, stop(err)
	}

	// Step 5: the gated servers released, then the done entry.
	released := "none"
	for i, gated := range reading.Gated {
		if err := host.ReleaseGate(ctx, gated.Pod, recoveryID); err != nil {
			return nil, stop(hostUnknown(StepGate, err, "release gated server %s with recovery id %s (released before it: %s); the row stays held",
				gated.Pod, recoveryID, released))
		}
		if i == 0 {
			released = gated.Pod
		} else {
			released += ", " + gated.Pod
		}
	}
	outputs := map[string]string{}
	for _, r := range reading.Restarted {
		outputs["server_id."+r.Pod] = r.Varz.ServerID
		outputs["exit."+r.Pod] = r.Exit.String()
	}
	for _, g := range reading.Gated {
		outputs["gated."+g.Pod] = g.Gate.String()
		outputs["released."+g.Pod] = recoveryID
	}
	if err := records.AppendDone(ctx, holdID, holdrecord.CommandSet, outputs); err != nil {
		return nil, stop(err)
	}
	return reading, nil
}

// classifyServers is the recovery mode's reading of each declared server, in the Host's order
// (Host.Servers): it runs when its nats-server answers /varz through its monitoring port
// (Hub.Monitor) with a server_id and a server_name of its own, whatever its pod's Ready condition
// says; otherwise it is gated when its start gate's state proves it (GateState.Gated). A server
// that is neither is UNKNOWN, naming it, its gate's state and its /varz read: the mode cannot say
// whether it holds a connection. Two servers answering one id or one name are UNKNOWN too, as a
// reading that reaches the wrong server would show.
func classifyServers(ctx context.Context, hub Hub, host RecoveryHost) ([]recoveryServer, error) {
	pods, err := hub.Host.Servers(ctx)
	if err != nil {
		return nil, hostUnknown(StepPreflight, err, "read the declared servers")
	}
	if len(pods) == 0 {
		return nil, unknownf(StepPreflight, nil, "the hub's host declares no server")
	}
	ids, names := map[string]string{}, map[string]string{}
	servers := make([]recoveryServer, 0, len(pods))
	for _, pod := range pods {
		varz, varzErr := readRecoveryVarz(ctx, hub, pod)
		if varzErr == nil {
			if other, ok := ids[varz.ServerID]; ok {
				return nil, unknownf(StepPreflight, nil, "pods %s and %s both answer as server %s", other, pod, varz.ServerID)
			}
			if other, ok := names[varz.ServerName]; ok {
				return nil, unknownf(StepPreflight, nil, "pods %s and %s both answer server_name %q", other, pod, varz.ServerName)
			}
			ids[varz.ServerID], names[varz.ServerName] = pod, pod
			servers = append(servers, recoveryServer{Pod: pod, Varz: varz})
			continue
		}
		gate, err := host.GateState(ctx, pod)
		if err != nil {
			return nil, hostUnknown(StepPreflight, err, "declared server %s does not run (its /varz: %v), and its start gate could not be read", pod, varzErr)
		}
		if !gate.Gated() {
			return nil, unknownf(StepPreflight, varzErr, "declared server %s neither runs nor is gated, so whether it holds a connection is unknown: its start gate reads %s, and its /varz did not answer", pod, gate)
		}
		servers = append(servers, recoveryServer{Pod: pod, Gate: gate})
	}
	return servers, nil
}

// readRecoveryVarz reads pod's /varz once through its monitoring port. An answer with no server_id or no
// server_name is an error: no running server answers one.
func readRecoveryVarz(ctx context.Context, hub Hub, pod string) (Varz, error) {
	monitor, stop, err := hub.Monitor(ctx, pod)
	if err != nil {
		return Varz{}, err
	}
	defer stop()
	var varz Varz
	if err := monitor.Get(ctx, "/varz", &varz); err != nil {
		return Varz{}, err
	}
	if varz.ServerID == "" || varz.ServerName == "" {
		return Varz{}, fmt.Errorf("/varz answered server_id %q and server_name %q", varz.ServerID, varz.ServerName)
	}
	return varz, nil
}

// hubHealth is what the running servers' /jsz says of the hub's JetStream: the meta leader any of
// them names, "" when none does, and each stream any of them holds a copy of, with its group's
// leader as any of them names it ("" when none does).
type hubHealth struct {
	MetaLeader string
	Leaders    map[string]string
}

// readHealth reads /jsz?accounts=true&streams=true on each running server (nats-server's JSInfo:
// meta_cluster's leader, and each account's stream_detail with its cluster's leader). A server
// that does not answer, or answers as another server, is UNKNOWN. With no running server it reads
// nothing: no meta leader, no stream.
func readHealth(ctx context.Context, hub Hub, running Declared) (hubHealth, error) {
	health := hubHealth{Leaders: map[string]string{}}
	for _, server := range running {
		described := describeServer(server.Pod, server.Varz)
		monitor, stop, err := hub.Monitor(ctx, server.Pod)
		if err != nil {
			return hubHealth{}, unknownf(StepPreflight, err, "%s's monitoring port", described)
		}
		var jsz Jsz
		err = monitor.Get(ctx, "/jsz?accounts=true&streams=true", &jsz)
		stop()
		if err != nil {
			return hubHealth{}, unknownf(StepPreflight, err, "%s's /jsz", described)
		}
		if jsz.ServerID != server.Varz.ServerID {
			return hubHealth{}, unknownf(StepPreflight, nil, "%s's /jsz answered as server %s: the server changed during the reading", described, jsz.ServerID)
		}
		if jsz.Meta != nil && health.MetaLeader == "" {
			health.MetaLeader = jsz.Meta.Leader
		}
		for _, account := range jsz.Accounts {
			for _, stream := range account.Streams {
				if health.Leaders[stream.Name] == "" {
					health.Leaders[stream.Name] = stream.Cluster.Leader
				}
			}
		}
	}
	return health, nil
}

// notHealthy is why the hub is not one `hold set` without --recovery takes, or "" when it is: a hub
// with a meta leader whose every protected stream (streamset.HoldStreams) exists and has a leader.
// An absent protected stream reads as one with no leader.
func (h hubHealth) notHealthy() string {
	if h.MetaLeader == "" {
		return "no running server names a JetStream meta leader"
	}
	var unled []string
	for _, name := range streamset.HoldStreams() {
		leader, present := h.Leaders[name]
		switch {
		case !present:
			unled = append(unled, name+" is absent")
		case leader == "":
			unled = append(unled, name+" has no leader")
		}
	}
	if len(unled) == 0 {
		return ""
	}
	return fmt.Sprintf("the JetStream meta leader is %s, and %s", h.MetaLeader, strings.Join(unled, ", "))
}

// restartByDelete is the recovery mode's restart of one running server: its pod deleted through its
// RecoveryHost, never an eviction, then, within the pod's limit, the running servers read until the
// replacement's nats-server answers /varz with a new server_id and every running server's routes,
// leafnodes and gateways pass step 1's checks again; a route still listed to a restarted server's
// old id (before) is read again until it is gone. A replacement that answers its old id stops the
// mode. It dials no probe, reads no binding, asks no $JS.API.INFO and waits for no stream's group:
// a hub that lost its quorum answers none of them. A pod past its limit is UNKNOWN, with the row
// still held.
func restartByDelete(ctx context.Context, hub Hub, host RecoveryHost, running Declared, server DeclaredServer, before map[string]string, limit time.Duration) (Restarted, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	exit, err := host.DeletePod(ctx, server.Pod, limit)
	if err != nil {
		return Restarted{}, hostUnknown(StepRestart, err, "restart %s by a pod delete within its limit, %s; the row stays held", server.Pod, limit)
	}
	for {
		varz, err := restartedOnce(ctx, hub, running, server, before)
		if err == nil {
			return Restarted{Pod: server.Pod, Exit: exit, Varz: varz}, nil
		}
		var refusal *Refusal
		if errors.As(err, &refusal) {
			return Restarted{}, err
		}
		select {
		case <-ctx.Done():
			return Restarted{}, unknownf(StepRestart, err, "pod %s's new nats-server did not answer with a new server_id and pass the route checks within its limit, %s; the row stays held", server.Pod, limit)
		case <-time.After(restartPoll):
		}
	}
}

// restartedOnce is one reading of the running servers after server's pod delete: its /varz
// server_id differs from its preflight id, and every running server's routes, leafnodes and
// gateways pass step 1's checks against the ids now.
func restartedOnce(ctx context.Context, hub Hub, running Declared, server DeclaredServer, before map[string]string) (Varz, error) {
	reading, err := readServers(ctx, StepRestart, hub.Monitor, running.pods())
	if err != nil {
		return Varz{}, err
	}
	defer reading.close()
	now := reading.varz[server.Pod]
	if now.ServerID == server.Varz.ServerID {
		return Varz{}, refusef(StepRestart, "%s kept its preflight id across its pod's delete: its nats-server did not restart", describeServer(server.Pod, now))
	}
	if err := reading.checkTopology(ctx, StepRestart, running.names(), before); err != nil {
		return Varz{}, err
	}
	return now, nil
}

// recoveryConnections is the recovery mode's connection reading, settled as the report's is
// (settle): at each reading every running server's /varz, its routes, leafnodes and gateways, as
// the report checks them (a client behind a leafnode or a gateway shows in no /connz), and its open
// connections, /connz?auth=1&state=open paged past 1,024. The mode holds no connection of its own,
// so every connection must be the auth service's (resolved, with no caller); any other one listed
// at two readings refuses the mode, which then releases no gated server. A running server that
// still answers its preflight id has not restarted since the hold began, a refusal. With no
// running server the reading is empty, which passes.
func recoveryConnections(ctx context.Context, op *Operator, running Declared, before map[string]string, authUser string) (*ReportReading, error) {
	if authUser == "" {
		return nil, unknownf(StepReport, nil, "the render names no auth service user, so no connection of the auth service can be read as its")
	}
	read := func(ctx context.Context) (*ReportReading, []listedConn, error) {
		result := &ReportReading{}
		if len(running) == 0 {
			return result, nil, nil
		}
		reading, err := readServers(ctx, StepReport, op.Hub.Monitor, running.pods())
		if err != nil {
			return nil, nil, err
		}
		defer reading.close()
		for _, server := range running {
			if now := reading.varz[server.Pod]; now.ServerID == server.Varz.ServerID {
				return nil, nil, refusef(StepReport, "%s still has its preflight id: it has not restarted since the hold began", describeServer(server.Pod, now))
			}
		}
		if err := reading.checkTopology(ctx, StepReport, running.names(), before); err != nil {
			return nil, nil, err
		}
		var unresolved []listedConn
		for _, pod := range reading.pods {
			varz := reading.varz[pod]
			conns, err := connz(ctx, reading.monitors[pod], pod, varz)
			if err != nil {
				return nil, nil, err
			}
			result.Servers = append(result.Servers, ServerConnections{Pod: pod, Varz: varz, Connections: conns})
			for _, conn := range conns {
				if !resolved(conn, varz.ServerID, ConnRef{}, authUser) {
					unresolved = append(unresolved, listedConn{pod: pod, varz: varz, conn: conn})
				}
			}
		}
		return result, unresolved, nil
	}
	return settle(ctx, op.wait, running.AuthTimeout()+time.Second, "the auth service's", read)
}

// printRecovery prints the recovery mode's reading: the hold's record of what it restarted, who
// remained, and what it recorded gated and released.
func printRecovery(stdout io.Writer, holdID string, r *recoveryReading) {
	fmt.Fprintf(stdout, "hold %s: recovery mode, recovery id %s: %s\n", holdID, r.RecoveryID, r.NotHealthy)
	for _, s := range r.Restarted {
		fmt.Fprintf(stdout, "  %s restarted by a pod delete: now server %s; its old container: %s\n", s.Pod, s.Varz.ServerID, s.Exit)
	}
	if len(r.Connections.Servers) == 0 {
		fmt.Fprintf(stdout, "hold %s: no server runs, so no connection remains\n", holdID)
	} else {
		fmt.Fprintf(stdout, "hold %s: only the auth service remains on the %d running servers, read %d times\n", holdID, len(r.Connections.Servers), r.Connections.Readings)
	}
	for _, s := range r.Connections.Servers {
		fmt.Fprintf(stdout, "  %s %s (%s): %d connections\n", s.Pod, s.Varz.ServerName, s.Varz.ServerID, len(s.Connections))
		for _, c := range s.Connections {
			fmt.Fprintf(stdout, "    cid %d name %q user %q\n", c.CID, c.Name, c.AuthorizedUser)
		}
	}
	for _, s := range r.Gated {
		fmt.Fprintf(stdout, "  %s gated (%s): released with recovery id %s\n", s.Pod, s.Gate, r.RecoveryID)
	}
}
