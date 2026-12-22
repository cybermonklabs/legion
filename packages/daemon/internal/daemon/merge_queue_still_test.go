package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The daemon owns the wake and message delivery, not the controller agent's queue reading.
func TestUnchangedMergeQueueEntriesStayQueued(t *testing.T) {
	control := os.Getenv("LEGION_TEST_QUEUE_STILL_CONTROL")
	if control != "" && control != "notice" && control != "requeue" {
		t.Fatalf("unknown queue-still control %q", control)
	}
	p := newLiveProofOn(t, workflowNATS(t))
	github := newQueueStillGitHub(t, &p)
	controller := claim.ControllerToken(p.project)
	const session = "ses_queue_still_controller"
	registerProjectControllerAs(t, p.cfg.PostgresDSN, p.cfg.Project, session)
	p.notices.holds(string(controller), session)
	ticks := make(chan time.Time, 1)
	runtime := fake.NewRuntime()
	runtime.InPod = true
	o := fakeRuntime(runtime, &built{})
	o.githubAPI, o.workflowTokens = github.url, &workflowTokenRecorder{}
	o.controllerTicks, o.outboxSweep = ticks, 20*time.Millisecond
	p.d = startDaemonLogging(t, p.cfg, o, p.log())

	controllerTopic := notify.RoleTopicPrefix + string(controller)
	stateTopic := notify.StateTopic(p.project)
	stateEvent := func(n listenerPublish) bool { return n.Topic == stateTopic }
	ordinaryTick := func(n listenerPublish) bool {
		var payload record.Notice
		return n.Topic == controllerTopic && n.Message == noticeSummary(record.TickNotice, p.cfg.Project) &&
			json.Unmarshal([]byte(n.Payload), &payload) == nil && payload.Kind == record.TickNotice
	}
	assertEntries := func(pulls []queueStillPull) {
		t.Helper()
		state := p.d.state()
		for i, pull := range pulls {
			want := github.initial[i]
			if pull.ID != want.ID || pull.Number != want.Number || pull.Head != want.Head || pull.Entry == nil ||
				pull.Entry.ID != want.Entry.ID || pull.Entry.Position != want.Entry.Position ||
				pull.Entry.State != want.Entry.State || !pull.Entry.EnqueuedAt.Equal(github.start) {
				t.Errorf("E%d: GitHub pull request #%d has queue entry %+v, want original entry %+v at head %s (read %s)",
					i+1, want.Number, pull.Entry, want.Entry, want.Head, pull.Head)
			}
			issue := state.Issues[github.issues[i]]
			if issue.Phase != phase.Merging || issue.PullRequest == nil || issue.PullRequest.Number != want.Number ||
				issue.PullRequest.Head != want.Head || issue.PullRequest.State != string(record.PullRequestOpen) {
				t.Fatalf("E%d: daemon issue %s is at %s with pull request %+v, want merging with #%d open at %s",
					i+1, github.issues[i], issue.Phase, issue.PullRequest, want.Number, want.Head)
			}
		}
	}
	initial := github.readPulls(t)
	assertEntries(initial)
	for i, pull := range initial {
		t.Logf("minute 0: GitHub pull request #%d has queue entry %+v; daemon issue %s is merging", pull.Number, pull.Entry, github.issues[i])
	}
	noticeIssues := append(slices.Clone(github.issues), p.cfg.Project)

	github.startRunAndEditPullAt170(&p)
	seen, seenRefused := 0, 0
	for i, checkpoint := range []struct {
		minute int
		listed []int // Entry positions on the fake controller's list.
	}{
		{minute: 179},
		{minute: 180, listed: []int{1, 3}},
		{minute: 350, listed: []int{1, 2, 3}},
	} {
		at := github.stepTo(checkpoint.minute)
		if control == "notice" && checkpoint.minute == 180 {
			// Put the removed age notice back through the daemon's real outbox, not the listener's trace.
			for _, pos := range []int{1, 3} {
				row := mustOutboxRow(t, github.issues[pos-1], record.ControllerNotice{Kind: record.TreeStalledNotice,
					Reason: fmt.Sprintf("E%d (pull request #%d) has not moved for 180 minutes", pos, github.initial[pos-1].Number)}, time.Now())
				enqueueOutbox(t, p.st.Pool(), p.records, row)
			}
		}
		ticks <- at
		tickID := fmt.Sprintf("controller-tick:%s:%%:%d", p.cfg.Project, at.UnixNano())
		testwait.Eventually(t, fmt.Sprintf("the %d-minute tick to commit and publish its ordinary wake", checkpoint.minute), func() bool {
			var committed bool
			if err := p.st.Pool().QueryRow(t.Context(), `select exists(select 1 from processed_events
				where source = 'controller' and event_id like $1)`, tickID).Scan(&committed); err != nil {
				t.Fatalf("read the %d-minute tick: %v", checkpoint.minute, err)
			}
			published := p.notices.acceptedOn(controllerTopic)
			var ordinary int
			for _, n := range published {
				if ordinaryTick(n) {
					ordinary++
				}
			}
			return committed && ordinary >= i+1
		})

		// The controller agent owns this list. The daemon's tick only woke it; the fake agent
		// reads GitHub now and never mistakes a comment or a label for queue movement.
		pulls := github.readPulls(t)
		assertEntries(pulls)
		listed := github.controllerList(t, at, pulls)
		if !slices.Equal(listed, checkpoint.listed) {
			t.Errorf("minute %d: fake controller lists entries %v, want %v", checkpoint.minute, listed, checkpoint.listed)
		}
		if control == "requeue" && checkpoint.minute == 180 {
			// The daemon never controls the queue; inject the bad writes as a merger would make them.
			github.mutation(t, "dequeuePullRequest", "id", pulls[2].ID)
			github.mutation(t, "enqueuePullRequest", "pullRequestId", pulls[2].ID)
			assertEntries(github.readPulls(t))
		}

		// A committed tick is not a delivery barrier: its notices may still be in the outbox.
		// Drain the notice rows before inspecting both accepted and refused Envoy publishes.
		testwait.Eventually(t, "the queue proof's notice outbox to drain", func() bool {
			var pending bool
			if err := p.st.Pool().QueryRow(t.Context(), `select exists(select 1 from outbox
				where issue = any($1) and kind in ('controller_notice', 'notice', 'role_message',
					'agent_message', 'merge_queue_read', 'merge_queue_removal', 'merge_forward'))`, noticeIssues).Scan(&pending); err != nil {
				t.Fatalf("read the notice outbox: %v", err)
			}
			return !pending
		})
		p.notices.mu.Lock()
		accepted, refused := slices.Clone(p.notices.accepted), slices.Clone(p.notices.refused)
		p.notices.mu.Unlock()
		// The state topic publishes a project snapshot, not a notice to a person or agent.
		accepted = slices.DeleteFunc(accepted, stateEvent)
		refused = slices.DeleteFunc(refused, stateEvent)
		writes := github.queueWrites()
		t.Logf("minute %d: daemon tick committed; controller list %v; Envoy accepted %+v, refused %+v; GitHub queue writes %+v",
			checkpoint.minute, listed, accepted[seen:], refused[seenRefused:], writes)
		ordinary := 0
		for _, n := range accepted[seen:] {
			if ordinaryTick(n) {
				ordinary++
			} else {
				t.Errorf("minute %d: unsolicited Envoy notice: %+v", checkpoint.minute, n)
			}
		}
		if ordinary != 1 {
			t.Errorf("minute %d: got %d ordinary controller wakes, want one for this tick", checkpoint.minute, ordinary)
		}
		if len(refused) != seenRefused {
			t.Errorf("minute %d: refused Envoy publishes: %+v", checkpoint.minute, refused[seenRefused:])
		}
		if len(writes) != 0 {
			t.Errorf("minute %d: GitHub recorded queue mutations: %+v; want no dequeue or enqueue", checkpoint.minute, writes)
		}
		seen, seenRefused = len(accepted), len(refused)
	}
}

