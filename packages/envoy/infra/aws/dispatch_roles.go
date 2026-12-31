package aws

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

const (
	dispatchDefaultCPU    = 1024
	dispatchDefaultMemory = 4096
	ecsMaxServiceReplicas = 5000
)

var dispatchRoleName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

type DispatchRoleArgs struct {
	Name       string                  `pulumi:"name"`
	Roles      []string                `pulumi:"roles"`
	Replicas   *int                    `pulumi:"replicas,optional"`
	Autoscaler *DispatchAutoscalerArgs `pulumi:"autoscaler,optional"`
	Cpu        *int                    `pulumi:"cpu,optional"`
	Memory     *int                    `pulumi:"memory,optional"`
	PoolSizes  *DispatchPoolSizesArgs  `pulumi:"poolSizes,optional"`
}

func (r *DispatchRoleArgs) Annotate(a infer.Annotator) {
	a.SetToken("aws", "DispatchRole")
	a.Describe(&r.Name, "A distinct lowercase DNS label for the role entry.")
	a.Describe(&r.Roles, "One entry runs api and rooms and another runs worker. A single entry can run all.")
	a.Describe(&r.Replicas, "Fixed task count. Set exactly one of replicas or autoscaler.")
	a.Describe(&r.Autoscaler, "Target tracking for average ECS service CPU utilization.")
	a.Describe(&r.Cpu, "Fargate CPU units for the whole task, defaults to 1024 (one vCPU).")
	a.Describe(&r.Memory, "Fargate memory in MiB for the whole task, defaults to 4096.")
	a.Describe(&r.PoolSizes, "Optional PostgreSQL pool sizes for each Dispatch process of this entry.")
}

type DispatchAutoscalerArgs struct {
	MinReplicas          int `pulumi:"minReplicas"`
	MaxReplicas          int `pulumi:"maxReplicas"`
	TargetCpuUtilization int `pulumi:"targetCpuUtilization"`
}

func (a *DispatchAutoscalerArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "DispatchAutoscaler")
	an.Describe(&a.MinReplicas, "Minimum task count, also the initial desired count.")
	an.Describe(&a.MaxReplicas, "Maximum desired task count before any deployment surge.")
	an.Describe(&a.TargetCpuUtilization, "Target average ECS service CPU utilization, from 1 to 100 percent.")
}

type DispatchPoolSizesArgs core.DispatchPoolSizesArgs

func (*DispatchPoolSizesArgs) Annotate(a infer.Annotator) { a.SetToken("aws", "DispatchPoolSizes") }

// DispatchServiceRole describes one ECS service. With an autoscaler, DesiredCount is
// the initial count and Application Auto Scaling owns later desired-count changes.
// ECS rounds the deployment maximum down. The percent must rise by at least
// ceil(100/DesiredCount) to allow a replacement to start at the desired count.
type DispatchServiceRole struct {
	Name                            string
	CPU, Memory                     int
	DesiredCount, MaxReplicas       int
	DeploymentMinimumHealthyPercent int
	DeploymentMaximumPercent        int
	MaxTasks                        int
	ConnectionsPerTask              int
	Autoscaler                      *DispatchAutoscalerArgs
	Environment                     map[string]string
}

type DispatchRoleSettings struct {
	API, Worker          *DispatchServiceRole
	MigrationEnvironment map[string]string
	RequiredConnections  int
}

