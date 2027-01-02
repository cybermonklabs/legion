package rendering

import (
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natslayout"
)

// NatsAuthorization is aws:NatsService's authorization input as plain data, keyed as the schema's
// aws:Authorization type: the operator renderer decodes it from JSON, and the component copies its
// Pulumi input into it. Each key is a named field, never an embedded one, so the renderer's
// re-encoding of a decoded file names every key that the file can hold.
type NatsAuthorization struct {
	Users                     []NatsUser              `json:"users"`
	NoAuthUser                string                  `json:"noAuthUser"`
	Callout                   *core.AuthCallout       `json:"callout"`
	PrivateProjects           bool                    `json:"privateProjects"`
	PrivateProjectsDaemon     string                  `json:"privateProjectsDaemon"`
	ProtectedConsumers        *NatsProtectedConsumers `json:"protectedConsumers"`
	StreamsOperatorMade       bool                    `json:"streamsOperatorMade"`
	AccountLayout             string                  `json:"accountLayout"`
	AccountLayoutEdgeMachines []string                `json:"accountLayoutEdgeMachines"`
	HeldRender                bool                    `json:"heldRender"`
	StaticPublishDeny         []string                `json:"staticPublishDeny"`
	LoginLevel                *int                    `json:"loginLevel"`
	LoginJudge                bool                    `json:"loginJudge"`
}

// NatsUser is one user of NatsAuthorization, keyed as the schema's aws:User type: a topology grant
// to build, or explicit NATS rules.
type NatsUser struct {
	Name              string      `json:"name"`
	NKey              string      `json:"nkey"`
	Publish           *core.Rules `json:"publish"`
	Subscribe         *core.Rules `json:"subscribe"`
	HasSeed           bool        `json:"hasSeed"`
	MachineID         *string     `json:"machineId"`
	ListenerMachineID *string     `json:"listenerMachineId"`
	DispatchMachineID *string     `json:"dispatchMachineId"`
	Daemon            bool        `json:"daemon"`
	ClickHouse        bool        `json:"clickHouse"`
	GitHubWebhook     bool        `json:"githubWebhook"`
}

// NatsProtectedConsumers names the project consumers and listener durables to protect, keyed as
// the schema's aws:ProtectedConsumers type.
type NatsProtectedConsumers struct {
	Projects           []string `json:"projects"`
	ListenerMachineIDs []string `json:"listenerMachineIds"`
}

// awsInputNames spells the aws:Authorization inputs that the shared builder's refusals name.
var awsInputNames = core.HubInputNames{Callout: "callout", UserPublishSubscribe: true, NoListener: true}

// Core builds the hub's authorization: its users through core.HubAuthorization, the builder of the
// Google hubs too, then the settings that only aws:NatsService takes. The component and the
// operator renderer both call it, and neither checks the input itself.
func (a *NatsAuthorization) Core() (*core.Authorization, error) {
	if a == nil {
		return nil, nil
	}
	users := make([]core.HubUser, len(a.Users))
	for i, user := range a.Users {
		users[i] = core.HubUser{
			User: core.User{
				Name: user.Name, NKey: user.NKey, Publish: user.Publish, Subscribe: user.Subscribe,
				HasSeed: user.HasSeed, ClickHouse: user.ClickHouse,
			},
			MachineID: user.MachineID, ListenerMachineID: user.ListenerMachineID, DispatchMachineID: user.DispatchMachineID,
			Daemon: user.Daemon, GitHubWebhook: user.GitHubWebhook,
		}
	}
	args := core.HubAuthorization{
		Users: users, Callout: a.Callout, NoAuthUser: a.NoAuthUser, PrivateProjects: a.PrivateProjects,
		StaticPublishDeny: a.StaticPublishDeny, AllowPendingUsers: true, Names: awsInputNames,
	}
	if protected := a.ProtectedConsumers; protected != nil {
		args.ProtectedConsumers = &core.HubUserInventory{Projects: protected.Projects, ListenerMachineIDs: protected.ListenerMachineIDs}
	}
	auth, err := args.Build()
	if err != nil {
		return nil, core.InputErrorf("authorization", "authorization: %w", err)
	}
	if a.Callout != nil && a.NoAuthUser != "" {
		return nil, core.InputErrorf("authorization", "authorization: noAuthUser beside callout lets in a client that presents no credential, and the auth service never sees it: remove noAuthUser, and give each client that uses it a credential")
	}
	if auth.Layout, err = natslayout.ParseStep(a.AccountLayout); err != nil {
		return nil, core.InputErrorf("authorization", "authorization.accountLayout: %w", err)
	}
	auth.EdgeMachines = a.AccountLayoutEdgeMachines
	auth.Held = a.HeldRender
	auth.LoginLevel = a.LoginLevel
	auth.LoginJudge = a.LoginJudge
	auth.PrivateProjectsDaemon = a.PrivateProjectsDaemon
	auth.StreamsOperatorMade = a.StreamsOperatorMade
	return &auth, nil
}
