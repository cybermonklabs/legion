package daemon

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type joinedMergeRig struct {
	*tasksRig
	client *dispatch.HTTPClient
	db     *pgx.Conn
	mu     sync.Mutex
	landed map[int]joinedMergeLanding
}

type joinedMergeLanding struct {
	merge, base string
	at          time.Time
}

type joinedMergePull struct {
	number        int
	id            int64
	branch, title string
	head, base    string
}

func newJoinedMergeRig(t *testing.T) *joinedMergeRig {
	t.Helper()
	nats := workflowNATS(t)
	proof := newLiveProofOn(t, nats)
	r := &joinedMergeRig{tasksRig: newTasksPodRig(t, &proof, false), landed: map[int]joinedMergeLanding{}}
	r.repo.Identify(attestationRepositoryID)
	repository := "/repos/" + liveRepo
	app := newRigGitHubCore(t, r.repo.Head(t, "main"))
	routes := http.NewServeMux()
	app.registerRoutes(routes, repository)
	routes.HandleFunc("GET "+repository+"/contents/"+repositoryRolePath(claim.RolePlanner), func(w http.ResponseWriter, _ *http.Request) {
		app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	})
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if number, pull := strings.CutPrefix(req.URL.Path, repository+"/pulls/"); pull && req.Method == http.MethodGet && r.answerLanded(w, req, number) {
			return
		}
		if r.repo.Handler(w, req) {
			return
		}
		if ref, commit := strings.CutPrefix(req.URL.Path, repository+"/commits/"); req.Method == http.MethodGet && commit {
			out, err := r.git.Try(r.repo.Dir(), "git", "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
			if err != nil {
				http.NotFound(w, req)
				return
			}
			sha := strings.TrimSpace(out)
			if strings.Contains(req.Header.Get("Accept"), "vnd.github.sha") {
				_, _ = fmt.Fprint(w, sha)
				return
			}
			app.write(w, http.StatusOK, map[string]string{"sha": sha})
			return
		}
		routes.ServeHTTP(w, req)
	}})
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: r.githubURL, env: createsStaged})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 1, config.Project{}, nil)
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	r.client = typedPlanDispatchClient(t, r.cfg)
	r.boot()
	r.registerArchitects()
	r.db = attestationProvider(r.tasksRig)
	var switched bool
	if err := r.db.QueryRow(t.Context(), `select to_regproc('public.begin_named_merge_activation') is not null`).Scan(&switched); err != nil {
		t.Fatalf("read whether this Dispatch switches named merges on: %v", err)
	}
	if !switched {
		return r
	}
	fence := uuid.NewString()
	var readers []string
	if err := r.db.QueryRow(t.Context(), `select public.begin_named_merge_activation($1)::text[]`, fence).Scan(&readers); err != nil || len(readers) != 0 {
		t.Fatalf("fence named merges on the one current Dispatch: predecessors=%v, err=%v", readers, err)
	}
	var active bool
	if err := r.db.QueryRow(t.Context(), `select public.finish_named_merge_activation($1, array[]::uuid[])`, fence).Scan(&active); err != nil || !active {
		t.Fatalf("turn named merges on: active=%t, err=%v", active, err)
	}
	return r
}

