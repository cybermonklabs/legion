package gcp

import (
	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/sjawhar/envoy/infra/core"
)

type HubFloorCensusArgs struct {
	Image string `pulumi:"image"`
	Hub   string `pulumi:"hub"`
}

func (c *HubFloorCensusArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "HubFloorCensus")
	a.Describe(&c.Image, "The Envoy image, pinned by digest, whose envoy-floor-census runs beside NATS on the VM.")
	a.Describe(&c.Hub, "The hub label of the census's series: the host and port of the first server in Dispatch's NATS_URLS, as that setting writes them.")
}

func resolveFloorCensus(c *HubFloorCensusArgs) (*core.FloorCensus, error) {
	if c == nil {
		return nil, nil
	}
	if !imageRule.MatchString(c.Image) {
		return nil, core.InputErrorf("floorCensus.image", "floorCensus.image %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", c.Image)
	}
	census := &core.FloorCensus{Image: c.Image, Hub: c.Hub}
	return census, census.Check()
}