// ResolveDispatchRoles returns the settings used to register the services and migration.
// With no entries it resolves the legacy all-roles service with one task, leaving Worker nil.
// The optional budget is the number of PostgreSQL connections available to these workloads.
// The migration runs with the API entry's pool settings beside the existing services.
func ResolveDispatchRoles(entries []DispatchRoleArgs, budget *int, tailnet bool) (DispatchRoleSettings, error) {
	if budget != nil && *budget <= 0 {
		return DispatchRoleSettings{}, core.InputErrorf("connectionBudget", "connectionBudget must be positive")
	}
	if err := seededPlainInput(struct {
		Roles []DispatchRoleArgs `pulumi:"roles"`
	}{Roles: entries}); err != nil {
		return DispatchRoleSettings{}, err
	}
	var settings DispatchRoleSettings
	var covered roles.Set
	seen := make(map[string]bool, len(entries))
	for i, entry := range entries {
		refuse := func(format string, args ...any) error {
			return core.InputErrorf("roles", "roles[%d] %q: %s", i, entry.Name, fmt.Sprintf(format, args...))
		}
		if !dispatchRoleName.MatchString(entry.Name) {
			return DispatchRoleSettings{}, refuse("name must be a lowercase DNS label")
		}
		if seen[entry.Name] {
			return DispatchRoleSettings{}, refuse("name repeats an earlier entry")
		}
		seen[entry.Name] = true
		mask, badWord, err := roles.ParseWords(slices.Values(entry.Roles))
		if err != nil {
			if badWord >= 0 {
				return DispatchRoleSettings{}, refuse("roles[%d]: %v", badWord, err)
			}
			return DispatchRoleSettings{}, refuse("%v", err)
		}
		isAPI := mask.Has(roles.API)
		switch {
		case isAPI && !mask.Has(roles.Rooms):
			return DispatchRoleSettings{}, refuse("api requires rooms in the same entry")
		case mask.Has(roles.Rooms) && !isAPI:
			return DispatchRoleSettings{}, refuse("rooms requires api in the same entry")
		case mask == roles.All && len(entries) > 1:
			return DispatchRoleSettings{}, refuse("put worker in a separate entry, or give a single entry that runs all roles")
		case isAPI && covered.Has(roles.API):
			return DispatchRoleSettings{}, refuse("an earlier entry already runs api and rooms")
		case mask.Has(roles.Worker) && covered.Has(roles.Worker):
			return DispatchRoleSettings{}, refuse("an earlier entry already runs worker")
		}
		covered |= mask
		service, err := resolveDispatchServiceRole(entry, mask, tailnet && isAPI, refuse)
		if err != nil {
			return DispatchRoleSettings{}, err
		}
		if isAPI {
			settings.API = service
		} else {
			settings.Worker = service
		}
	}
	if len(entries) == 0 {
		settings.API = &DispatchServiceRole{
			CPU: dispatchDefaultCPU, Memory: dispatchDefaultMemory, DesiredCount: 1, MaxReplicas: 1,
			ConnectionsPerTask: core.DefaultDispatchConnections, Environment: make(map[string]string),
		}
		settings.API.setRolloutLimits(tailnet)
	} else if covered != roles.All {
		return DispatchRoleSettings{}, core.InputErrorf("roles", "roles must include an entry that runs %s", roles.All&^covered)
	}

	api := settings.API
	rolloutConnections := api.MaxTasks * api.ConnectionsPerTask
	migrationConnections := (api.MaxReplicas + 1) * api.ConnectionsPerTask
	if worker := settings.Worker; worker != nil {
		rolloutConnections += worker.MaxTasks * worker.ConnectionsPerTask
		migrationConnections += worker.MaxReplicas * worker.ConnectionsPerTask
	}
	settings.RequiredConnections = max(rolloutConnections, migrationConnections)
	if budget != nil && settings.RequiredConnections > *budget {
		return DispatchRoleSettings{}, core.InputErrorf("connectionBudget", "connectionBudget %d is below the required %d connections: services during an ECS rollout can hold %d, and the migration beside running services can hold %d", *budget, settings.RequiredConnections, rolloutConnections, migrationConnections)
	}
	settings.MigrationEnvironment = maps.Clone(api.Environment)
	if budget != nil {
		addDispatchRoleEnv(settings.MigrationEnvironment, core.DispatchConnectionEnvironment(api.ConnectionsPerTask, 1))
		for _, service := range []*DispatchServiceRole{api, settings.Worker} {
			if service != nil {
				addDispatchRoleEnv(service.Environment, core.DispatchConnectionEnvironment(service.MaxTasks*service.ConnectionsPerTask, service.MaxTasks))
			}
		}
	}
	return settings, nil
}

