package gcp

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/dispatchsettings/roles"
)

const dispatchPoolsFile = "testdata/dispatch-pools.json"

// DispatchServerPools are the pools that a process of Dispatch opens, as a test of Dispatch writes
// them (packages/envoy/internal/dispatch/store/deploymentpools).
type DispatchServerPools struct {
	ConnectionsPerProcess int `json:"connections_per_process"`
	Table                 []struct {
		Name         string `json:"name"`
		Roles        string `json:"roles"`
		Configurable bool   `json:"configurable"`
		Setting      string `json:"setting"`
		Default      int    `json:"default"`
		Floor        int    `json:"floor"`
	} `json:"table"`
	Roles map[string]struct {
		Defaults map[string]int `json:"defaults"`
		Floors   map[string]int `json:"floors"`
	} `json:"roles"`
	Connections map[string]int `json:"connections"`
}

// ReadDispatchServerPools reads the pools from their file.
func ReadDispatchServerPools(t *testing.T) DispatchServerPools {
	t.Helper()
	raw, err := os.ReadFile(dispatchPoolsFile)
	require.NoError(t, err)
	var pools DispatchServerPools
	require.NoError(t, json.Unmarshal(raw, &pools))
	return pools
}

// Demand is how many connections a process of these roles and sizes opens.
func (p DispatchServerPools) Demand(t *testing.T, mask roles.Set, sizes *DispatchPoolSizesArgs) int {
	t.Helper()
	var set []string
	for i := range dispatchPoolTable {
		if row := &dispatchPoolTable[i]; sizes != nil && row.configurable {
			if size := *row.field(sizes); size != nil {
				set = append(set, fmt.Sprintf(" %s=%d", row.setting, *size))
			}
		}
	}
	slices.Sort(set)
	key := mask.String() + strings.Join(set, "")
	demand, ok := p.Connections[key]
	require.True(t, ok, "%s holds no count for %q: count it in packages/envoy/internal/dispatch/store/deploymentpools, whose test writes the file with -update", dispatchPoolsFile, key)
	return demand
}

func dispatchPoolsCase(t *testing.T, key string) (roles.Set, *DispatchPoolSizesArgs) {
	t.Helper()
	words := strings.Fields(key)
	mask, err := roles.Parse(words[0])
	require.NoError(t, err)
	var sizes DispatchPoolSizesArgs
	for _, word := range words[1:] {
		setting, text, _ := strings.Cut(word, "=")
		size, err := strconv.Atoi(text)
		require.NoError(t, err)
		row := slices.IndexFunc(dispatchPoolTable[:], func(row dispatchPoolRow) bool { return row.configurable && row.setting == setting })
		require.GreaterOrEqual(t, row, 0, "the table has no setting %s", setting)
		*dispatchPoolTable[row].field(&sizes) = &size
	}
	return mask, &sizes
}
