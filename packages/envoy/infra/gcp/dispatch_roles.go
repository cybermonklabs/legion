package gcp

import (
	"fmt"
	"iter"
	"math"
	"slices"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

type DispatchRoleArgs struct {
	Name            string                  `pulumi:"name"`
	Roles           []string                `pulumi:"roles"`
	Replicas        *int                    `pulumi:"replicas,optional"`
	Autoscaler      *DispatchAutoscalerArgs `pulumi:"autoscaler,optional"`
	Cpu             *string                 `pulumi:"cpu,optional"`
	Memory          *string                 `pulumi:"memory,optional"`
	PdbMinAvailable *int                    `pulumi:"pdbMinAvailable,optional"`
	MaxSurge        *int                    `pulumi:"maxSurge,optional"`
	PoolSizes       *DispatchPoolSizesArgs  `pulumi:"poolSizes,optional"`
}

func (r *DispatchRoleArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "DispatchRole")
	a.Describe(&r.Autoscaler, "A HorizontalPodAutoscaler in place of replicas. "+
		"An update that takes a running entry from replicas to an autoscaler drops it to 1 replica.")
}

type DispatchAutoscalerArgs struct {
	MinReplicas          int `pulumi:"minReplicas"`
	MaxReplicas          int `pulumi:"maxReplicas"`
	TargetCpuUtilization int `pulumi:"targetCpuUtilization"`
}

func (*DispatchAutoscalerArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "DispatchAutoscaler") }

type DispatchPoolSizesArgs struct {
	Shared       *int `pulumi:"shared,optional"`
	Rooms        *int `pulumi:"rooms,optional"`
	RoomAppends  *int `pulumi:"roomAppends,optional"`
	Compaction   *int `pulumi:"compaction,optional"`
	EventHorizon *int `pulumi:"eventHorizon,optional"`
	Outbox       *int `pulumi:"outbox,optional"`
	TextTrees    *int `pulumi:"textTrees,optional"`
	Leases       *int `pulumi:"leases,optional"`
}

func (*DispatchPoolSizesArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "DispatchPoolSizes") }

type dispatchRole struct {
	name             string
	roles            roles.Set
	autoscaler       *DispatchAutoscalerArgs
	strategyReplicas int
	maxSurge         int
	pdbMinAvailable  int
	cpu, memory      string
	poolSizes        *DispatchPoolSizesArgs
}

func (r dispatchRole) hasAPI() bool { return r.roles.Has(roles.API) }

func (r dispatchRole) runsWorker() bool { return r.roles.Has(roles.Worker) }

