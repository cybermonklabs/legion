package aws

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWebhookIntakeRejectsSharedRoles(t *testing.T) {
	const receiver = "receiver-from-provider"
	roles, err := intakeRoleNames(receiver, "listener-role", "resend-role")
	require.NoError(t, err)
	require.Equal(t, []string{"listener-role", "resend-role"}, roles)

	_, err = intakeRoleNames(receiver, "RECEIVER-FROM-PROVIDER", "resend-role")
	require.ErrorContains(t, err, "listenerRoleName")
	_, err = intakeRoleNames(receiver, "listener-role", receiver)
	require.ErrorContains(t, err, "resendRoleName")
	_, err = intakeRoleNames(receiver, "listener-role", "LISTENER-ROLE")
	require.ErrorContains(t, err, "resendRoleName")
}

func TestWebhookIntakeRejectsSharedAndSelectedSigningSecrets(t *testing.T) {
	const github = "arn:aws-cn:secretsmanager:cn-north-1:000000000000:secret:example/github-a1b2c3"
	const slack = "arn:aws-cn:secretsmanager:cn-north-1:000000000000:secret:example/slack-d4e5f6"
	secrets, err := intakeSigningSecrets(github, slack)
	require.NoError(t, err)
	require.Equal(t, []string{github, slack}, secrets)

	_, err = intakeSigningSecrets(github, github)
	require.ErrorContains(t, err, "slackSigningSecretArn")
	_, err = intakeSigningSecrets(github+":token::", slack)
	require.ErrorContains(t, err, "githubWebhookSecretArn")
	_, err = intakeSigningSecrets(github, slack+"::AWSCURRENT:")
	require.ErrorContains(t, err, "slackSigningSecretArn")
	_, err = intakeSigningSecrets("arn:aws-cn:secretsmanager:cn-north-1:000000000000:secret:example/*", slack)
	require.ErrorContains(t, err, "githubWebhookSecretArn")
}
