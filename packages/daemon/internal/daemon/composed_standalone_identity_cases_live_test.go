//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

const standaloneRenamedRepo = "example-org/source-renamed"

type composedProviderRedirect struct {
	target string
}

func (f *composedOutside) requireNoDeliveryTake(issue string) {
	t := f.t
	t.Helper()
	var slots, takes int
	err := f.deliveryBoard().QueryRow(t.Context(), `select
		(select count(*) from workflow_task_slots where issue_key = $1 and task_id = 'dependent'),
		(select count(*) from workflow_task_take_requests where issue_key = $1 and task_key in
			(select task_key from workflow_task_slots where issue_key = $1 and task_id = 'dependent'))`, issue).
		Scan(&slots, &takes)
	if err != nil || slots != 1 || takes != 0 {
		t.Fatalf("%s has %d dependent slots and %d takes before release (%v)", issue, slots, takes, err)
	}
}

func (f *composedOutside) selectUnassignedDeliverySource(producer scratchIssue) {
	f.t.Helper()
	task := composedOutsideTask("produce")
	task["merges"], task["repository"] = true, composedSourceRepo
	f.selectAs("unassigned-source-plan", composedTeam{rig: f.home}, producer.Key, uuid.NewString(),
		composedPlanBody("owner", f.document(producer.Key, "produce"), 1, task), http.StatusOK)
}

func (f *composedOutside) acceptDeliveryBeforeAttribution(producer scratchIssue, pull composedPull) (composedWorker, report.Facts, report.Receipt) {
	f.t.Helper()
	f.pullObservations.Store(pull.path(), pull.object)
	f.admitWithApprovedSpec(f.home, producer)
	worker := f.worker(f.home, producer.Key, claim.RoleImplementer)
	f.ensureDeliveryUnattributed(pull)
	facts := report.Facts{Summary: "The source worker finished the original pull", Commit: pull.head, Body: `{}`, PullRequest: pull.result()}
	receipt := f.report(worker, facts)
	f.requirePendingDeliveryReceipt("before-finalization", receipt, pull)
	return worker, facts, receipt
}

//nolint:paralleltest // This invocation owns a live daemon fixture.
func TestComposedStandaloneAcceptedReportReplaysDuringOutage(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	f := newComposedOutside(t, "standalone-outage-replay")
	f.serveDeliveryRepository(standaloneOriginalRepoID)
	source := f.issue(f.home, "A producer with an accepted receipt", "backlog", "")
	pull := f.prepareDeliveryPull(source.Key, "outage-replay", "main").withProviderIdentity(standaloneOriginalRepoID)
	f.selectUnassignedDeliverySource(source)
	f.home.boot()
	worker, facts, receipt := f.acceptDeliveryBeforeAttribution(source, pull)

	f.pullObservations.Store(pull.path(), http.StatusServiceUnavailable)
	status, _ := dispatchAnswerWith(t, f.home.github, http.MethodGet, pull.path(), nil, func(*http.Request) {})
	if status != http.StatusServiceUnavailable {
		t.Fatalf("controlled provider outage returned HTTP %d, want 503", status)
	}
	replay := f.replayDeliveryReport("report-replay-during-provider-outage", worker, facts, receipt)
	f.requirePendingDeliveryReceipt("after-outage-replay", replay, pull)
	var count, matching int
	err := f.deliveryBoard().QueryRow(t.Context(), `select count(*), count(*) filter (where id = $3)
		from workflow_run_reports where issue_key = $1 and run_id = $2`, receipt.Issue, receipt.Run, receipt.ID).
		Scan(&count, &matching)
	if err != nil || count != 1 || matching != 1 {
		t.Fatalf("expected one original receipt %s, found %d receipts and %d matches (%v)", receipt.ID, count, matching, err)
	}
	t.Logf("STANDALONE_REPORT_OUTAGE_REPLAY receipt=%s provider_status=%d receipt_count=%d", receipt.ID, status, count)
}

func (p composedPull) renameObservation(repository string, final map[string]any) composedPull {
	object := maps.Clone(final)
	p.repository = repository
	object["html_url"] = fmt.Sprintf("https://github.com/%s/pull/%d", repository, p.number)
	object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	for _, side := range []string{"head", "base"} {
		ref := maps.Clone(object[side].(map[string]any))
		repo := maps.Clone(ref["repo"].(map[string]any))
		repo["full_name"] = repository
		repo["name"] = strings.TrimPrefix(repository, "example-org/")
		ref["repo"] = repo
		object[side] = ref
	}
	p.object = object
	return p
}

