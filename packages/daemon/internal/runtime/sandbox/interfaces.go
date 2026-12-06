package sandbox

import (
	"context"
	"net/netip"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

// These capabilities are shared by a namespace runtime and the placement router. The daemon
// depends on the capability, not on which concrete runtime implements it.
type RepositoryCacheReader interface{ RepositoryCaches() []CacheStatus }
type DispatchTokenReader interface{ DispatchTokens() DispatchTokens }
type CallerPodReader interface {
	PodAt(netip.Addr) (string, bool)
}
type IssueContractReader interface {
	IssuePodContract(string) (PodContract, bool)
}
type ImageProber interface {
	ProbeImage(context.Context, ImageProbe) (bootprobe.ImageReport, error)
}
type LauncherResolverSource interface {
	LauncherResolver() stream.LauncherResolver
}

type PlacementLifecycle interface {
	DrainPlacement(context.Context) error
	PlacementEmpty(context.Context, bool, func(context.Context) error) (bool, error)
}
