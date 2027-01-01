package aws

import (
	"net/url"
	"path"
	"strings"
	"unicode"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const (
	listenerNatsTokenDir   = "/var/run/secrets/envoy-nats"
	listenerBrokerTokenDir = "/var/run/secrets/agent-secrets"
)

type listenerRoleToken struct{ name, dir, audience string }

func (args *WebhookListenerArgs) roleTokens() []listenerRoleToken {
	var tokens []listenerRoleToken
	if args.NatsAudience != "" {
		tokens = append(tokens, listenerRoleToken{"listener-nats-token", listenerNatsTokenDir, args.NatsAudience})
	}
	if args.AgentSecretsAwsAudience != "" {
		tokens = append(tokens, listenerRoleToken{"listener-broker-token", listenerBrokerTokenDir, args.AgentSecretsAwsAudience})
	}
	return tokens
}

// sidecar renders the container that keeps this token's file current. It is essential: the
// listener reads the file again for each NATS login and each broker check, and after the writer
// stops the file only ages, so ECS stops the task and the service starts another.
func (t listenerRoleToken) sidecar(image, region, logGroup string) core.Object {
	return awsRoleTokenWriter(image, region, logGroup, t.name, t.dir, t.audience, true)
}

func listenerTokenFile(audience, directory string) string {
	if audience == "" {
		return ""
	}
	return path.Join(directory, "token")
}

func (args *WebhookListenerArgs) checkRoleTokens() error {
	if args.NatsAudience != "" {
		if args.SeedSecretArn != nil {
			return core.InputErrorf("seedSecretArn", "seedSecretArn and natsAudience both configure the listener's identity at NATS")
		}
		if err := checkListenerAudience("natsAudience", args.NatsAudience); err != nil {
			return err
		}
		if !natsgrant.ServiceMachineID(args.MachineID) {
			return core.InputErrorf("machineId", "machineId must name a machine in the broker's NATS service grants when natsAudience is set")
		}
	}
	if args.AgentSecretsAwsAudience == "" && (args.AgentSecretsUrl != "" || args.PublicUrl != "") {
		return core.InputErrorf("agentSecretsAwsAudience", "agentSecretsAwsAudience is required with agentSecretsUrl or publicUrl for the listener's broker introspection token")
	}
	if args.AgentSecretsAwsAudience == "" {
		return nil
	}
	if err := checkListenerAudience("agentSecretsAwsAudience", args.AgentSecretsAwsAudience); err != nil {
		return err
	}
	if args.AgentSecretsAwsAudience == args.NatsAudience {
		return core.InputErrorf("agentSecretsAwsAudience", "agentSecretsAwsAudience must differ from natsAudience: the broker HTTP API and NATS verify tokens for different services")
	}
	if args.AgentSecretsUrl != "" && !listenerHTTPURL(args.AgentSecretsUrl, false) {
		return core.InputErrorf("agentSecretsUrl", "agentSecretsUrl must be an absolute HTTP(S) URL without credentials, query or fragment")
	}
	if args.PublicUrl != "" && !listenerHTTPURL(args.PublicUrl, true) {
		return core.InputErrorf("publicUrl", "publicUrl must be an HTTP(S) origin without credentials, path, query or fragment")
	}
	return nil
}

func checkListenerAudience(field, value string) error {
	if strings.ContainsFunc(value, unicode.IsControl) || strings.ContainsFunc(value, unicode.IsSpace) {
		return core.InputErrorf(field, "%s must contain no whitespace or control characters", field)
	}
	return core.CheckAWSRoleTokenAudience(field, value)
}

func listenerHTTPURL(raw string, origin bool) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil &&
		!strings.ContainsAny(raw, "?#") && (!origin || u.Path == "" || u.Path == "/")
}
