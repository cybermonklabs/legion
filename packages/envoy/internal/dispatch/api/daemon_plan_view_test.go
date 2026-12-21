package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	planViewA = ":::plan_task{#a steps=\"implementer reviewer\"}\nBuild café.\n:::\n"
	planViewB = ":::plan_task{#b run=\"none\"}\nOwner note B.\n:::\n"
	planViewC = ":::plan_task{#c steps=\"implementer reviewer\"}\nBuild C.\n:::\n"
	planViewE = ":::plan_task{#e run=\"none\"}\nOwner note E.\n:::\n"
)

func planViewD(issue string, needs ...string) string {
	for i, id := range needs {
		needs[i] = "dispatch://" + issue + "/artifact/plan-md#b-" + id
	}
	return ":::plan_task{#d needs=\"" + strings.Join(needs, " ") + "\" steps=\"implementer reviewer\"}\nBuild D.\n:::\n"
}

func TestDaemonPlanViewProjectsEveryDocumentRead(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest changes the process-wide document schema.
	defer pmdoc.CreateStagedForTest()()
	rig := newBrokerTokenRig(t)
	project := seedProject(t, rig, brokerTestProject, "Plan view")
	seedProject(t, rig, "OTHER", "Other daemon")
	caller := newBrokerCaller(t)
	rig.broker.Says("same-daemon", liveDaemonToken(caller.jkt))
	rig.broker.Says("cross-daemon", liveDaemonTokenOf(caller.jkt, "OTHER"))
	rig.broker.Says("architect", liveNamedToken(caller.jkt))
	wrong := liveDaemonToken(caller.jkt)
	wrong.Session = "legion-daemon:OTHER"
	rig.broker.Says("wrong-project-name", wrong)
	nonscoped := liveNamedToken(caller.jkt)
	nonscoped.Session = "legion-daemon:" + brokerTestProject
	rig.broker.Says("no-daemon-scope", nonscoped)

	const intro = "# Café plan\n\n"
	const callout = `:::callout{#wrapper kind="note" title=""}` + "\nKeep the outer text.\n:::\n"
	const plain = ":::plan_task{#f}\nNot registered yet.\n:::\n"
	nested := "::::callout{#wrapper kind=\"note\" title=\"\"}\nKeep the outer text.\n\n" + planViewB + "::::\n"
	d := planViewD(project.issue, "a", "c")
	withOwner := intro + nested + "\n" + planViewA + "\n" + planViewC + "\n" + d + "\n" + plain
	withLive := strings.Replace(withOwner, "Owner note B.", "Owner note B. A later edit.", 1)
	withLive = strings.TrimSuffix(withLive, plain) + planViewE + "\n" + plain
	withoutOwner := intro + callout + "\n" + planViewA + "\n" + planViewC + "\n" + d + "\n" + plain
	id := uploadVersionsTo(t, rig.handler, project.issue, "plan.md", withOwner, withLive)
	other := uploadVersionsTo(t, rig.handler, project.issue, "scratch.md", planViewB)
	v1 := "/api/v1/artifacts/" + id
	v2 := "/api/v2/artifacts/" + id
	slug := "/api/v1/issues/" + project.issue + "/artifacts/plan-md"
	cut := databaseCut(t, rig.database)

	for _, credential := range []string{"same-daemon", "cross-daemon", "architect", "no-daemon-scope", "wrong-project-name", "legacy"} {
		t.Run(credential, func(t *testing.T) {
			readStatus := func(path string, status int) *httptest.ResponseRecorder {
				t.Helper()
				var req *http.Request
				if credential == "legacy" {
					req = brokerRequest(t, http.MethodGet, path, nil, "Bearer agent-token", "")
					req.Header.Set("X-Dispatch-Actor", "legion-daemon:"+brokerTestProject)
					req.Header.Set("User-Agent", "legion-daemon/test")
				} else {
					req = caller.presenting(t, http.MethodGet, path, credential, nil)
				}
				req.Header.Set(displayTreesHeader, "1")
				resp := rig.serve(req)
				if resp.Code != status {
					t.Fatalf("GET %s = %d, want %d: %s", path, resp.Code, status, resp.Body)
				}
				return resp
			}
			read := func(path string) *httptest.ResponseRecorder {
				t.Helper()
				return readStatus(path, http.StatusOK)
			}
			projected := credential == "same-daemon" || credential == "cross-daemon"
			wantVersion, wantLive := withOwner, withLive
			wantIDs := []string{"b", "a", "c", "d", "f"}
			if projected {
				wantVersion, wantLive = withoutOwner, withoutOwner
				wantIDs = []string{"a", "c", "d", "f"}
			}
			for _, path := range []string{v1 + "/versions/1?blocks=true", slug + "/versions/1?blocks=true", v2 + "/versions/1?include=blocks", v1 + "/versions/1", v2 + "/versions/1"} {
				resp := read(path)
				answer := decodeBody[versionBlocksAnswer](t, resp)
				wantSHA := fmt.Sprintf("%x", sha256.Sum256([]byte(wantVersion)))
				if answer.Number != 1 || answer.Markdown != wantVersion || answer.Size == nil || *answer.Size != len(wantVersion) || answer.SHA256 == nil || *answer.SHA256 != wantSHA {
					t.Fatalf("version representation on %s = %s, want version 1 with %q, %d bytes, sha256 %s", path, resp.Body, wantVersion, len(wantVersion), wantSHA)
				}
				if projected && decodeBody[artifactVersionText](t, resp).Token != nil {
					t.Fatalf("version representation on %s returned an edit token", path)
				}
				if strings.Contains(path, "?") {
					if answer.Blocks == nil || !slices.Equal(planViewTaskIDs(*answer.Blocks), wantIDs) {
						t.Fatalf("version tasks on %s = %s, want %v", path, resp.Body, wantIDs)
					}
					checkProjectedPlanSpans(t, answer.Markdown, *answer.Blocks)
				}
				if projected && strings.Contains(resp.Body.String(), "Owner note") {
					t.Fatalf("version display tree on %s exposes owner text: %s", path, resp.Body)
				}
			}
			for _, path := range []string{v1 + "/versions/1?download=true", v2 + "/versions/1?download=true"} {
				resp := read(path)
				if got := resp.Body.String(); got != wantVersion || resp.Header().Get("Content-Length") != strconv.Itoa(len(wantVersion)) {
					t.Fatalf("download on %s = %q (%s bytes), want %q (%d bytes)", path, got, resp.Header().Get("Content-Length"), wantVersion, len(wantVersion))
				}
			}
			if !projected {
				wantIDs = []string{"b", "a", "c", "d", "e", "f"}
			}
			for _, path := range []string{v1 + "/text", slug + "/text", v1 + "/text?blocks=true", slug + "/text?blocks=true", v2 + "?include=text", v2 + "?include=blocks,text"} {
				resp := read(path)
				answer := decodeBody[artifactText](t, resp)
				if answer.Markdown != wantLive || answer.Version == nil || *answer.Version != 2 || answer.Unsettled {
					t.Fatalf("live text on %s = %s, want settled version 2 with %q", path, resp.Body, wantLive)
				}
				if projected && answer.Token != "" {
					t.Fatalf("live text on %s returned an edit token", path)
				}
				if projected && strings.Contains(resp.Body.String(), "Owner note") {
					t.Fatalf("live display tree on %s exposes owner text: %s", path, resp.Body)
				}
				if strings.Contains(path, "blocks") {
					if answer.Blocks == nil || !slices.Equal(planViewTaskIDs(*answer.Blocks), wantIDs) {
						t.Fatalf("GET %s did not list tasks %v: %s", path, wantIDs, resp.Body)
					}
					checkProjectedPlanSpans(t, wantLive, *answer.Blocks)
				}
				if projected && answer.Blocks != nil {
					checkProjectedPlanHasNoBlockTokens(t, *answer.Blocks)
				}
			}
			for _, path := range []string{v1 + "/blocks", slug + "/blocks", v2 + "?include=blocks"} {
				resp := read(path)
				var listed []model.ArtifactBlock
				if strings.HasSuffix(path, "/blocks") {
					listed = decodeBody[[]model.ArtifactBlock](t, resp)
				} else if answer := decodeBody[artifactV2](t, resp); answer.Blocks != nil {
					listed = *answer.Blocks
				}
				if got := planViewTaskIDs(listed); !slices.Equal(got, wantIDs) {
					t.Fatalf("blocks-only on %s lists tasks %v, want %v", path, got, wantIDs)
				}
				checkProjectedPlanSpans(t, wantLive, listed)
				if projected {
					checkProjectedPlanHasNoBlockTokens(t, listed)
				}
			}
			for _, base := range []string{v1, v2} {
				status, index := http.StatusOK, 6
				if projected {
					status, index = http.StatusNotFound, 5
				}
				readStatus(base+"/blocks/b", status)
				found := decodeBody[model.BlockPath](t, read(base+"/blocks/f"))
				if found.ID != "f" || len(found.Path) != 1 || found.Path[0].Index != index {
					t.Fatalf("path for f on %s = %+v, want top-level index %d", base, found, index)
				}
			}
			for _, path := range []string{"/api/v2/issues/" + project.issue + "/artifacts?include=text,blocks", "/api/v2/projects/" + brokerTestProject + "/artifacts?issue=" + project.issue + "&include=text,blocks"} {
				page := decodeBody[page[artifactV2]](t, read(path))
				for _, doc := range []struct{ id, markdown string }{{id, wantLive}, {other, planViewB}} {
					index := slices.IndexFunc(page.Items, func(a artifactV2) bool { return a.ID == doc.id })
					if index < 0 || page.Items[index].Markdown == nil || *page.Items[index].Markdown != doc.markdown || page.Items[index].Blocks == nil {
						t.Fatalf("GET %s did not serve text and blocks for %s with %q: %+v", path, doc.id, doc.markdown, page.Items)
					}
					checkProjectedPlanSpans(t, doc.markdown, *page.Items[index].Blocks)
					if projected && doc.id == id {
						if token := page.Items[index].Token; token != nil && *token != "" {
							t.Fatalf("live plan list on %s returned an edit token", path)
						}
						checkProjectedPlanHasNoBlockTokens(t, *page.Items[index].Blocks)
					}
				}
			}
			for _, path := range []string{v1 + "/changes?from=1&to=2", v2 + "/changes?version_from=1&version_to=2"} {
				resp := read(path)
				changes := decodeBody[servedChanges](t, resp)
				if projected {
					if !changes.Unchanged || changes.DecisionOnly || len(changes.Blocks) != 0 || len(changes.Sections) != 0 {
						t.Fatalf("owner-only change on %s is visible to daemon: %s", path, resp.Body)
					}
				} else {
					want := []servedBlockRef{{ID: "wrapper", Type: "callout", Change: "changed"}, {ID: "b", Type: "plan_task", Change: "changed"}, {ID: "e", Type: "plan_task", Change: "added"}}
					if changes.Unchanged || !slices.Equal(changes.Blocks, want) {
						t.Fatalf("owner-only change on %s missing from normal view: %s", path, resp.Body)
					}
				}
			}
			past := decodeBody[artifactText](t, read(withAsOf(t, v1+"/text?blocks=true", cut)))
			if past.Markdown != wantLive || past.Blocks == nil || !slices.Equal(planViewTaskIDs(*past.Blocks), wantIDs) {
				t.Fatalf("historical text or blocks = %+v, want %q with tasks %v", past, wantLive, wantIDs)
			}
			checkProjectedPlanSpans(t, past.Markdown, *past.Blocks)
			pastBlocks := decodeBody[[]model.ArtifactBlock](t, read(withAsOf(t, slug+"/blocks", cut)))
			if got := planViewTaskIDs(pastBlocks); !slices.Equal(got, wantIDs) {
				t.Fatalf("historical blocks-only lists %v, want %v", got, wantIDs)
			}
			checkProjectedPlanSpans(t, wantLive, pastBlocks)
			if projected {
				if past.Token != "" {
					t.Fatal("text at a cut returned an edit token for a projected plan")
				}
				checkProjectedPlanHasNoBlockTokens(t, *past.Blocks)
				checkProjectedPlanHasNoBlockTokens(t, pastBlocks)
			}
		})
	}
}

