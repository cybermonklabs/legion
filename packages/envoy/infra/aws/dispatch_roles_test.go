package aws

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func fixedDispatchRoles(api, worker int) []DispatchRoleArgs {
	return []DispatchRoleArgs{
		{Name: "web", Roles: []string{"api", "rooms"}, Replicas: &api},
		{Name: "worker", Roles: []string{"worker"}, Replicas: &worker},
	}
}

func TestResolveDispatchRolesKeepsTheLegacyService(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		tailnet  bool
		min, max int
	}{
		{"load balancer", false, 100, 200},
		{"tailnet state lease", true, 0, 100},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := ResolveDispatchRoles(nil, nil, row.tailnet)
			require.NoError(t, err)
			require.Nil(t, got.Worker)
			require.Equal(t, 1, got.API.DesiredCount)
			require.Equal(t, 1024, got.API.CPU)
			require.Equal(t, 4096, got.API.Memory)
			require.Equal(t, row.min, got.API.DeploymentMinimumHealthyPercent)
			require.Equal(t, row.max, got.API.DeploymentMaximumPercent)
			require.Empty(t, got.API.Environment)
			require.Empty(t, got.MigrationEnvironment)
		})
	}
}

func TestResolveDispatchRolesKeepsAllDesiredTasksHealthy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		replicas, maxPercent, rolloutTasks int
	}{
		{2, 150, 3},
		{3, 134, 4},
		{80, 102, 81},
		{101, 101, 102},
		{5000, 101, 5050},
	} {
		got, err := ResolveDispatchRoles(fixedDispatchRoles(row.replicas, 1), nil, false)
		require.NoError(t, err)
		require.Equal(t, row.replicas, got.API.DesiredCount)
		require.Equal(t, 100, got.API.DeploymentMinimumHealthyPercent)
		require.Equal(t, row.maxPercent, got.API.DeploymentMaximumPercent)
		require.Equal(t, row.rolloutTasks, got.API.MaxTasks)
		require.Nil(t, got.API.Autoscaler)
		require.Equal(t, "api,rooms", got.API.Environment["DISPATCH_ROLES"])
		require.Equal(t, "worker", got.Worker.Environment["DISPATCH_ROLES"])
	}
}

// TestResolveDispatchRolesBudgetsBothServicesAtOnce counts three API tasks at
// 78 connections each and two worker tasks at 141 during an update.
func TestResolveDispatchRolesBudgetsBothServicesAtOnce(t *testing.T) {
	t.Parallel()
	entries := fixedDispatchRoles(2, 1)
	got, err := ResolveDispatchRoles(entries, new(516), false)
	require.NoError(t, err)
	require.Equal(t, 516, got.RequiredConnections)
	require.Equal(t, map[string]string{
		"DISPATCH_ROLES": "api,rooms", "DISPATCH_CONNECTION_PROCESSES": "3", "DISPATCH_CONNECTION_BUDGET": "234",
	}, got.API.Environment)
	require.Equal(t, map[string]string{
		"DISPATCH_ROLES": "worker", "DISPATCH_CONNECTION_PROCESSES": "2", "DISPATCH_CONNECTION_BUDGET": "282",
	}, got.Worker.Environment)
	for _, budget := range []int{515, 296} {
		_, err = ResolveDispatchRoles(entries, &budget, false)
		require.ErrorContains(t, err, "516")
		require.ErrorContains(t, err, "connectionBudget")
	}
}

// TestResolveDispatchRolesBudgetsTheAutoscalersMaximum accounts for six API tasks
// at 150% of four. A budget for five API tasks is 672. The services need 750.
func TestResolveDispatchRolesBudgetsTheAutoscalersMaximum(t *testing.T) {
	t.Parallel()
	entries := fixedDispatchRoles(2, 1)
	entries[0].Replicas = nil
	entries[0].Autoscaler = &DispatchAutoscalerArgs{MinReplicas: 2, MaxReplicas: 4, TargetCpuUtilization: 60}
	_, err := ResolveDispatchRoles(entries, new(672), false)
	require.ErrorContains(t, err, "750")
	got, err := ResolveDispatchRoles(entries, new(750), false)
	require.NoError(t, err)
	require.Equal(t, 750, got.RequiredConnections)
	require.Equal(t, 2, got.API.DesiredCount)
	require.Equal(t, 150, got.API.DeploymentMaximumPercent)
	require.Equal(t, 6, got.API.MaxTasks)
	require.EqualValues(t, DispatchAutoscalerArgs{MinReplicas: 2, MaxReplicas: 4, TargetCpuUtilization: 60}, *got.API.Autoscaler)
	entries[0].Autoscaler.TargetCpuUtilization = 90
	require.Equal(t, 60, got.API.Autoscaler.TargetCpuUtilization)
}

