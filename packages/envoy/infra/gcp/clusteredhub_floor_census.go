package gcp

import (
	"fmt"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	clusteredHubFloorCensusName   = "floor-census"
	clusteredHubFloorCensusPort   = 7778
	clusteredHubFloorCensusCPU    = "50m"
	clusteredHubFloorCensusMemory = "64Mi"
)

type ClusteredHubFloorCensusArgs struct {
	Image      string   `pulumi:"image"`
	Namespaces []string `pulumi:"namespaces"`
}

func (c *ClusteredHubFloorCensusArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubFloorCensus")
	a.Describe(&c.Image, "The Envoy image, pinned by digest, whose envoy-floor-census runs in each hub pod as the reader of that pod's server.")
	a.Describe(&c.Namespaces, "The namespaces admitted to the readers' port, 7778: the floor census's own. A reader names the connections of listeners and of the auth callout, and no other.")
}

func checkClusteredHubFloorCensus(c *ClusteredHubFloorCensusArgs) error {
	if c == nil {
		return nil
	}
	if !imageRule.MatchString(c.Image) {
		return core.InputErrorf("floorCensus.image", "floorCensus.image %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", c.Image)
	}
	if len(c.Namespaces) == 0 {
		return core.InputErrorf("floorCensus.namespaces", "floorCensus.namespaces: at least one namespace is required, or no floor census reaches the readers")
	}
	return checkNamespaces("floorCensus.namespaces", c.Namespaces)
}

func clusteredHubFloorCensusReader(image string) pulumi.Map {
	variable := func(name, value string) pulumi.Map {
		return pulumi.Map{"name": pulumi.String(name), "value": pulumi.String(value)}
	}
	return pulumi.Map{
		"name":    pulumi.String(clusteredHubFloorCensusName),
		"image":   pulumi.String(image),
		"command": pulumi.StringArray{pulumi.String("/usr/local/bin/envoy-floor-census")},
		"env": pulumi.Array{
			variable("ENVOY_FLOOR_CENSUS_SERVERS", fmt.Sprintf("http://localhost:%d", monitorPort)),
			variable("ENVOY_FLOOR_CENSUS_READER_ADDR", fmt.Sprintf(":%d", clusteredHubFloorCensusPort)),
		},
		"ports":     pulumi.Array{pulumi.Map{"name": pulumi.String(clusteredHubFloorCensusName), "containerPort": pulumi.Int(clusteredHubFloorCensusPort)}},
		"resources": chartResources(clusteredHubFloorCensusCPU, clusteredHubFloorCensusMemory),
		"securityContext": pulumi.Map{
			"runAsUser":                pulumi.Int(clusteredHubTailnetUID),
			"runAsGroup":               pulumi.Int(clusteredHubTailnetUID),
			"runAsNonRoot":             pulumi.Bool(true),
			"allowPrivilegeEscalation": pulumi.Bool(false),
			"capabilities":             pulumi.Map{"drop": pulumi.StringArray{pulumi.String("ALL")}},
			"seccompProfile":           pulumi.Map{"type": pulumi.String("RuntimeDefault")},
		},
	}
}
