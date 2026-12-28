package core_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// The helpers both the render's tests and the layout's live tests take.

// layoutSteps are the steps a render declares an account layout for.
var layoutSteps = []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment}

// declaredStep is step's declaration with in.
func declaredStep(t *testing.T, step natslayout.Step, in natslayout.Inputs) natslayout.Layout {
	t.Helper()
	l, err := natslayout.Declared(step, in)
	require.NoError(t, err, "natslayout.Declared(%q)", step)
	return l
}

// productionInputs are the declaration's inputs a hub's render takes for its edge machines.
func productionInputs(t *testing.T, edgeMachines []string) natslayout.Inputs {
	t.Helper()
	in, err := natslayout.TopologyInputs(edgeMachines)
	require.NoError(t, err)
	return in
}

// grantSnapshot is a read-only snapshot of every applied hub stack's static users and deployed
// services, as the tester takes it (TestTheBarrierDenyHoldsOnASnapshot): each stack by its index.
type grantSnapshot struct {
	Stacks []snapshotStack `json:"stacks"`
}

// snapshotStack is one applied hub stack: its component type; why it could not be read, "" for a
// stack read whole; its hub's users as gcp:NatsUser inputs, its own listener and session user; its
// deployed auth.conf verbatim; and the callout's services as BROKER_NATS_SERVICES lists them, its
// entries' account parts dropped, nil with no auth_callout.
type snapshotStack struct {
	Type        string            `json:"type"`
	Unread      string            `json:"unread"`
	Users       []snapshotUser    `json:"users"`
	Listener    *snapshotUser     `json:"listener"`
	SessionUser *snapshotUser     `json:"sessionUser"`
	AuthConf    string            `json:"authConf"`
	Callout     *snapshotServices `json:"callout"`
}

// snapshotUser is one gcp:NatsUser input: its name and key, and the one builder input it names,
// or its explicit permissions, which mark a hand-written user.
type snapshotUser struct {
	Name              string `json:"name"`
	NKey              string `json:"nkey"`
	MachineID         string `json:"machineId,omitempty"`
	ListenerMachineID string `json:"listenerMachineId,omitempty"`
	DispatchMachineID string `json:"dispatchMachineId,omitempty"`
	Daemon            bool   `json:"daemon,omitempty"`
	ClickHouse        bool   `json:"clickHouse,omitempty"`
	GitHubWebhook     bool   `json:"githubWebhook,omitempty"`
	Permissions       *struct {
		Publish   core.Rules `json:"publish"`
		Subscribe core.Rules `json:"subscribe"`
	} `json:"permissions,omitempty"`
}

// snapshotServices are the callout's services, each <kind>/<machine id or ->/<scope>, and whether
// ClickHouse's reader is admitted.
type snapshotServices struct {
	Services   []string `json:"services"`
	ClickHouse bool     `json:"clickhouse"`
}

// kindOf is u's core.UserKind and the machine id its builder takes: the builder input it names,
// KindPermissions for explicit permissions, false for a user that names neither.
func (u snapshotUser) kindOf() (core.UserKind, string, bool) {
	for _, input := range []struct {
		name, id string
		set      bool
	}{
		{"machineId", u.MachineID, u.MachineID != ""},
		{"listenerMachineId", u.ListenerMachineID, u.ListenerMachineID != ""},
		{"dispatchMachineId", u.DispatchMachineID, u.DispatchMachineID != ""},
		{"daemon", "", u.Daemon},
		{"clickHouse", "", u.ClickHouse},
		{"permissions", "", u.Permissions != nil},
	} {
		if input.set {
			kind, ok := core.UserKindOfInput(input.name)
			return kind, input.id, ok
		}
	}
	return "", "", false
}

// snapshotInput is one input of a stack the harness renders: a user, the stack's listener or its
// session user, under the label the harness's server names it by, with its deployed nkey, the kind
// and machine id its builder takes ("" for a user that names no kind), and its explicit
// permissions, nil for a builder-key user.
type snapshotInput struct {
	label, nkey, machineID string
	kind                   core.UserKind
	webhook                bool
	explicit               *core.Permissions
}