func (f *composedOutside) prepareRenamePull(issue string) (composedPull, []map[string]any) {
	t := f.t
	t.Helper()
	const branch = "deliver-through-rename"
	base := f.gitHome.Head(t, "main")
	head := f.gitHome.Commit(t, branch, map[string]string{"renamed-work.txt": "The original work.\n"},
		"Produce the original work\n\nDispatch: "+issue)
	pull := f.prepareDeliveryPullOnHead(issue, branch, "main", head, "Deliver the original work", "The original work.").
		withProviderIdentity(standaloneOriginalRepoID)
	git := fixturegit.Isolated(t, t.TempDir())
	dir := f.gitHome.Dir()
	if commits := git.Run(dir, "git", "rev-list", base+".."+head); commits != head {
		t.Fatalf("the rename fixture requires exactly the original commit %s, got %s", head, commits)
	}
	fields := strings.SplitN(git.Raw(dir, "git", "show", "-s", "--format=%H%x00%aI%x00%cI%x00%B", head), "\x00", 4)
	if len(fields) != 4 || fields[0] != head || !strings.Contains(fields[3], "\nDispatch: "+issue+"\n") {
		t.Fatalf("the pull head %s did not retain its attribution trailer", head)
	}
	return pull, []map[string]any{{
		"sha": head,
		"commit": map[string]any{
			"message":   strings.TrimRight(fields[3], "\n"),
			"author":    map[string]string{"date": fields[1]},
			"committer": map[string]string{"date": fields[2]},
		},
	}}
}