func newDispatchRoles(entries []DispatchRoleArgs, s dispatchSettings) ([]dispatchRole, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	resolved := make([]dispatchRole, len(entries))
	seen := make(map[string]struct{}, len(entries))
	var covered roles.Set
	for i := range entries {
		entry := &entries[i]
		refuse := func(format string, args ...any) error {
			return core.InputErrorf("roles", "roles[%d] %q: %s", i, entry.Name, fmt.Sprintf(format, args...))
		}
		if !dnsLabel(entry.Name) {
			return nil, refuse("name must be a DNS label")
		}
		if _, duplicate := seen[entry.Name]; duplicate {
			return nil, refuse("name repeats an earlier entry")
		}
		seen[entry.Name] = struct{}{}
		switch entry.Name {
		case s.hostname + "-listener", s.hostname + "-tailnet", dispatchMergeWindowName(s), dispatchMigrateJobName(s):
			return nil, refuse("name is reserved for another workload")
		}
		mask, badWord, err := roles.ParseWords(slices.Values(entry.Roles))
		if err != nil {
			if badWord < 0 {
				return nil, refuse("%v", err)
			}
			if entry.Roles[badWord] == "" {
				return nil, refuse("roles[%d]: empty role word", badWord)
			}
			return nil, refuse("roles[%d]: %v", badWord, err)
		}
		r := dispatchRole{name: entry.Name, roles: mask, autoscaler: entry.Autoscaler, maxSurge: dispatchDefaultMaxSurge}
		switch {
		case r.hasAPI() && !mask.Has(roles.Rooms):
			return nil, refuse("api requires rooms in the same entry")
		case mask.Has(roles.Rooms) && !r.hasAPI():
			return nil, refuse("rooms requires api in the same entry")
		case r.hasAPI() && covered.Has(roles.API):
			return nil, refuse("an earlier entry already runs api")
		case r.hasAPI() && entry.Name != s.hostname:
			return nil, refuse("the api entry must be named %q to match hostname", s.hostname)
		case (entry.Replicas == nil) == (entry.Autoscaler == nil):
			return nil, refuse("set exactly one of replicas or autoscaler")
		}
		covered |= mask
		var limit string
		if a := entry.Autoscaler; a != nil {
			switch {
			case a.MinReplicas < minDispatchReplicas:
				return nil, refuse("autoscaler.minReplicas %d must be at least %d", a.MinReplicas, minDispatchReplicas)
			case a.MaxReplicas < a.MinReplicas:
				return nil, refuse("autoscaler.maxReplicas %d must be at least minReplicas (%d)", a.MaxReplicas, a.MinReplicas)
			case a.TargetCpuUtilization < 1 || a.TargetCpuUtilization > 100:
				return nil, refuse("autoscaler.targetCpuUtilization %d must be from 1 to 100", a.TargetCpuUtilization)
			}
			if err := refuseAboveInt32(refuse, "autoscaler.maxReplicas", a.MaxReplicas); err != nil {
				return nil, err
			}
			r.strategyReplicas = a.MinReplicas
			limit = "autoscaler.minReplicas"
		} else {
			if *entry.Replicas < minDispatchReplicas {
				return nil, refuse("replicas %d must be at least %d", *entry.Replicas, minDispatchReplicas)
			}
			if err := refuseAboveInt32(refuse, "replicas", *entry.Replicas); err != nil {
				return nil, err
			}
			r.strategyReplicas = *entry.Replicas
			limit = "replicas"
		}
		if surge := entry.MaxSurge; surge != nil {
			if *surge < 1 {
				return nil, refuse("maxSurge %d must be at least 1", *surge)
			}
			if err := refuseAboveInt32(refuse, "maxSurge", *surge); err != nil {
				return nil, err
			}
			r.maxSurge = *surge
		}
		if budget := entry.PdbMinAvailable; budget != nil {
			if *budget < 1 || *budget > r.strategyReplicas {
				return nil, refuse("pdbMinAvailable %d must be from 1 to %s (%d)", *budget, limit, r.strategyReplicas)
			}
			r.pdbMinAvailable = *budget
		}
		resources := &s.appResources
		r.cpu, r.memory = resources.appCPU, resources.appMemory
		if entry.Cpu != nil || entry.Memory != nil {
			cpu, memory := entry.Cpu, entry.Memory
			if cpu == nil {
				cpu = &resources.appCPU
			}
			if memory == nil {
				memory = &resources.appMemory
			}
			sized, err := newDispatchCPUAndMemory("cpu", "memory", cpu, memory, &resources.proxyCPU, &resources.proxyMemory)
			if err != nil {
				return nil, refuse("%v", err)
			}
			r.cpu, r.memory = sized.appCPU, sized.appMemory
		}
		if err := dispatchPoolSizes(mask, entry.PoolSizes, refuse); err != nil {
			return nil, err
		}
		r.poolSizes = entry.PoolSizes
		resolved[i] = r
	}
	for _, role := range [...]roles.Role{roles.API, roles.Rooms, roles.Worker} {
		if !covered.Has(role) {
			return nil, core.InputErrorf("roles", "roles must include an entry that runs %s", roles.Set(role))
		}
	}
	return resolved, nil
}

const dispatchConnectionsPerPod = 142

const dispatchWorkerLeaseCallers = 52

const dispatchLeasePoolSetting = "DISPATCH_POOL_SIZE_LEASES"

const dispatchSharedPoolSetting = "DISPATCH_POOL_SIZE_SHARED"

const (
	dispatchLivePoolRow   = "live pages"
	dispatchIndexBuildRow = "background index builds"
)

const (
	dispatchRequestPoolConnections = 4
	dispatchRequestPoolFloor       = 2
	dispatchSystemPoolFloor        = 3
)

type dispatchPoolRow struct {
	name         string
	roles        roles.Set
	configurable bool
	setting      string
	defaultSize  int
	floor        int
	field        func(*DispatchPoolSizesArgs) **int
}

