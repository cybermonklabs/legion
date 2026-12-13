package writerhold

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/streamset"
)

// stepSourceClosure is the source-closure proof, as its findings name it.
const stepSourceClosure = "source closure"

// closureAccount is the account every client of the hub, and so every stream, is in: the hub runs
// with no accounts block, and the auth service places each client in the global account (core's
// AuthCallout). /jsz, /raftz and the internal queues' names name it $G.
const closureAccount = "$G"

// The source-closure proof's fixed monitoring reads. /ipqueuesz takes all=true and no queues
// filter: without all=true nats-server leaves out every idle queue, and the filter keeps only the
// names holding its text, so either answer can leave out a queue that is registered.
const (
	closureMetaRead   = "/raftz?group=" + metaGroupName
	closureHealthRead = "/healthz?js-meta-only=true"
	closureJszRead    = "/jsz?acc=%24G&streams=true&config=true&raft=true"
	closureQueuesRead = "/ipqueuesz?all=true"
)

// serverIncarnation is one declared server's process as its Host knows it, beside its /varz:
// KubeHub's is its pod's UID and its nats container's id and restart count.
type serverIncarnation struct {
	PodUID       string
	ContainerID  string
	RestartCount int32
}

// closureHost is the capability of a Host the source-closure proof reads through: a reach of the
// hub's monitoring ports under the operator's own identity, and each server's incarnation. KubeHub
// is one only over the in-cluster configuration; the methods are unexported, so no other package
// can make a Host one, and a test's in-process host is one through its own methods.
type closureHost interface {
	// operatorIdentity is nil when the Host reaches the hub as the operator's Job itself, and
	// otherwise says what identity it reaches it with instead.
	operatorIdentity() error
	// incarnation reads server's incarnation now. A fact it cannot read is its error.
	incarnation(ctx context.Context, server string) (serverIncarnation, error)
}

// closureDestination is a destination as the step that removed its source recorded it before the
// removal: its stream's Raft group and every original member of that group.
type closureDestination struct {
	// Group is the stream's Raft group, as STREAM.INFO's cluster.raft_group and /jsz's
	// stream_raft_group name it.
	Group   string
	Members []closureMember
}

// closureMember is one original member of a destination's group: the declared pod whose
// monitoring port answers as it, and its server_name.
type closureMember struct {
	Pod  string
	Name string
}

// problem says why d is no record the proof can read every original member by, or "".
func (d closureDestination) problem() string {
	if d.Group == "" {
		return "the step recorded no Raft group of the destination"
	}
	if len(d.Members) == 0 {
		return "the step recorded no member of the destination's group"
	}
	pods, names := map[string]bool{}, map[string]bool{}
	for _, m := range d.Members {
		switch {
		case m.Pod == "" || m.Name == "":
			return fmt.Sprintf("the step recorded a member with no pod or no server name (pod %q, server %q)", m.Pod, m.Name)
		case pods[m.Pod]:
			return fmt.Sprintf("the step recorded pod %s twice", m.Pod)
		case names[m.Name]:
			return fmt.Sprintf("the step recorded server %s twice", m.Name)
		}
		pods[m.Pod], names[m.Name] = true, true
	}
	return ""
}

// pods are d's members' pods, in d's order.
func (d closureDestination) pods() []string {
	pods := make([]string, len(d.Members))
	for i, m := range d.Members {
		pods[i] = m.Pod
	}
	return pods
}

// names are d's members' server names, sorted.
func (d closureDestination) names() []string {
	names := make([]string, len(d.Members))
	for i, m := range d.Members {
		names[i] = m.Name
	}
	slices.Sort(names)
	return names
}

// closureCertificate is a source-closure proof that passed, with every reading it rests on.
type closureCertificate struct {
	Stream string
	Group  string
	// Boundary is the greatest meta committed index the members answered after the removal, which
	// every member applied through.
	Boundary uint64
	// OwnQueues are the stream's own queues every member's unfiltered answer held, and SourceQueue
	// the source queue none held.
	OwnQueues   []string
	SourceQueue string
	Members     []closureReading
}

