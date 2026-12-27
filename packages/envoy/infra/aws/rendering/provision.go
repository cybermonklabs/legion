package rendering

import (
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

const ProvisionContainerName = "provision"

var provisionBuckets = []string{"envoy_interests", "envoy_roles", "envoy_sessions", "envoy_known_sessions", "envoy_ci_state", "envoy_private_projects"}

// Provision is the provisioning job's run-once task, every value resolved: envoy-infra buckets create as the hub's
// static buckets user, whose seed ECS injects from BucketsSeedArn, for each bucket the hub's clients open and do not
// make. A bucket that is there with its own configuration is left as it is.
type Provision struct {
	Image            string
	NatsURLs         []string
	BucketsSeedArn   string
	LogGroup, Region string
}

func ProvisionContainerDefinitions(p Provision) string {
	command := []string{"buckets", "create", "--nats", strings.Join(p.NatsURLs, ","), "--replicas", "1"}
	for _, bucket := range provisionBuckets {
		command = append(command, "--bucket", bucket)
	}
	return core.PyJSON([]core.Object{{
		{Key: "name", Value: ProvisionContainerName},
		{Key: "image", Value: p.Image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/usr/local/bin/envoy-infra"}},
		{Key: "command", Value: command},
		{Key: "secrets", Value: []core.Object{secret(core.EnvNATSSeed, p.BucketsSeedArn)}},
		{Key: "logConfiguration", Value: logConfiguration(p.LogGroup, p.Region, ProvisionContainerName)},
	}}, core.PyJSONOptions{EnsureASCII: true})
}
