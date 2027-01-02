package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestATreeWithAnExistingChildKeepsItsBoundariesAcrossOneRun runs one story on the daemon and its
// controlled runtime against a scratch Dispatch that holds the tree's project and a second project,
// each with a published controller and proven sessions on. The tree is one root and a child a person
// made under it before any plan names it. The parts run in story order on the same root, child and
// sessions; each part is a subtest so a failure names the part it belongs to.
func TestATreeWithAnExistingChildKeepsItsBoundariesAcrossOneRun(t *testing.T) {
	t.Parallel()
	t.Logf("diag %s start", time.Now().Format("15:04:05.000"))
	t.Cleanup(func() { t.Logf("diag %s cleanup-end", time.Now().Format("15:04:05.000")) })
	s := newBoundariesRun(t)
	t.Logf("diag %s fixture-end", time.Now().Format("15:04:05.000"))
	for _, part := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"the write routes of the tree", s.routes},
		{"outside takes of the root and the child", s.takes},
		{"the existing child is bound admitted and parked", s.bindAdmitAndPark},
		{"a person parks the root while the child works", s.parkTheRootUnderAWorkingChild},
		{"the unfinished child closes only as cancelled", s.closeUnfinishedChild},
	} {
		ok := t.Run(part.name, part.run)
		t.Logf("diag %s part-end %s", time.Now().Format("15:04:05.000"), part.name)
		if !ok {
			return
		}
	}
}

type boundariesRun struct {
	r      *tasksRig
	client *dispatch.HTTPClient

	project     string
	other       string
	controllers map[string]string

	root               string
	child              string
	outsideChild       string
	architect          *stepClaimant
	unrelated          string
	unrelatedArchitect *stepClaimant
	worker             *stepClaimant

	rootPlan  string
	childTask string

	holdRow      atomic.Pointer[func(record.OutboxRow) bool]
	holdTaskRead atomic.Pointer[func(context.Context, string)]
}

const boundariesPerson = "step-records"

func newBoundariesRun(t *testing.T) *boundariesRun {
	t.Helper()
	s := &boundariesRun{controllers: map[string]string{}}
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		s.r = r
		t.Logf("diag %s configure-start", time.Now().Format("15:04:05.000"))
		r.tune = func(o *overrides) { o.holdOutbox, o.beforeTaskSnapshot = s.holds, s.taskRead }
		s.project, s.root = r.cfg.Project, r.key
		s.other = "OB" + strings.ToUpper(randomSuffix(t)[:6])
		r.person(http.MethodPost, "/api/v2/projects", map[string]string{"key": s.other, "name": "Outside team"}, http.StatusCreated, nil)
		r.person(http.MethodPatch, "/api/v2/projects/"+s.other, map[string]any{"default_repository": liveRepo}, http.StatusOK, nil)
		r.dispatch.stop()
		r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+s.project)
		r.dispatch.start()
		t.Logf("diag %s restart-end", time.Now().Format("15:04:05.000"))
		for _, project := range []string{s.project, s.other} {
			r.person(http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"proven_sessions": true}, http.StatusOK, nil)
			s.publishController(t, project)
		}
		t.Logf("diag %s seed-start", time.Now().Format("15:04:05.000"))
		s.unrelated = s.seedRoot(t, "Another root of the same project")
	})
	s.client = client
	t.Logf("diag %s boot-end", time.Now().Format("15:04:05.000"))
	s.architect = r.workerOf(s.root, claim.RoleArchitect)
	s.unrelatedArchitect = r.workerOf(s.unrelated, claim.RoleArchitect)
	t.Logf("diag %s architects-end", time.Now().Format("15:04:05.000"))
	child, _ := r.approvedIssueIn("The child made before any plan", s.root)
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	s.child = child.Key
	t.Errorf("diagnostic run: print the log")
	return s
}

func (s *boundariesRun) seedRoot(t *testing.T, title string) string {
	t.Helper()
	r := s.r
	var created struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": s.project, "title": title,
		"spec": "The issue's change, as its owner states it.\n"}, http.StatusCreated, &created)
	root := created.createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+root.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &root)
	r.specs[root.Key] = created.PrimaryArtifactID
	r.issues = append(r.issues, walkIssue{key: root.Key, title: title})
	r.on(root.Key)
	r.seedAdmitted(root.Rank, root.LastSeq)
	r.on(s.root)
	return root.Key
}

func (s *boundariesRun) publishController(t *testing.T, project string) {
	t.Helper()
	session := "ses-controller-" + strings.ToLower(project)
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	cfg := config.Config{Project: project, DispatchURL: s.r.dispatch.base, DispatchTokenBroker: true}
	transport, err := settledDispatch(t.Context(), cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the controller publisher of %s: %v", project, err)
	}
	binding, err := daemonDispatchClient(cfg, transport, "").PutProjectController(t.Context(), project, dispatch.ProjectControllerPublication{
		StatusSession: &session, Revision: 1,
	})
	if err != nil || binding.StatusSession == nil || *binding.StatusSession != session {
		t.Fatalf("publish %s as the controller of %s: %+v, %v", session, project, binding, err)
	}
	s.controllers[project] = session
}

func (s *boundariesRun) taskRead(ctx context.Context, issue string) {
	if hold := s.holdTaskRead.Load(); hold != nil {
		(*hold)(ctx, issue)
	}
}

func (s *boundariesRun) holds(row record.OutboxRow) bool {
	if hold := s.holdRow.Load(); hold != nil {
		return (*hold)(row)
	}
	return false
}

func (s *boundariesRun) person(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	return dispatchAnswerWithClient(t, &http.Client{Timeout: 10 * time.Second}, s.r.dispatch.base, method, path, body, func(request *http.Request) {
		request.Header.Set("X-Dispatch-User", boundariesPerson)
	})
}

func (s *boundariesRun) as(t *testing.T, session, project, method, path string, body any) (int, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, project, false, keyThumbprint(t, key))
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	return dispatchAnswerWithClient(t, client, s.r.dispatch.base, method, path, body, func(request *http.Request) {
		request.Header.Set("Authorization", "DPoP "+token)
	})
}

func (s *boundariesRun) controller(t *testing.T, project, method, path string, body any) (int, []byte) {
	t.Helper()
	return s.as(t, s.controllers[project], project, method, path, body)
}

func (s *boundariesRun) read(t *testing.T, path string, into any) {
	t.Helper()
	status, answer := s.person(t, http.MethodGet, path, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d %s, want 200", path, status, answerNote(answer))
	}
	if err := json.Unmarshal(answer, into); err != nil {
		t.Fatalf("decode GET %s: %v", path, err)
	}
}
