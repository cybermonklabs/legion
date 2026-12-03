package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

type jobID int

const (
	jobListenerHub jobID = iota
	jobRoomSync
	jobSchemaInstaller
	jobStartupAnnouncer
	jobPprof
	jobNATSStreamKeeper
	jobSignIn
	jobServiceTokens
	jobKeywordFill
	jobSchemaAdmission
	jobGitHubRateReading
	jobOutboxPublisher
	jobEmbeddingQueue
	jobEmbeddingProjectKeyFill
	jobSearchItemsWorker
	jobSearchItemsFill
	jobSettlementResumption
	jobTermStatisticsRefresh
	jobTaskProgressReconciliation
	jobReferenceExcerptReconciliation
	jobCompactionSweep
	jobDisplayTreeFill
	jobEditNotices
	jobBlockIndexReconciliation
	jobDecisionStep
	jobRefsFormsReconciliation
	jobIssueAskRepair
	jobGitHubReadsCopy
	jobWebhookRedelivery
	jobCIReconcile
	jobCIVerify
	jobMergeWindowReconcile
	jobArchitectureImport
	jobDeliveryReconcile
	jobDeliveryIntakes
	jobLegionIntake
	jobSearchCoverageCounts
	jobSuggestionOutcomeSweep
	jobLegionFacts
	jobMaintenanceSweep
	jobDeliveryResume
	jobRegistryPrune
)

const (
	apiRole               = roles.Set(roles.API)
	roomsRole             = roles.Set(roles.Rooms)
	workerRole            = roles.Set(roles.Worker)
	parentStatusFixCaller = "parent status fix"
)

// A job's role mask is inclusive: a process with any of those roles can start it.
// Configuration may leave a job idle, but its lease callers are still reserved.
var jobs = [...]struct {
	name    string
	roles   roles.Set
	callers []string
}{
	jobListenerHub:                    {"listener hub", roles.All, nil},
	jobRoomSync:                       {"room sync", roles.All, nil},
	jobSchemaInstaller:                {"schema installer", roles.All, nil},
	jobStartupAnnouncer:               {"startup announcer", roles.All, nil},
	jobPprof:                          {"pprof", roles.All, nil},
	jobNATSStreamKeeper:               {"NATS stream keeper", roles.All, nil},
	jobSignIn:                         {"sign-in discovery", apiRole, nil},
	jobServiceTokens:                  {"service token discovery", apiRole, nil},
	jobKeywordFill:                    {"keyword fill", apiRole, textversions.LeaseCallers()},
	jobSchemaAdmission:                {"schema admission", roomsRole, nil},
	jobGitHubRateReading:              {"GitHub rate reading", apiRole | workerRole, nil},
	jobOutboxPublisher:                {"outbox publisher", workerRole, nil},
	jobEmbeddingQueue:                 {"embedding queue", workerRole, nil},
	jobEmbeddingProjectKeyFill:        {"embedding project-key fill", workerRole, []string{"embeddings project key fill"}},
	jobSearchItemsWorker:              {"search items worker", workerRole, nil},
	jobSearchItemsFill:                {"search items fill", workerRole, []string{"search items fill"}},
	jobSettlementResumption:           {"settlement resumption", workerRole, []string{"settlement resumption"}},
	jobTermStatisticsRefresh:          {"term statistics refresh", workerRole, []string{"search term statistics"}},
	jobTaskProgressReconciliation:     {"task progress reconciliation", workerRole, nil},
	jobReferenceExcerptReconciliation: {"reference excerpt reconciliation", workerRole, []string{"reference excerpts"}},
	jobCompactionSweep:                {"compaction sweep", workerRole, []string{"document compaction"}},
	jobDisplayTreeFill:                {"display tree fill", workerRole, []string{"text tree fill"}},
	jobEditNotices:                    {"edit notices", workerRole, []string{"edit notices"}},
	jobBlockIndexReconciliation:       {"block index reconciliation", workerRole, []string{"block index"}},
	jobDecisionStep:                   {"decision step", workerRole, nil},
	jobRefsFormsReconciliation:        {"refs forms reconciliation", workerRole, []string{"refs forms"}},
	jobIssueAskRepair:                 {"issue ask repair", workerRole, []string{"issue ask repair"}},
	jobGitHubReadsCopy:                {"GitHub reads copy", workerRole, nil},
	jobWebhookRedelivery:              {"webhook redelivery sweep", workerRole, []string{"webhook redelivery"}},
	jobCIReconcile:                    {"CI reconcile", workerRole, []string{"CI reconcile"}},
	jobCIVerify:                       {"CI verify", workerRole, []string{"CI verify"}},
	jobMergeWindowReconcile:           {"merge window reconcile", workerRole, []string{"merge window reconcile"}},
	jobArchitectureImport:             {"architecture import", workerRole, []string{"architecture import"}},
	jobDeliveryReconcile:              {"delivery reconcile", workerRole, []string{"delivery reconcile"}},
	jobDeliveryIntakes:                {"delivery intakes", workerRole, delivery.IntakeLeaseCallers()},
	jobLegionIntake:                   {"Legion state intake", workerRole, legion.LeaseCallers()},
	jobSearchCoverageCounts:           {"search coverage counts", workerRole, nil},
	jobSuggestionOutcomeSweep:         {"suggestion outcome sweep", workerRole, nil},
	jobLegionFacts:                    {"Legion facts", workerRole, []string{"Legion facts"}},
	jobMaintenanceSweep:               {"maintenance sweep", workerRole, []string{"maintenance sweep"}},
	jobDeliveryResume:                 {"delivery resume", workerRole, []string{"delivery resume"}},
	jobRegistryPrune:                  {"registry prune", workerRole, []string{"process registry prune"}},
}