func (r *joinedMergeRig) answerLanded(w http.ResponseWriter, req *http.Request, number string) bool {
	n, err := strconv.Atoi(number)
	if err != nil {
		return false
	}
	r.mu.Lock()
	landed, ok := r.landed[n]
	r.mu.Unlock()
	if !ok {
		return false
	}
	recorded := httptest.NewRecorder()
	if !r.repo.Handler(recorded, req) || recorded.Code != http.StatusOK {
		return false
	}
	var pull map[string]any
	if err := json.Unmarshal(recorded.Body.Bytes(), &pull); err != nil {
		return false
	}
	at := landed.at.UTC().Format(time.RFC3339)
	pull["state"], pull["merged"], pull["merge_commit_sha"], pull["merged_at"], pull["closed_at"] = "closed", true, landed.merge, at, at
	if base, ok := pull["base"].(map[string]any); ok {
		base["sha"] = landed.base
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(pull)
	return true
}

func (r *joinedMergeRig) openPull(branch, head, base string) joinedMergePull {
	t := r.t
	t.Helper()
	var opened struct {
		Number int    `json:"number"`
		ID     int64  `json:"id"`
		URL    string `json:"html_url"`
	}
	title := r.key + " " + strings.TrimPrefix(branch, claim.IssueBranch(r.key))
	r.hub("worker", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{"head": branch, "base": "main", "title": title}, http.StatusCreated, &opened)
	if opened.Number == 0 || opened.ID <= 0 {
		t.Fatalf("the stand-in opened no identified pull request for %s: %+v", branch, opened)
	}
	r.recordPull(opened.Number, opened.ID, title, branch, head, base)
	return joinedMergePull{number: opened.Number, id: opened.ID, branch: branch, title: title, head: head, base: base}
}

func (r *joinedMergeRig) recordPull(number int, id int64, title, branch, head, base string) {
	t := r.t
	t.Helper()
	var verifiedIDs bool
	if err := r.db.QueryRow(t.Context(), `select exists (select 1 from information_schema.columns
		where table_name = 'pull_request_heads' and column_name = 'verified_repository_pull_request_id')`).Scan(&verifiedIDs); err != nil {
		t.Fatalf("read the columns of pull_request_heads: %v", err)
	}
	columns, values := "", ""
	if verifiedIDs {
		columns, values = ", verified_repository_pull_repository_id, verified_repository_pull_request_id", ", $9, $10"
	}
	_, err := r.db.Exec(t.Context(), `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, base_sha, state, issue_key, title, url,
		 attribution_source, attribution_complete, event_at, checked_at,
		 verified_head_repository, verified_repository_head_sha, verified_repository_event_at, pull_repository_id, pull_request_id`+columns+`)
		values ($1, $2, $3, $4, 'main', $5, 'open', $6, $7, $8, 'title_body', true, now(), now(), $1, $3, now(), $9, $10`+values+`)`,
		liveRepo, number, head, branch, base, r.key, title, fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number),
		attestationRepositoryID, id)
	if err != nil {
		t.Fatalf("record pull #%d's provider head %s: %v", number, head, err)
	}
}