var dispatchPoolTable = [...]dispatchPoolRow{
	{"shared", roles.All, true, dispatchSharedPoolSetting, 48, dispatchRequestPoolFloor + dispatchSystemPoolFloor, func(s *DispatchPoolSizesArgs) **int { return &s.Shared }},
	{dispatchLivePoolRow, roles.Set(roles.API | roles.Rooms), false, "", 8, 0, nil},
	{"health", roles.All, false, "", 1, 0, nil},
	{"health retirement", roles.All, false, "", 1, 0, nil},
	{"registry", roles.All, false, "", 1, 0, nil},
	{"event horizon", roles.Set(roles.API | roles.Worker), true, "DISPATCH_POOL_SIZE_EVENT_HORIZON", 2, 1, func(s *DispatchPoolSizesArgs) **int { return &s.EventHorizon }},
	{"event wakes", roles.All, false, "", 1, 0, nil},
	{"rooms", roles.All, true, "DISPATCH_POOL_SIZE_ROOMS", 4, 1, func(s *DispatchPoolSizesArgs) **int { return &s.Rooms }},
	{"room appends", roles.All, true, "DISPATCH_POOL_SIZE_ROOM_APPENDS", 8, 1, func(s *DispatchPoolSizesArgs) **int { return &s.RoomAppends }},
	{"compaction", roles.All, true, "DISPATCH_POOL_SIZE_COMPACTION", 2, 1, func(s *DispatchPoolSizesArgs) **int { return &s.Compaction }},
	{"lease", roles.All, true, dispatchLeasePoolSetting, dispatchWorkerLeaseCallers, 0, func(s *DispatchPoolSizesArgs) **int { return &s.Leases }},
	{"outbox", roles.Set(roles.Worker), true, "DISPATCH_POOL_SIZE_OUTBOX", 2, 2, func(s *DispatchPoolSizesArgs) **int { return &s.Outbox }},
	{"delivery relay", roles.Set(roles.Worker), false, "", 4, 0, nil},
	{"display tree fill", roles.Set(roles.Worker), true, "DISPATCH_POOL_SIZE_TEXT_TREES", 2, 1, func(s *DispatchPoolSizesArgs) **int { return &s.TextTrees }},
	{"GitHub bulk GraphQL", roles.Set(roles.Worker), false, "", 4, 0, nil},
	{"GitHub targeted GraphQL", roles.Set(roles.API | roles.Worker), false, "", 4, 0, nil},
	{"document checks", roles.All, false, "", 3, 0, nil},
	{"HNSW freeze", roles.Set(roles.Worker), false, "", 1, 0, nil},
	{dispatchIndexBuildRow, roles.Set(roles.Worker), false, "", 6, 0, nil},
	{"listener: hub", roles.All, false, "", 1, 0, nil},
	{"listener: outbox LISTEN", roles.Set(roles.Worker), false, "", 1, 0, nil},
}

func leaseCallersFor(mask roles.Set) int {
	if mask.Has(roles.Worker) {
		return dispatchWorkerLeaseCallers
	}
	return 0
}

func (row dispatchPoolRow) override(sizes *DispatchPoolSizesArgs) *int {
	if sizes == nil || !row.configurable {
		return nil
	}
	return *row.field(sizes)
}

func (row dispatchPoolRow) countedBeside(mask roles.Set) (connections int, pools string) {
	if row.setting != dispatchSharedPoolSetting {
		return 0, ""
	}
	var names []string
	for _, beside := range &dispatchPoolTable {
		if (beside.name == dispatchLivePoolRow || beside.name == dispatchIndexBuildRow) && mask&beside.roles != 0 {
			connections += beside.defaultSize
			names = append(names, fmt.Sprintf("the %d of its %s", beside.defaultSize, beside.name))
		}
	}
	return connections, strings.Join(names, " and ")
}

func (row dispatchPoolRow) floorFor(mask roles.Set) int {
	if row.setting == dispatchLeasePoolSetting {
		return leaseCallersFor(mask)
	}
	beside, _ := row.countedBeside(mask)
	return row.floor + beside
}

func (row dispatchPoolRow) defaultFor(mask roles.Set) int {
	if row.setting == dispatchLeasePoolSetting {
		return leaseCallersFor(mask)
	}
	return row.defaultSize
}

func dispatchPoolSizes(mask roles.Set, sizes *DispatchPoolSizesArgs, refuse func(string, ...any) error) error {
	if sizes == nil {
		return nil
	}
	for _, row := range &dispatchPoolTable {
		size := row.override(sizes)
		if size == nil {
			continue
		}
		if mask&row.roles == 0 {
			return refuse("pool %s (%s) is not open for roles %s", row.name, row.setting, mask)
		}
		floor := row.floorFor(mask)
		if row.setting == dispatchLeasePoolSetting && floor == 0 && *size > 0 {
			return refuse("pool %s (%s) has no caller for roles %s", row.name, row.setting, mask)
		}
		if *size < floor {
			if beside, pools := row.countedBeside(mask); beside != 0 {
				return refuse("pool %s (%s) size %d is below its floor of %d: an entry of the roles %s takes %s out of this size; raise it to %d or more, or unset it", row.name, row.setting, *size, floor, mask, pools, floor)
			}
			return refuse("pool %s (%s) size %d is below its floor of %d", row.name, row.setting, *size, floor)
		}
		if err := refuseAboveInt32(refuse, fmt.Sprintf("pool %s (%s) size", row.name, row.setting), *size); err != nil {
			return err
		}
	}
	return nil
}