func leaseCallersOf(set roles.Set) []string {
	callers := make([]string, 0, store.LeaseCallersFor(set))
	if set != 0 {
		callers = append(callers, parentStatusFixCaller)
	}
	for _, job := range jobs {
		if set&job.roles != 0 {
			callers = append(callers, job.callers...)
		}
	}
	return callers
}

type bootLeases struct {
	jobs            [len(jobs)]*store.LeasePool
	parentStatusFix *store.LeasePool
	deliveryIntakes delivery.IntakeLeases
	legionIntake    delivery.DurableLeases
}

// reserveBootLeases does not dial Postgres. A consumer receives no reservation
// outside its roles; a consumer with concurrent lease users reserves all of them.
func reserveBootLeases(set roles.Set, callers *store.LeaseCallers) (bootLeases, error) {
	var leases bootLeases
	var err error
	leases.parentStatusFix, err = callers.For(parentStatusFixCaller)
	if err != nil {
		return bootLeases{}, err
	}
	for id, job := range jobs {
		if set&job.roles == 0 || len(job.callers) == 0 {
			continue
		}
		switch jobID(id) {
		case jobDeliveryIntakes:
			leases.deliveryIntakes, err = delivery.ReserveIntakeLeases(callers)
		case jobLegionIntake:
			leases.legionIntake, err = legion.ReserveLeases(callers)
		case jobKeywordFill:
			leases.jobs[id], err = textversions.ReserveLeases(callers)
		default:
			leases.jobs[id], err = callers.ForAll(job.callers...)
		}
		if err != nil {
			return bootLeases{}, fmt.Errorf("reserve lease callers for %s: %w", job.name, err)
		}
	}
	return leases, nil
}

// jobRunner is used on the boot goroutine. The jobs themselves do not write its log.
type jobRunner struct {
	roles   roles.Set
	started []string
}

func (r *jobRunner) allows(id jobID) bool {
	if id < 0 || int(id) >= len(jobs) || jobs[id].name == "" {
		panic(fmt.Sprintf("dispatch: unknown job %d", id))
	}
	return r.roles&jobs[id].roles != 0
}

// recordJob also accounts for helpers that start their own goroutines after
// synchronous setup (the profiler, NATS stream keeper and the intakes).
func (r *jobRunner) recordJob(id jobID) bool {
	if !r.allows(id) {
		return false
	}
	r.started = append(r.started, jobs[id].name)
	return true
}

func (r *jobRunner) startJob(id jobID, fn func()) {
	if r.recordJob(id) {
		go fn()
	}
}

// startTrackedJob returns nil when the job does not start.
func (r *jobRunner) startTrackedJob(id jobID, fn func()) <-chan struct{} {
	if !r.allows(id) {
		return nil
	}
	done := make(chan struct{})
	r.startJob(id, func() {
		defer close(done)
		fn()
	})
	return done
}

func waitForJob(done <-chan struct{}) {
	if done != nil {
		<-done
	}
}

func logProcessRoles(ctx context.Context, boot bootConfig, callers int, process string) {
	var attrs [12]slog.Attr // roles, up to eight configurable pool sizes, and three totals/identifiers
	fields := append(attrs[:0], slog.String("roles", boot.Roles.String()))
	defaults := store.DefaultPoolSizes(boot.Roles)
	pools := poolSizeSettings(&defaults)
	for i, override := range poolSizeSettings(&boot.PoolSizes) {
		size := *override.size
		if size == nil {
			size = *pools[i].size
		}
		if size != nil {
			fields = append(fields, slog.Int(override.logKey, *size))
		}
	}
	fields = append(fields,
		slog.Int("connections", store.ConnectionsFor(boot.Roles, boot.PoolSizes)),
		slog.Int("lease_callers", callers),
		slog.String("process", process),
	)
	slog.LogAttrs(ctx, slog.LevelInfo, "dispatch: roles", fields...)
}
