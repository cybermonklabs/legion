package core

import (
	"fmt"
	"regexp"
)

const (
	FloorCensusProgram    = "/usr/local/bin/envoy-floor-census"
	FloorCensusSeriesPort = 9090
)

var floorCensusHub = regexp.MustCompile(`^(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9.-]+)(:[0-9]{1,5})?$`)

// FloorCensus is the floor census that runs beside the one server of its hub. It reads that server's
// monitoring port at loopback, so the port is opened to nobody for it.
type FloorCensus struct {
	Image, Hub string
}

func (c FloorCensus) Check() error {
	if !floorCensusHub.MatchString(c.Hub) {
		return InputErrorf("floorCensus.hub", "floorCensus.hub is not one host and port with no scheme, credential or path: give the first server of Dispatch's NATS_URLS as that setting writes it (not echoed)")
	}
	return nil
}

func (c FloorCensus) Env(monitorPort int) [][2]string {
	return [][2]string{
		{"ENVOY_FLOOR_CENSUS_HUB", c.Hub},
		{"ENVOY_FLOOR_CENSUS_SERVERS", fmt.Sprintf("http://%s:%d", PrivateMonitorHost, monitorPort)},
		{"ENVOY_FLOOR_CENSUS_METRICS_ADDR", fmt.Sprintf(":%d", FloorCensusSeriesPort)},
	}
}