// closureReading is one original member's readings. Its Varz's server_id, server_name, version and
// start, its Incarnation, and its Meta and Stream groups held from the proof's first reading of it
// to its last.
type closureReading struct {
	Pod         string
	Varz        Varz
	Incarnation serverIncarnation
	// MetaCommitted is the meta committed index the member answered for the boundary, and
	// MetaApplied the applied index it answered once the boundary was taken.
	MetaCommitted, MetaApplied uint64
	// Meta is the member's view of the meta group, and Stream of the destination's group.
	Meta, Stream raftMembership
}

// raftMembership is one member's view of a raft group: its own node id and its peers.
type raftMembership struct {
	Node  string
	Peers map[string]RaftzPeer
}

func membershipOf(group RaftzGroup) raftMembership {
	return raftMembership{Node: group.ID, Peers: group.Peers}
}

func (m raftMembership) equal(other raftMembership) bool {
	return m.Node == other.Node && maps.Equal(m.Peers, other.Peers)
}

// String is m as a finding names it: its node, then each peer's name and node, in node order.
func (m raftMembership) String() string {
	peers := make([]string, 0, len(m.Peers))
	for _, id := range slices.Sorted(maps.Keys(m.Peers)) {
		peer := m.Peers[id]
		pending := ""
		if !peer.Known {
			pending = ", change pending"
		}
		peers = append(peers, fmt.Sprintf("%s (%s%s)", peer.Name, id, pending))
	}
	return fmt.Sprintf("node %s with peers [%s]", m.Node, strings.Join(peers, ", "))
}

// sourceQueue is the one queue the leader of stream registers, while it runs any source, for every
// source's messages, and unregisters, after dropping what it holds, once it runs no source (at its
// next 10 s source check) or no longer leads, or the stream stops (nats-server stream.go
// setupSourceConsumer and processAllSourceMsgs, the same on 2.15.1 and 2.15.3).
func sourceQueue(account, stream string) string {
	return fmt.Sprintf("[ACC:%s] stream sources '%s' msgs", account, stream)
}

// streamQueues are two queues every member of stream's group registers for as long as it holds the
// stream: its inbound messages (stream.go newStream) and its Raft group's committed entries
// (raft.go startRaftNode). An answer that holds both covers that stream on that server.
func streamQueues(account, stream, group string) []string {
	return []string{
		fmt.Sprintf("[ACC:%s] stream '%s' messages", account, stream),
		fmt.Sprintf("[ACC:%s] RAFT '%s' committedEntry", account, group),
	}
}

