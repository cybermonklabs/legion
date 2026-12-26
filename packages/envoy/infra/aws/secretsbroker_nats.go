package aws

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"slices"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
)

//go:embed secretsbroker_authority.sql
var authorityBootstrapSQL string

func (s *brokerSettings) resolveNats(args *SecretsBrokerArgs) error {
	given := []struct {
		input string
		set   bool
	}{
		{"natsUrls", args.NatsUrls != nil}, {"natsSeedSecretArn", args.NatsSeedSecretArn != nil},
		{"natsIssuerSeedSecretArn", args.NatsIssuerSeedSecretArn != nil}, {"natsXkeySeedSecretArn", args.NatsXkeySeedSecretArn != nil},
		{"stsIssuer", args.StsIssuer != ""}, {"natsAudience", args.NatsAudience != ""},
	}
	for _, g := range given {
		s.nats = s.nats || g.set
	}
	if args.ProtectedConsumers != nil {
		if !s.nats {
			return core.InputErrorf("protectedConsumers", "protectedConsumers is set without the NATS auth service")
		}
		pc, err := args.ProtectedConsumers.Resolve()
		if err != nil {
			return err
		}
		listed := pc.ListenerMachineIDs()
		for i, service := range args.NatsServices {
			if service.MachineId != "" && !slices.Contains(listed, service.MachineId) {
				return core.InputErrorf("protectedConsumers.listenerMachineIds", "protectedConsumers.listenerMachineIds omits natsServices[%d]'s machine id %q", i, service.MachineId)
			}
		}
	}
	if !s.nats {
		if len(args.NatsServices) > 0 {
			return core.InputErrorf("natsServices", "natsServices lists the services the NATS auth service admits, and natsUrls, the hub it answers, is not given")
		}
		return nil
	}
	for _, g := range given {
		if !g.set {
			return core.InputErrorf(g.input, "%s is missing: the NATS auth service needs natsUrls, natsSeedSecretArn, natsIssuerSeedSecretArn, natsXkeySeedSecretArn, stsIssuer and natsAudience together", g.input)
		}
	}
	if err := rendering.CheckStsIssuer("stsIssuer", args.StsIssuer); err != nil {
		return err
	}
	if err := rendering.CheckNatsAudience("natsAudience", args.NatsAudience); err != nil {
		return err
	}
	for i, service := range args.NatsServices {
		input := fmt.Sprintf("natsServices[%d]", i)
		if err := rendering.CheckNatsService(input, service.Kind, service.MachineId); err != nil {
			return err
		}
		if service.RoleArn == nil {
			return core.InputErrorf(input, "%s.roleArn is missing: each service is admitted as its own task role", input)
		}
	}
	return nil
}

func (b *brokerBuild) natsSecretArns() []any {
	if !b.s.nats {
		return nil
	}
	return []any{b.args.NatsSeedSecretArn, b.args.NatsIssuerSeedSecretArn, b.args.NatsXkeySeedSecretArn}
}

func (b *brokerBuild) natsServices() pulumi.StringOutput {
	roles := make([]any, len(b.args.NatsServices))
	for i, service := range b.args.NatsServices {
		roles[i] = service.RoleArn
	}
	return pulumi.All(roles...).ApplyT(func(v []any) (string, error) {
		services := make([]rendering.NatsService, len(v))
		for i, arn := range v {
			s := b.args.NatsServices[i]
			services[i] = rendering.NatsService{Kind: s.Kind, MachineID: s.MachineId, RoleArn: arn.(string)}
		}
		setting, err := rendering.NatsServicesSetting(services)
		if err != nil {
			return "", fmt.Errorf("%s %s: %w", secretsBrokerType, b.s.name, err)
		}
		return setting, nil
	}).(pulumi.StringOutput)
}

func (b *brokerBuild) newAuthorityBootstrap() error {
	if !b.s.nats {
		return nil
	}
	s := b.s
	logs, err := b.logGroup("authority-bootstrap-log-group", s.physical("authority-bootstrap"), 30, "-db")
	if err != nil {
		return err
	}
	container := s.logical("authority-bootstrap")
	definitions := pulumi.All(logs.Name, b.db.endpoint, b.db.masterSecretArn, b.region).ApplyT(func(v []any) (string, error) {
		bundle, err := regionCABundle(secretsBrokerType, v[3].(string))
		if err != nil {
			return "", err
		}
		return core.PyJSON([]core.Object{{
			{Key: "name", Value: container},
			{Key: "image", Value: s.databaseClientImage},
			{Key: "essential", Value: true},
			{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
			{Key: "command", Value: []string{brokerBootstrapScript(bundle, b.db.masterUsername, "postgres", authorityBootstrapSQL)}},
			{Key: "environment", Value: []core.Object{environment("AGENT_SECRETS_DB_HOST", v[1].(string))}},
			{Key: "secrets", Value: []core.Object{secretFrom("PGPASSWORD", v[2].(string)+":password::")}},
			{Key: "logConfiguration", Value: awslogs(v[0].(string), v[3].(string), container)},
		}}, core.PyJSONOptions{}), nil
	}).(pulumi.StringOutput)
	task, err := ecs.NewTaskDefinition(b.ctx, s.logical("authority-bootstrap-task"), fargateTask{
		family: s.physical("authority-bootstrap"), cpu: "256", memory: "512",
		executionRoleArn: b.bootstrapRole.Arn, containerDefinitions: definitions, tags: b.tags("-db"),
	}.args(), withOpts(b.child, pulumi.DependsOn(b.bootstrapReads))...)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(authorityBootstrapSQL))
	b.authorityBootstrap, err = newRunOnce(b.ctx, s.logical("authority-bootstrap"), b.place(), task, logs, onceTask{containerName: container}, "15m",
		pulumi.Array{task.Arn, b.db.endpoint, pulumi.String(hex.EncodeToString(sum[:]))},
		withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{task, b.bootstrap}))...)
	return err
}