type queueStillEntry struct {
	ID         string    `json:"id"`
	Position   int       `json:"position"`
	State      string    `json:"state"`
	EnqueuedAt time.Time `json:"enqueuedAt"`
}

type queueStillLabel struct {
	Name string `json:"name"`
}

type queueStillComment struct {
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
}

type queueStillPull struct {
	ID        string           `json:"id"`
	Number    int              `json:"number"`
	Head      string           `json:"headRefOid"`
	UpdatedAt time.Time        `json:"updatedAt"`
	Entry     *queueStillEntry `json:"mergeQueueEntry"`
	Labels    struct {
		Nodes []queueStillLabel `json:"nodes"`
	} `json:"labels"`
	Comments struct {
		Nodes []queueStillComment `json:"nodes"`
	} `json:"comments"`
}

type queueStillRun struct {
	Event     string    `json:"event"`
	Status    string    `json:"status"`
	HeadRef   string    `json:"head_branch"`
	StartedAt time.Time `json:"run_started_at"`
}

type queueStillWrite struct{ Operation, Pull, Caller string }

type queueStillGitHub struct {
	url     string
	start   time.Time
	initial [3]queueStillPull
	issues  []string

	mu     sync.Mutex
	at     time.Time
	pulls  [3]queueStillPull
	runs   []queueStillRun
	writes []queueStillWrite
}

