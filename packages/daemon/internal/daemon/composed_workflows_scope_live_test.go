//go:build e2e

package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

type composedAppAccess struct {
	*workflowTokenRecorder
	manager *appauth.Manager
}

const composedImplementToken = "composed-implement-app-installation"

func (a composedAppAccess) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := a.workflowTokenRecorder.Token(ctx, role, owner)
	if err == nil && role == appauth.Implement {
		lease.Token = composedImplementToken
	}
	return lease, err
}

func (a composedAppAccess) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := a.Token(ctx, role, owner)
	if err == nil {
		lease.Token += "-read"
	}
	return lease, err
}

func (a composedAppAccess) InstalledOn(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	return a.manager.InstalledOn(ctx, role, repo)
}

func (a composedAppAccess) InstalledUnder(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	return a.manager.InstalledUnder(ctx, role, repo)
}

type composedSourceApp struct {
	repositoryStatus atomic.Int32
	refusals         atomic.Int64
}

func (f *composedOutside) sourceApp(rigs ...*personHandoverRig) *composedSourceApp {
	f.t.Helper()
	access := f.sourceAccess
	server := githubtest.Serve(f.t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || !strings.HasSuffix(req.URL.Path, "/installation") {
			githubtest.Unexpected(f.t, w, req)
			return
		}
		app := jwtIssuer(f.t, req)
		if app != "101" && app != "102" {
			githubtest.Unexpected(f.t, w, req)
			return
		}
		_, _ = io.WriteString(w, `{"id":1,"account":{"login":"example-org"}}`)
	}})
	pem, err := base64.StdEncoding.DecodeString(scratchAppKey(f.t))
	if err != nil {
		f.t.Fatal(err)
	}
	manager := appauth.New(config.GitHubApps{
		Implement: config.GitHubApp{AppID: "101", PrivateKey: string(pem)},
		Review:    config.GitHubApp{AppID: "102", PrivateKey: string(pem)},
	}, appauth.Options{BaseURL: server.URL, HTTPClient: server.Client()})
	f.t.Cleanup(manager.Close)
	if len(rigs) == 0 {
		rigs = []*personHandoverRig{f.other}
	}
	for _, rig := range rigs {
		configure := rig.tune
		rig.tune = func(o *overrides) {
			configure(o)
			o.workflowTokens = composedAppAccess{workflowTokenRecorder: &workflowTokenRecorder{}, manager: manager}
		}
	}
	return access
}

func (f *composedOutside) requireDaemonPlanSelection(label string, team composedTeam, issue, artifact string) {
	f.t.Helper()
	architect, ok := team.rig.architects[team.issue]
	if !ok || architect.session == "" || architect.secret == "" {
		f.t.Fatalf("UNKNOWN: no authenticated architect for %s", team.issue)
	}
	status, body := team.rig.d.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
		"grantId": sessionGrants(f.t, team.rig.d, architect.session, architect.secret, team.issue)(),
		"issue":   issue, "artifactId": artifact, "version": 1,
	}, false)
	var registered api.PlanRegisterResponse
	if status != http.StatusOK || json.Unmarshal(body, &registered) != nil || registered.Plan.Version != 1 || len(registered.Plan.Tasks) == 0 {
		f.t.Fatalf("%s: the architect could not register %s's plan: HTTP %d %s", label, issue, status, body)
	}
	composedCapture(f.t, f.name+"-"+label+".json", registered)
}

func (f *composedOutside) requestDaemonTake(label string, team composedTeam, issue string, task composedOutsideSlot) (int, []byte, []proxyRecord) {
	f.t.Helper()
	architect, ok := team.rig.architects[team.issue]
	if !ok || architect.session == "" || architect.secret == "" {
		f.t.Fatalf("UNKNOWN: no authenticated architect for %s", team.issue)
	}
	mark := f.proxy.count()
	status, body := team.rig.d.request(http.MethodPost, "/legion/v1/tasks/take", map[string]any{
		"grantId": sessionGrants(f.t, team.rig.d, architect.session, architect.secret, team.issue)(),
		"issue":   issue, "task": task.Key,
	}, false)
	var requests []proxyRecord
	prefix := "/api/v2/issues/" + issue + "/tasks/"
	for _, record := range f.proxy.since(f.t, mark) {
		if record.Method != http.MethodPost || !strings.HasPrefix(record.Route, prefix) {
			continue
		}
		part, ok := strings.CutSuffix(strings.TrimPrefix(record.Route, prefix), "/take")
		key, err := url.PathUnescape(part)
		if ok && err == nil && (key == task.Key || key == task.ID) {
			requests = append(requests, record)
		}
	}
	capture := map[string]any{"status": status, "body": string(body), "upstream_takes": len(requests)}
	if json.Valid(body) {
		capture["body"] = json.RawMessage(body)
	}
	composedCapture(f.t, f.name+"-"+label+".json", capture, team.rig.d.base, "http://daemon.example", f.origin, "http://dispatch.example")
	return status, body, requests
}

func (f *composedOutside) requireDaemonTaskTake(label string, team composedTeam, issue string, task composedOutsideSlot) api.TaskTakeResponse {
	f.t.Helper()
	status, body, sent := f.requestDaemonTake(label, team, issue, task)
	if composedProductionControl("omit-current-take") && label == "subset-grant" {
		sent = nil
	}
	if status == http.StatusOK && len(sent) == 0 {
		f.t.Fatalf("omit-current-take: %s has no observation of a committed Take", label)
	}
	if status != http.StatusOK || len(sent) != 1 || sent[0].Status != http.StatusOK {
		f.t.Fatalf("%s: daemon answered HTTP %d %s, with upstream takes %+v", label, status, body, sent)
	}
	var taken api.TaskTakeResponse
	if err := json.Unmarshal(body, &taken); err != nil || taken.Issue != issue || taken.Task != task.Key || taken.Attempt == "" {
		f.t.Fatalf("%s: take did not return the original %s/%s attempt: %+v (%v)", label, issue, task.Key, taken, err)
	}
	return taken
}

func (f *composedOutside) requireRuntimeTakeRefusal(label string, team composedTeam, issue string, task composedOutsideSlot, want int, code string) {
	f.t.Helper()
	status, body, sent := f.requestDaemonTake(label, team, issue, task)
	var refusal struct {
		Code string `json:"code"`
	}
	if status != want || json.Unmarshal(body, &refusal) != nil || refusal.Code != code || len(sent) != 0 {
		f.t.Fatalf("%s: daemon answered HTTP %d %s and made %d Dispatch takes; want HTTP %d %s before any take", label, status, body, len(sent), want, code)
	}
	if got := f.workflow(label+"-custody", issue).slot(f.t, task.ID); got.Attempt != "" {
		f.t.Fatalf("%s: refused runtime check still installed a grant: %+v", label, got)
	}
}