func TestResolveDispatchRolesKeepsOneTailnetTaskAndAllowsWorkerScaling(t *testing.T) {
	t.Parallel()
	entries := fixedDispatchRoles(1, 1)
	entries[1].Replicas = nil
	entries[1].Autoscaler = &DispatchAutoscalerArgs{MinReplicas: 2, MaxReplicas: 3, TargetCpuUtilization: 80}
	got, err := ResolveDispatchRoles(entries, nil, true)
	require.NoError(t, err)
	require.Equal(t, 0, got.API.DeploymentMinimumHealthyPercent)
	require.Equal(t, 100, got.API.DeploymentMaximumPercent)
	require.Equal(t, 1, got.API.MaxTasks)
	require.Equal(t, 100, got.Worker.DeploymentMinimumHealthyPercent)
	require.Equal(t, 150, got.Worker.DeploymentMaximumPercent)
	require.Equal(t, 4, got.Worker.MaxTasks)
	require.NotNil(t, got.Worker.Autoscaler)
	_, err = ResolveDispatchRoles(fixedDispatchRoles(2, 1), nil, true)
	require.ErrorContains(t, err, "tailnet")
	entries[0].Replicas = nil
	entries[0].Autoscaler = &DispatchAutoscalerArgs{MinReplicas: 1, MaxReplicas: 1, TargetCpuUtilization: 80}
	_, err = ResolveDispatchRoles(entries, nil, true)
	require.ErrorContains(t, err, "tailnet")
}

// TestResolveDispatchRolesMigrationKeepsAPIOverrides budgets three API tasks at
// 46 connections each and two worker tasks at 119 with the configured overrides.
func TestResolveDispatchRolesMigrationKeepsAPIOverrides(t *testing.T) {
	t.Parallel()
	entries := fixedDispatchRoles(2, 1)
	entries[0].PoolSizes = &DispatchPoolSizesArgs{Shared: new(16), Leases: new(0)}
	entries[1].PoolSizes = &DispatchPoolSizesArgs{Shared: new(24), Outbox: new(4)}
	got, err := ResolveDispatchRoles(entries, new(376), false)
	require.NoError(t, err)
	require.Equal(t, 376, got.RequiredConnections)
	require.Equal(t, "16", got.API.Environment["DISPATCH_POOL_SIZE_SHARED"])
	require.Equal(t, "24", got.Worker.Environment["DISPATCH_POOL_SIZE_SHARED"])
	require.Equal(t, "4", got.Worker.Environment["DISPATCH_POOL_SIZE_OUTBOX"])
	require.Equal(t, map[string]string{
		"DISPATCH_ROLES": "api,rooms", "DISPATCH_POOL_SIZE_SHARED": "16", "DISPATCH_POOL_SIZE_LEASES": "0",
		"DISPATCH_CONNECTION_PROCESSES": "1", "DISPATCH_CONNECTION_BUDGET": "46",
	}, got.MigrationEnvironment)
}

func TestResolveDispatchRolesBudgetsMigrationBesideTheSingleton(t *testing.T) {
	t.Parallel()
	_, err := ResolveDispatchRoles(nil, new(283), true)
	require.ErrorContains(t, err, "284")
	got, err := ResolveDispatchRoles(nil, new(284), true)
	require.NoError(t, err)
	require.Equal(t, 284, got.RequiredConnections)
	require.Equal(t, "1", got.MigrationEnvironment["DISPATCH_CONNECTION_PROCESSES"])
	require.Equal(t, "142", got.MigrationEnvironment["DISPATCH_CONNECTION_BUDGET"])
}

func TestResolveDispatchRolesAcceptsFargateSizes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ cpu, memory int }{
		{256, 512}, {256, 2048}, {512, 3072}, {1024, 7168}, {2048, 16384}, {4096, 30720},
		{8192, 20480}, {16384, 40960}, {32768, 61440}, {32768, 122880}, {32768, 249856},
	} {
		entries := fixedDispatchRoles(2, 1)
		entries[0].Cpu, entries[0].Memory = &row.cpu, &row.memory
		got, err := ResolveDispatchRoles(entries, nil, false)
		require.NoError(t, err)
		require.Equal(t, row.cpu, got.API.CPU)
		require.Equal(t, row.memory, got.API.Memory)
	}
	for _, row := range []struct{ cpu, memory int }{
		{0, 4096}, {256, 1536}, {512, 512}, {1024, 8193}, {2048, 3072}, {4096, 31744},
		{8192, 17408}, {16384, 33792}, {32768, 65536}, {65536, 249856},
	} {
		entries := fixedDispatchRoles(2, 1)
		entries[0].Cpu, entries[0].Memory = &row.cpu, &row.memory
		_, err := ResolveDispatchRoles(entries, nil, false)
		require.ErrorContains(t, err, "Fargate")
	}
}

