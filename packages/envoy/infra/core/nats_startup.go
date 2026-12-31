package core

import (
	"strconv"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

const (
	// NATSStoreStartup is the time allowed for a message server to load an existing store.
	NATSStoreStartup = 90 * time.Minute
	// NATSDeploymentWait includes time for scheduling and probes beyond NATSStoreStartup.
	NATSDeploymentWait = NATSStoreStartup + 10*time.Minute
	// BucketProvisioningTimeout bounds an attempt to provision and verify the copied buckets.
	BucketProvisioningTimeout = 10 * time.Minute
	// EnvoyInfraExecutable is the operator command shipped in the Envoy image.
	EnvoyInfraExecutable = "/usr/local/bin/envoy-infra"
)

// CopiedBucketCreateArgs runs the same create-only command on both clouds, for every copied bucket.
func CopiedBucketCreateArgs(natsURL string, replicas int) []string {
	if replicas == 0 {
		replicas, _ = bus.ParseNATSReplicas("")
	}
	return []string{"buckets", "create", "--nats", natsURL, "--replicas", strconv.Itoa(replicas)}
}
