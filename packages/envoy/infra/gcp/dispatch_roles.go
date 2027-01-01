package gcp

import (
	"fmt"
	"iter"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/codegraphbases/buildersettings"
	"github.com/sjawhar/envoy/internal/codegraphbases/readprofiles"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

type DispatchRoleArgs struct {
	Name            string                          `pulumi:"name"`
	Roles           []string                        `pulumi:"roles"`
	Replicas        *int                            `pulumi:"replicas,optional"`
	Autoscaler      *DispatchAutoscalerArgs         `pulumi:"autoscaler,optional"`
	Cpu             *string                         `pulumi:"cpu,optional"`
	Memory          *string                         `pulumi:"memory,optional"`
	PdbMinAvailable *int                            `pulumi:"pdbMinAvailable,optional"`
	MaxSurge        *int                            `pulumi:"maxSurge,optional"`
	PoolSizes       *DispatchPoolSizesArgs          `pulumi:"poolSizes,optional"`
	ServiceAccount  *DispatchRoleServiceAccountArgs `pulumi:"serviceAccount,optional"`
	Env             map[string]string               `pulumi:"env,optional"`
}

func (r *DispatchRoleArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "DispatchRole")
	a.Describe(&r.Autoscaler, "A HorizontalPodAutoscaler in place of replicas. "+
		"An update that takes a running entry from replicas to an autoscaler drops it to 1 replica.")
	a.Describe(&r.ServiceAccount, "A dedicated Kubernetes ServiceAccount for a non-API role. Required for codegraph-bases.")
	a.Describe(&r.Env, "Non-secret DISPATCH_CODEGRAPH_* settings for the codegraph-bases role. "+
		"Unless DISPATCH_CODEGRAPH_DISCOVERY_ONLY is 1, the scheduler reads GitHub with the primary GitHub App or with "+
		"DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_PROFILES, owner=PROFILE entries, and never with no credential. "+
		"The profiles need DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_SERVICE, each repository in DISPATCH_CODEGRAPH_PRIVATE_SOURCES a normalized github.com/owner/name with an entry for its owner, "+
		"agentSecretsUrl, agentSecretsAudience, brokerUrl, brokerProxyUrl and brokerCaConfigMap.")
}

type DispatchRoleServiceAccountArgs struct {
	Name                 string `pulumi:"name"`
	GoogleServiceAccount string `pulumi:"googleServiceAccount"`
}

func (*DispatchRoleServiceAccountArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "DispatchRoleServiceAccount")
}

type DispatchAutoscalerArgs struct {
	MinReplicas          int `pulumi:"minReplicas"`
	MaxReplicas          int `pulumi:"maxReplicas"`
	TargetCpuUtilization int `pulumi:"targetCpuUtilization"`
}

func (*DispatchAutoscalerArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "DispatchAutoscaler") }

type DispatchPoolSizesArgs struct {
	Shared         *int `pulumi:"shared,optional"`
	Rooms          *int `pulumi:"rooms,optional"`
	RoomAppends    *int `pulumi:"roomAppends,optional"`
	Compaction     *int `pulumi:"compaction,optional"`
	EventHorizon   *int `pulumi:"eventHorizon,optional"`
	Outbox         *int `pulumi:"outbox,optional"`
	TextTrees      *int `pulumi:"textTrees,optional"`
	Leases         *int `pulumi:"leases,optional"`
	CodegraphBases *int `pulumi:"codegraphBases,optional"`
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
	serviceAccount   *DispatchRoleServiceAccountArgs
	env              map[string]string
}

func (r dispatchRole) hasAPI() bool { return r.roles.Has(roles.API) }

func (r dispatchRole) runsWorker() bool { return r.roles.Has(roles.Worker) }

func (r dispatchRole) runsCodegraphBases() bool { return r.roles.Has(roles.CodegraphBases) }

const (
	dispatchCodegraphOwnerProjectEnv      = "DISPATCH_CODEGRAPH_OWNER_PROJECT"
	dispatchCodegraphGitHubReadServiceEnv = "DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_SERVICE"
)

func codegraphDiscoveryOnly(env map[string]string) bool {
	on, _ := readprofiles.Mode(readprofiles.DiscoveryOnlySetting, env[readprofiles.DiscoveryOnlySetting])
	return on
}