// inputs are stack's users, then its listener and its session user.
func (stack snapshotStack) inputs() []snapshotInput {
	var inputs []snapshotInput
	for i, u := range stack.Users {
		kind, machineID, _ := u.kindOf()
		in := snapshotInput{label: fmt.Sprintf("snapshot-user-%d", i), nkey: u.NKey, machineID: machineID, kind: kind, webhook: u.GitHubWebhook}
		if u.Permissions != nil {
			in.explicit = &core.Permissions{Publish: u.Permissions.Publish, Subscribe: u.Permissions.Subscribe}
		}
		inputs = append(inputs, in)
	}
	if stack.Listener != nil {
		inputs = append(inputs, snapshotInput{label: "snapshot-listener", nkey: stack.Listener.NKey, machineID: "snapshot-listener", kind: core.KindListener})
	}
	if stack.SessionUser != nil {
		inputs = append(inputs, snapshotInput{label: "snapshot-sessions", nkey: stack.SessionUser.NKey, kind: core.KindSession})
	}
	return inputs
}

// grant is the grant this tree renders for in, which judgeSnapshotStack starts its server
// with: its explicit permissions, else its kind's builder's (core.KindGrant); false for a kind with
// no builder.
func (in snapshotInput) grant() (core.Permissions, bool) {
	if in.explicit != nil {
		return *in.explicit, true
	}
	return core.KindGrant(in.kind, in.machineID, in.webhook)
}

// snapshotFault is what a snapshotFinding found.
type snapshotFault string

const (
	// snapshotUnread is a stack left unread.
	snapshotUnread snapshotFault = "unread"
	// snapshotUnparsed is a stack whose auth.conf does not parse.
	snapshotUnparsed snapshotFault = "unparsed"
	// snapshotUnknownNKey is an auth.conf entry whose nkey no input of the stack names.
	snapshotUnknownNKey snapshotFault = "unknown-nkey"
	// snapshotAdmitsRequired is an auth.conf entry that admits a subject every static user is
	// refused.
	snapshotAdmitsRequired snapshotFault = "admits-required"
	// snapshotAdmitsRoleLeaseKey is an auth.conf entry that admits a role-lease key.
	snapshotAdmitsRoleLeaseKey snapshotFault = "admits-role-lease-key"
)

// snapshotFinding is one finding of compareSnapshotStack: the stack's index and what it found;
// for an auth.conf entry, the entry's index and, for an entry that admits a subject, each subject
// it admits; for an unread stack, its type and why; for an auth.conf that does not parse, the
// parse error as Reason. It names an identity by stack and index alone, never by name, and String
// is the line TestTheBarrierDenyHoldsOnASnapshot prints.
type snapshotFinding struct {
	Stack        int
	Fault        snapshotFault
	Entry        int
	Subjects     []string
	Type, Reason string
}

func (f snapshotFinding) String() string {
	switch f.Fault {
	case snapshotUnread:
		return fmt.Sprintf("stacks[%d] (%s) is unread: %s", f.Stack, f.Type, f.Reason)
	case snapshotUnparsed:
		return fmt.Sprintf("stacks[%d]: authConf: %s", f.Stack, f.Reason)
	case snapshotUnknownNKey:
		return fmt.Sprintf("stacks[%d]: the auth.conf's user %d is no user, listener, session user or callout service user of the stack", f.Stack, f.Entry)
	case snapshotAdmitsRequired:
		return fmt.Sprintf("stacks[%d]: the auth.conf's static user %d admits %s", f.Stack, f.Entry, strings.Join(f.Subjects, ", "))
	}
	return fmt.Sprintf("stacks[%d]: the auth.conf's static user %d admits the role-lease key %s", f.Stack, f.Entry, strings.Join(f.Subjects, ", "))
}