// proveSourceClosed proves, after a source removal the caller has made and the hub answered, that
// no original member of row's destination still runs a source handler for it. destination is the
// step's record, taken before the removal, of the destination's group and every original member.
// It reads each member's monitoring port through hub's Host, and only when that Host reaches the
// hub under the operator's own in-cluster identity (closureHost), as the serving broker's read
// (BrokerRoute.Read) reads through the operator's Job alone. It changes nothing.
//
// Each step reads every member before the next starts: the opening /varz and incarnation (open);
// the meta committed indexes, whose greatest is the boundary (boundary); each member's meta layer
// applied through the boundary and out of recovery, the destination run with no source in the
// recorded group, and that group's members the recorded ones (installed); the unfiltered queue
// answer (queues); and the closing readings, which must find the same group, history, process and
// incarnation (close). A finding refuses; an answer that did not come, did not decode or was not
// whole is UNKNOWN, never an absence; each names the member.
//
// The queue's absence shows that no member's handler can take another message from the source. It
// does not cover a message a handler had already handed to the destination's Raft group as a
// proposal, which can still commit: the attach step's check that the next source's copy landed,
// and the final enumeration of every copy, stay required. A destination of one copy has no Raft
// group, so its proof is UNKNOWN.
func proveSourceClosed(ctx context.Context, hub Hub, row streamset.Stream, destination closureDestination) (closureCertificate, error) {
	host, ok := hub.Host.(closureHost)
	if !ok {
		return closureCertificate{}, unknownf(stepSourceClosure, nil, "stream %s's source closure has no read route: the hold's host reaches the hub under no identity of the operator's own", row.Name)
	}
	if err := host.operatorIdentity(); err != nil {
		return closureCertificate{}, unknownf(stepSourceClosure, err, "stream %s's source closure has no read route: it reads through the operator's in-cluster identity alone", row.Name)
	}
	if row.Name == "" {
		return closureCertificate{}, unknownf(stepSourceClosure, nil, "the source closure names no stream")
	}
	if problem := destination.problem(); problem != "" {
		return closureCertificate{}, unknownf(stepSourceClosure, nil, "stream %s's source closure: %s", row.Name, problem)
	}
	reading, err := readServers(ctx, stepSourceClosure, hub.Monitor, destination.pods())
	if err != nil {
		return closureCertificate{}, err
	}
	defer reading.close()
	p := &closureProof{host: host, stream: row.Name, destination: destination, reading: reading, members: make([]closureReading, len(destination.Members))}
	if err := p.open(ctx); err != nil {
		return closureCertificate{}, err
	}
	boundary, err := p.boundary(ctx)
	if err != nil {
		return closureCertificate{}, err
	}
	if err := p.installed(ctx, boundary); err != nil {
		return closureCertificate{}, err
	}
	own, source := streamQueues(closureAccount, row.Name, destination.Group), sourceQueue(closureAccount, row.Name)
	if err := p.queues(ctx, own, source); err != nil {
		return closureCertificate{}, err
	}
	if err := p.close(ctx); err != nil {
		return closureCertificate{}, err
	}
	return closureCertificate{Stream: row.Name, Group: destination.Group, Boundary: boundary, OwnQueues: own, SourceQueue: source, Members: p.members}, nil
}

// closureProof is one run of proveSourceClosed: each member's monitoring port, open throughout,
// and its readings so far.
type closureProof struct {
	host        closureHost
	stream      string
	destination closureDestination
	reading     *serverReading
	members     []closureReading
}

// member is member i's monitoring port, and how a finding names it.
func (p *closureProof) member(i int) (Monitor, string) {
	m := p.members[i]
	return p.reading.monitors[m.Pod], describeServer(m.Pod, m.Varz)
}

// open is the first reading of every member: the /varz readServers read as it opened the member's
// port, and the member's incarnation.
func (p *closureProof) open(ctx context.Context) error {
	for i, m := range p.destination.Members {
		varz := p.reading.varz[m.Pod]
		who := describeServer(m.Pod, varz)
		if varz.ServerName != m.Name {
			return refusef(stepSourceClosure, "%s answers as another server than stream %s's recorded member %s", who, p.stream, m.Name)
		}
		if varz.Version == "" || varz.Start.IsZero() {
			return unknownf(stepSourceClosure, nil, "%s's /varz answers no version or no start", who)
		}
		incarnation, err := p.host.incarnation(ctx, m.Pod)
		if err != nil {
			return hostUnknown(stepSourceClosure, err, "%s's incarnation", who)
		}
		p.members[i] = closureReading{Pod: m.Pod, Varz: varz, Incarnation: incarnation}
	}
	return nil
}

// boundary reads every member's meta committed index and answers the greatest. Where the meta
// leader that committed the removal before the hub answered it is a member, as on the clustered
// hub, whose three servers each hold every three-copy stream, the greatest is at or past the
// removal; elsewhere each member's /jsz (runsUnsourced) is what shows the removal installed. An
// applied index read alongside it is no boundary: nats-server answers an update before its applied
// index moves past it.
func (p *closureProof) boundary(ctx context.Context) (uint64, error) {
	var boundary uint64
	for i := range p.members {
		meta, err := p.readMeta(ctx, i)
		if err != nil {
			return 0, err
		}
		p.members[i].MetaCommitted, p.members[i].Meta = meta.Committed, membershipOf(meta)
		boundary = max(boundary, meta.Committed)
	}
	if boundary == 0 {
		return 0, unknownf(stepSourceClosure, nil, "no member of stream %s's group answers a meta committed index", p.stream)
	}
	return boundary, nil
}

