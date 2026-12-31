package rendering

import (
	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/natslayout"
)

// AuthorizationArgs is the named authorization input accepted by aws:NatsService.
type AuthorizationArgs struct {
	Users                     []UserArgs              `pulumi:"users" json:"users"`
	NoAuthUser                string                  `pulumi:"noAuthUser,optional" json:"noAuthUser"`
	Callout                   *nats.AuthCalloutArgs   `pulumi:"callout,optional" json:"callout"`
	PrivateProjects           bool                    `pulumi:"privateProjects,optional" json:"privateProjects"`
	PrivateProjectsDaemon     string                  `pulumi:"privateProjectsDaemon,optional" json:"privateProjectsDaemon"`
	ProtectedConsumers        *ProtectedConsumersArgs `pulumi:"protectedConsumers,optional" json:"protectedConsumers"`
	StreamsOperatorMade       bool                    `pulumi:"streamsOperatorMade,optional" json:"streamsOperatorMade"`
	AccountLayout             string                  `pulumi:"accountLayout,optional" json:"accountLayout"`
	AccountLayoutEdgeMachines []string                `pulumi:"accountLayoutEdgeMachines,optional" json:"accountLayoutEdgeMachines"`
	HeldRender                bool                    `pulumi:"heldRender,optional" json:"heldRender"`
	StaticPublishDeny         []string                `pulumi:"staticPublishDeny,optional" json:"staticPublishDeny"`
	LoginLevel                *int                    `pulumi:"loginLevel,optional" json:"loginLevel"`
}

func (a *AuthorizationArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "Authorization") }

// UserArgs selects a topology grant or supplies explicit NATS rules for compatibility.
type UserArgs struct {
	Name              string          `pulumi:"name" json:"name"`
	NKey              string          `pulumi:"nkey,optional" json:"nkey"`
	Publish           *nats.RulesArgs `pulumi:"publish,optional" json:"publish"`
	Subscribe         *nats.RulesArgs `pulumi:"subscribe,optional" json:"subscribe"`
	HasSeed           bool            `pulumi:"hasSeed,optional" json:"hasSeed"`
	MachineID         *string         `pulumi:"machineId,optional" json:"machineId"`
	ListenerMachineID *string         `pulumi:"listenerMachineId,optional" json:"listenerMachineId"`
	DispatchMachineID *string         `pulumi:"dispatchMachineId,optional" json:"dispatchMachineId"`
	Daemon            bool            `pulumi:"daemon,optional" json:"daemon"`
	ClickHouse        bool            `pulumi:"clickHouse,optional" json:"clickHouse"`
	GitHubWebhook     bool            `pulumi:"githubWebhook,optional" json:"githubWebhook"`
}

func (u *UserArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "User") }

// ProtectedConsumersArgs names project consumers and listener durables to protect.
type ProtectedConsumersArgs struct {
	Projects           []string `pulumi:"projects" json:"projects"`
	ListenerMachineIDs []string `pulumi:"listenerMachineIds" json:"listenerMachineIds"`
}

func (p *ProtectedConsumersArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "ProtectedConsumers")
}

// Core prepares authorization identically for the ECS component and the operator renderer.
func (a *AuthorizationArgs) Core() (*core.Authorization, error) {
	if a == nil {
		return nil, nil
	}
	users := make([]core.HubUser, len(a.Users))
	for i, user := range a.Users {
		users[i] = core.HubUser{
			User: core.User{
				Name: user.Name, NKey: user.NKey, Publish: user.Publish.Core(), Subscribe: user.Subscribe.Core(),
				HasSeed: user.HasSeed, ClickHouse: user.ClickHouse,
			},
			MachineID: user.MachineID, ListenerMachineID: user.ListenerMachineID, DispatchMachineID: user.DispatchMachineID,
			Daemon: user.Daemon, GitHubWebhook: user.GitHubWebhook,
		}
	}
	args := core.HubAuthorization{
		Users: users, Callout: a.Callout.Core(), NoAuthUser: a.NoAuthUser, PrivateProjects: a.PrivateProjects,
		StaticPublishDeny: a.StaticPublishDeny, AllowPendingUsers: true,
	}
	if protected := a.ProtectedConsumers; protected != nil {
		args.ProtectedConsumers = &core.HubUserInventory{Projects: protected.Projects, ListenerMachineIDs: protected.ListenerMachineIDs}
	}
	auth, err := args.Build()
	if err != nil {
		return nil, core.InputErrorf("authorization", "authorization: %w", err)
	}
	if auth.Layout, err = natslayout.ParseStep(a.AccountLayout); err != nil {
		return nil, core.InputErrorf("authorization", "authorization.accountLayout: %w", err)
	}
	auth.EdgeMachines = a.AccountLayoutEdgeMachines
	auth.Held = a.HeldRender
	auth.LoginLevel = a.LoginLevel
	auth.PrivateProjectsDaemon = a.PrivateProjectsDaemon
	auth.StreamsOperatorMade = a.StreamsOperatorMade
	return &auth, nil
}
