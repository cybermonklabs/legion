package rendering

import (
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

// The generation authority's database on aws:SecretsBroker's cluster, the IAM database user the provisioning job
// makes its tables as, and the variable ECS injects the buckets user's seed into.
const (
	AuthorityDatabase      = "role_generation"
	AuthorityProvisionUser = "role_generation_provision"
	ProvisionContainerName = "provision"
	ProvisionBucketsSeed   = "PROVISION_BUCKETS_NKEY_SEED"
	rdsCABundle            = "/etc/ssl/rds/global-bundle.pem"
)

var provisionBuckets = []string{"envoy_interests", "envoy_roles", "envoy_sessions", "envoy_known_sessions", "envoy_ci_state"}

// AuthorityAddress is the address the provisioning job advances the authority at: the provisioning user on the
// cluster's endpoint, signing in by RDS IAM token over TLS verified against the image's RDS bundle.
func AuthorityAddress(endpoint string) string {
	return "postgres://" + AuthorityProvisionUser + "@" + endpoint + ":5432/" + AuthorityDatabase +
		"?sslmode=verify-full&sslrootcert=" + rdsCABundle
}

// ProvisionScript is what the provisioning job runs under /bin/sh -ec: the buckets the listener copies, as the hub's
// static buckets user, whose seed only that step's environment holds, since a token file in the same environment would
// be read first; then, as the topology service through the callout with its own token, the declared topology; then the
// authority, created at generation 1 where it is missing. Over a provisioned store each step changes nothing and exits 0.
func ProvisionScript(natsURLs []string, authorityAddress string) string {
	servers := core.ShellQuote(strings.Join(natsURLs, ","))
	buckets := ""
	for _, b := range provisionBuckets {
		buckets += " --bucket " + b
	}
	return strings.Join([]string{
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
}

func ProvisionContainerDefinitions(p Provision) string {
	reader := tokenReader{}
	job := core.Object{
		{Key: "name", Value: ProvisionContainerName},
		{Key: "image", Value: p.Image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
		{Key: "command", Value: []string{ProvisionScript(p.NatsURLs, p.AuthorityAddress)}},
		{Key: "environment", Value: []core.Object{environment("AWS_REGION", p.Region)}},
		{Key: "secrets", Value: []core.Object{secret(ProvisionBucketsSeed, p.BucketsSeedArn)}},
		{Key: "mountPoints", Value: []core.Object{reader.mount()}},
		reader.dependsOn(),
		{Key: "logConfiguration", Value: logConfiguration(p.LogGroup, p.Region, ProvisionContainerName)},
	}
	writer := TokenWriter{Image: p.Image, Audience: p.Audience, LogGroup: p.LogGroup, Region: p.Region}.container()
	return core.PyJSON([]core.Object{job, writer}, core.PyJSONOptions{EnsureASCII: true})
}
