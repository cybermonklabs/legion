package topology

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const addLanesEnvVar = "ENVOY_TOPOLOGY_ADD_LANES"

var addableLanes = []string{native.SessionListPrefix + "*", native.NoticePrefix + ">", native.DeadLetterPrefix + "*.*", native.BrokerWakePrefix + ">", bus.PrivateLegionWakeSubjects()}

func lanesToAdd(setting, set string) ([]string, error) {
	setting = strings.TrimSpace(setting)
	if setting == "" {
		return nil, nil
	}
	if set == topology.NativeSet {
		return nil, fmt.Errorf("%s names lanes of the notification stream, which belongs on %s, and the run is for --set %s", addLanesEnvVar, otherServers(set), set)
	}
	lanes := strings.Split(setting, ",")
	for i, lane := range lanes {
		lanes[i] = strings.TrimSpace(lane)
		if !slices.Contains(addableLanes, lanes[i]) {
			return nil, fmt.Errorf("%s names %q, and the lanes it may name are %s", addLanesEnvVar, lanes[i], strings.Join(addableLanes, ", "))
		}
	}
	return lanes, nil
}
