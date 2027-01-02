package topology

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// AddLanesVariable names the lanes of the notification stream that apply adds.
const AddLanesVariable = "ENVOY_TOPOLOGY_ADD_LANES"

var addableLanes = []string{native.SessionListPrefix + "*", native.NoticePrefix + ">", native.DeadLetterPrefix + "*.*", native.BrokerWakePrefix + ">", bus.PrivateLegionWakeSubjects()}

func lanesToAdd(setting, set string) ([]string, error) {
	setting = strings.TrimSpace(setting)
	if setting == "" {
		return nil, nil
	}
	if set == topology.NativeSet {
		return nil, fmt.Errorf("%s names lanes of the notification stream, which belongs on %s, and the run is for --set %s", AddLanesVariable, otherServers(set), set)
	}
	lanes := strings.Split(setting, ",")
	for i, lane := range lanes {
		lanes[i] = strings.TrimSpace(lane)
	}
	if err := CheckLanes(AddLanesVariable, lanes); err != nil {
		return nil, err
	}
	return lanes, nil
}

// CheckLanes refuses a lane that apply never adds. setting is where the lanes stand.
func CheckLanes(setting string, lanes []string) error {
	for _, lane := range lanes {
		if !slices.Contains(addableLanes, lane) {
			return fmt.Errorf("%s names %q, and the lanes it may name are %s", setting, lane, strings.Join(addableLanes, ", "))
		}
	}
	return nil
}