func newQueueStillGitHub(t *testing.T, p *liveProof) *queueStillGitHub {
	t.Helper()
	ordinary := newDoneByChecksGitHub(t)
	target, err := url.Parse(ordinary.url)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	start := time.Now().UTC().Truncate(time.Second)
	g := &queueStillGitHub{start: start, at: start}
	for i := range g.initial {
		pos := i + 1
		key := fmt.Sprintf("%s-%d", p.cfg.Project, pos)
		number, head := 860+pos, fmt.Sprintf("%040x", pos)
		g.issues = append(g.issues, key)
		g.initial[i] = queueStillPull{ID: fmt.Sprintf("PR_%d", number), Number: number, Head: head, UpdatedAt: start,
			Entry: &queueStillEntry{ID: fmt.Sprintf("E%d", pos), Position: pos, State: "AWAITING_CHECKS", EnqueuedAt: start}}
		ordinary.open(number, claim.IssueBranch(key), head)
		p.board.show(key, "retro")
		p.board.approve("spec-"+key, 1, 1)
		if err := store.Transact(t.Context(), p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := seedIssueAt(ctx, tx, p.records, record.Issue{Key: key, Tree: key, Project: p.cfg.Project,
				Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main", Title: "Wait for the GitHub merge queue",
				Generation: 1, Status: "retro", DispatchStatus: "retro", Rank: "U", LastDispatchSeq: 1, HandedOver: true}, phase.Merging); err != nil {
				return err
			}
			if err := p.records.PutGate(ctx, tx, record.DesignGate{Issue: key, ArtifactID: "spec-" + key,
				LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true}); err != nil {
				return err
			}
			return p.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key,
				Repo: liveRepo, Number: number, Branch: claim.IssueBranch(key), HeadSHA: head, Base: "main", Generation: 1,
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean, Failing: []string{},
				Approval: &record.Approval{Yes: true, Head: head, MergerTold: "merge@" + head}})
		}); err != nil {
			t.Fatalf("seed queue entry E%d's merging issue: %v", pos, err)
		}
		if _, err := p.st.OpenTreeLifecycle(t.Context(), p.project, key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open tree %s: %v", key, err)
		}
		for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleMerger} {
			token, err := claim.NewToken(p.project, key, role)
			if err != nil {
				t.Fatal(err)
			}
			p.admitReleased(token, key, role, fmt.Sprintf("ses_%s_%d", role, pos))
		}
	}
	g.pulls = g.initial
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !g.serveQueue(w, r) {
			proxy.ServeHTTP(w, r)
		}
	}})
	return g
}

func (g *queueStillGitHub) stepTo(minute int) time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.at = g.start.Add(time.Duration(minute) * time.Minute)
	return g.at
}

