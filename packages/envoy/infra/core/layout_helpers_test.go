package core_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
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
// services, as the tester takes it (TestTheBarrierDenyHoldsOnASnapshot): when it was taken, and
// each stack by its index.
type grantSnapshot struct {
	TakenAt string          `json:"takenAt"`
	Stacks  []snapshotStack `json:"stacks"`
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

// grant is the grant this merge's head renders for in, which judgeSnapshotStack starts its server
// with: its explicit permissions, else its kind's builder's (core.KindGrant); false for a kind with
// no builder.
func (in snapshotInput) grant() (core.Permissions, bool) {
	if in.explicit != nil {
		return *in.explicit, true
	}
	return core.KindGrant(in.kind, in.machineID, in.webhook)
}

// compareSnapshotStack is the static comparison of the stack at index: each refusal of it, and each
// report, naming identities by stack and index alone, never by name. A stack left unread is
// refused. Each auth.conf entry with an nkey must be rendered from an input of the stack: a user,
// the callout's service user among them, its listener or its session user. No entry may admit one
// of the four subjects every static user is refused (core.AdmittedRequiredDenySubjects, whose whole
// answer it judges). An entry is judged as deployed, but a builder-key user's, the listener's and
// the session user's, which are judged as this merge's head renders them (snapshotInput.grant):
// their deployed entries admit the barriers until a release carrying this merge is pinned. Each
// deployed entry that admits a role-lease key (natsgrant.RoleLeaseKeys, by core.AdmittedSubjects'
// rule) is reported, by stack, user index and key, and refused not.
func compareSnapshotStack(index int, stack snapshotStack) (refusals, reports []string) {
	if stack.Unread != "" {
		return []string{fmt.Sprintf("stacks[%d] (%s) is unread: %s", index, stack.Type, stack.Unread)}, nil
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
		return []string{fmt.Sprintf("stacks[%d]: authConf: %v", index, err)}, nil
	}
	for k, u := range users {
		if u.NKey != "" && !known[u.NKey] {
			refusals = append(refusals, fmt.Sprintf("stacks[%d]: the auth.conf's user %d is no user, listener, session user or callout service user of the stack", index, k))
		}
		publish := u.Publish
		if rendered, ok := head[u.NKey]; ok {
			publish = rendered
		}
		if admitted := core.AdmittedRequiredDenySubjects(publish); len(admitted) > 0 {
			refusals = append(refusals, fmt.Sprintf("stacks[%d]: the auth.conf's static user %d admits %s", index, k, strings.Join(admitted, ", ")))
		}
		if admitted := core.AdmittedSubjects(u.Publish, natsgrant.RoleLeaseKeys()); len(admitted) > 0 {
			reports = append(reports, fmt.Sprintf("stacks[%d]: the auth.conf's static user %d admits the role-lease key %s", index, k, strings.Join(admitted, ", ")))
		}
	}
	return refusals, reports
}
