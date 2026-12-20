package core_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/conf"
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

// confNKeys are the nkeys of every user authConf's authorization block and accounts list.
func confNKeys(authConf string) ([]string, error) {
	parsed, err := conf.Parse(authConf)
	if err != nil {
		return nil, err
	}
	var keys []string
	collect := func(block any) {
		fields, _ := block.(map[string]any)
		users, _ := fields["users"].([]any)
		for _, u := range users {
			if user, ok := u.(map[string]any); ok {
				if key, ok := user["nkey"].(string); ok {
					keys = append(keys, key)
				}
			}
		}
	}
	collect(parsed["authorization"])
	accounts, _ := parsed["accounts"].(map[string]any)
	for _, account := range accounts {
		collect(account)
	}
	return keys, nil
}

// compareSnapshotStack is the static comparison of the stack at index: each refusal of it, and each
// report, naming identities by kind and index alone, never by name. A stack left unread is refused.
// Every nkey of its auth.conf must be one of its users', the callout's service user among them, its
// listener's or its session user's; and every static user core.ConfUsers reads in its auth.conf,
// rendered or written by hand, must admit none of the four subjects every static user is refused
// (core.AdmittedRequiredDenySubjects, whose whole answer it judges). A static user that admits a
// role-lease key (natsgrant.RoleLeaseKeys, by core.AdmittedSubjects' rule) is reported, by stack,
// user index and key, and refused not.
func compareSnapshotStack(index int, stack snapshotStack) (refusals, reports []string) {
	if stack.Unread != "" {
		return []string{fmt.Sprintf("stacks[%d] (%s) is unread: %s", index, stack.Type, stack.Unread)}, nil
	}
	known := map[string]string{}
	for i, u := range stack.Users {
		kind, _, _ := u.kindOf()
		known[u.NKey] = fmt.Sprintf("users[%d] (%s)", i, kind)
	}
	if stack.Listener != nil {
		known[stack.Listener.NKey] = "listener"
	}
	if stack.SessionUser != nil {
		known[stack.SessionUser.NKey] = "sessionUser"
	}
	keys, err := confNKeys(stack.AuthConf)
	if err != nil {
		return []string{fmt.Sprintf("stacks[%d]: authConf: %v", index, err)}, nil
	}
	for k, key := range keys {
		if _, ok := known[key]; !ok {
			refusals = append(refusals, fmt.Sprintf("stacks[%d]: the auth.conf's user %d is no user, listener, session user or callout service user of the stack", index, k))
		}
	}
	users, err := core.ConfUsers([]byte(stack.AuthConf))
	if err != nil {
		return []string{fmt.Sprintf("stacks[%d]: authConf: %v", index, err)}, nil
	}
	for k, u := range users {
		if admitted := core.AdmittedRequiredDenySubjects(u.Publish); len(admitted) > 0 {
			refusals = append(refusals, fmt.Sprintf("stacks[%d]: the auth.conf's static user %d admits %s", index, k, strings.Join(admitted, ", ")))
		}
		if admitted := core.AdmittedSubjects(u.Publish, natsgrant.RoleLeaseKeys()); len(admitted) > 0 {
			reports = append(reports, fmt.Sprintf("stacks[%d]: the auth.conf's static user %d admits the role-lease key %s", index, k, strings.Join(admitted, ", ")))
		}
	}
	return refusals, reports
}