// installed requires, on every member in turn, its meta group applied through boundary, its meta
// layer out of recovery and current, the destination run with no source in the recorded group, and
// that group's members the recorded ones; then the members' agreement on the group's nodes. The
// order matters: an applied index read while the meta layer still recovers can count an update it
// has only staged, and the health read after it shows that recovery, which installs what it staged
// before it ends, had ended, so the /jsz read after both shows what the member runs.
func (p *closureProof) installed(ctx context.Context, boundary uint64) error {
	for i := range p.members {
		monitor, who := p.member(i)
		meta, err := p.readMeta(ctx, i)
		if err != nil {
			return err
		}
		if err := p.sameMeta(i, meta, p.members[i].MetaCommitted, 0); err != nil {
			return err
		}
		if meta.Applied < boundary {
			return refusef(stepSourceClosure, "%s's meta group applied through %d, short of %d, the greatest meta committed index the members of stream %s's group answered after the removal", who, meta.Applied, boundary, p.stream)
		}
		p.members[i].MetaApplied = meta.Applied
		var health Healthz
		if err := monitor.Get(ctx, closureHealthRead, &health); err != nil {
			return unknownf(stepSourceClosure, err, "%s's %s, which shows its meta layer out of recovery", who, closureHealthRead)
		}
		if health.Status != "ok" {
			return refusef(stepSourceClosure, "%s's %s answers %q (%s): its meta layer is not shown out of recovery", who, closureHealthRead, health.Status, health.Error)
		}
		if err := p.runsUnsourced(ctx, i); err != nil {
			return err
		}
		group, err := p.readGroup(ctx, i)
		if err != nil {
			return err
		}
		if err := p.recordedGroup(i, group); err != nil {
			return err
		}
		p.members[i].Stream = membershipOf(group)
	}
	return p.nodesAgree()
}

// runsUnsourced requires member i's /jsz, answered as the member's own server, to show the
// destination with no source in the configuration the member runs, in the recorded group.
func (p *closureProof) runsUnsourced(ctx context.Context, i int) error {
	monitor, who := p.member(i)
	var jsz Jsz
	if err := monitor.Get(ctx, closureJszRead, &jsz); err != nil {
		return unknownf(stepSourceClosure, err, "%s's %s", who, closureJszRead)
	}
	if jsz.ServerID != p.members[i].Varz.ServerID {
		return unknownf(stepSourceClosure, nil, "%s's /jsz answered as server %s", who, jsz.ServerID)
	}
	stream, found := jszStream(jsz, closureAccount, p.stream)
	switch {
	case !found:
		return refusef(stepSourceClosure, "%s holds no copy of stream %s in account %s", who, p.stream, closureAccount)
	case stream.Config == nil:
		return unknownf(stepSourceClosure, nil, "%s's /jsz answers stream %s with no configuration", who, p.stream)
	case len(stream.Config.Sources) > 0:
		names := make([]string, len(stream.Config.Sources))
		for j, source := range stream.Config.Sources {
			names[j] = source.Name
		}
		return refusef(stepSourceClosure, "%s still runs stream %s with sources %s", who, p.stream, strings.Join(names, ", "))
	case stream.RaftGroup != p.destination.Group:
		return refusef(stepSourceClosure, "%s runs stream %s in Raft group %q, not the recorded group %q", who, p.stream, stream.RaftGroup, p.destination.Group)
	}
	return nil
}

// jszStream is stream name of account in jsz, and whether jsz holds it.
func jszStream(jsz Jsz, account, name string) (JszStream, bool) {
	for _, a := range jsz.Accounts {
		if a.Name != account {
			continue
		}
		for _, s := range a.Streams {
			if s.Name == name {
				return s, true
			}
		}
	}
	return JszStream{}, false
}

