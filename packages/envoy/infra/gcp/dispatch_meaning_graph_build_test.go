package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
)

// Unset, the meaning graph build's three inputs leave existing pods unchanged, and the server
// takes its own defaults. Set, each reaches the app alone, in every mode that runs Dispatch.
func TestTheMeaningGraphBuildInputsRenderTheirSettings(t *testing.T) {
	t.Parallel()
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			unset, err := runDispatch(t, mode.args(), true)
			require.NoError(t, err)
			unsetEnv := appEnv(t, unset)
			for _, name := range []string{"DISPATCH_MEANING_GRAPH_BUILD_MEMORY", "DISPATCH_MEANING_GRAPH_BUILD_CPUS", "DISPATCH_MEANING_GRAPH_BUILD_WORKERS"} {
				require.NotContains(t, unsetEnv, name)
			}

			args := mode.args()
			args.MeaningGraphBuildMemory = pulumi.StringRef("52GB")
			args.MeaningGraphBuildCpus = pulumi.IntRef(4)
			args.MeaningGraphBuildWorkers = pulumi.IntRef(0)
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			env := appEnv(t, m)
			require.Equal(t, "52GB", env["DISPATCH_MEANING_GRAPH_BUILD_MEMORY"])
			require.Equal(t, "4", env["DISPATCH_MEANING_GRAPH_BUILD_CPUS"])
			require.Equal(t, "0", env["DISPATCH_MEANING_GRAPH_BUILD_WORKERS"])
			requireOnlyTheAppEnvDiffers(t, unset, m,
				"DISPATCH_MEANING_GRAPH_BUILD_MEMORY", "DISPATCH_MEANING_GRAPH_BUILD_CPUS", "DISPATCH_MEANING_GRAPH_BUILD_WORKERS")
		})
	}
}

func TestTheMeaningSearchInputsRenderTheirSettings(t *testing.T) {
	t.Parallel()
	variables := []string{"DISPATCH_MEANING_VECTOR_ARMS", "DISPATCH_MEANING_SLOTS", "DISPATCH_MEANING_PREWARM_SCOPE", "DISPATCH_MEANING_PREWARM_SESSIONS"}
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			unset, err := runDispatch(t, mode.args(), true)
			require.NoError(t, err)
			unsetEnv := appEnv(t, unset)
			for _, name := range variables {
				require.NotContains(t, unsetEnv, name)
			}

			args := mode.args()
			args.MeaningVectorArms = pulumi.BoolRef(true)
			args.MeaningSlots = pulumi.IntRef(7)
			args.MeaningPrewarmScope = pulumi.StringRef("rerank")
			args.MeaningPrewarmSessions = pulumi.IntRef(2)
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			env := appEnv(t, m)
			require.Equal(t, "on", env["DISPATCH_MEANING_VECTOR_ARMS"])
			require.Equal(t, "7", env["DISPATCH_MEANING_SLOTS"])
			require.Equal(t, "rerank", env["DISPATCH_MEANING_PREWARM_SCOPE"])
			require.Equal(t, "2", env["DISPATCH_MEANING_PREWARM_SESSIONS"])
			requireOnlyTheAppEnvDiffers(t, unset, m, variables...)
		})
	}
}

func TestAFalseMeaningVectorArmsRendersOff(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	args.MeaningVectorArms = pulumi.BoolRef(false)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	require.Equal(t, "off", appEnv(t, m)["DISPATCH_MEANING_VECTOR_ARMS"])
}

func TestTheMeaningInputsTakeWhatDispatchTakesAtBoot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit func(*gcp.DispatchArgs)
	}{
		{"the least build memory", func(a *gcp.DispatchArgs) { a.MeaningGraphBuildMemory = pulumi.StringRef("64MB") }},
		{"the most build memory", func(a *gcp.DispatchArgs) { a.MeaningGraphBuildMemory = pulumi.StringRef("2147483647kB") }},
		{"the most build memory with workers", func(a *gcp.DispatchArgs) {
			a.MeaningGraphBuildMemory = pulumi.StringRef("44GB")
			a.MeaningGraphBuildCpus = pulumi.IntRef(9)
			a.MeaningGraphBuildWorkers = pulumi.IntRef(8)
		}},
		{"the default prewarm scope and one session", func(a *gcp.DispatchArgs) {
			a.MeaningPrewarmScope = pulumi.StringRef("graphs")
			a.MeaningPrewarmSessions = pulumi.IntRef(1)
		}},
		{"the least meaning slots", func(a *gcp.DispatchArgs) { a.MeaningSlots = pulumi.IntRef(2) }},
		{"the most meaning slots the default pool serves", func(a *gcp.DispatchArgs) { a.MeaningSlots = pulumi.IntRef(7) }},
		{"more meaning slots in a larger pool where api runs", func(a *gcp.DispatchArgs) {
			*a = *dispatchRoleArgs()
			a.Roles[0].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(59)}
			a.MeaningSlots = pulumi.IntRef(11)
		}},
		{"the most meaning slots where api runs without worker, beside a small pool where api does not run", func(a *gcp.DispatchArgs) {
			*a = *dispatchRoleArgs()
			a.Roles[1].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(11)}
			a.MeaningSlots = pulumi.IntRef(8)
		}},
		{"values with whitespace at either end", func(a *gcp.DispatchArgs) {
			a.MeaningGraphBuildMemory = pulumi.StringRef(" 44GB\n")
			a.MeaningPrewarmScope = pulumi.StringRef(" rerank ")
		}},
		{"blank values, which mean the defaults", func(a *gcp.DispatchArgs) {
			a.MeaningGraphBuildMemory = pulumi.StringRef("")
			a.MeaningPrewarmScope = pulumi.StringRef(" ")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			row.edit(args)
			_, err := gcp.ResolveDispatch(args)
			require.NoError(t, err)
		})
	}
}

