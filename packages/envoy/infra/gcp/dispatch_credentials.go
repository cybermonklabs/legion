package gcp

import "github.com/sjawhar/envoy/infra/core"

func refuseDispatchNATSCredential(args *DispatchArgs) error {
	if args.NatsAudience == "" {
		return core.InputErrorf("natsAudience", "natsAudience is required: the listener beside Dispatch answers what Dispatch asks about sessions only when it signs in to NATS with a ServiceAccount token for this audience, and not with a fixed key")
	}
	return checkNatsAudience("natsAudience", args.NatsAudience)
}