// readMeta reads member i's meta group.
func (p *closureProof) readMeta(ctx context.Context, i int) (RaftzGroup, error) {
	monitor, who := p.member(i)
	var raftz Raftz
	if err := monitor.Get(ctx, closureMetaRead, &raftz); err != nil {
		return RaftzGroup{}, unknownf(stepSourceClosure, err, "%s's %s", who, closureMetaRead)
	}
	meta, ok := metaGroup(raftz)
	if !ok || meta.ID == "" {
		return RaftzGroup{}, unknownf(stepSourceClosure, nil, "%s's %s answers no meta group with a node id", who, closureMetaRead)
	}
	return meta, nil
}

// readGroup reads member i's view of the destination's recorded group.
func (p *closureProof) readGroup(ctx context.Context, i int) (RaftzGroup, error) {
	monitor, who := p.member(i)
	read := "/raftz?acc=%24G&group=" + url.QueryEscape(p.destination.Group)
	var raftz Raftz
	if err := monitor.Get(ctx, read, &raftz); err != nil {
		return RaftzGroup{}, unknownf(stepSourceClosure, err, "%s's %s", who, read)
	}
	group, ok := raftz[closureAccount][p.destination.Group]
	if !ok || group.ID == "" {
		return RaftzGroup{}, unknownf(stepSourceClosure, nil, "%s's %s answers no group %s with a node id in account %s", who, read, p.destination.Group, closureAccount)
	}
	return group, nil
}

// sameMeta requires meta, a later reading of member i's meta group, to keep the history of the
// first: the same node and peers, and committed and applied indexes no lower than committed and
// applied, the earlier readings'. An index that went back is a log another history replaced.
func (p *closureProof) sameMeta(i int, meta RaftzGroup, committed, applied uint64) error {
	_, who := p.member(i)
	first, now := p.members[i].Meta, membershipOf(meta)
	if !now.equal(first) {
		return refusef(stepSourceClosure, "%s's meta group changed during the proof: %s, then %s", who, first, now)
	}
	if meta.Committed < committed || meta.Applied < applied {
		return refusef(stepSourceClosure, "%s's meta group went back during the proof: committed %d and applied %d, after %d and %d", who, meta.Committed, meta.Applied, committed, applied)
	}
	return nil
}

// recordedGroup requires member i's view of the destination's group to hold exactly the recorded
// members, the server itself and its peers, with no membership change pending.
func (p *closureProof) recordedGroup(i int, group RaftzGroup) error {
	_, who := p.member(i)
	members := []string{p.members[i].Varz.ServerName}
	for _, peer := range group.Peers {
		members = append(members, peer.Name)
	}
	slices.Sort(members)
	if recorded := p.destination.names(); !slices.Equal(members, recorded) {
		return refusef(stepSourceClosure, "%s answers stream %s's group %s with members %s, not the recorded %s", who, p.stream, p.destination.Group, strings.Join(members, ", "), strings.Join(recorded, ", "))
	}
	for _, id := range slices.Sorted(maps.Keys(group.Peers)) {
		if peer := group.Peers[id]; !peer.Known {
			return refusef(stepSourceClosure, "%s's group %s holds a pending membership change of %s (node %s)", who, p.destination.Group, peer.Name, id)
		}
	}
	return nil
}

// nodesAgree requires the members to agree which server each node of the destination's group is:
// each node one server name, and each name one node, across every member's own node and peers.
func (p *closureProof) nodesAgree() error {
	byNode, byName := map[string]string{}, map[string]string{}
	pair := func(node, name string) error {
		if other, ok := byNode[node]; ok && other != name {
			return refusef(stepSourceClosure, "the members of stream %s's group %s name node %s both server %s and server %s", p.stream, p.destination.Group, node, other, name)
		}
		if other, ok := byName[name]; ok && other != node {
			return refusef(stepSourceClosure, "the members of stream %s's group %s name server %s both node %s and node %s", p.stream, p.destination.Group, name, other, node)
		}
		byNode[node], byName[name] = name, node
		return nil
	}
	for _, m := range p.members {
		if err := pair(m.Stream.Node, m.Varz.ServerName); err != nil {
			return err
		}
		for _, id := range slices.Sorted(maps.Keys(m.Stream.Peers)) {
			if err := pair(id, m.Stream.Peers[id].Name); err != nil {
				return err
			}
		}
	}
	return nil
}