func (r *joinedMergeRig) land(pull joinedMergePull) string {
	t := r.t
	t.Helper()
	base := r.repo.Head(t, "main")
	var merged struct {
		SHA     string `json:"sha"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	r.hub("merger", http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{"base": "main", "head": pull.branch}, http.StatusCreated, &merged)
	if len(merged.Parents) != 2 || merged.Parents[0].SHA != base || merged.Parents[1].SHA != pull.head || r.repo.Head(t, "main") != merged.SHA {
		t.Fatalf("the stand-in did not land %s on main at %s: %+v", pull.head, base, merged)
	}
	at := time.Now()
	r.mu.Lock()
	r.landed[pull.number] = joinedMergeLanding{merge: merged.SHA, base: base, at: at}
	r.mu.Unlock()
	r.publishPull(pull, "closed", merged.SHA, base, at)
	return merged.SHA
}

func (r *joinedMergeRig) publishPull(pull joinedMergePull, action, merge, base string, at time.Time) uint64 {
	t := r.t
	t.Helper()
	stamp := at.UTC().Format(time.RFC3339)
	payload := map[string]string{
		"kind": "pr", "action": action, "repo": liveRepo, "number": strconv.Itoa(pull.number), "title": pull.title,
		"author": "joined-worker", "url": fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull.number),
		"head_sha": pull.head, "head_ref": pull.branch, "head_repo": liveRepo, "base_ref": "main", "base_sha": base,
		"state": "open", "draft": "false", "stack_read": "true", "merged": "false", "updated_at": stamp,
		"pull_repository_id": strconv.Itoa(attestationRepositoryID), "pull_request_id": strconv.FormatInt(pull.id, 10),
	}
	if merge != "" {
		payload["state"], payload["merged"], payload["merge_commit_sha"], payload["merged_at"], payload["merged_by"] = "closed", "true", merge, stamp, "joined-merger"
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	owner, name, _ := strings.Cut(liveRepo, "/")
	subject := fmt.Sprintf("notifications.github.%s.%s.pr.%d", owner, name, pull.number)
	id := fmt.Sprintf("joined-%s-%d-%s-%d", r.key, pull.number, action, time.Now().UnixNano())
	envelope, err := json.Marshal(map[string]any{
		"event_id": id, "source": "github", "source_event_id": id, "topic": subject, "dedupe_key": id,
		"issued_at": time.Now().UnixMilli(), "payload_summary": subject, "payload": string(encoded), "trace_id": id,
	})
	if err != nil {
		t.Fatal(err)
	}
	ack, err := r.js.Publish(t.Context(), subject, envelope)
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	return ack.Sequence
}

func (r *joinedMergeRig) replayLanding(pull joinedMergePull) {
	r.t.Helper()
	r.mu.Lock()
	landed, ok := r.landed[pull.number]
	r.mu.Unlock()
	if !ok {
		r.t.Fatalf("pull #%d never landed", pull.number)
	}
	r.awaitIntake(r.publishPull(pull, "closed", landed.merge, landed.base, landed.at))
}

func (r *joinedMergeRig) awaitIntake(sequence uint64) {
	t := r.t
	t.Helper()
	var seen []string
	taken := testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		seen = seen[:0]
		for _, durable := range []string{consumernames.DispatchDeliveryDurable, "delivery-pull-requests"} {
			consumer, err := r.js.PushConsumer(t.Context(), consumernames.NotificationStream, durable)
			if err != nil {
				seen = append(seen, durable+": "+err.Error())
				continue
			}
			info, err := consumer.Info(t.Context())
			if err != nil {
				seen = append(seen, durable+": "+err.Error())
				continue
			}
			seen = append(seen, fmt.Sprintf("%s: ack floor %d delivered %d pending acks %d", durable, info.AckFloor.Stream, info.Delivered.Stream, info.NumAckPending))
			if info.AckFloor.Stream >= sequence || info.NumAckPending == 0 && info.Delivered.Stream >= sequence {
				return true
			}
		}
		return false
	})
	if !taken {
		t.Fatalf("Dispatch's delivery intake did not take stream sequence %d: %v", sequence, seen)
	}
}

func (r *joinedMergeRig) awaitFinalized(pull joinedMergePull, merge string) string {
	t := r.t
	t.Helper()
	var evidence string
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("Dispatch to finalize #%d as the protected merge %s", pull.number, merge), func() bool {
		err := r.db.QueryRow(t.Context(), `select id::text from events where issue_key = $1 and type = 'pull_request.finalized'
			and payload @> jsonb_build_object('number', $2::int, 'head', $3::text, 'merge', $4::text, 'state', 'merged', 'protected', true)
			order by seq limit 1`, r.key, pull.number, pull.head, merge).Scan(&evidence)
		if err != nil && err != pgx.ErrNoRows {
			t.Fatalf("read the finalization of #%d: %v", pull.number, err)
		}
		return err == nil
	})
	return evidence
}

func (r *joinedMergeRig) take(id string, role claim.Role) attestationTask {
	t := r.t
	t.Helper()
	var task attestationTask
	var received shimwire.Prompt
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the "+id+" prompt", func() bool {
		r.attach()
		for _, c := range r.claims {
			if c.issue != r.key || c.role != role {
				continue
			}
			select {
			case p := <-c.prompts:
				text, body, ok := strings.Cut(p.Message, "\n\nTask report identity: ")
				if !ok || !strings.HasPrefix(text, "Work on task ") {
					if before, begun := c.begunAt(p); begun {
						c.awaitTurn(p, before)
					} else {
						c.startTurn(p)
					}
					c.endTurn()
					continue
				}
				body, _, _ = strings.Cut(body, "\n")
				var identity reportTaskIdentity
				if err := json.Unmarshal([]byte(body), &identity); err != nil || identity.Run == "" ||
					identity.Launch == 0 || identity.BindingID != p.DeliveryID {
					t.Fatalf("the %s delivery lacks its launch identity: %+v (%v)", id, p, err)
				}
				view := readTypedPlan(t, r.client, r.key)
				attempt := attestationAttempt(t, view, identity.Run)
				if attempt.Definition.ID != id {
					c.prompts <- p
					continue
				}
				slot := typedPlanSlot(t, view, id)
				if !attempt.Current || slot.Attempt != identity.Run || attempt.Definition.Role != string(role) {
					t.Fatalf("the %s prompt names a different selected attempt: %+v, slot %+v", id, attempt, slot)
				}
				for _, launch := range attempt.Launches {
					if launch.Number != identity.Launch {
						continue
					}
					if launch.Retired || launch.Session != c.session || launch.Placement == nil ||
						!strings.EqualFold(launch.Placement.Repository, liveRepo) {
						t.Fatalf("the %s prompt lacks its binding in %s: %+v", id, liveRepo, launch)
					}
					task.placement = *launch.Placement
					break
				}
				if task.placement.Repository == "" {
					t.Fatalf("the %s prompt names no confirmed launch: %+v", id, attempt)
				}
				saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, identity.Run)
				if err != nil || !found || saved.Launch != identity.Launch || saved.BindingID != identity.BindingID ||
					saved.Claim != c.token || saved.Session != c.session || saved.ProcessLocator == nil {
					t.Fatalf("the %s prompt lacks its saved process: %+v (%v)", id, saved, err)
				}
				task.worker, task.start, task.saved, task.message, received = c, identity, saved, p.Message, p
				return true
			default:
			}
		}
		return false
	})
	if before, begun := task.worker.begunAt(received); begun {
		task.worker.awaitTurn(received, before)
	} else {
		task.worker.startTurn(received)
	}
	return task
}

func (r *joinedMergeRig) report(task attestationTask, facts report.Facts) report.Receipt {
	r.t.Helper()
	receipt := task.submit(r.t, r.client, facts)
	task.worker.endTurn()
	return receipt
}

func joinedMergeBranch(t *testing.T, worker attestationTask) string {
	t.Helper()
	if branch := briefBranch.FindStringSubmatch(worker.message); branch != nil {
		return branch[1]
	}
	t.Fatalf("the task's agent received no working branch: %s", worker.message)
	return ""
}

var joinedMergeRequired = regexp.MustCompile(`(?m)^Required result from \S+ \(([^)]+)\)(?: in \S+)? at ([0-9a-f]{40})\.$`)

const joinedMergeStartWait = 20 * time.Second

func (r *joinedMergeRig) registerJoinedMergePlan() {
	r.t.Helper()
	ref := "dispatch://" + r.key + "/artifact/plan-md#b-"
	var md strings.Builder
	task := func(id, role, text string, attrs ...string) {
		fmt.Fprintf(&md, ":::plan_task{#%s role=%q", id, role)
		for i := 0; i+1 < len(attrs); i += 2 {
			fmt.Fprintf(&md, " %s=%q", attrs[i], attrs[i+1])
		}
		fmt.Fprintf(&md, "}\n%s\n:::\n\n", text)
	}
	needs := func(ids ...string) string {
		refs := make([]string, len(ids))
		for i, id := range ids {
			refs[i] = ref + id
		}
		return strings.Join(refs, " ")
	}
	attester := func(id, role, of string) {
		task(id, role, "Check "+of+" independently.", "needs", needs(of), "attests", needs(of))
	}
	task("work", "implementer", "Inspect the repository and report if there is no change.", "workspace", "worktree")
	attester("review-work", "reviewer", "work")
	task("deliver", "merger", "Deliver the inspected work if it changed.", "merge_of", "work", "workspace", "worktree")
	task("from-work", "implementer", "Use the inspection report.", "workspace", "worktree", "needs", needs("work"))
	task("from-deliver", "implementer", "Use the delivery of the inspection.", "workspace", "worktree", "needs", needs("deliver"))
	task("a", "implementer", "Implement A.", "workspace", "worktree")
	attester("review-a", "reviewer", "a")
	task("b", "implementer", "Implement B.", "workspace", "worktree")
	attester("t", "tester", "b")
	task("m", "merger", "Deliver B to the protected base.", "merge_of", "b")
	task("c", "implementer", "Build on B's protected delivery.", "workspace", "worktree", "needs", needs("m"))
	attester("review-c", "reviewer", "c")
	task("f", "implementer", "Build on B's report.", "workspace", "worktree", "needs", needs("b"))
	attester("review-f", "reviewer", "f")
	task("c-swapped", "implementer", "Build on B's report, as C with the dependencies exchanged.", "workspace", "worktree", "needs", needs("b"))
	task("f-swapped", "implementer", "Build on B's protected delivery, as F with the dependencies exchanged.", "workspace", "worktree", "needs", needs("m"))
	task("d", "implementer", "Join A and C.", "workspace", "worktree", "needs", needs("a", "c"))
	attester("review-d", "reviewer", "d")
	task("e", "implementer", "Join D with F.", "workspace", "worktree", "needs", needs("d", "f"))
	attester("review-e", "reviewer", "e")
	task("deliver-e", "merger", "Deliver E.", "merge_of", "e")
	task("g", "implementer", "Implement G, which no task merges.", "workspace", "worktree")
	attester("check-g", "reviewer", "g")
	task("use-g", "implementer", "Use G's result.", "workspace", "worktree", "needs", needs("g"))
	if status, body := r.registerPlan(r.document("plan.md", md.String()), 1); status != http.StatusOK {
		r.t.Fatalf("register the named-merge plan: HTTP %d %s", status, body)
	}
	approveTypedPlan(r.tasksRig)
}

func (r *joinedMergeRig) start(id string, role claim.Role) attestationTask {
	r.t.Helper()
	if !testwait.Holds(joinedMergeStartWait, testwait.Poll, func() bool { return r.slot(id).Attempt != "" }) {
		r.t.Fatalf("%s did not start once its named inputs stood: %+v", id, r.slot(id))
	}
	return r.take(id, role)
}

func (r *joinedMergeRig) startOnInput(id, producer string, want dispatch.WorkflowDependencyInput) attestationTask {
	t := r.t
	t.Helper()
	var slot dispatch.WorkflowTaskSlot
	started := testwait.Holds(joinedMergeStartWait, testwait.Poll, func() bool {
		slot = r.slot(id)
		return slot.Attempt != ""
	})
	want.Issue, want.TaskKey, want.Repository = r.key, r.slot(producer).Key, liveRepo
	if !started || len(slot.DependencyInputs) != 1 || !joinedMergeSameInput(slot.DependencyInputs[0], want) {
		t.Fatalf("%s did not start on the named %s result without further delivery: attempt %q, inputs %+v, want %+v", id, producer, slot.Attempt, slot.DependencyInputs, want)
	}
	task := r.take(id, claim.RoleImplementer)
	if p := task.placement; p.Revision != want.Revision || joinedMergeCheckout(p) != want.Revision || p.PullRequest != 0 {
		t.Fatalf("%s started at %+v, want the %s checkout %s without a pull request", id, p, producer, want.Revision)
	}
	return task
}

func joinedMergeSameInput(got, want dispatch.WorkflowDependencyInput) bool {
	return got.Issue == want.Issue && got.TaskKey == want.TaskKey && strings.EqualFold(got.Repository, want.Repository) &&
		got.Revision == want.Revision && (want.Attempt == "" || got.Attempt == want.Attempt) && (want.Evidence == "" || got.Evidence == want.Evidence)
}

func (r *joinedMergeRig) pass(id string, role claim.Role, head string) {
	r.t.Helper()
	checker := r.start(id, role)
	if checker.placement.Revision != head {
		r.t.Fatalf("%s did not start on the reported revision %s it checks: %+v", id, head, checker.placement)
	}
	r.report(checker, report.Facts{Summary: "Checked " + head, Commit: head, Verdict: "pass", Body: "{}"})
}

func (r *joinedMergeRig) finish(id string, worker attestationTask) (string, report.Receipt) {
	r.t.Helper()
	head := r.repo.Commit(r.t, r.startOn(worker), map[string]string{id + ".txt": id + "\n"}, "Implement "+id)
	if joinedMergePreparesPull(worker, true) {
		r.t.Fatalf("%s, which no task merges, was told to open a pull request: %s", id, worker.message)
	}
	return head, r.report(worker, report.Facts{Summary: "Implemented " + id, Commit: head, Body: "{}"})
}

func (r *joinedMergeRig) requirePullCommits(failure, base, head string, heads map[string]string, ids ...string) {
	r.t.Helper()
	commits, err := r.repo.PullCommits(base, head)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, id := range ids {
		if !slices.ContainsFunc(commits, func(commit map[string]any) bool { return commit["sha"] == heads[id] }) {
			r.t.Fatalf("%s %s at %s: %s..%s has %d commits", failure, id, heads[id], base, head, len(commits))
		}
	}
}

func joinedMergeRequiredResults(worker attestationTask) map[string]string {
	required := map[string]string{}
	for _, match := range joinedMergeRequired.FindAllStringSubmatch(worker.message, -1) {
		required[match[1]] = match[2]
	}
	return required
}

func joinedMergePreparesPull(worker attestationTask, changed bool) bool {
	for line := range strings.SplitSeq(worker.message, "\n") {
		if strings.Contains(strings.ToLower(line), "prepare or reuse its pull request before reporting") {
			return changed || !strings.Contains(line, "If your work changes the repository")
		}
	}
	return false
}

func (r *joinedMergeRig) view() dispatch.WorkflowSnapshot {
	r.t.Helper()
	return readTypedPlan(r.t, r.client, r.key)
}

func (r *joinedMergeRig) slot(id string) dispatch.WorkflowTaskSlot {
	r.t.Helper()
	return typedPlanSlot(r.t, r.view(), id)
}

func (r *joinedMergeRig) requireWaiting(failure string, ids ...string) {
	r.t.Helper()
	view := r.view()
	for _, id := range ids {
		if slot := typedPlanSlot(r.t, view, id); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
			message := failure
			if strings.Contains(failure, "%s") {
				message = fmt.Sprintf(failure, id)
			}
			r.t.Fatalf("%s: %s is ready=%t launch_ready=%t attempt=%q inputs=%+v", message, id, slot.Ready, slot.LaunchReady, slot.Attempt, slot.DependencyInputs)
		}
	}
}

func (r *joinedMergeRig) requireOnlyNamedMergers() {
	r.t.Helper()
	for _, slot := range r.view().Tasks {
		if slot.Role == string(claim.RoleMerger) && (slot.Ready || slot.LaunchReady || slot.Attempt != "") && !slices.Contains([]string{"m", "deliver", "deliver-e"}, slot.ID) {
			r.t.Fatalf("an unnamed delivery launched a merger: %+v", slot)
		}
	}
}

func joinedMergeAttempts(view dispatch.WorkflowSnapshot, id string) (attempts, launches int) {
	for _, attempt := range view.Attempts {
		if attempt.Definition.ID == id {
			attempts++
			launches += len(attempt.Launches)
		}
	}
	return attempts, launches
}

func (r *joinedMergeRig) startOn(task attestationTask) string {
	r.t.Helper()
	branch := joinedMergeBranch(r.t, task)
	if start := cmp.Or(joinedMergeCheckout(task.placement), task.placement.Revision); start != "" {
		r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, start)
	}
	return branch
}

func (r *joinedMergeRig) joinInputs(branch string, revisions ...string) string {
	r.t.Helper()
	for _, revision := range revisions {
		if !r.ancestor(revision, r.repo.Head(r.t, branch)) {
			mergeAttestationInput(r.tasksRig, branch, revision)
		}
	}
	return r.repo.Head(r.t, branch)
}

type joinedMergeBlocker struct {
	Rule string   `json:"rule"`
	Keys []string `json:"keys"`
}

type joinedMergeClose struct {
	State    string               `json:"state"`
	Blockers []joinedMergeBlocker `json:"blockers"`
}

func (r *joinedMergeRig) closeState() joinedMergeClose {
	r.t.Helper()
	var state joinedMergeClose
	if err := r.personRead("/api/v2/issues/"+r.key+"/close", &state); err != nil {
		r.t.Fatalf("read the close state of %s: %v", r.key, err)
	}
	return state
}

func (c joinedMergeClose) missingDelivery(id string) bool {
	return slices.ContainsFunc(c.Blockers, func(blocker joinedMergeBlocker) bool {
		return blocker.Rule == "CLOSE_DELIVERY_MISSING" && slices.Contains(blocker.Keys, id)
	})
}

func joinedMergeCheckout(placement report.Placement) string {
	encoded, err := json.Marshal(placement)
	if err != nil {
		return ""
	}
	var fields struct {
		Checkout string `json:"checkout_revision"`
	}
	if json.Unmarshal(encoded, &fields) != nil {
		return ""
	}
	return fields.Checkout
}
