package aws

// The refusal tables are in package aws_test, so they build from the same example inputs as the
// components' tests, and run against each component's resolver directly, as host's do.

// Validate refuses what NewNatsService refuses before it requires a provider.
func (args *NatsServiceArgs) Validate() error {
	_, err := args.validate()
	return err
}

// Validate refuses what NewWebhookListener refuses before it requires a provider.
func (args *WebhookListenerArgs) Validate() error {
	_, err := args.validate()
	return err
}

// RdsHostRegion is rdsHostRegion, which decides whether a bootstrap verifies its database server.
var RdsHostRegion = rdsHostRegion

// RegionCABundle is regionCABundle, the RDS roots of one region that a bootstrap writes.
var RegionCABundle = regionCABundle

// RdsGlobalBundle is the RDS CA bundle the components embed, which regionCABundle reads.
var RdsGlobalBundle = rdsGlobalBundle

// ClusterNameOf is clusterNameOf, the cluster name the no-running-task alarm's dimension takes.
var ClusterNameOf = clusterNameOf

// DispatchImageShape is dispatchImageShape, an image reference pinned by digest.
var DispatchImageShape = dispatchImageShape