func refuseAboveInt32(refuse func(string, ...any) error, field string, value int) error {
	if value <= math.MaxInt32 {
		return nil
	}
	return refuse("%s %d exceeds the maximum of %d", field, value, math.MaxInt32)
}

func dispatchRoleDemand(mask roles.Set, sizes *DispatchPoolSizesArgs) int {
	total := 0
	for _, row := range &dispatchPoolTable {
		if mask&row.roles == 0 {
			continue
		}
		size := row.defaultFor(mask)
		if override := row.override(sizes); override != nil {
			size = *override
		}
		beside, _ := row.countedBeside(mask)
		total += size - beside
	}
	return total
}

type dispatchRoleConnectionTerm struct {
	Name                  string
	PodsAtOneTime         uint64
	ConnectionsPerPod     int
	MigrateJobConnections int
}

const dispatchMigrateJobs = 2

func dispatchRolePods(minimum, maximum, previous, maxSurge int, autoscaled, replaceUnderHold bool) dispatchPodCounts {
	strategy := heldReplacementStrategy
	if !replaceUnderHold {
		strategy = dispatchStrategyFor(minimum, maxSurge)
	}
	replicas, old := maximum, max(previous, maximum)
	if autoscaled {
		replicas = old
	}
	return dispatchPodCounts{replicas: replicas, old: old, rolling: strategy.rollingUpdate}
}

type dispatchPodCounts struct {
	replicas, old int
	rolling       *dispatchRollingUpdate
}

func (p dispatchPodCounts) total() uint64 {
	if p.rolling == nil {
		return uint64(p.old)
	}
	return uint64(p.replicas) + uint64(p.rolling.maxSurge) + uint64(p.old)
}

func (p dispatchPodCounts) terms(connections int) []connectionTerm {
	if p.rolling == nil {
		return []connectionTerm{{"pods", p.old, connections}}
	}
	return []connectionTerm{
		{"new pods", p.replicas, connections},
		{"surge pods", p.rolling.maxSurge, connections},
		{"terminating pods", p.old, connections},
	}
}

type dispatchWorkload struct {
	term    dispatchRoleConnectionTerm
	pods    dispatchPodCounts
	subject string
}

func (w dispatchWorkload) processes() int {
	processes := int(w.term.PodsAtOneTime)
	if w.term.MigrateJobConnections > 0 {
		processes += dispatchMigrateJobs
	}
	return processes
}

func (w dispatchWorkload) terms() []connectionTerm {
	terms := w.pods.terms(w.term.ConnectionsPerPod)
	if w.term.MigrateJobConnections > 0 {
		terms = append(terms, connectionTerm{"migrate Jobs", dispatchMigrateJobs, w.term.MigrateJobConnections})
	}
	return terms
}

func dispatchWorkloads(s dispatchSettings, previous map[string]int) iter.Seq[dispatchWorkload] {
	return func(yield func(dispatchWorkload) bool) {
		if len(s.roles) == 0 {
			pods := dispatchRolePods(s.replicas, s.replicas, previous[dispatchServerRole], dispatchDefaultMaxSurge, false, s.replaceUnderHold)
			var migrateJob int
			if s.migrateStep {
				migrateJob = dispatchConnectionsPerPod
			}
			yield(dispatchWorkload{dispatchRoleConnectionTerm{s.hostname, pods.total(), dispatchConnectionsPerPod, migrateJob}, pods, fmt.Sprintf("role entry %q", s.hostname)})
			return
		}
		for _, entry := range s.roles {
			maximum := entry.strategyReplicas
			if entry.autoscaler != nil {
				maximum = entry.autoscaler.MaxReplicas
			}
			term := dispatchRoleConnectionTerm{Name: entry.name, ConnectionsPerPod: dispatchRoleDemand(entry.roles, entry.poolSizes)}
			if s.migrateStep && entry.hasAPI() {
				term.MigrateJobConnections = term.ConnectionsPerPod
			}
			pods := dispatchRolePods(entry.strategyReplicas, maximum, previous[term.budgetKey(s.hostname)], entry.maxSurge, entry.autoscaler != nil, s.replaceUnderHold)
			term.PodsAtOneTime = pods.total()
			if !yield(dispatchWorkload{term, pods, fmt.Sprintf("role entry %q", entry.name)}) {
				return
			}
		}
		if f := s.signInFrontend; f != nil {
			pods := dispatchRolePods(f.replicas, f.replicas, previous[f.name], dispatchDefaultMaxSurge, false, s.replaceUnderHold)
			term := dispatchRoleConnectionTerm{Name: f.name, PodsAtOneTime: pods.total(), ConnectionsPerPod: dispatchRoleDemand(roles.Set(roles.API), nil)}
			yield(dispatchWorkload{term, pods, fmt.Sprintf("signInFrontend %q", f.name)})
		}
	}
}