//nolint:paralleltest // This invocation owns both live daemon fixtures.
func TestComposedStandaloneRenamedPullWithDuplicateObservationsDelivers(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	f := newComposedOutside(t, "standalone-renamed-pull")
	f.serveDeliveryRepository(standaloneOriginalRepoID)
	source := f.issue(f.home, "The producer's repository will move", "backlog", "")
	dependent := f.issue(f.other, "A task waiting for the renamed pull to deliver", "backlog", "")
	listener := f.deliveryListener()
	pull, commits := f.prepareRenamePull(source.Key)
	f.pullObservations.Store(pull.path()+"/commits", commits)
	f.selectUnassignedDeliverySource(source)
	f.selectAs("rename-dependent-plan", composedTeam{rig: f.other}, dependent.Key, uuid.NewString(),
		composedPlanBody("owner", f.document(dependent.Key, "dependent"), 1,
			composedOutsideTask("dependent", composedOutsideRef(source.Key, "produce"))), http.StatusOK)
	f.home.boot()
	f.other.boot()
	producer, _, receipt := f.acceptDeliveryBeforeAttribution(source, pull)
	f.requireNoDeliveryTake(dependent.Key)
	landed := f.landDeliveryPull(listener, "before-rename", pull, true)
	f.requireDeliveryOfOriginalReceipt("before-rename", receipt)
	final, ok := f.pullObservations.Load(pull.path())
	if !ok {
		t.Fatal("the provider does not have the original finalized pull")
	}
	rename := pull.renameObservation(standaloneRenamedRepo, final.(map[string]any))
	oldRepoPath, newRepoPath := "/repos/"+pull.repository, "/repos/"+rename.repository
	f.pullObservations.Store(newRepoPath, map[string]any{"id": pull.repositoryID, "full_name": rename.repository, "default_branch": "main"})
	f.pullObservations.Store(rename.path(), rename.object)
	f.pullObservations.Store(rename.path()+"/commits", commits)
	f.pullObservations.Store(pull.path()+"/commits", composedProviderRedirect{target: rename.path() + "/commits"})
	f.pullObservations.Store(oldRepoPath, composedProviderRedirect{target: newRepoPath})
	f.pullObservations.Store(pull.path(), composedProviderRedirect{target: rename.path()})
	status, body := dispatchAnswerWith(t, f.home.github, http.MethodGet, pull.path(), nil, func(*http.Request) {})
	var observed struct {
		ID   int64 `json:"id"`
		Base struct {
			Repo struct {
				Name string `json:"full_name"`
				ID   int64  `json:"id"`
			} `json:"repo"`
		} `json:"base"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &observed) != nil ||
		observed.ID != pull.pullID || observed.Base.Repo.ID != pull.repositoryID || observed.Base.Repo.Name != rename.repository {
		t.Fatalf("the old pull URL did not resolve to the same pull under the new name: HTTP %d %s", status, body)
	}
	composedCapture(t, f.name+"-old-url-after-rename.json", json.RawMessage(body))
	composedCapture(t, f.name+"-provider-commit-list.json", commits)
	f.home.patch(source.Key, asPerson, map[string]any{"repo": rename.repository})
	scope := r36FoldSnapshot(f, "renamed-source-repository", source.Key)
	if scope.Repository == nil || *scope.Repository != rename.repository {
		t.Fatalf("the source issue does not resolve to the renamed repository %s", rename.repository)
	}
	f.deliveryObservation(listener, "closed", rename, rename.object)
	f.requireAttributedDeliveryPull(rename)
	f.requireRenamedObservations(pull, rename, landed)
	f.requirePendingDeliveryReceipt("after-rename", receipt, pull)
	f.requireDeliveryOfOriginalReceipt("after-rename", receipt)
	f.requireNoDeliveryTake(dependent.Key)
	f.admitWithApprovedSpec(f.other, dependent)
	worker := f.worker(f.other, dependent.Key, claim.RoleImplementer)
	f.assertStart(worker, dependent.Key, f.workflow("renamed-pull-dependent-start", dependent.Key).slot(t, "dependent"))
	f.requireOriginalDeliveryTake("after-two-rename-observations", worker)
	f.completed("renamed-producer-receipt-unchanged", source.Key, producer, receipt)
	t.Logf("STANDALONE_DELIVERY_RENAME receipt=%s repository_id=%d pull_id=%d merge=%s dependent=%s attempt=%s",
		receipt.ID, pull.repositoryID, pull.pullID, landed.Merge, dependent.Key, worker.start.Attempt)
}

func (f *composedOutside) requireRenamedObservations(old, renamed composedPull, original composedFinalization) {
	t := f.t
	t.Helper()
	t.Log("CAPACITY_NOTICE_ASSERT requireRenamedObservations")
	var names []string
	var matching int
	err := f.deliveryBoard().QueryRow(t.Context(), `select array_agg(repo order by repo),
		count(*) filter (where issue_key = $4 and attribution_complete and attribution_source = 'commit_message'
			and pull_repository_id = $5 and pull_request_id = $6 and state = 'merged'
			and base_ref = $7 and head_sha = $8 and merge_commit_sha = $9)
		from pull_request_heads where repo in ($1, $2) and number = $3`,
		old.repository, renamed.repository, old.number, old.issue, old.repositoryID, old.pullID, old.base, old.head, original.Merge).
		Scan(&names, &matching)
	if err != nil || !slices.Equal(names, []string{old.repository, renamed.repository}) || matching != 2 {
		t.Fatalf("real rename left observations for %v with %d matching original pull and merge (%v)", names, matching, err)
	}
	var eventID, sequence int64
	err = f.deliveryBoard().QueryRow(t.Context(), `select id, seq from events
		where issue_key = $1 and type = 'pull_request.finalized'
		and payload @> jsonb_build_object('repository', $2::text, 'number', $3::int,
			'head', $4::text, 'merge', $5::text, 'state', 'merged', 'base', $6::text)
		order by seq desc limit 1`, old.issue, renamed.repository, renamed.number, old.head, original.Merge, old.base).
		Scan(&eventID, &sequence)
	if err != nil || eventID <= 0 || sequence <= 0 {
		t.Fatalf("read the renamed pull's committed finalization: %d/%d (%v)", eventID, sequence, err)
	}
	composedCapture(t, f.name+"-matching-observations.json", map[string]any{
		"repositories": names, "observations": matching, "repository_id": old.repositoryID, "pull_id": old.pullID,
		"number": old.number, "head": old.head, "merge": original.Merge, "attribution_source": "commit_message",
		"before_rename_finalization": original.Evidence,
		"after_rename_finalization":  eventID, "after_rename_finalization_sequence": sequence,
	})
}

func (f *composedOutside) requireDeliveryOfOriginalReceipt(label string, receipt report.Receipt) {
	t := f.t
	t.Helper()
	t.Log("CAPACITY_NOTICE_ASSERT requireDeliveryOfOriginalReceipt")
	view := r36FoldSnapshot(f, label+"-receipt-delivery", receipt.Issue)
	for _, attempt := range view.Attempts {
		if attempt.ID == receipt.Run && attempt.Report != nil && attempt.Report.ID == receipt.ID && attempt.Delivered {
			return
		}
	}
	t.Fatalf("%s: the original receipt %s does not hold delivery", label, receipt.ID)
}