var dispatchCodegraphEnvName = regexp.MustCompile(`^DISPATCH_CODEGRAPH_[A-Z0-9_]+$`)

func dispatchCodegraphAPISetting(name string) bool {
	switch name {
	case "DISPATCH_CODEGRAPH_BUCKETS", "DISPATCH_CODEGRAPH_TEST_BUCKETS",
		"DISPATCH_CODEGRAPH_REGISTRATION_AUDIENCE", "DISPATCH_CODEGRAPH_REGISTRATION_SUBJECT",
		"DISPATCH_CODEGRAPH_AUTHORIZATION_ONLY_SOURCES", "DISPATCH_CODEGRAPH_DISK_PROFILES",
		"DISPATCH_CODEGRAPH_SPOT_CLASS", "DISPATCH_CODEGRAPH_ON_DEMAND_CLASS":
		return true
	default:
		return false
	}
}

func newDispatchRoles(entries []DispatchRoleArgs, s dispatchSettings) ([]dispatchRole, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	resolved := make([]dispatchRole, len(entries))
	seen := make(map[string]struct{}, len(entries))
	accounts := make(map[string]struct{})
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
		case r.hasAPI() && entry.ServiceAccount != nil:
			return nil, refuse("the api entry uses the application ServiceAccount")
		case r.runsCodegraphBases() && covered.Has(roles.CodegraphBases):
			return nil, refuse("an earlier entry already runs codegraph-bases")
		case r.runsCodegraphBases() && (entry.Replicas == nil || *entry.Replicas != 1 || entry.Autoscaler != nil):
			return nil, refuse("codegraph-bases requires exactly one replica with no autoscaler")
		case r.runsCodegraphBases() && entry.ServiceAccount == nil:
			return nil, refuse("codegraph-bases requires serviceAccount")
		case !r.runsCodegraphBases() && len(entry.Env) != 0:
			return nil, refuse("env is only allowed for codegraph-bases")
		case (entry.Replicas == nil) == (entry.Autoscaler == nil):
			return nil, refuse("set exactly one of replicas or autoscaler")
		}
		covered |= mask
		if account := entry.ServiceAccount; account != nil {
			if !dnsLabel(account.Name) {
				return nil, refuse("serviceAccount.name must be a DNS label")
			}
			switch account.Name {
			case "default", s.hostname, s.hostname + "-listener", s.hostname + "-tailnet", dispatchMergeBotRunnerAccount:
				return nil, refuse("serviceAccount.name is reserved for another account")
			}
			if _, duplicate := accounts[account.Name]; duplicate {
				return nil, refuse("serviceAccount.name repeats an earlier entry's account")
			}
			if !googleServiceAccountRule.MatchString(account.GoogleServiceAccount) {
				return nil, refuse("serviceAccount.googleServiceAccount must be <account>@<project>.iam.gserviceaccount.com with valid Google IAM account and project ids")
			}
			accounts[account.Name] = struct{}{}
		}
		for _, name := range slices.Sorted(maps.Keys(entry.Env)) {
			if name == dispatchCodegraphOwnerProjectEnv {
				return nil, refuse("%s is set by codegraphOwnerProject on the api workload", name)
			}
			if !dispatchCodegraphEnvName.MatchString(name) {
				return nil, refuse("env key %q must start with DISPATCH_CODEGRAPH_ and have a suffix of uppercase letters, digits, or underscores", name)
			}
		}
		if r.runsCodegraphBases() {
			if err := refuseDispatchSchedulerSettings(s, entry.Env, refuse); err != nil {
				return nil, err
			}
		}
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
		r.serviceAccount, r.env = entry.ServiceAccount, entry.Env
		resolved[i] = r
	}
	for _, role := range [...]roles.Role{roles.API, roles.Rooms, roles.Worker} {
		if !covered.Has(role) {
			return nil, core.InputErrorf("roles", "roles must include an entry that runs %s", roles.Set(role))
		}
	}
	return resolved, nil
}

