package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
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
	jobPriorityMembersFill
	jobPriorityMembersFieldsFill
	jobIssueResolvedFill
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
	jobMergeWindow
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
	// duties are the database lease and hold names, not pool reservations.
	duties []string
}{
	jobListenerHub:                    {"listener hub", roles.All, nil, nil},
	jobRoomSync:                       {"room sync", roles.All, nil, nil},
	jobSchemaInstaller:                {"schema installer", roles.All, nil, nil},
	jobStartupAnnouncer:               {"startup announcer", roles.All, nil, nil},
	jobPprof:                          {"pprof", roles.All, nil, nil},
	jobNATSStreamKeeper:               {"NATS stream keeper", roles.All, nil, nil},
	jobSignIn:                         {"sign-in discovery", apiRole, nil, nil},
	jobServiceTokens:                  {"service token discovery", apiRole, nil, nil},
	jobKeywordFill:                    {"keyword fill", apiRole, textversions.LeaseCallers(), []string{"search-text-versions-fill"}},
	jobSchemaAdmission:                {"schema admission", roomsRole, nil, nil},
	jobGitHubRateReading:              {"GitHub rate reading", apiRole | workerRole, nil, nil},
	jobOutboxPublisher:                {"outbox publisher", workerRole, nil, []string{"dispatch-outbox"}},
	jobEmbeddingQueue:                 {"embedding queue", workerRole, nil, nil},
	jobEmbeddingProjectKeyFill:        {"embedding project-key fill", workerRole, []string{"embeddings project key fill"}, []string{"embeddings-project-key-fill"}},
	jobSearchItemsWorker:              {"search items worker", workerRole, nil, nil},
	jobSearchItemsFill:                {"search items fill", workerRole, []string{"search items fill"}, []string{"search-items-fill"}},
	jobPriorityMembersFill:            {"priority members fill", workerRole, nil, nil},
	jobPriorityMembersFieldsFill:      {"priority members fields fill", workerRole, nil, nil},
	jobIssueResolvedFill:              {"issue_resolved fill", workerRole, nil, nil},
	jobSettlementResumption:           {"settlement resumption", workerRole, []string{"settlement resumption"}, []string{"settlement-resumption"}},
	jobTermStatisticsRefresh:          {"term statistics refresh", workerRole, []string{"search term statistics"}, []string{"search-term-stats"}},
	jobTaskProgressReconciliation:     {"task progress reconciliation", workerRole, nil, nil},
	jobReferenceExcerptReconciliation: {"reference excerpt reconciliation", workerRole, []string{"reference excerpts"}, []string{"reference-excerpts"}},
	jobCompactionSweep:                {"compaction sweep", workerRole, []string{"document compaction"}, []string{"document-compaction"}},
	jobDisplayTreeFill:                {"display tree fill", workerRole, []string{"text tree fill"}, []string{"text-tree-fill"}},
	jobEditNotices:                    {"edit notices", workerRole, []string{"edit notices"}, []string{"edit-notices"}},
	jobBlockIndexReconciliation:       {"block index reconciliation", workerRole, []string{"block index"}, []string{docs.BlockIndexLease}},
	jobDecisionStep:                   {"decision step", workerRole, nil, nil},
	jobRefsFormsReconciliation:        {"refs forms reconciliation", workerRole, []string{"refs forms"}, []string{docs.RefsFormsLease}},
	jobIssueAskRepair:                 {"issue ask repair", workerRole, []string{"issue ask repair"}, []string{"issue-ask-repair"}},
	jobGitHubReadsCopy:                {"GitHub reads copy", workerRole, nil, nil},
	jobWebhookRedelivery:              {"webhook redelivery sweep", workerRole, []string{"webhook redelivery"}, []string{"webhook-redelivery"}},
	jobCIReconcile:                    {"CI reconcile", workerRole, []string{"CI reconcile"}, []string{cireconcile.Lease}},
	jobCIVerify:                       {"CI verify", workerRole, []string{"CI verify"}, []string{cireconcile.VerifyLease}},
	jobMergeWindowReconcile:           {"merge window reconcile", workerRole, []string{"merge window reconcile"}, []string{"merge-window-reconcile"}},
	jobMergeWindow:                    {"merge window", workerRole, []string{"merge window"}, []string{"merge-window"}},
	jobArchitectureImport:             {"architecture import", workerRole, []string{"architecture import"}, []string{"architecture-import"}},
	jobDeliveryReconcile:              {"delivery reconcile", workerRole, []string{"delivery reconcile"}, []string{"delivery-reconcile"}},
	jobDeliveryIntakes:                {"delivery intakes", workerRole, delivery.IntakeLeaseCallers(), []string{"delivery-consumer-" + bus.DispatchDeliveryDurable, "delivery-intake-" + bus.DispatchDeliveryDurable, "delivery-consumer-" + bus.DispatchJobDurable, "delivery-intake-" + bus.DispatchJobDurable}},
	jobLegionIntake:                   {"Legion state intake", workerRole, legion.LeaseCallers(), []string{"delivery-consumer-" + bus.DispatchLegionStateDurable, "delivery-intake-" + bus.DispatchLegionStateDurable}},
	jobSearchCoverageCounts:           {"search coverage counts", workerRole, nil, nil},
	jobSuggestionOutcomeSweep:         {"suggestion outcome sweep", workerRole, nil, nil},
	jobLegionFacts:                    {"Legion facts", workerRole, []string{"Legion facts"}, []string{legionfacts.Lease}},
	jobMaintenanceSweep:               {"maintenance sweep", workerRole, []string{"maintenance sweep"}, []string{"suggestion-outcomes"}},
	jobDeliveryResume:                 {"delivery resume", workerRole, []string{"delivery resume"}, []string{api.DeliveryResumeLease}},
	jobRegistryPrune:                  {"registry prune", workerRole, []string{"process registry prune"}, []string{"server-processes"}},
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

// bootLeases holds the reservations reserveBootLeases takes. A leased loop runs its passes under
// duty.Exclusive on the tracked handle (store.LeaseCallers.For); the keyword fill and the
// intakes run their hold statements on the raw pool (store.LeaseCallers.ForAll).
type bootLeases struct {
	jobs            [len(jobs)]*store.LeasePool
	parentStatusFix *store.LeasePool
	keywordFill     *store.RawLeasePool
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
		case jobKeywordFill:
			leases.keywordFill, err = callers.ForAll(job.callers...)
		case jobDeliveryIntakes:
			leases.deliveryIntakes, err = delivery.ReserveIntakeLeases(callers)
		case jobLegionIntake:
			leases.legionIntake, err = legion.ReserveLeases(callers)
		default:
			// A leased loop is one caller; Complete refuses a row that declares more.
			leases.jobs[id], err = callers.For(job.callers[0])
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
	pools := defaults.Settings()
	for i, override := range boot.PoolSizes.Settings() {
		size := *override.Size
		if size == nil {
			size = *pools[i].Size
		}
		if size != nil {
			fields = append(fields, slog.Int(override.LogKey, *size))
		}
	}
	fields = append(fields,
		slog.Int("connections", store.ConnectionsFor(boot.Roles, boot.PoolSizes)),
		slog.Int("lease_callers", callers),
		slog.String("process", process),
	)
	slog.LogAttrs(ctx, slog.LevelInfo, "dispatch: roles", fields...)
}
