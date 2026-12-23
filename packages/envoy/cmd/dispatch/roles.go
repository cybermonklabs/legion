package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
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
	jobNATSStreamPresence
	jobGitHubCallReceipts
	jobCallerShares
	jobGitHubRatePublisher
	jobSignIn
	jobServiceTokens
	jobKeywordFill
	jobGitHubSnippetEvictions
	jobCommentListWarm
	jobSchemaAdmission
	jobGitHubRateReading
	jobOutboxPublisher
	jobEmbeddingQueue
	jobEmbeddingProjectKeyFill
	jobMeaningVectorsFill
	jobMeaningVectorIndexBuild
	jobSearchItemsWorker
	jobSearchItemsFill
	jobSearchIndexBuild
	jobIndexRetirement
	jobPriorityMembersFill
	jobPriorityMembersFieldsFill
	jobPriorityMembersOrderFill
	jobMergeWindowJournalPrune
	jobIssueResolvedFill
	jobSettlementResumption
	jobTermStatisticsRefresh
	jobTaskProgressReconciliation
	jobReferenceExcerptReconciliation
	jobCompactionSweep
	jobDisplayTreeFill
	jobHNSWFreeze
	jobEditNotices
	jobBlockIndexReconciliation
	jobDecisionStep
	jobRefsFormsReconciliation
	jobIssueAskRepair
	jobGitHubReadsCopy
	jobWebhookRedelivery
	jobCIReconcile
	jobCIVerify
	jobKeptCounts
	jobMergeStateReads
	jobMergeWindowReconcile
	jobMergeWindow
	jobMergeBot
	jobMergeGroupCancel
	jobArchitectureImport
	jobDeliveryReconcile
	jobDeployFanOut
	jobDeliveryIntakes
	jobLegionIntake
	jobSearchCoverageCounts
	jobSuggestionOutcomeSweep
	jobCheckStates
	jobLegionFacts
	jobMaintenanceSweep
	jobDeliveryResume
	jobRegistryPrune
	jobEventStoreMigrations
	jobBootRepairs
	jobCIIntake
	jobPrivateProjects
)

