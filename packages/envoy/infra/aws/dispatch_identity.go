package aws

import (
	"path"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

const dispatchListenerTokenDir = "/run/dispatch-listener"

type dispatchTaskToken struct {
	name, directory, audience, setting string
}

func (b *dispatchBuild) awsRoleTokens() []dispatchTaskToken {
	var tokens []dispatchTaskToken
	if b.args.EnvoyAwsTokenAudience != "" {
		tokens = append(tokens, dispatchTaskToken{
			name: b.s.logical("listener-token"), directory: dispatchListenerTokenDir,
			audience: strings.TrimSpace(b.args.EnvoyAwsTokenAudience), setting: "ENVOY_ACCOUNT_TOKEN_FILE",
		})
	}
	if broker := b.args.Broker; broker != nil && broker.AwsRoleToken {
		tokens = append(tokens, dispatchTaskToken{
			name: brokerCallerContainer, directory: brokerCallerTokenDir,
			audience: strings.TrimSpace(broker.Audience), setting: "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE",
		})
	}
	if settings := b.args.AppSettings; settings != nil && settings.AzureTenantId != nil && settings.AzureClientId != nil {
		tokens = append(tokens, dispatchTaskToken{
			name: b.s.logical("azure-token"), directory: path.Dir(dispatchAzureFederatedTokenFile),
			audience: "api://AzureADTokenExchange",
		})
	}
	return tokens
}

func (token dispatchTaskToken) writer(image, region, group string) core.Object {
	container := awsRoleTokenSidecar(image, region, group, token.name, token.directory, token.audience)
	return append(container, core.Field{Key: "healthCheck", Value: core.Object{
		{Key: "command", Value: []string{"CMD", "envoy-infra", "aws-role-token", "--check", "--file", path.Join(token.directory, "token")}},
		{Key: "interval", Value: 10}, {Key: "timeout", Value: 5}, {Key: "retries", Value: 3}, {Key: "startPeriod", Value: 120},
	}})
}

func checkDispatchBrokerIdentity(args *DispatchBrokerArgs) error {
	if args == nil {
		return nil
	}
	if err := core.CheckAWSRoleTokenAudience("broker.audience", args.Audience); err != nil {
		return err
	}
	eks := []struct {
		field string
		set   bool
	}{
		{"namespace", args.Namespace != ""}, {"serviceAccount", args.ServiceAccount != ""},
		{"eksClusterName", args.EksClusterName != nil}, {"eksClusterEndpoint", args.EksClusterEndpoint != nil},
		{"eksClusterCaData", args.EksClusterCaData != nil},
	}
	for _, field := range eks {
		if args.AwsRoleToken && field.set {
			return core.InputErrorf("broker.awsRoleToken", "broker.awsRoleToken and broker.%s select different identities", field.field)
		}
		if !args.AwsRoleToken && !field.set {
			return core.InputErrorf("broker."+field.field, "broker.%s is required for a Kubernetes service account", field.field)
		}
	}
	return nil
}
