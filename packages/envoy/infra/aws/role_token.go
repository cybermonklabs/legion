package aws

import (
	"path"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

func awsRoleTokenSidecar(image, region, logGroup, name, volumeMountDir, audience string) core.Object {
	return awsRoleTokenWriter(image, region, logGroup, name, volumeMountDir, audience, false)
}

func awsRoleTokenWriter(image, region, logGroup, name, volumeMountDir, audience string, essential bool) core.Object {
	tokenFile := path.Join(volumeMountDir, "token")
	return core.Object{
		{Key: "name", Value: name},
		{Key: "image", Value: image},
		{Key: "essential", Value: essential},
		{Key: "user", Value: "0"},
		{Key: "entryPoint", Value: []string{"envoy-infra", "aws-role-token"}},
		{Key: "command", Value: []string{"--audience", audience, "--file", tokenFile, "--owner", "envoy"}},
		{Key: "environment", Value: []core.Object{environment("AWS_REGION", region)}},
		{Key: "mountPoints", Value: []core.Object{mountAt(name, volumeMountDir, false)}},
		{Key: "logConfiguration", Value: awslogs(logGroup, region, name)},
	}
}

const roleTokenFreshMetric = "RoleTokenFresh"

const roleTokenMonitorScript = `while :; do
    fresh=1
    for token in "$@"; do
        if ! envoy-infra aws-role-token --check --file "$token"; then
            fresh=0
            break
        fi
    done
    printf '{"_aws":{"Timestamp":%s000,"CloudWatchMetrics":[{"Namespace":%s,"Dimensions":[["Environment"]],"Metrics":[{"Name":"` + roleTokenFreshMetric + `","Unit":"Count"}]}]},"Environment":%s,"` + roleTokenFreshMetric + `":%d}\n' \
        "$(date -u +%s)" "$ROLE_TOKEN_METRIC_NAMESPACE" "$ROLE_TOKEN_METRIC_ENVIRONMENT" "$fresh"
    sleep 60
done`

type roleTokenMount struct{ volume, dir string }

func awsRoleTokenMonitor(image, region, logGroup, name, namespace, deployment string, tokens []roleTokenMount) core.Object {
	command := []string{roleTokenMonitorScript, name}
	mounts := make([]core.Object, 0, len(tokens))
	for _, token := range tokens {
		mounts = append(mounts, mountAt(token.volume, token.dir, true))
		command = append(command, path.Join(token.dir, "token"))
	}
	return core.Object{
		{Key: "name", Value: name}, {Key: "image", Value: image}, {Key: "essential", Value: false},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}}, {Key: "command", Value: command},
		{Key: "environment", Value: []core.Object{
			environment("ROLE_TOKEN_METRIC_NAMESPACE", core.PyJSON(namespace, core.PyJSONOptions{})),
			environment("ROLE_TOKEN_METRIC_ENVIRONMENT", core.PyJSON(deployment, core.PyJSONOptions{})),
		}},
		{Key: "mountPoints", Value: mounts},
		{Key: "logConfiguration", Value: awslogs(logGroup, region, name)},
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
			{Key: "NumericLessThanEquals", Value: core.Object{{Key: "sts:DurationSeconds", Value: core.AWSRoleTokenSeconds}}},
			{Key: "StringEquals", Value: core.Object{
				{Key: "sts:SigningAlgorithm", Value: core.AWSRoleTokenSigningAlgorithm},
				{Key: "sts:SubjectMode", Value: "AWSIdentity"},
			}},
			{Key: "StringEqualsIfExists", Value: core.Object{{Key: "sts:TokenType", Value: "AWSIdentity"}}},
		}},
	})
}