// refuseDispatchSchedulerSettings holds a scheduler entry's settings to what the scheduler refuses
// at startup (configureCodegraph in cmd/dispatch): each mode setting 1 or unset, no builder or
// GitHub read setting in discovery-only mode, every setting the mode requires, and a GitHub read
// with a credential.
func refuseDispatchSchedulerSettings(s dispatchSettings, env map[string]string, refuse func(string, ...any) error) error {
	discoveryOnly, err := readprofiles.Mode(readprofiles.DiscoveryOnlySetting, env[readprofiles.DiscoveryOnlySetting])
	if err != nil {
		return refuse("%v", err)
	}
	if discoveryOnly {
		for _, name := range readprofiles.DiscoveryOnlyRefused() {
			if strings.TrimSpace(env[name]) != "" {
				return refuse("%s cannot be set in discovery-only mode: the scheduler reads no GitHub and schedules no builder Job there", name)
			}
		}
	}
	for _, name := range readprofiles.Required(discoveryOnly, env[readprofiles.ManagerKubeconfigSetting]) {
		if strings.TrimSpace(env[name]) == "" {
			return refuse("%s is required for codegraph-bases", name)
		}
	}
	if discoveryOnly {
		return nil
	}
	if _, err := readprofiles.Mode(readprofiles.TestOnlySetting, env[readprofiles.TestOnlySetting]); err != nil {
		return refuse("%v", err)
	}
	if err := dispatchSchedulerBuilderRefusal(env); err != nil {
		return refuse("%v", err)
	}
	if strings.TrimSpace(env[readprofiles.Setting]) != "" || strings.TrimSpace(env[dispatchCodegraphGitHubReadServiceEnv]) != "" {
		return refuseDispatchSchedulerGitHubRead(s, env, refuse)
	}
	if s.appClientID == "" {
		return refuse("codegraph-bases reads GitHub only with a credential: set the primary GitHub App (appClientId) or %s on the entry", readprofiles.Setting)
	}
	return nil
}

// dispatchSchedulerBuilderRefusal holds a scheduler entry's builder settings to the values the
// scheduler accepts at startup (configureCodegraph in cmd/dispatch), with the same rules: the
// regional bucket pairs, the disk profiles, the probe workers on the spot class, the builder
// broker's URL, and the source bundle bucket and fallback repositories when either is set.
func dispatchSchedulerBuilderRefusal(env map[string]string) error {
	get := func(name string) string { return strings.TrimSpace(env[name]) }
	production, err := buildersettings.BucketPair(buildersettings.BucketsSetting, get(buildersettings.BucketsSetting))
	if err != nil {
		return err
	}
	test, err := buildersettings.BucketPair(buildersettings.TestBucketsSetting, get(buildersettings.TestBucketsSetting))
	if err != nil {
		return err
	}
	if err := buildersettings.TestBucketsRefusal(production, test); err != nil {
		return err
	}
	if _, err := buildersettings.ParseDiskProfiles(get(buildersettings.DiskProfilesSetting)); err != nil {
		return fmt.Errorf("%s: %w", buildersettings.DiskProfilesSetting, err)
	}
	if _, err := buildersettings.ProbeWorkers(get(buildersettings.ProbeWorkersSetting), get("DISPATCH_CODEGRAPH_SPOT_CLASS")); err != nil {
		return fmt.Errorf("%s: %w", buildersettings.ProbeWorkersSetting, err)
	}
	if err := buildersettings.BrokerURLRefusal(get(buildersettings.BrokerURLSetting)); err != nil {
		return err
	}
	testOnly, err := readprofiles.Mode(readprofiles.TestOnlySetting, env[readprofiles.TestOnlySetting])
	if err != nil {
		return err
	}
	bucketErr, fallbackErr := buildersettings.SourceBundleRefusals(get(buildersettings.SourceBundleBucketSetting),
		buildersettings.List(env[buildersettings.SourceBundleFallbackSetting]), buildersettings.List(env[buildersettings.PrivateSourcesSetting]),
		testOnly, production, test)
	if bucketErr != nil {
		return bucketErr
	}
	return fallbackErr
}

const dispatchConnectionsPerPod = 142

const dispatchLeasePoolSetting = "DISPATCH_POOL_SIZE_LEASES"

const dispatchSharedPoolSetting = "DISPATCH_POOL_SIZE_SHARED"

const dispatchIndexBuildConnections = 6

