package core_test

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/verify"
	"github.com/sjawhar/envoy/topology"
)

var layoutSteps = []natslayout.Step{natslayout.StepSession}

func declaredStep(t *testing.T, step natslayout.Step, in natslayout.Inputs) natslayout.Layout {
	t.Helper()
	l, err := natslayout.Declared(step, in)
	require.NoError(t, err, "natslayout.Declared(%q)", step)
	return l
}

func productionInputs(t *testing.T, edgeMachines []string) natslayout.Inputs {
	t.Helper()
	in, err := natslayout.TopologyInputs(edgeMachines)
	require.NoError(t, err)
	return in
}

type grantSnapshot struct {
	Stacks []snapshotStack `json:"stacks"`
}

type snapshotStack struct {
	Type        string            `json:"type"`
	Unread      string            `json:"unread"`
	Users       []snapshotUser    `json:"users"`
	Listener    *snapshotUser     `json:"listener"`
	SessionUser *snapshotUser     `json:"sessionUser"`
	AuthConf    string            `json:"authConf"`
	Callout     *snapshotServices `json:"callout"`
}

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

type snapshotServices struct {
	Services   []string `json:"services"`
	ClickHouse bool     `json:"clickhouse"`
}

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

type snapshotInput struct {
	label, nkey, machineID string
	kind                   core.UserKind
	webhook                bool
	explicit               *core.Permissions
}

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

func (in snapshotInput) grant() (core.Permissions, bool) {
	if in.explicit != nil {
		return *in.explicit, true
	}
	return core.KindGrant(in.kind, in.machineID, in.webhook)
}

type snapshotFault string

const (
	snapshotUnread             snapshotFault = "unread"
	snapshotUnparsed           snapshotFault = "unparsed"
	snapshotUnknownNKey        snapshotFault = "unknown-nkey"
	snapshotAdmitsRequired     snapshotFault = "admits-required"
	snapshotAdmitsRoleLeaseKey snapshotFault = "admits-role-lease-key"
)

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

const stepEdgeMachine = "example-edge"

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

func contextInputs() natslayout.Inputs {
	return natslayout.Inputs{
		EdgeMachines:          []string{stepEdgeMachine},
		ContextSourceServices: []natslayout.ContextService{contextInfoRow, contextResetRow, contextFlowFirstRow, contextFlowSecondRow},
		ContextSourceStreams:  []natslayout.ContextStream{contextStreamRow},
	}
}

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

func catchupStoreStreams() []string {
	return append([]string{native.MailboxStream, bus.Stream, topology.CatchupRequestsStream}, catchupBuckets...)
}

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

func layoutStreamImport(t *testing.T, l *natslayout.Layout, to, from, subject string, local natslayout.Local) {
	t.Helper()
	exporter := layoutAccount(t, l, from)
	exporter.StreamExports = append(exporter.StreamExports, natslayout.StreamExport{Subject: subject, To: []string{to}})
	importer := layoutAccount(t, l, to)
	importer.StreamImports = append(importer.StreamImports, natslayout.StreamImport{Subject: subject, From: from, Local: local})
}

func layoutServiceImport(t *testing.T, l *natslayout.Layout, to, from, subject, alias string) {
	t.Helper()
	exporter := layoutAccount(t, l, from)
	if i := slices.IndexFunc(exporter.ServiceExports, func(e natslayout.ServiceExport) bool { return e.Subject == subject }); i >= 0 {
		exporter.ServiceExports[i].To = append(exporter.ServiceExports[i].To, to)
	} else {
		exporter.ServiceExports = append(exporter.ServiceExports, natslayout.ServiceExport{Subject: subject, To: []string{to}})
	}
	importer := layoutAccount(t, l, to)
	importer.ServiceImports = append(importer.ServiceImports, natslayout.ServiceImport{Subject: subject, From: from, Alias: alias})
}

// withoutJetStream is text with the line jetstream: enabled taken out of account's entry.
func withoutJetStream(t *testing.T, text, account string) string {
	t.Helper()
	const line = "    jetstream: enabled\n"
	name := account
	if account == natslayout.GlobalAccount {
		name = strconv.Quote(account)
	}
	entry := "\n  " + name + " {\n" + line
	require.Equal(t, 1, strings.Count(text, entry), "%s's entry opens with the line", account)
	return strings.Replace(text, entry, strings.TrimSuffix(entry, line), 1)
}

func deliveryInputsOf(l natslayout.Layout) core.DeliveryInputs {
	return core.DeliveryInputsOf(verify.InputFor(l, nil))
}

func requireDeliveryFault(t *testing.T, err error, rule verify.Rule, clause, account, subject string) {
	t.Helper()
	require.Error(t, err, "the render's check passed")
	var joined interface{ Unwrap() []error }
	require.True(t, errors.As(err, &joined), "the render's check returned %T, which joins no refusals: %v", err, err)
	var faults []core.DeliveryFault
	for _, member := range joined.Unwrap() {
		var fault core.DeliveryFault
		if errors.As(member, &fault) {
			faults = append(faults, fault)
		}
	}
	i := slices.IndexFunc(faults, func(f core.DeliveryFault) bool {
		return f.Clause == clause && f.Refusal.Rule == rule && f.Refusal.Account == account && f.Refusal.Subject == subject
	})
	require.GreaterOrEqual(t, i, 0, "no %s refusal of clause %s on %s in %s among %+v", rule, clause, subject, account, faults)
	var refusal verify.Refusal
	require.True(t, errors.As(faults[i], &refusal), "%v unwraps to no verify.Refusal", faults[i])
	require.Equal(t, faults[i].Refusal, refusal)
}
