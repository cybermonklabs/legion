package aws

import (
	"path"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

func roleTokenFile(volumeMountDir string) string { return path.Join(volumeMountDir, "token") }

// awsRoleTokenSidecar renders the container that keeps a role-token file current beside a one-off
// job that reads the file once. It is not essential: the job's own container ends the task.
func awsRoleTokenSidecar(image, region, logGroup, name, volumeMountDir, audience string) core.Object {
	return awsRoleTokenWriter(image, region, logGroup, name, volumeMountDir, audience, false)
}

// awsRoleTokenWriter renders the container that runs envoy-infra aws-role-token. A service whose
// container reads the file again for each login makes it essential, so ECS stops the task, and the
// service starts another, when the writer stops.
func awsRoleTokenWriter(image, region, logGroup, name, volumeMountDir, audience string, essential bool) core.Object {
	return core.Object{
		{Key: "name", Value: name},
		{Key: "image", Value: image},
		{Key: "essential", Value: essential},
		{Key: "user", Value: "0"},
		{Key: "entryPoint", Value: []string{"envoy-infra", "aws-role-token"}},
		{Key: "command", Value: []string{"--audience", audience, "--file", roleTokenFile(volumeMountDir), "--owner", "envoy"}},
		{Key: "environment", Value: []core.Object{environment("AWS_REGION", region)}},
		{Key: "mountPoints", Value: []core.Object{mountAt(name, volumeMountDir, false)}},
		{Key: "logConfiguration", Value: awslogs(logGroup, region, name)},
	}
}

// awsRoleTokenPolicy admits exactly the request envoy-infra aws-role-token sends: a token for one
// of audiences, of at most core.AWSRoleTokenSeconds, signed with core.AWSRoleTokenSigningAlgorithm, for the
// caller's own AWS identity.
func awsRoleTokenPolicy(audiences ...string) string {
	literalAudiences := make([]string, len(audiences))
	for i, audience := range audiences {
		literalAudiences[i] = strings.ReplaceAll(audience, "${", "${$}{")
	}
	return policyDocument(core.Object{
		{Key: "Effect", Value: "Allow"},
		{Key: "Action", Value: "sts:GetWebIdentityToken"},
		{Key: "Resource", Value: "*"},
		{Key: "Condition", Value: core.Object{
			{Key: "ForAllValues:StringEquals", Value: core.Object{{Key: "sts:IdentityTokenAudience", Value: literalAudiences}}},
			{Key: "Null", Value: core.Object{{Key: "sts:IdentityTokenAudience", Value: "false"}}},
			{Key: "NumericLessThanEquals", Value: core.Object{{Key: "sts:DurationSeconds", Value: core.AWSRoleTokenSeconds}}},
			{Key: "StringEquals", Value: core.Object{
				{Key: "sts:SigningAlgorithm", Value: core.AWSRoleTokenSigningAlgorithm},
				{Key: "sts:SubjectMode", Value: "AWSIdentity"},
			}},
			{Key: "StringEqualsIfExists", Value: core.Object{{Key: "sts:TokenType", Value: "AWSIdentity"}}},
		}},
	})
}
