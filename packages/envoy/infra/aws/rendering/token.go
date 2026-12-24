package rendering

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natscred"
)

// The token writer's container, the task volume it shares with the containers that read its token, the file it
// keeps there, and the line it logs at each token it writes, which the stale-token alarms count.
const (
	NatsTokenWriterName  = "nats-token-writer"
	NatsTokenVolume      = "nats-token"
	natsTokenDir         = "/run/envoy-nats-token"
	NatsTokenFile        = natsTokenDir + "/token"
	NatsTokenWrittenLine = "envoy-identity sts: token written"
)

// CheckNatsAudience refuses, naming input, an audience a writer cannot ask STS for: empty, or holding white space or a
// control character.
func CheckNatsAudience(input, audience string) error {
	if audience == "" || strings.ContainsFunc(audience, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return core.InputErrorf(input, "%s %q is not an audience STS takes: one audience with no space or control character", input, audience)
	}
	return nil
}

// TokenWriter is the container that keeps NatsTokenFile holding the task role's identity token for Audience from STS
// GetWebIdentityToken (envoy-identity sts). It runs as root, since the task's bind volume is root's, and writes the
// token with mode 0644 for the containers of the image's own user that read it. It is healthy once the token is there,
// and each container that reads the token starts only then. A service's writer is essential, so a dead writer
// restarts the task; a one-shot task's is not, so the task ends when its job does.
type TokenWriter struct {
	Image, Audience, LogGroup, Region string
	Essential                         bool
}

func (w TokenWriter) container() core.Object {
	return core.Object{
		{Key: "name", Value: NatsTokenWriterName},
		{Key: "image", Value: w.Image},
		{Key: "essential", Value: w.Essential},
		{Key: "user", Value: "0"},
		{Key: "entryPoint", Value: []string{"/usr/local/bin/envoy-identity"}},
		{Key: "command", Value: []string{"sts", "--audience", w.Audience, "--token-file", NatsTokenFile}},
		{Key: "environment", Value: []core.Object{environment("AWS_REGION", w.Region)}},
		{Key: "mountPoints", Value: []core.Object{mountPoint(NatsTokenVolume, natsTokenDir)}},
		{Key: "healthCheck", Value: core.Object{
			{Key: "command", Value: []string{"CMD-SHELL", "test -s " + NatsTokenFile}},
			{Key: "interval", Value: 5}, {Key: "timeout", Value: 2}, {Key: "retries", Value: 3}, {Key: "startPeriod", Value: 10},
		}},
		{Key: "logConfiguration", Value: logConfiguration(w.LogGroup, w.Region, NatsTokenWriterName)},
	}
}

// NatsTokenStaleDescription is the description of a component's alarm on its writer's minted lines, for the service
// whose token it is.
func NatsTokenStaleDescription(service, logGroup string) string {
	return fmt.Sprintf("%s's `%s` container wrote no token for 30 minutes (it writes one every 10 minutes), so its NATS connection fails through the auth service once the last token expires. Read %s, stream prefix `%s`: `OutboundWebIdentityFederationDisabled` is the account's outbound identity federation, turned off; `AccessDenied` is the task role's `sts:GetWebIdentityToken` policy or its audience; no lines at all means the task stopped.",
		service, NatsTokenWriterName, logGroup, NatsTokenWriterName)
}

type tokenReader struct{}

func (tokenReader) environment() core.Object {
	return environment(natscred.ServiceTokenFileEnvVar, NatsTokenFile)
}

func (tokenReader) mount() core.Object {
	return mountAt(NatsTokenVolume, natsTokenDir, true)
}

func (tokenReader) dependsOn() core.Field {
	return core.Field{Key: "dependsOn", Value: []core.Object{{{Key: "containerName", Value: NatsTokenWriterName}, {Key: "condition", Value: "HEALTHY"}}}}
}
