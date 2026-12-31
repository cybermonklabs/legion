package aws

import (
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// DispatchLegionStateTokenArgs binds a Secrets Manager token to its project's daemon URL.
type DispatchLegionStateTokenArgs core.DispatchLegionStateToken

// Annotate preserves the AWS component's schema token.
func (*DispatchLegionStateTokenArgs) Annotate(a infer.Annotator) {
	a.SetToken("aws", "DispatchLegionStateToken")
}

const dispatchStateTokensContainer = "legion-state-tokens"

func dispatchSecretARN(field string, value pulumi.StringInput) pulumi.StringOutput {
	return value.ToStringOutput().ApplyT(func(arn string) (string, error) {
		if !natsSeedSecretArnShape.MatchString(arn) {
			return "", core.InputErrorf(field, "%s must be a full Secrets Manager ARN", field)
		}
		return arn, nil
	}).(pulumi.StringOutput)
}

func stateTokenSecretName(index int) string {
	return "LEGION_STATE_TOKEN_" + strconv.Itoa(index)
}

func (b *dispatchBuild) stateTokenWriter(region, group string, arn func(string) string) core.Object {
	directory := core.DispatchLegionStateTokenDir
	var command strings.Builder
	command.WriteString("umask 077\ncd " + directory + "\n")
	secrets := make([]core.Object, 0, len(b.args.LegionStateTokens))
	for i, token := range b.args.LegionStateTokens {
		name := stateTokenSecretName(i)
		command.WriteString(`test -n "$` + name + `"` + "\n")
		command.WriteString(`printf '%s\n' "$` + name + `" > ` + token.Project + "\n")
		command.WriteString("chown envoy:envoy " + token.Project + "\n")
		secrets = append(secrets, secretFrom(name, arn(name)))
	}
	return core.Object{
		{Key: "name", Value: dispatchStateTokensContainer},
		{Key: "image", Value: b.args.Image},
		{Key: "essential", Value: false},
		{Key: "user", Value: "0"},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
		{Key: "command", Value: []string{command.String()}},
		{Key: "secrets", Value: secrets},
		{Key: "mountPoints", Value: []core.Object{mountAt(dispatchStateTokensContainer, directory, false)}},
		{Key: "logConfiguration", Value: awslogs(group, region, dispatchStateTokensContainer)},
	}
}
