package aws

import (
	"fmt"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
)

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
	services := make([]rendering.NatsService, len(args.NatsServices))
	for i, service := range args.NatsServices {
		input := fmt.Sprintf("natsServices[%d]", i)
		if err := rendering.CheckNatsService(input, service.Kind, service.MachineId); err != nil {
			return err
		}
		if service.RoleArn == nil {
			return core.InputErrorf(input, "%s.roleArn is missing: each service is admitted as its own task role", input)
		}
		services[i] = rendering.NatsService{Kind: service.Kind, MachineID: service.MachineId}
	}
	var err error
	s.natsServiceNames, err = rendering.NatsServiceNames(services)
	return err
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