// queues requires every member's one unfiltered /ipqueuesz?all=true answer to hold no queue named
// source, and to hold each queue of own, the evidence that the answer covers the stream.
func (p *closureProof) queues(ctx context.Context, own []string, source string) error {
	for i := range p.members {
		monitor, who := p.member(i)
		var queues IPQueuez
		if err := monitor.Get(ctx, closureQueuesRead, &queues); err != nil {
			return unknownf(stepSourceClosure, err, "%s's %s, so no absence of stream %s's source queue is shown", who, closureQueuesRead, p.stream)
		}
		if _, held := queues[source]; held {
			return refusef(stepSourceClosure, "%s still holds stream %s's source queue %q", who, p.stream, source)
		}
		for _, name := range own {
			if _, held := queues[name]; !held {
				return unknownf(stepSourceClosure, nil, "%s's %s holds no queue %q of stream %s's own: an answer that does not cover the stream shows no absence of its source queue", who, closureQueuesRead, name, p.stream)
			}
		}
	}
	return nil
}

// close is the last reading of every member, which must find the first reading's group, history,
// process and incarnation: the destination's group with the same node and peers, the meta group
// with the same node and peers and indexes no lower, /varz with the same server_id, server_name,
// version and start, and the same incarnation.
func (p *closureProof) close(ctx context.Context) error {
	for i, m := range p.members {
		monitor, who := p.member(i)
		group, err := p.readGroup(ctx, i)
		if err != nil {
			return err
		}
		if now := membershipOf(group); !now.equal(m.Stream) {
			return refusef(stepSourceClosure, "%s's view of stream %s's group %s changed during the proof: %s, then %s", who, p.stream, p.destination.Group, m.Stream, now)
		}
		meta, err := p.readMeta(ctx, i)
		if err != nil {
			return err
		}
		if err := p.sameMeta(i, meta, m.MetaCommitted, m.MetaApplied); err != nil {
			return err
		}
		var varz Varz
		if err := monitor.Get(ctx, "/varz", &varz); err != nil {
			return unknownf(stepSourceClosure, err, "%s's closing /varz", who)
		}
		if changed := processChange(m.Varz, varz); changed != "" {
			return refusef(stepSourceClosure, "%s changed process during the proof: %s", who, changed)
		}
		incarnation, err := p.host.incarnation(ctx, m.Pod)
		if err != nil {
			return hostUnknown(stepSourceClosure, err, "%s's closing incarnation", who)
		}
		if incarnation != m.Incarnation {
			return refusef(stepSourceClosure, "%s's incarnation changed during the proof: %+v, then %+v", who, m.Incarnation, incarnation)
		}
	}
	return nil
}

// processChange names each of server_id, server_name, version and start that differs between
// before and after, two /varz of one member, or "" when none does.
func processChange(before, after Varz) string {
	var changed []string
	for _, field := range []struct{ name, before, after string }{
		{"server_id", before.ServerID, after.ServerID},
		{"server_name", before.ServerName, after.ServerName},
		{"version", before.Version, after.Version},
	} {
		if field.after != field.before {
			changed = append(changed, fmt.Sprintf("%s %s, then %s", field.name, field.before, field.after))
		}
	}
	if !after.Start.Equal(before.Start) {
		changed = append(changed, fmt.Sprintf("start %s, then %s", before.Start.Format(time.RFC3339Nano), after.Start.Format(time.RFC3339Nano)))
	}
	return strings.Join(changed, "; ")
}