func TestDaemonProjectedPlanCannotBeWrittenBack(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest changes the process-wide document schema.
	defer pmdoc.CreateStagedForTest()()
	rig := newBrokerTokenRig(t)
	project := seedProject(t, rig, brokerTestProject, "Plan edits")
	caller := newBrokerCaller(t)
	rig.broker.Says("same-daemon", liveDaemonToken(caller.jkt))
	original := planViewA + "\n" + planViewB
	id := uploadVersionsTo(t, rig.handler, project.issue, "plan.md", original)
	path := "/api/v1/artifacts/" + id + "/text"
	response := rig.serve(caller.presenting(t, http.MethodGet, path, "same-daemon", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("read plan as daemon: %d %s", response.Code, response.Body)
	}
	read := decodeBody[artifactText](t, response)
	if read.Markdown != planViewA {
		t.Fatalf("the daemon read %q, want %q", read.Markdown, planViewA)
	}
	// Use the person's writer so the result tests the token, not the daemon's write scope.
	upload := func(markdown, token string) *httptest.ResponseRecorder {
		t.Helper()
		return postUpload(t, rig.handler, project.issue, map[string]any{
			"name": "plan.md", "content": markdown, "precondition": map[string]string{"document": token},
		})
	}
	assertRankRouteRefusal(t, upload(read.Markdown, read.Token), http.StatusBadRequest, "INVALID_PRECONDITION")
	standing := readDocumentPrecondition(t, rig.handler, id)
	if standing.Markdown != original {
		t.Fatalf("refused upload changed the plan: %q, want %q", standing.Markdown, original)
	}
	if written := upload("# Next\n\n"+standing.Markdown, standing.Token); written.Code != http.StatusCreated {
		t.Fatalf("upload from an unfiltered read: %d %s", written.Code, written.Body)
	}
}

func checkProjectedPlanHasNoBlockTokens(t *testing.T, blocks []model.ArtifactBlock) {
	t.Helper()
	for _, block := range blocks {
		if block.Token != "" {
			t.Fatalf("projected plan returned an edit token for block %s", block.ID)
		}
	}
}

func planViewTaskIDs(blocks []model.ArtifactBlock) []string {
	var ids []string
	for _, b := range blocks {
		if b.Type == "plan_task" {
			ids = append(ids, b.ID)
		}
	}
	return ids
}

func checkProjectedPlanSpans(t *testing.T, markdown string, blocks []model.ArtifactBlock) {
	t.Helper()
	body := map[string]string{"wrapper": "Keep the outer text.", "a": "Build café.", "b": "Owner note B.", "c": "Build C.", "d": "Build D.", "e": "Owner note E.", "f": "Not registered yet."}
	for _, b := range blocks {
		if b.From < 0 || b.To < b.From || b.To > len(markdown) {
			t.Fatalf("%s points at bytes %d..%d of %d", b.ID, b.From, b.To, len(markdown))
		}
		if text, known := body[b.ID]; known && (!strings.Contains(markdown[b.From:b.To], "#"+b.ID) || !strings.Contains(markdown[b.From:b.To], text)) {
			t.Fatalf("%s points at %q, want its own opening fence and %q", b.ID, markdown[b.From:b.To], text)
		}
	}
}

func TestDaemonRegistersProjectedDispatchPlan(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest changes the process-wide document schema.
	binary := os.Getenv("LEGION_TEST_PLAN_DAEMON_BINARY")
	if binary == "" {
		t.Skip("set LEGION_TEST_PLAN_DAEMON_BINARY to the compiled daemon API test")
	}
	if !filepath.IsAbs(binary) && os.Getenv("TEST_SRCDIR") != "" {
		binary = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), binary)
	}
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN must name the daemon's test Postgres")
	}
	defer pmdoc.CreateStagedForTest()()
	live := httptest.NewUnstartedServer(nil)
	testcleanup.Add(t, live.Close)
	url := "http://" + live.Listener.Addr().String()
	rig := newBrokerTokenRig(t, func(o *ciphertoken.Options) { o.Origins = append(o.Origins, url) })
	project := seedProject(t, rig, "PLAN", "Cross-project plan")
	seedProject(t, rig, "LEGION", "Legion daemon")
	if marked := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+project.issue, map[string]any{"labels": []string{"legion"}}); marked.Code != http.StatusOK {
		t.Fatalf("mark plan issue as Legion-managed: %d %s", marked.Code, marked.Body)
	}
	for _, conflict := range []string{`steps="implementer"`, `issue="dispatch://` + project.issue + `"`} {
		refused := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+project.issue+"/artifacts", map[string]any{
			"name": "invalid-plan.md", "content": ":::plan_task{#bad run=\"none\" " + conflict + "}\nInvalid owner task.\n:::\n",
		})
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "cannot be combined") {
			t.Fatalf("run=none beside %s: want attribute conflict, got %d %s", conflict, refused.Code, refused.Body)
		}
	}
	id := uploadVersionsTo(t, rig.handler, project.issue, "plan.md",
		strings.Join([]string{planViewA, planViewB, planViewC, planViewD(project.issue, "a", "c")}, "\n"),
		strings.Join([]string{planViewA, planViewB, planViewC, planViewD(project.issue, "a", "c"), planViewE}, "\n"),
		strings.Join([]string{planViewA, planViewB, ":::plan_task{#c run=\"none\"}\nBuild C.\n:::\n", planViewD(project.issue, "a"), planViewE}, "\n"),
	)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	caller := ciphertokentest.NewCallerWith(t, key)
	architect := liveNamedToken(caller.JKT())
	architect.Projects = []string{"PLAN"}
	rig.broker.Says("registration-architect", architect)
	rig.broker.Says("registration-daemon", liveDaemonTokenOf(caller.JKT(), "LEGION"))
	live.Config.Handler = rig.handler
	live.Start()
	cmd := exec.CommandContext(t.Context(), binary, "-test.v", "-test.run=^TestRegisterPlanAgainstLiveDispatchProjection$")
	cmd.Env = append(cmd.Environ(),
		"LEGION_TEST_PLAN_DISPATCH_URL="+live.URL,
		"LEGION_TEST_PLAN_ARTIFACT_ID="+id,
		"LEGION_TEST_PLAN_ISSUE="+project.issue,
		"LEGION_TEST_PLAN_PROOF_KEY="+base64.StdEncoding.EncodeToString(encoded),
	)
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "--- PASS: TestRegisterPlanAgainstLiveDispatchProjection") {
		t.Fatalf("daemon registration witness did not pass: %v\n%s", err, output)
	}
	t.Logf("%s", output)
}
