package aws

import (
	"path"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

func awsRoleTokenSidecar(image, region, logGroup, name, volumeMountDir, audience string) core.Object {
	tokenFile := path.Join(volumeMountDir, "token")
	return core.Object{
		{Key: "name", Value: name},
		{Key: "image", Value: image},
		{Key: "essential", Value: true},
		{Key: "user", Value: "0"},
		{Key: "entryPoint", Value: []string{"envoy-infra", "aws-role-token"}},
		{Key: "command", Value: []string{"--audience", audience, "--file", tokenFile, "--owner", "envoy"}},
		{Key: "environment", Value: []core.Object{environment("AWS_REGION", region)}},
		{Key: "mountPoints", Value: []core.Object{mountAt(name, volumeMountDir, false)}},
		{Key: "logConfiguration", Value: awslogs(logGroup, region, name)},
		{Key: "healthCheck", Value: core.Object{
			{Key: "command", Value: []string{"CMD", "envoy-infra", "aws-role-token", "--check", "--file", tokenFile}},
			{Key: "interval", Value: 5},
			{Key: "timeout", Value: 5},
			{Key: "retries", Value: 3},
			{Key: "startPeriod", Value: 30},
		}},
	}
}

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
			{Key: "NumericEquals", Value: core.Object{{Key: "sts:DurationSeconds", Value: 300}}},
			{Key: "StringEquals", Value: core.Object{
				{Key: "sts:SigningAlgorithm", Value: "RS256"},
				{Key: "sts:SubjectMode", Value: "AWSIdentity"},
			}},
			{Key: "StringEqualsIfExists", Value: core.Object{{Key: "sts:TokenType", Value: "AWSIdentity"}}},
		}},
	})
}