func (g *queueStillGitHub) startRunAndEditPullAt170(p *liveProof) {
	t := p.t
	t.Helper()
	const comment = "Still waiting on the queue."
	at := g.stepTo(170)
	p2, p3 := g.initial[1], g.initial[2]
	branch := fmt.Sprintf("gh-readonly-queue/main/pr-%d-%s", p2.Number, p2.Head)
	p3.UpdatedAt = at
	p3.Labels.Nodes = []queueStillLabel{{Name: "triaged"}}
	p3.Comments.Nodes = []queueStillComment{{Body: comment, CreatedAt: at}}
	g.mu.Lock()
	g.runs = []queueStillRun{{Event: "merge_group", Status: "in_progress", HeadRef: branch, StartedAt: at}}
	g.pulls[2] = p3
	g.mu.Unlock()

	prefix := p.githubSubjectPrefix()
	prTopic := fmt.Sprintf("%s.pr.%d", prefix, p3.Number)
	p.publish(prefix+".workflow.ci_yml.in_progress", "github", "queue-still-group-start", fmt.Sprintf(
		`{"kind":"workflow","action":"in_progress","status":"in_progress","repo":%q,"event":"merge_group","head_branch":%q,"run_started_at":%q}`,
		liveRepo, branch, at.Format(time.RFC3339)))
	p.publish(prTopic+".comment", "github", "queue-still-comment", fmt.Sprintf(
		`{"kind":"comment","action":"created","repo":%q,"number":%q,"parent_kind":"pr","author":"a-person","body":%q}`,
		liveRepo, strconv.Itoa(p3.Number), comment))
	id := p.publishPullRequest(livePullRequestEvent{action: "labeled", number: p3.Number, issue: g.issues[2],
		head: p3.Head, base: "main", updated: at}, "queue-still-label")
	// These envelopes do not create facts. The GitHub consumer's ack floor covers all three
	// deliveries once it passes the last one.
	stream, err := p.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	last, err := stream.GetLastMsgForSubject(t.Context(), prTopic)
	var envelope struct {
		EventID string `json:"event_id"`
	}
	if err != nil || last == nil || json.Unmarshal(last.Data, &envelope) != nil || envelope.EventID != id {
		t.Fatalf("read the minute-170 label webhook %s: got %q, error %v", id, envelope.EventID, err)
	}
	testwait.Eventually(t, "the daemon to acknowledge all minute-170 GitHub events", func() bool {
		consumer, err := stream.Consumer(t.Context(), "legion-go-"+p.cfg.Project+"-github")
		if err != nil {
			return false
		}
		info, err := consumer.Info(t.Context())
		return err == nil && info.AckFloor.Stream >= last.Sequence
	})
}

func (g *queueStillGitHub) queueWrites() []queueStillWrite {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.writes)
}

