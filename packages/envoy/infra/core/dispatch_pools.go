package core

import (
	"math"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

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

const (
	dispatchLeasePoolSetting      = "DISPATCH_POOL_SIZE_LEASES"
	dispatchSharedPoolSetting     = "DISPATCH_POOL_SIZE_SHARED"
	dispatchIndexBuildConnections = 6
	dispatchWorkerLeaseCallers    = 50
)

// DefaultDispatchConnections is the connection demand of a process running all roles at default pool sizes.
const DefaultDispatchConnections = 142

type dispatchPoolRow struct {
	name        string
	roles       roles.Set
	setting     string
	defaultSize int
	floor       int
	field       func(*DispatchPoolSizesArgs) **int
}

var dispatchSharedPool = dispatchPoolRow{
	"shared", roles.All, dispatchSharedPoolSetting, 48, 3, func(s *DispatchPoolSizesArgs) **int { return &s.Shared },
}

var dispatchPoolTable = [...]dispatchPoolRow{
	dispatchSharedPool,
	{"health", roles.All, "", 1, 0, nil},
	{"health retirement", roles.All, "", 1, 0, nil},
	{"registry", roles.All, "", 1, 0, nil},
	{"event horizon", roles.Of(roles.API, roles.Worker), "DISPATCH_POOL_SIZE_EVENT_HORIZON", 2, 1, func(s *DispatchPoolSizesArgs) **int { return &s.EventHorizon }},
	{"event wakes", roles.All, "", 1, 0, nil},
	{"rooms", roles.All, "DISPATCH_POOL_SIZE_ROOMS", 4, 1, func(s *DispatchPoolSizesArgs) **int { return &s.Rooms }},
	{"room appends", roles.All, "DISPATCH_POOL_SIZE_ROOM_APPENDS", 8, 1, func(s *DispatchPoolSizesArgs) **int { return &s.RoomAppends }},
	{"compaction", roles.All, "DISPATCH_POOL_SIZE_COMPACTION", 2, 1, func(s *DispatchPoolSizesArgs) **int { return &s.Compaction }},
	{"lease", roles.All, dispatchLeasePoolSetting, dispatchWorkerLeaseCallers, 0, func(s *DispatchPoolSizesArgs) **int { return &s.Leases }},
	{"outbox", roles.Of(roles.Worker), "DISPATCH_POOL_SIZE_OUTBOX", 2, 2, func(s *DispatchPoolSizesArgs) **int { return &s.Outbox }},
	{"delivery relay", roles.Of(roles.Worker), "", 4, 0, nil},
	{"display tree fill", roles.Of(roles.Worker), "DISPATCH_POOL_SIZE_TEXT_TREES", 2, 1, func(s *DispatchPoolSizesArgs) **int { return &s.TextTrees }},
	{"GitHub bulk GraphQL", roles.Of(roles.Worker), "", 4, 0, nil},
	{"GitHub targeted GraphQL", roles.Of(roles.API, roles.Worker), "", 4, 0, nil},
	{"document checks", roles.All, "", 3, 0, nil},
	{"HNSW freeze", roles.Of(roles.Worker), "", 1, 0, nil},
	{"background index builds", roles.Of(roles.Worker), "", dispatchIndexBuildConnections, 0, nil},
	{"listener: hub", roles.All, "", 1, 0, nil},
	{"listener: room-sync sender", roles.All, "", 1, 0, nil},
	{"listener: event relay", roles.Of(roles.API), "", 1, 0, nil},
	{"listener: outbox LISTEN", roles.Of(roles.Worker), "", 1, 0, nil},
}

func (row dispatchPoolRow) override(sizes *DispatchPoolSizesArgs) *int {
	if sizes == nil || row.field == nil {
		return nil
	}
	return *row.field(sizes)
}

func (row dispatchPoolRow) indexBuildsShare(mask roles.Set) int {
	if row.setting == dispatchSharedPoolSetting && mask.Has(roles.Worker) {
		return dispatchIndexBuildConnections
	}
	return 0
}

func (row dispatchPoolRow) floorFor(mask roles.Set) int {
	if row.setting == dispatchLeasePoolSetting {
		return row.defaultFor(mask)
	}
	return row.floor + row.indexBuildsShare(mask)
}

func (row dispatchPoolRow) defaultFor(mask roles.Set) int {
	if row.setting == dispatchLeasePoolSetting && !mask.Has(roles.Worker) {
		return 0
	}
	return row.defaultSize
}

func ValidateDispatchPoolSizes(mask roles.Set, sizes *DispatchPoolSizesArgs, refuse func(string, ...any) error) error {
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
			if share := row.indexBuildsShare(mask); share != 0 {
				return refuse("pool %s (%s) size %d is below its floor of %d: an entry whose roles include worker takes the %d connections of its background index builds out of the shared pool; raise it to %d or more, or unset it", row.name, row.setting, *size, floor, share, floor)
			}
			return refuse("pool %s (%s) size %d is below its floor of %d", row.name, row.setting, *size, floor)
		}
		if *size > math.MaxInt32 {
			return refuse("pool %s (%s) size %d exceeds the maximum of %d", row.name, row.setting, *size, math.MaxInt32)
		}
	}
	return nil
}

func (row dispatchPoolRow) demandFor(mask roles.Set, sizes *DispatchPoolSizesArgs) int {
	size := row.defaultFor(mask)
	if override := row.override(sizes); override != nil {
		size = *override
	}
	return size - row.indexBuildsShare(mask)
}

// DispatchSharedPoolCapacity is the shared pool size after reserving connections for background index builds.
func DispatchSharedPoolCapacity(mask roles.Set, sizes *DispatchPoolSizesArgs) int {
	return dispatchSharedPool.demandFor(mask, sizes)
}

// DispatchPoolDemand is the maximum number of connections one process can hold.
// Call it after validating the pool sizes for the process's roles. Tests check
// these sizes against the server's store without adding it to the infrastructure binaries.
func DispatchPoolDemand(mask roles.Set, sizes *DispatchPoolSizesArgs) int {
	total := 0
	for _, row := range &dispatchPoolTable {
		if mask&row.roles == 0 {
			continue
		}
		total += row.demandFor(mask, sizes)
	}
	return total
}

// DispatchRoleEnvironment renders the role selection and the configured pool sizes in order.
func DispatchRoleEnvironment(mask roles.Set, sizes *DispatchPoolSizesArgs) []string {
	return append([]string{"DISPATCH_ROLES=" + mask.String()}, DispatchPoolEnvironment(sizes)...)
}

// DispatchPoolEnvironment renders only explicitly set sizes, including a zero lease size.
func DispatchPoolEnvironment(sizes *DispatchPoolSizesArgs) []string {
	var env []string
	for _, row := range &dispatchPoolTable {
		if size := row.override(sizes); size != nil {
			env = append(env, row.setting+"="+strconv.Itoa(*size))
		}
	}
	return env
}

// DispatchConnectionEnvironment renders the two settings that the server checks together.
func DispatchConnectionEnvironment(budget, processes int) []string {
	if budget == 0 {
		return nil
	}
	return []string{"DISPATCH_CONNECTION_BUDGET=" + strconv.Itoa(budget),
		"DISPATCH_CONNECTION_PROCESSES=" + strconv.Itoa(processes)}
}