func TestTheMeaningInputsRefuseWhatDispatchRefusesAtBoot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, input, want string
		edit              func(*gcp.DispatchArgs)
	}{
		{"a build memory with a Kubernetes unit", "meaningGraphBuildMemory", `meaningGraphBuildMemory "44Gi" is no PostgreSQL size`,
			func(a *gcp.DispatchArgs) { a.MeaningGraphBuildMemory = pulumi.StringRef("44Gi") }},
		{"a build memory above PostgreSQL's largest", "meaningGraphBuildMemory", `meaningGraphBuildMemory "2TB" is more than PostgreSQL's largest maintenance_work_mem, 2147483647kB`,
			func(a *gcp.DispatchArgs) { a.MeaningGraphBuildMemory = pulumi.StringRef("2TB") }},
		{"a build memory past int64", "meaningGraphBuildMemory", "is more than PostgreSQL's largest maintenance_work_mem",
			func(a *gcp.DispatchArgs) { a.MeaningGraphBuildMemory = pulumi.StringRef("99999999999999999999kB") }},
		{"a build memory below the least", "meaningGraphBuildMemory", `meaningGraphBuildMemory "65535kB" is under 64MB`,
			func(a *gcp.DispatchArgs) { a.MeaningGraphBuildMemory = pulumi.StringRef("65535kB") }},
		{"a build memory above the ceiling with a worker", "meaningGraphBuildMemory", `meaningGraphBuildMemory "45GB" is more than 44GB with meaningGraphBuildWorkers 1`,
			func(a *gcp.DispatchArgs) {
				a.MeaningGraphBuildMemory = pulumi.StringRef("45GB")
				a.MeaningGraphBuildCpus = pulumi.IntRef(2)
				a.MeaningGraphBuildWorkers = pulumi.IntRef(1)
			}},
		{"no build CPU", "meaningGraphBuildCpus", "meaningGraphBuildCpus 0 must be at least 1",
			func(a *gcp.DispatchArgs) { a.MeaningGraphBuildCpus = pulumi.IntRef(0) }},
		{"fewer build CPUs than a build with its workers takes", "meaningGraphBuildCpus", "meaningGraphBuildCpus 4 is under 1 + meaningGraphBuildWorkers 4",
			func(a *gcp.DispatchArgs) {
				a.MeaningGraphBuildCpus = pulumi.IntRef(4)
				a.MeaningGraphBuildWorkers = pulumi.IntRef(4)
			}},
		{"build workers without build CPUs", "meaningGraphBuildCpus", "meaningGraphBuildCpus 1 (its value when unset) is under 1 + meaningGraphBuildWorkers 1",
			func(a *gcp.DispatchArgs) { a.MeaningGraphBuildWorkers = pulumi.IntRef(1) }},
		{"a negative build worker count", "meaningGraphBuildWorkers", "meaningGraphBuildWorkers -1 must be from 0 to 8",
			func(a *gcp.DispatchArgs) { a.MeaningGraphBuildWorkers = pulumi.IntRef(-1) }},
		{"too many build workers", "meaningGraphBuildWorkers", "meaningGraphBuildWorkers 9 must be from 0 to 8",
			func(a *gcp.DispatchArgs) {
				a.MeaningGraphBuildCpus = pulumi.IntRef(10)
				a.MeaningGraphBuildWorkers = pulumi.IntRef(9)
			}},
		{"an unknown prewarm scope", "meaningPrewarmScope", `meaningPrewarmScope "all" must be graphs or rerank`,
			func(a *gcp.DispatchArgs) { a.MeaningPrewarmScope = pulumi.StringRef("all") }},
		{"no prewarm session", "meaningPrewarmSessions", "meaningPrewarmSessions 0 must be a positive integer",
			func(a *gcp.DispatchArgs) { a.MeaningPrewarmSessions = pulumi.IntRef(0) }},
		{"one meaning slot", "meaningSlots", "meaningSlots 1 must be at least 2",
			func(a *gcp.DispatchArgs) { a.MeaningSlots = pulumi.IntRef(1) }},
		{"more meaning slots than the default pool serves", "meaningSlots", "meaningSlots 8 is too many for the 38 connections of the system pool",
			func(a *gcp.DispatchArgs) { a.MeaningSlots = pulumi.IntRef(8) }},
		{"more meaning slots than the default pool serves where api runs without worker", "meaningSlots", "meaningSlots 9 is too many for the 44 connections of the system pool",
			func(a *gcp.DispatchArgs) {
				*a = *dispatchRoleArgs()
				a.MeaningSlots = pulumi.IntRef(9)
			}},
		{"more meaning slots than the pool where api runs serves", "meaningSlots", "meaningSlots 4 is too many for the 15 connections of the system pool",
			func(a *gcp.DispatchArgs) {
				*a = *dispatchRoleArgs()
				a.Roles[0].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(19)}
				a.MeaningSlots = pulumi.IntRef(4)
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			row.edit(args)
			_, err := gcp.ResolveDispatch(args)
			require.ErrorContains(t, err, row.want)
			requireInputError(t, err, row.input)
		})
	}
}