func resolveDispatchServiceRole(entry DispatchRoleArgs, mask roles.Set, tailnet bool, refuse func(string, ...any) error) (*DispatchServiceRole, error) {
	if (entry.Replicas == nil) == (entry.Autoscaler == nil) {
		return nil, refuse("set exactly one of replicas or autoscaler")
	}
	service := &DispatchServiceRole{Name: entry.Name, CPU: dispatchDefaultCPU, Memory: dispatchDefaultMemory}
	if a := entry.Autoscaler; a != nil {
		switch {
		case a.MinReplicas < 1 || a.MinReplicas > ecsMaxServiceReplicas:
			return nil, refuse("autoscaler.minReplicas must be from 1 to %d", ecsMaxServiceReplicas)
		case a.MaxReplicas < a.MinReplicas || a.MaxReplicas > ecsMaxServiceReplicas:
			return nil, refuse("autoscaler.maxReplicas must be from minReplicas (%d) to %d", a.MinReplicas, ecsMaxServiceReplicas)
		case a.TargetCpuUtilization < 1 || a.TargetCpuUtilization > 100:
			return nil, refuse("autoscaler.targetCpuUtilization must be from 1 to 100")
		}
		service.Autoscaler = new(*a)
		service.DesiredCount, service.MaxReplicas = a.MinReplicas, a.MaxReplicas
	} else {
		if *entry.Replicas < 1 || *entry.Replicas > ecsMaxServiceReplicas {
			return nil, refuse("replicas must be from 1 to %d", ecsMaxServiceReplicas)
		}
		service.DesiredCount, service.MaxReplicas = *entry.Replicas, *entry.Replicas
	}
	if tailnet && (service.Autoscaler != nil || service.DesiredCount != 1) {
		return nil, refuse("tailnet shares one Tailscale state lease: set replicas to 1 for the api entry")
	}
	service.setRolloutLimits(tailnet)
	if entry.Cpu != nil {
		service.CPU = *entry.Cpu
	}
	if entry.Memory != nil {
		service.Memory = *entry.Memory
	}
	if !validDispatchFargateSize(service.CPU, service.Memory) {
		return nil, refuse("cpu %d and memory %d MiB are not a supported Linux Fargate task size", service.CPU, service.Memory)
	}
	pools := (*core.DispatchPoolSizesArgs)(entry.PoolSizes)
	if err := core.ValidateDispatchPoolSizes(mask, pools, refuse); err != nil {
		return nil, err
	}
	service.ConnectionsPerTask = core.DispatchPoolDemand(mask, pools)
	service.Environment = make(map[string]string)
	addDispatchRoleEnv(service.Environment, core.DispatchRoleEnvironment(mask, pools))
	return service, nil
}

func (s *DispatchServiceRole) setRolloutLimits(tailnet bool) {
	if tailnet {
		s.DeploymentMaximumPercent, s.MaxTasks = 100, 1
		return
	}
	s.DeploymentMinimumHealthyPercent = 100
	s.DeploymentMaximumPercent = 100 + (100+s.DesiredCount-1)/s.DesiredCount
	s.MaxTasks = s.MaxReplicas * s.DeploymentMaximumPercent / 100
}

func addDispatchRoleEnv(dst map[string]string, env []string) {
	for _, item := range env {
		name, value, _ := strings.Cut(item, "=")
		dst[name] = value
	}
}

func validDispatchFargateSize(cpu, memory int) bool {
	const gib = 1024
	var minimum, maximum, step int
	switch cpu {
	case 256:
		return memory == 512 || memory == gib || memory == 2*gib
	case 512:
		minimum, maximum, step = gib, 4*gib, gib
	case 1024:
		minimum, maximum, step = 2*gib, 8*gib, gib
	case 2048:
		minimum, maximum, step = 4*gib, 16*gib, gib
	case 4096:
		minimum, maximum, step = 8*gib, 30*gib, gib
	case 8192:
		minimum, maximum, step = 16*gib, 60*gib, 4*gib
	case 16384:
		minimum, maximum, step = 32*gib, 120*gib, 8*gib
	case 32768:
		return memory == 60*gib || memory == 120*gib || memory == 244*gib
	default:
		return false
	}
	return memory >= minimum && memory <= maximum && (memory-minimum)%step == 0
}