const dispatchWorkerLeaseCallers = 50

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
	{"shared", roles.All, true, dispatchSharedPoolSetting, 48, 3, func(s *DispatchPoolSizesArgs) **int { return &s.Shared }},
	{"health", roles.All | roles.Set(roles.CodegraphBases), false, "", 1, 0, nil},
	{"health retirement", roles.All | roles.Set(roles.CodegraphBases), false, "", 1, 0, nil},
	{"registry", roles.All, false, "", 1, 0, nil},
	{"event horizon", roles.Set(roles.API | roles.Worker), true, "DISPATCH_POOL_SIZE_EVENT_HORIZON", 2, 1, func(s *DispatchPoolSizesArgs) **int { return &s.EventHorizon }},
	{"event wakes", roles.All, false, "", 1, 0, nil},
	{"rooms", roles.All, true, "DISPATCH_POOL_SIZE_ROOMS", 4, 1, func(s *DispatchPoolSizesArgs) **int { return &s.Rooms }},
	{"room appends", roles.All, true, "DISPATCH_POOL_SIZE_ROOM_APPENDS", 8, 1, func(s *DispatchPoolSizesArgs) **int { return &s.RoomAppends }},
	{"compaction", roles.All, true, "DISPATCH_POOL_SIZE_COMPACTION", 2, 1, func(s *DispatchPoolSizesArgs) **int { return &s.Compaction }},
	{"lease", roles.All | roles.Set(roles.CodegraphBases), true, dispatchLeasePoolSetting, dispatchWorkerLeaseCallers, 0, func(s *DispatchPoolSizesArgs) **int { return &s.Leases }},
	{"outbox", roles.Set(roles.Worker), true, "DISPATCH_POOL_SIZE_OUTBOX", 2, 2, func(s *DispatchPoolSizesArgs) **int { return &s.Outbox }},
	{"delivery relay", roles.Set(roles.Worker), false, "", 4, 0, nil},
	{"display tree fill", roles.Set(roles.Worker), true, "DISPATCH_POOL_SIZE_TEXT_TREES", 2, 1, func(s *DispatchPoolSizesArgs) **int { return &s.TextTrees }},
	{"GitHub bulk GraphQL", roles.Set(roles.Worker), false, "", 4, 0, nil},
	{"GitHub targeted GraphQL", roles.Set(roles.API | roles.Worker), false, "", 4, 0, nil},
	{"document checks", roles.All, false, "", 3, 0, nil},
	{"HNSW freeze", roles.Set(roles.Worker), false, "", 1, 0, nil},
	{"background index builds", roles.Set(roles.Worker), false, "", dispatchIndexBuildConnections, 0, nil},
	{"listener: hub", roles.All | roles.Set(roles.CodegraphBases), false, "", 1, 0, nil},
	{"listener: room-sync sender", roles.All, false, "", 1, 0, nil},
	{"listener: event relay", roles.Set(roles.API), false, "", 1, 0, nil},
	{"listener: outbox LISTEN", roles.Set(roles.Worker), false, "", 1, 0, nil},
	{"codegraph bases", roles.Set(roles.CodegraphBases), true, "DISPATCH_POOL_SIZE_CODEGRAPH_BASES", 2, 1, func(s *DispatchPoolSizesArgs) **int { return &s.CodegraphBases }},
}

func leaseCallersFor(mask roles.Set) int {
	count := 0
	if mask.Has(roles.Worker) {
		count += dispatchWorkerLeaseCallers
	}
	if mask.Has(roles.CodegraphBases) {
		count++
	}
	return count
}

func (row dispatchPoolRow) override(sizes *DispatchPoolSizesArgs) *int {
	if sizes == nil || !row.configurable {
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
		return leaseCallersFor(mask)
	}
	return row.floor + row.indexBuildsShare(mask)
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
			if share := row.indexBuildsShare(mask); share != 0 {
				return refuse("pool %s (%s) size %d is below its floor of %d: an entry whose roles include worker takes the %d connections of its background index builds out of the shared pool; raise it to %d or more, or unset it", row.name, row.setting, *size, floor, share, floor)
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
		total += size - row.indexBuildsShare(mask)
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
	term dispatchRoleConnectionTerm
	pods dispatchPodCounts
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
			yield(dispatchWorkload{dispatchRoleConnectionTerm{s.hostname, pods.total(), dispatchConnectionsPerPod, migrateJob}, pods})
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
			if !yield(dispatchWorkload{term, pods}) {
				return
			}
		}
	}
}