// compareSnapshotStack is the static comparison of the stack at index: each refusal of it, and each
// report, naming identities by stack and index alone, never by name. A stack left unread is
// refused. Each auth.conf entry with an nkey must be rendered from an input of the stack: a user,
// the callout's service user among them, its listener or its session user. No entry may admit one
// of the four subjects every static user is refused (core.AdmittedRequiredDenySubjects, whose whole
// answer it judges). An entry is judged as deployed, but a builder-key user's, the listener's and
// the session user's, which are judged as this tree renders them (snapshotInput.grant), since their
// deployed entries come from the builders of the release the stack pins. Each deployed entry that
// admits a role-lease key (natsgrant.RoleLeaseKeys, by core.AdmittedSubjects' rule) is reported, by
// stack, user index and key, and refused not.
func compareSnapshotStack(index int, stack snapshotStack) (refusals, reports []snapshotFinding) {
	if stack.Unread != "" {
		return []snapshotFinding{{Stack: index, Fault: snapshotUnread, Type: stack.Type, Reason: stack.Unread}}, nil
	}
	known := map[string]bool{}
	head := map[string]*core.Rules{}
	for _, in := range stack.inputs() {
		known[in.nkey] = true
		if in.explicit != nil {
			continue
		}
		if grant, ok := in.grant(); ok {
			head[in.nkey] = &grant.Publish
		}
	}
	users, err := core.ConfUsers([]byte(stack.AuthConf))
	if err != nil {
		return []snapshotFinding{{Stack: index, Fault: snapshotUnparsed, Reason: err.Error()}}, nil
	}
	for k, u := range users {
		if u.NKey != "" && !known[u.NKey] {
			refusals = append(refusals, snapshotFinding{Stack: index, Fault: snapshotUnknownNKey, Entry: k})
		}
		publish := u.Publish
		if rendered, ok := head[u.NKey]; ok {
			publish = rendered
		}
		if admitted := core.AdmittedRequiredDenySubjects(publish); len(admitted) > 0 {
			refusals = append(refusals, snapshotFinding{Stack: index, Fault: snapshotAdmitsRequired, Entry: k, Subjects: admitted})
		}
		if admitted := core.AdmittedSubjects(u.Publish, natsgrant.RoleLeaseKeys()); len(admitted) > 0 {
			reports = append(reports, snapshotFinding{Stack: index, Fault: snapshotAdmitsRoleLeaseKey, Entry: k, Subjects: admitted})
		}
	}
	return refusals, reports
}

// stepEdgeMachine is the edge listener's machine id of defaultRenderInput, whose inbox prefix a
// step's delivery exports name.
const stepEdgeMachine = "example-edge"

// The context source's crossing rows as a fixture, in the shape topology.ContextSourceCrossing's
// rows take: an epoch consumer's info and reset under the envoyctx alias, both flow-control forms
// under their own names, and one source subject.
var (
	contextInfoRow = natslayout.ContextService{
		Subject:  "$JS.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1",
		Local:    "$JS.envoyctx.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1",
		Response: natslayout.Response{Type: topology.ResponseSingleton},
	}
	contextResetRow = natslayout.ContextService{
		Subject:  "$JS.API.CONSUMER.RESET.KV_envoy_context_records.ctx-epoch-1",
		Local:    "$JS.envoyctx.API.CONSUMER.RESET.KV_envoy_context_records.ctx-epoch-1",
		Response: natslayout.Response{Type: topology.ResponseSingleton},
	}
	contextFlowFirstRow  = natslayout.ContextService{Subject: "$JS.FC.KV_envoy_context_records.>", Local: "$JS.FC.KV_envoy_context_records.>", Response: natslayout.Response{Type: topology.ResponseSingleton}}
	contextFlowSecondRow = natslayout.ContextService{Subject: "$JS.FC.*.*.KV_envoy_context_records.>", Local: "$JS.FC.*.*.KV_envoy_context_records.>", Response: natslayout.Response{Type: topology.ResponseSingleton}}
	contextStreamRow     = natslayout.ContextStream{Subject: "envoyctx.deliver.>"}
)

// contextInputs are the containment cut's inputs with the fixture context-source rows and the edge
// listener's machine id.
func contextInputs() natslayout.Inputs {
	return natslayout.Inputs{
		EdgeMachines:          []string{stepEdgeMachine},
		ContextSourceServices: []natslayout.ContextService{contextInfoRow, contextResetRow, contextFlowFirstRow, contextFlowSecondRow},
		ContextSourceStreams:  []natslayout.ContextStream{contextStreamRow},
	}
}

// The fixture of catch-up's storage: a fixture subject of the catch-up requests stream; the filter
// of catch-up's retirement durable; the notification stream's catch-up families, the pair of
// catch-up's records it carries and its dead letters, which no stream of this module captures;
// catch-up's buckets, each by its stream; and its two durables, each with the stream it reads.
const (
	catchupRequestsFixture = "layout.catchup.requests.>"
	catchupRetirements     = "notifications.envoy.retire.*"
)