func TestResolveDispatchRolesRefusesInvalidLayouts(t *testing.T) {
	t.Parallel()
	entries := fixedDispatchRoles(2, 1)
	api, worker := entries[0], entries[1]
	for _, row := range []struct {
		name    string
		entries []DispatchRoleArgs
		want    string
	}{
		{"missing rooms", []DispatchRoleArgs{{Name: "web", Roles: []string{"api"}, Replicas: new(2)}, worker}, "api requires rooms"},
		{"missing API", []DispatchRoleArgs{{Name: "web", Roles: []string{"rooms"}, Replicas: new(2)}, worker}, "rooms requires api"},
		{"unknown role", []DispatchRoleArgs{{Name: "web", Roles: []string{"ui"}, Replicas: new(2)}, worker}, "unknown role"},
		{"no worker", []DispatchRoleArgs{api}, "must include an entry that runs worker"},
		{"worker repeated", []DispatchRoleArgs{api, worker, {Name: "other", Roles: []string{"worker"}, Replicas: new(1)}}, "already runs worker"},
		{"bad name", []DispatchRoleArgs{{Name: "-web", Roles: []string{"api", "rooms"}, Replicas: new(2)}, worker}, "name must be"},
		{"repeated name", []DispatchRoleArgs{api, {Name: "web", Roles: []string{"worker"}, Replicas: new(1)}}, "name repeats"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := ResolveDispatchRoles(row.entries, nil, false)
			require.ErrorContains(t, err, row.want)
		})
	}
}

func TestResolveDispatchRolesRefusesInvalidCounts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		replicas   *int
		autoscaler *DispatchAutoscalerArgs
		want       string
	}{
		{"both count modes", new(1), &DispatchAutoscalerArgs{}, "exactly one"},
		{"no count mode", nil, nil, "exactly one"},
		{"replicas zero", new(0), nil, "replicas"},
		{"above ECS quota", new(5001), nil, "5000"},
		{"autoscaler minimum zero", nil, &DispatchAutoscalerArgs{MinReplicas: 0, MaxReplicas: 3, TargetCpuUtilization: 80}, "minReplicas"},
		{"autoscaler inverted", nil, &DispatchAutoscalerArgs{MinReplicas: 4, MaxReplicas: 3, TargetCpuUtilization: 80}, "maxReplicas"},
		{"autoscaler maximum above ECS quota", nil, &DispatchAutoscalerArgs{MinReplicas: 4, MaxReplicas: 5001, TargetCpuUtilization: 80}, "maxReplicas"},
		{"autoscaler target too high", nil, &DispatchAutoscalerArgs{MinReplicas: 2, MaxReplicas: 3, TargetCpuUtilization: 101}, "targetCpuUtilization"},
	} {
		t.Run(row.name, func(t *testing.T) {
			entries := fixedDispatchRoles(2, 1)
			entries[0].Replicas, entries[0].Autoscaler = row.replicas, row.autoscaler
			_, err := ResolveDispatchRoles(entries, nil, false)
			require.ErrorContains(t, err, row.want)
		})
	}
}

func TestResolveDispatchRolesRefusesInvalidPoolSizesAndBudget(t *testing.T) {
	t.Parallel()
	entries := fixedDispatchRoles(2, 1)
	entries[1].PoolSizes = &DispatchPoolSizesArgs{Shared: new(8)}
	_, err := ResolveDispatchRoles(entries, nil, false)
	require.ErrorContains(t, err, "floor of 9")

	entries = fixedDispatchRoles(2, 1)
	entries[0].PoolSizes = &DispatchPoolSizesArgs{Outbox: new(2)}
	_, err = ResolveDispatchRoles(entries, nil, false)
	require.ErrorContains(t, err, "not open")

	_, err = ResolveDispatchRoles(nil, new(0), false)
	require.ErrorContains(t, err, "connectionBudget")
}

func TestResolveDispatchRolesCanSizeOneCombinedService(t *testing.T) {
	t.Parallel()
	entries := []DispatchRoleArgs{{Name: "web", Roles: []string{"all"}, Replicas: new(2)}}
	got, err := ResolveDispatchRoles(entries, nil, false)
	require.NoError(t, err)
	require.Nil(t, got.Worker)
	require.Equal(t, "all", got.API.Environment["DISPATCH_ROLES"])
	require.Equal(t, 2, got.API.DesiredCount)
	require.Equal(t, 426, got.RequiredConnections)
}
