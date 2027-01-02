package aws

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

func TestWebhookIntakeRejectsSharedRoles(t *testing.T) {
	const receiver = "receiver-from-provider"
	_, err := intakeRoleNames(receiver, "RECEIVER-FROM-PROVIDER", "resend-role")
	require.ErrorContains(t, err, "listenerRoleName")
	_, err = intakeRoleNames(receiver, "listener-role", receiver)
	require.ErrorContains(t, err, "resendRoleName")
	_, err = intakeRoleNames(receiver, "listener-role", "LISTENER-ROLE")
	require.ErrorContains(t, err, "resendRoleName")
}

func TestWebhookIntakeRejectsSharedAndSelectedSigningSecrets(t *testing.T) {
	const github = "arn:aws-cn:secretsmanager:cn-north-1:000000000000:secret:example/github-a1b2c3"
	const slack = "arn:aws-cn:secretsmanager:cn-north-1:000000000000:secret:example/slack-d4e5f6"
	_, err := intakeSigningSecrets(github, github)
	require.ErrorContains(t, err, "slackSigningSecretArn")
	_, err = intakeSigningSecrets(github+":token::", slack)
	require.ErrorContains(t, err, "githubWebhookSecretArn")
	_, err = intakeSigningSecrets(github, slack+"::AWSCURRENT:")
	require.ErrorContains(t, err, "slackSigningSecretArn")
	_, err = intakeSigningSecrets("arn:aws-cn:secretsmanager:cn-north-1:000000000000:secret:example/*", slack)
	require.ErrorContains(t, err, "githubWebhookSecretArn")
	_, err = intakeSigningSecrets("arn:aws-*:secretsmanager:cn-north-1:000000000000:secret:example/github-a1b2c3", slack)
	require.ErrorContains(t, err, "githubWebhookSecretArn")
}

func TestWebhookIntakeRejectsMissingQueueActors(t *testing.T) {
	const lane = "check-runs"
	roles := map[string]pulumi.StringOutput{
		"reader": pulumi.String("arn:aws:iam::000000000000:role/reader").ToStringOutput(),
	}
	_, err := intakeQueueResourcePolicy(core.IntakeQueueAccess{Lane: lane, Subscriber: "missing-reader"}, roles)
	require.ErrorContains(t, err, `intake queue "check-runs" has no IAM role for subscriber "missing-reader"`)
	_, err = intakeQueueResourcePolicy(core.IntakeQueueAccess{Lane: lane, Subscriber: "reader", Publishers: []string{"missing-writer"}}, roles)
	require.ErrorContains(t, err, `intake queue "check-runs" has no IAM role for publisher "missing-writer"`)
}

func TestWebhookIntakeRejectsSigningKeyAliasesAndOtherScopes(t *testing.T) {
	const secret = "arn:aws-cn:secretsmanager:cn-north-1:000000000000:secret:example/github-a1b2c3"
	const id = "4e043039-b4ba-48ce-8787-cc832ce719f2"
	for _, test := range []struct{ name, key string }{
		{"empty key input", ""},
		{"alias ARN", "arn:aws-cn:kms:cn-north-1:000000000000:alias/github"},
		{"bare key ID", id},
		{"wildcard account", "arn:aws-cn:kms:cn-north-1:*:key/" + id},
		{"wildcard resource", "arn:aws-cn:kms:cn-north-1:000000000000:key/*"},
		{"wrong region", "arn:aws-cn:kms:cn-northwest-1:000000000000:key/" + id},
		{"wrong partition", "arn:aws:kms:cn-north-1:000000000000:key/" + id},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := intakeSigningKeyStatement("githubWebhookSecretKeyArn", secret, test.key)
			require.ErrorContains(t, err, "githubWebhookSecretKeyArn")
		})
	}
}
