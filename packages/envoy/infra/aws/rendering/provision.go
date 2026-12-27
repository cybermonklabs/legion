package rendering

import (
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	AuthorityDatabase       = "role_generation"
	AuthorityProvisionUser  = "role_generation_provision"
	ProvisionContainerName  = "provision"
	ProvisionBucketsSeed    = "PROVISION_BUCKETS_NKEY_SEED"
	rdsCABundle             = "/etc/ssl/rds/global-bundle.pem"
	ProvisionAuthConfigFile = "/tmp/envoy-provision-auth.conf"
)

var provisionBuckets = []string{"envoy_interests", "envoy_roles", "envoy_sessions", "envoy_known_sessions", "envoy_ci_state"}

// AuthorityAddress is the address the provisioning job advances the authority at: the provisioning user on the
// cluster's endpoint, signing in by RDS IAM token over TLS verified against the image's RDS bundle.
func AuthorityAddress(endpoint string) string {
	return "postgres://" + AuthorityProvisionUser + "@" + endpoint + ":5432/" + AuthorityDatabase +
		"?sslmode=verify-full&sslrootcert=" + rdsCABundle
}

// ProvisionScript isolates the buckets credential, then applies the topology and initializes the authority.
func ProvisionScript(natsURLs []string, authorityAddress, hubAuthConfig string) string {
	servers := core.ShellQuote(strings.Join(natsURLs, ","))
	buckets := ""
	for _, b := range provisionBuckets {
		buckets += " --bucket " + b
	}
	return strings.Join([]string{
		"umask 077; printf '%s' " + core.ShellQuote(hubAuthConfig) + " > " + ProvisionAuthConfigFile,
		"seed=$" + ProvisionBucketsSeed + "; unset " + ProvisionBucketsSeed,
		`NATS_NKEY_SEED="$seed" envoy-infra buckets create --nats ` + servers + " --replicas 1" + buckets,
		"unset seed",
		"envoy-infra topology apply --servers " + servers + " --token-file " + NatsTokenFile,
		"envoy-infra roles generation advance --object " + core.ShellQuote(authorityAddress) + " --recovery-id bootstrap --create-at 1",
	}, "\n")
}

// Provision is the provisioning job's one-shot task, every value resolved: the job, ProvisionContainerName, beside
// its token writer for Audience, which is not essential, so the task ends when the job does. Its one volume is
// NatsTokenVolume; BucketsSeedArn is the secret ECS injects as ProvisionBucketsSeed.
type Provision struct {
	Image, Audience  string
	NatsURLs         []string
	AuthorityAddress string
	BucketsSeedArn   string
	LogGroup, Region string
	HubAuthConfig    string
}

func ProvisionContainerDefinitions(p Provision) string {
	reader := tokenReader{}
	job := core.Object{
		{Key: "name", Value: ProvisionContainerName},
		{Key: "image", Value: p.Image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
		{Key: "command", Value: []string{ProvisionScript(p.NatsURLs, p.AuthorityAddress, p.HubAuthConfig)}},
		{Key: "environment", Value: []core.Object{
			environment("AWS_REGION", p.Region),
			environment("ENVOY_TOPOLOGY_SETUP", "aws"),
			environment("ENVOY_TOPOLOGY_DENIED_FAMILIES", "own-release"),
			environment("ENVOY_TOPOLOGY_AUTH_CONF_FILE", ProvisionAuthConfigFile),
		}},
		{Key: "secrets", Value: []core.Object{secret(ProvisionBucketsSeed, p.BucketsSeedArn)}},
		{Key: "mountPoints", Value: []core.Object{reader.mount()}},
		reader.dependsOn(),
		{Key: "logConfiguration", Value: logConfiguration(p.LogGroup, p.Region, ProvisionContainerName)},
	}
	writer := TokenWriter{Image: p.Image, Audience: p.Audience, LogGroup: p.LogGroup, Region: p.Region}.container()
	return core.PyJSON([]core.Object{job, writer}, core.PyJSONOptions{EnsureASCII: true})
}
