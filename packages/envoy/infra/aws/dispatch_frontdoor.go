package aws

import (
	"fmt"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/infra/core"
)

func validateDispatchListenerProxyRanges(ranges []string) error {
	for i, value := range ranges {
		if _, err := cipheraddr.TrustedRange(value); err != nil {
			field := fmt.Sprintf("listener.trustedProxyRanges[%d]", i)
			return core.InputErrorf(field, "%s must be an IPv4 or IPv6 proxy subnet CIDR written as a network, with a prefix longer than /0: %v", field, err)
		}
	}
	return nil
}

func dispatchFrontDoorProxyEnvironment(args *DispatchArgs) []core.Object {
	switch {
	case args.Tailnet != nil:
		return []core.Object{
			environment("DISPATCH_TRUSTED_PROXY_MODE", "append"),
			environment("DISPATCH_TRUSTED_PROXY_RANGES", "127.0.0.1/32"),
		}
	case args.Listener != nil && len(args.Listener.TrustedProxyRanges) != 0:
		return []core.Object{environment("DISPATCH_TRUSTED_PROXY_MODE", "append")}
	default:
		return nil
	}
}