func (g *queueStillGitHub) serveQueue(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet && r.URL.Path == "/repos/"+liveRepo+"/actions/runs" && r.URL.Query().Get("event") == "merge_group" {
		g.mu.Lock()
		defer g.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": g.runs})
		return true
	}
	if r.Method != http.MethodPost || r.URL.Path != "/graphql" {
		return false
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return true
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var ask struct {
		Query     string                     `json:"query"`
		Variables map[string]json.RawMessage `json:"variables"`
	}
	if json.Unmarshal(body, &ask) != nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var id string
	_ = json.Unmarshal(ask.Variables["id"], &id)
	var mutations []string
	for _, op := range []string{"dequeuePullRequest", "enqueuePullRequest"} {
		if strings.Contains(ask.Query, op) {
			g.writes = append(g.writes, queueStillWrite{op, id, r.Header.Get("User-Agent")})
			mutations = append(mutations, op)
		}
	}
	if len(mutations) > 1 {
		http.Error(w, "one merge queue mutation per request", http.StatusBadRequest)
		return true
	}
	if len(mutations) == 1 {
		op := mutations[0]
		for i := range g.pulls {
			pull := &g.pulls[i]
			if pull.ID != id {
				continue
			}
			entry := pull.Entry
			if op == "dequeuePullRequest" && entry != nil {
				pull.Entry = nil
			} else if op == "enqueuePullRequest" && entry == nil {
				entry = &queueStillEntry{ID: g.initial[i].Entry.ID + "-new", Position: i + 1, State: "AWAITING_CHECKS", EnqueuedAt: g.at}
				pull.Entry = entry
			} else {
				break
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{op: map[string]any{"mergeQueueEntry": entry}}})
			return true
		}
		http.Error(w, "invalid merge queue mutation", http.StatusConflict)
		return true
	}
	if strings.Contains(ask.Query, "mergeQueueEntry") {
		number, _ := strconv.Atoi(strings.Trim(string(ask.Variables["number"]), `"`))
		var pull *queueStillPull
		for i := range g.pulls {
			if g.pulls[i].Number == number {
				pull = &g.pulls[i]
				break
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": pull}}})
		return true
	}
	return false
}

func (g *queueStillGitHub) readPulls(t *testing.T) []queueStillPull {
	t.Helper()
	const query = `query($number:Int!){repository(owner:"acme",name:"widgets"){pullRequest(number:$number){
		id number headRefOid updatedAt mergeQueueEntry{id position state enqueuedAt} labels(first:10){nodes{name}}
		comments(first:10){nodes{body createdAt}}}}}`
	var pulls []queueStillPull
	for _, want := range g.initial {
		var answer struct {
			Data struct {
				Repository struct{ PullRequest queueStillPull }
			}
		}
		g.call(t, http.MethodPost, "/graphql", query, map[string]any{"number": want.Number}, &answer)
		pulls = append(pulls, answer.Data.Repository.PullRequest)
	}
	return pulls
}

func (g *queueStillGitHub) controllerList(t *testing.T, at time.Time, pulls []queueStillPull) []int {
	t.Helper()
	var reply struct {
		Runs []queueStillRun `json:"workflow_runs"`
	}
	g.call(t, http.MethodGet, "/repos/"+liveRepo+"/actions/runs?event=merge_group", "", nil, &reply)
	want := g.start.Add(170 * time.Minute)
	if len(reply.Runs) != 1 || !reply.Runs[0].StartedAt.Equal(want) || reply.Runs[0].Event != "merge_group" || reply.Runs[0].Status != "in_progress" ||
		!strings.HasPrefix(reply.Runs[0].HeadRef, fmt.Sprintf("gh-readonly-queue/main/pr-%d-", pulls[1].Number)) {
		t.Fatalf("the merge-group run read from GitHub = %+v, want E2's run started at minute 170", reply.Runs)
	}
	for i, pull := range pulls[:2] {
		if !pull.UpdatedAt.Equal(g.start) || len(pull.Labels.Nodes) != 0 || len(pull.Comments.Nodes) != 0 {
			t.Fatalf("E%d: unexpected GitHub pull request edit: %+v", i+1, pull)
		}
	}
	p3 := pulls[2]
	if !p3.UpdatedAt.Equal(want) || len(p3.Labels.Nodes) != 1 || p3.Labels.Nodes[0].Name != "triaged" || len(p3.Comments.Nodes) != 1 ||
		!p3.Comments.Nodes[0].CreatedAt.Equal(want) || p3.Comments.Nodes[0].Body == "" {
		t.Fatalf("E3's GitHub comment and label = %+v and %+v, want the comment at minute 170 and label triaged", p3.Comments, p3.Labels)
	}
	var listed []int
	for i, pull := range pulls {
		if pull.Entry == nil {
			continue
		}
		lastMove := pull.Entry.EnqueuedAt
		for _, run := range reply.Runs {
			if strings.HasPrefix(run.HeadRef, fmt.Sprintf("gh-readonly-queue/main/pr-%d-", pull.Number)) && run.StartedAt.After(lastMove) {
				lastMove = run.StartedAt
			}
		}
		if at.Sub(lastMove) >= 180*time.Minute {
			listed = append(listed, i+1)
		}
	}
	return listed
}

func (g *queueStillGitHub) mutation(t *testing.T, op, input, id string) {
	t.Helper()
	query := fmt.Sprintf(`mutation($id:ID!){%s(input:{%s:$id}){mergeQueueEntry{id position}}}`, op, input)
	var answer struct {
		Data map[string]struct{ MergeQueueEntry *queueStillEntry }
	}
	g.call(t, http.MethodPost, "/graphql", query, map[string]any{"id": id}, &answer)
	if answer.Data[op].MergeQueueEntry == nil {
		t.Fatalf("the fake merger's %s of %s was not applied", op, id)
	}
}

func (g *queueStillGitHub) call(t *testing.T, method, path, query string, variables map[string]any, answer any) {
	t.Helper()
	var body io.Reader
	if query != "" {
		data, err := json.Marshal(map[string]any{"query": query, "variables": variables})
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, g.url+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.HasPrefix(query, "mutation") {
		req.Header.Set("User-Agent", "queue-still fake merger")
	} else {
		req.Header.Set("User-Agent", "queue-still fake controller")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GitHub %s %s = %s", method, path, res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(answer); err != nil {
		t.Fatalf("decode GitHub %s %s: %v", method, path, err)
	}
}
