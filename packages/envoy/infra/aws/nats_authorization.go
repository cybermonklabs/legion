package aws

import (
	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/cybermonklabs/legion/packages/envoy/infra/aws/rendering"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/nats"
)

// AuthorizationArgs is the named authorization input accepted by aws:NatsService.
type AuthorizationArgs struct {
	Users                     []UserArgs              `pulumi:"users"`
	NoAuthUser                string                  `pulumi:"noAuthUser,optional"`
	Callout                   *nats.AuthCalloutArgs   `pulumi:"callout,optional"`
	PrivateProjects           bool                    `pulumi:"privateProjects,optional"`
	PrivateProjectsDaemon     string                  `pulumi:"privateProjectsDaemon,optional"`
	ProtectedConsumers        *ProtectedConsumersArgs `pulumi:"protectedConsumers,optional"`
	StreamsOperatorMade       bool                    `pulumi:"streamsOperatorMade,optional"`
	AccountLayout             string                  `pulumi:"accountLayout,optional"`
	AccountLayoutEdgeMachines []string                `pulumi:"accountLayoutEdgeMachines,optional"`
	HeldRender                bool                    `pulumi:"heldRender,optional"`
	StaticPublishDeny         []string                `pulumi:"staticPublishDeny,optional"`
	LoginLevel                *int                    `pulumi:"loginLevel,optional"`
	LoginJudge                bool                    `pulumi:"loginJudge,optional"`
}

func (a *AuthorizationArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "Authorization") }

// UserArgs selects a topology grant or supplies explicit NATS rules for compatibility.
type UserArgs struct {
	Name              string          `pulumi:"name"`
	NKey              string          `pulumi:"nkey,optional"`
	Publish           *nats.RulesArgs `pulumi:"publish,optional"`
	Subscribe         *nats.RulesArgs `pulumi:"subscribe,optional"`
	HasSeed           bool            `pulumi:"hasSeed,optional"`
	MachineID         *string         `pulumi:"machineId,optional"`
	ListenerMachineID *string         `pulumi:"listenerMachineId,optional"`
	DispatchMachineID *string         `pulumi:"dispatchMachineId,optional"`
	Daemon            bool            `pulumi:"daemon,optional"`
	ClickHouse        bool            `pulumi:"clickHouse,optional"`
	GitHubWebhook     bool            `pulumi:"githubWebhook,optional"`
}

func (u *UserArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "User") }

// ProtectedConsumersArgs names project consumers and listener durables to protect.
type ProtectedConsumersArgs struct {
	Projects           []string `pulumi:"projects"`
	ListenerMachineIDs []string `pulumi:"listenerMachineIds"`
}

func (p *ProtectedConsumersArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "ProtectedConsumers")
}

// Core builds the authorization through rendering.NatsAuthorization, the input that the operator
// renderer decodes, so the component and the renderer build the same users with the same checks.
func (a *AuthorizationArgs) Core() (*core.Authorization, error) {
	return a.plain().Core()
}

// plain copies the input, field for field, into the plain form that the operator renderer decodes.
func (a *AuthorizationArgs) plain() *rendering.NatsAuthorization {
	if a == nil {
		return nil
	}
	users := make([]rendering.NatsUser, len(a.Users))
	for i, u := range a.Users {
		users[i] = rendering.NatsUser{
			Name: u.Name, NKey: u.NKey, Publish: u.Publish.Core(), Subscribe: u.Subscribe.Core(), HasSeed: u.HasSeed,
			MachineID: u.MachineID, ListenerMachineID: u.ListenerMachineID, DispatchMachineID: u.DispatchMachineID,
			Daemon: u.Daemon, ClickHouse: u.ClickHouse, GitHubWebhook: u.GitHubWebhook,
		}
	}
	var protected *rendering.NatsProtectedConsumers
	if p := a.ProtectedConsumers; p != nil {
		protected = &rendering.NatsProtectedConsumers{Projects: p.Projects, ListenerMachineIDs: p.ListenerMachineIDs}
	}
	return &rendering.NatsAuthorization{
		Users: users, NoAuthUser: a.NoAuthUser, Callout: a.Callout.Core(), PrivateProjects: a.PrivateProjects,
		PrivateProjectsDaemon: a.PrivateProjectsDaemon, ProtectedConsumers: protected, StreamsOperatorMade: a.StreamsOperatorMade,
		AccountLayout: a.AccountLayout, AccountLayoutEdgeMachines: a.AccountLayoutEdgeMachines, HeldRender: a.HeldRender,
		StaticPublishDeny: a.StaticPublishDeny, LoginLevel: a.LoginLevel, LoginJudge: a.LoginJudge,
	}
}