var (
	catchupFamilies = []string{"notifications.envoy.catchup.visibility", "notifications.envoy.catchup.witness", "notifications.envoy.deadletter.*.*"}
	catchupBuckets  = []string{"KV_" + native.ContextRecordsBucket, "KV_" + native.TransfersBucket, "KV_" + native.PositionsBucket, "KV_" + topology.SenderBudgetBucket}
	catchupDurables = []struct{ name, stream string }{
		{topology.CatchupRequestsDurable, topology.CatchupRequestsStream},
		{topology.CatchupRetirementsDurable, bus.Stream},
	}
)

// catchupStoreStreams are the streams of catch-up's stores but the control store, which only the
// tests that name it reach.
func catchupStoreStreams() []string {
	return append([]string{native.MailboxStream, bus.Stream, topology.CatchupRequestsStream}, catchupBuckets...)
}

// catchupInputs are a hub's production inputs for edgeMachines with catch-up's storage calls as a
// fixture: the stored publishes of the notification stream's catch-up families and of a request,
// an info of each store of catchupStoreStreams, a put and a direct get of each bucket, and an info,
// a pull and the acknowledgements of each durable; with the requests stream's fixture subject and
// the catch-up families as the subjects the notification stream adds.
func catchupInputs(t *testing.T, edgeMachines []string) natslayout.Inputs {
	t.Helper()
	single, streamed := topology.ResponseSingleton, topology.ResponseStream
	in := productionInputs(t, edgeMachines)
	for _, family := range catchupFamilies {
		in.CatchupStorageCalls = append(in.CatchupStorageCalls, natslayout.CatchupStorageCall{Call: family, Target: bus.Stream, Response: single})
	}
	in.CatchupStorageCalls = append(in.CatchupStorageCalls, natslayout.CatchupStorageCall{Call: catchupRequestsFixture, Target: topology.CatchupRequestsStream, Response: single})
	for _, stream := range catchupStoreStreams() {
		in.CatchupStorageCalls = append(in.CatchupStorageCalls, natslayout.CatchupStorageCall{Call: "$JS.API.STREAM.INFO." + stream, Target: stream, Response: single})
		if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
			in.CatchupStorageCalls = append(in.CatchupStorageCalls,
				natslayout.CatchupStorageCall{Call: "$KV." + bucket + ".>", Target: stream, Response: single},
				natslayout.CatchupStorageCall{Call: "$JS.API.DIRECT.GET." + stream + ".$KV." + bucket + ".>", Target: stream, Response: single},
			)
		}
	}
	for _, d := range catchupDurables {
		consumer := d.stream + "." + d.name
		in.CatchupStorageCalls = append(in.CatchupStorageCalls,
			natslayout.CatchupStorageCall{Call: "$JS.API.CONSUMER.INFO." + consumer, Target: d.name, Response: single},
			natslayout.CatchupStorageCall{Call: "$JS.API.CONSUMER.MSG.NEXT." + consumer, Target: d.name, Response: streamed},
			natslayout.CatchupStorageCall{Call: "$JS.ACK." + consumer + ".>", Target: d.name, Response: single},
		)
	}
	in.CatchupStreamSubjects = map[string][]string{
		topology.CatchupRequestsStream: {catchupRequestsFixture},
		bus.Stream:                     slices.Clone(catchupFamilies),
	}
	return in
}

// catchupStream is the stream a catch-up storage row's target is on: the store itself, or a
// durable's stream.
func catchupStream(target string) string {
	if i := slices.IndexFunc(catchupDurables, func(d struct{ name, stream string }) bool { return d.name == target }); i >= 0 {
		return catchupDurables[i].stream
	}
	return target
}

func layoutAccount(t *testing.T, l *natslayout.Layout, name string) *natslayout.Account {
	t.Helper()
	i := slices.IndexFunc(l.Accounts, func(a natslayout.Account) bool { return a.Name == name })
	require.GreaterOrEqual(t, i, 0, "the step declares no account %s", name)
	return &l.Accounts[i]
}

// layoutStreamImport adds to's stream import of subject from from, put where local says, with
// from's export of it to to.
func layoutStreamImport(t *testing.T, l *natslayout.Layout, to, from, subject string, local natslayout.Local) {
	t.Helper()
	exporter := layoutAccount(t, l, from)
	exporter.StreamExports = append(exporter.StreamExports, natslayout.StreamExport{Subject: subject, To: []string{to}})
	importer := layoutAccount(t, l, to)
	importer.StreamImports = append(importer.StreamImports, natslayout.StreamImport{Subject: subject, From: from, Local: local})
}