const (
	apiRole    = roles.Set(roles.API)
	roomsRole  = roles.Set(roles.Rooms)
	workerRole = roles.Set(roles.Worker)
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
	jobNATSStreamPresence:             {"NATS stream presence", roles.All, nil, nil},
	jobGitHubCallReceipts:             {"GitHub call receipts", roles.All, nil, nil},
	jobCallerShares:                   {"caller shares", roles.All, nil, nil},
	jobGitHubRatePublisher:            {"GitHub rate publisher", roles.All, nil, nil},
	jobSignIn:                         {"sign-in discovery", apiRole, nil, nil},
	jobServiceTokens:                  {"service token discovery", apiRole, nil, nil},
	jobKeywordFill:                    {"keyword fill", apiRole, textversions.LeaseCallers(), []string{"search-text-versions-fill"}},
	jobGitHubSnippetEvictions:         {"GitHub snippet evictions", apiRole, nil, nil},
	jobCommentListWarm:                {"comment list warm-up", apiRole, nil, nil},
	jobSchemaAdmission:                {"schema admission", roomsRole, nil, nil},
	jobGitHubRateReading:              {"GitHub rate reading", apiRole | workerRole, nil, nil},
	jobOutboxPublisher:                {"outbox publisher", workerRole, nil, []string{"dispatch-outbox"}},
	jobEmbeddingQueue:                 {"embedding queue", workerRole, nil, nil},
	jobEmbeddingProjectKeyFill:        {"embedding project-key fill", workerRole, []string{"embeddings project key fill"}, []string{"embeddings-project-key-fill"}},
	jobMeaningVectorsFill:             {"meaning vectors fill", workerRole, []string{"meaning vectors fill"}, []string{"meaning-vectors-fill"}},
	jobMeaningVectorIndexBuild:        {"meaning vector index build", workerRole, nil, nil},
	jobSearchItemsWorker:              {"search items worker", workerRole, nil, nil},
	jobSearchItemsFill:                {"search items fill", workerRole, []string{"search items fill"}, []string{"search-items-fill"}},
	jobSearchIndexBuild:               {"search index build", workerRole, nil, nil},
	jobIndexRetirement:                {"index retirement", workerRole, nil, nil},
	jobPriorityMembersFill:            {"priority members fill", workerRole, nil, nil},
	jobPriorityMembersFieldsFill:      {"priority members fields fill", workerRole, nil, nil},
	jobPriorityMembersOrderFill:       {"priority members order fill", workerRole, nil, nil},
	jobMergeWindowJournalPrune:        {"merge window journal prune", workerRole, nil, nil},
	jobIssueResolvedFill:              {"issue_resolved fill", workerRole, nil, nil},
	jobSettlementResumption:           {"settlement resumption", workerRole, []string{"settlement resumption"}, []string{"settlement-resumption"}},
	jobTermStatisticsRefresh:          {"term statistics refresh", workerRole, []string{"search term statistics"}, []string{"search-term-stats"}},
	jobTaskProgressReconciliation:     {"task progress reconciliation", workerRole, nil, nil},
	jobReferenceExcerptReconciliation: {"reference excerpt reconciliation", workerRole, []string{"reference excerpts"}, []string{docs.ReferenceExcerptLease}},
	jobCompactionSweep:                {"compaction sweep", workerRole, []string{"document compaction"}, []string{"document-compaction"}},
	jobDisplayTreeFill:                {"display tree fill", workerRole, []string{"text tree fill"}, []string{"text-tree-fill"}},
	jobHNSWFreeze:                     {"HNSW freeze", workerRole, []string{"HNSW freeze"}, []string{hnswfreeze.Lease}},
	jobEditNotices:                    {"edit notices", workerRole, []string{"edit notices"}, []string{"edit-notices"}},
	jobBlockIndexReconciliation:       {"block index reconciliation", workerRole, []string{"block index"}, []string{docs.BlockIndexLease}},
	jobDecisionStep:                   {"decision step", workerRole, nil, nil},
	jobRefsFormsReconciliation:        {"refs forms reconciliation", workerRole, []string{"refs forms"}, []string{docs.RefsFormsLease}},
	jobIssueAskRepair:                 {"issue ask repair", workerRole, []string{"issue ask repair"}, []string{"issue-ask-repair"}},
	jobGitHubReadsCopy:                {"GitHub reads copy", workerRole, nil, nil},
	jobWebhookRedelivery:              {"webhook redelivery sweep", workerRole, []string{"webhook redelivery"}, []string{"webhook-redelivery"}},
	jobCIReconcile:                    {"CI reconcile", workerRole, []string{"CI reconcile"}, []string{cireconcile.Lease}},
	jobCIVerify:                       {"CI verify", workerRole, []string{"CI verify"}, []string{cireconcile.VerifyLease}},
	// A count from a snapshot older than another worker's count of the same ask is refused, so it
	// takes no lease.
	jobKeptCounts: {"kept backlink counts", workerRole, nil, nil},
	// Each record is claimed for its read (mergestate.Record.Take), so it takes no lease.
	jobMergeStateReads:      {"merge-state reads", workerRole, nil, nil},
	jobMergeWindowReconcile: {"merge window reconcile", workerRole, []string{"merge window reconcile"}, []string{"merge-window-reconcile"}},
	jobMergeWindow:          {"merge window", workerRole, []string{"merge window"}, []string{"merge-window"}},
	// The merge bot's landing borrows jobMergeWindow's caller, and jobMergeWindowReconcile's gate
	// starts both: keep the three rows' roles equal.
	jobMergeBot:               {"merge bot", workerRole, nil, nil},
	jobMergeGroupCancel:       {"merge-group cancel", workerRole, nil, nil},
	jobArchitectureImport:     {"architecture import", workerRole, []string{"architecture import"}, []string{"architecture-import"}},
	jobDeliveryReconcile:      {"delivery reconcile", workerRole, []string{"delivery reconcile"}, []string{"delivery-reconcile"}},
	jobDeployFanOut:           {"deploy fan-out", workerRole, nil, nil},
	jobDeliveryIntakes:        {"delivery intakes", workerRole, delivery.IntakeLeaseCallers(), delivery.IntakeDuties()},
	jobLegionIntake:           {"Legion state intake", workerRole, legion.LeaseCallers(), legion.Duties()},
	jobSearchCoverageCounts:   {"search coverage counts", workerRole, nil, nil},
	jobSuggestionOutcomeSweep: {"suggestion outcome sweep", workerRole, nil, nil},
	// Each settle takes the lease of its issue, whose name is this prefix and the issue's key.
	jobCheckStates:      {"check states settler", workerRole, []string{"check states"}, []string{"check-states:"}},
	jobLegionFacts:      {"Legion facts", workerRole, []string{"Legion facts"}, []string{legionfacts.Lease}},
	jobMaintenanceSweep: {"maintenance sweep", workerRole, []string{"maintenance sweep"}, []string{"suggestion-outcomes"}},
	jobDeliveryResume:   {"delivery resume", workerRole, []string{"delivery resume"}, []string{api.DeliveryResumeLease}},
	jobRegistryPrune:    {"registry prune", workerRole, []string{"process registry prune"}, []string{"server-processes"}},
	// It holds its advisory key on a session of the shared pool (store.WithClickHouseMigrationKey).
	jobEventStoreMigrations: {"event store migrations", workerRole, nil, nil},
	// The four one-shot boot repairs run one after another (startBootRepairs), so they share one
	// caller, and each takes its own lease on it.
	jobBootRepairs: {"boot repairs", workerRole, []string{"boot repairs"}, oneShotBootRepairLeases()},
	jobCIIntake:    {"CI intake", workerRole, delivery.CIIntakeLeaseCallers(), delivery.CIIntakeDuties()},
	// The private-projects bucket's writer holds a NATS connection of its own and takes no lease:
	// one process's passes keep the bucket the database's private projects.
	jobPrivateProjects: {"private projects", workerRole, nil, nil},
}

func leaseCallersOf(set roles.Set) []string {
	callers := make([]string, 0, store.LeaseCallersFor(set))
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
	keywordFill     *store.RawLeasePool
	deliveryIntakes delivery.IntakeLeases
	legionIntake    delivery.DurableLeases
	ciIntake        delivery.DurableLeases
}

// reserveBootLeases does not dial Postgres. A consumer receives no reservation
// outside its roles; a consumer with concurrent lease users reserves all of them.
func reserveBootLeases(set roles.Set, callers *store.LeaseCallers) (bootLeases, error) {
	var leases bootLeases
	var err error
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
		case jobCIIntake:
			leases.ciIntake, err = delivery.ReserveCIIntakeLeases(callers)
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
// synchronous setup (the profiler, the intakes and the comment list warm-up).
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
