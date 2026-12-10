//go:build e2e

// The ConfigMap rollout live proof's driver (scripts/e2e/configmap-rollout-kind.sh, which builds it
// with `-tags e2e` and owns the throwaway kind cluster, the services and the daemon's container).
// The daemon is no part of this binary: the script runs `legion start` from the daemon image, in a
// container of its own, on a stage's legion.yaml. This binary makes the acts around it, one act a
// run, the one LEGION_E2E_PHASE names, each in a container that shares the services' network
// namespace on the kind network, so every act reaches each service at the run's one address:
//
//   - stage writes a stage's legion.yaml, ConfigMaps and the run's own bundle
//     (configmap_rollout_kind_test.go), and holds them to the loader, configdigest.Records,
//     configdigest.ReadBundle and the proof's coverage before the script applies them;
//   - seed writes what the daemon's first boot finds: the issue record, its experiment draws, its
//     admission slot, its tree's lifecycle, its implementer's claim mid-launch with the start's
//     task pending (rig_live_test.go's rig.seed holds the same shape), the role's prompt, and the
//     project's providers Secret with the session database's URL;
//   - stand-ins serves what the daemon and the pods reach beside the real listener, NATS and
//     Postgres: Dispatch (liveDispatch, behind configMapRolloutDispatch, which answers the reads
//     the pods' Oh My Pi plugins make that the board does not model), GitHub's REST root behind an
//     HTTPS CONNECT proxy, and the scripted model the operator route names (paneStandin),
//     recording every request, until the script asks it to stop;
//   - observe reads the cluster, the store, the daemon's state route and claim listing, the pods'
//     container logs and the stand-ins' records for the one check LEGION_E2E_CHECK names, and
//     prints and keeps one JSON object for it.
//
// What the proof stands in for: the GitHub Apps (a token command prints a fixture installation
// release, and the stand-in GitHub answers those tokens), Dispatch, and the model. The setup hook's
// command is the proof's own reader of what each role starts with. Everything else is production's:
// the daemon's boot, its image probe, its supervision, the pods, the workers' Oh My Pi and plugins.
package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/configdigest"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// configMapRolloutHead is the commit the stand-in GitHub answers for burstableLiveRepository's
// default branch, master: the commit GitHub serves there, so a ref the daemon makes from the read
// names a commit the pods' clone holds.
const configMapRolloutHead = "7fd1a60b01f91b314f59955a4e4d4e80d8edf11d"

// configMapRolloutPassWitness is the count of every read of the pod_replacements table the daemon
// store's statistics hold. The daemon reads every row of its project there at each update pass
// (podupdate.go's walkPodUpdates, through finishReplacements and store.PodReplacements), and
// nothing else reads the table without an issue's own row lock, which only a replacement takes, so
// the count's rise is the passes the daemon made while no pod was replaced. A pass writes no log
// line on its success path, which is why the store is the witness.
const configMapRolloutPassWitness = `select coalesce(seq_scan, 0) + coalesce(idx_scan, 0) from pg_stat_user_tables
	where schemaname = 'public' and relname = 'pod_replacements'`

// configMapRolloutHTTP reads the daemon's routes directly: the act's container sets no proxy.
var configMapRolloutHTTP = &http.Client{Timeout: 20 * time.Second}

// configMapRolloutLive is one act of the proof against one run's files, cluster and services.
type configMapRolloutLive struct {
	t        *testing.T
	ctx      context.Context
	run      configMapRolloutRun
	stage    string
	caseName string
	evidence string
}

// TestTheConfigMapRolloutLive makes the one act LEGION_E2E_PHASE names: stage, seed, stand-ins or
// observe (the file's header says what each does). LEGION_E2E_STAGE names the stage an act reads
// or writes and LEGION_E2E_CASE the case its results are kept under, before and baseline when unset.
func TestTheConfigMapRolloutLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	env := func(names ...string) map[string]string {
		t.Helper()
		values := map[string]string{}
		for _, name := range names {
			if values[name] = os.Getenv(name); values[name] == "" {
				t.Fatalf("%s is unset; scripts/e2e/configmap-rollout-kind.sh sets it", name)
			}
		}
		return values
	}
	common := env("LEGION_E2E_PHASE", "LEGION_E2E_WORK", "LEGION_E2E_EVIDENCE", "LEGION_E2E_SERVICES_HOST")
	r := &configMapRolloutLive{
		t: t, ctx: t.Context(), evidence: common["LEGION_E2E_EVIDENCE"],
		stage: cmp.Or(os.Getenv("LEGION_E2E_STAGE"), "before"), caseName: cmp.Or(os.Getenv("LEGION_E2E_CASE"), "baseline"),
		run: configMapRolloutRun{Work: common["LEGION_E2E_WORK"], Host: common["LEGION_E2E_SERVICES_HOST"]},
	}
	switch act := common["LEGION_E2E_PHASE"]; act {
	case "stage":
		values := env("LEGION_E2E_IMAGE", "LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_KIND_NODE",
			"LEGION_E2E_COMMIT", "LEGION_E2E_STORE_DSN")
		r.run.Image, r.run.Kubeconfig, r.run.KubeContext = values["LEGION_E2E_IMAGE"], values["LEGION_E2E_KUBECONFIG"], values["LEGION_E2E_KUBE_CONTEXT"]
		r.run.KindNode, r.run.Commit, r.run.StoreDSN = values["LEGION_E2E_KIND_NODE"], values["LEGION_E2E_COMMIT"], values["LEGION_E2E_STORE_DSN"]
		r.writeStage()
	case "seed":
		values := env("LEGION_E2E_STORE_DSN", "LEGION_E2E_SESSION_DSN")
		r.run.StoreDSN = values["LEGION_E2E_STORE_DSN"]
		r.seed(values["LEGION_E2E_SESSION_DSN"])
	case "stand-ins":
		r.standIns()
	case "observe":
		values := env("LEGION_E2E_STORE_DSN", "LEGION_E2E_CHECK")
		r.run.StoreDSN = values["LEGION_E2E_STORE_DSN"]
		switch check := values["LEGION_E2E_CHECK"]; check {
		case "pods-ready":
			r.podsReady()
		case "startup-receipts":
			r.startupReceipts()
		case "steady":
			r.steady()
		default:
			t.Fatalf("LEGION_E2E_CHECK is %q, want pods-ready, startup-receipts or steady", check)
		}
	default:
		t.Fatalf("LEGION_E2E_PHASE is %q, want stage, seed, stand-ins or observe", act)
	}
}

// note prints one observation line, indented under the script's `== <check>` line.
func (r *configMapRolloutLive) note(format string, args ...any) {
	fmt.Printf("   %s\n", fmt.Sprintf(format, args...))
}

// resultPath is where the act keeps check's JSON object for the run's case.
func (r *configMapRolloutLive) resultPath(check string) string {
	return filepath.Join(r.evidence, "results", r.caseName, check+".json")
}

// report prints check's one JSON object, `{"check", "case", "stage", "observed"}`, and keeps it in
// the evidence (resultPath), where a later act of the same case reads it back.
func (r *configMapRolloutLive) report(check string, observed any) {
	r.t.Helper()
	line, err := json.Marshal(map[string]any{"check": check, "case": r.caseName, "stage": r.stage, "observed": observed})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(r.resultPath(check)), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(r.resultPath(check), append(line, '\n'), 0o644); err != nil {
		r.t.Fatal(err)
	}
	fmt.Printf("   result %s\n", line)
}

// config is the stage's legion.yaml as the daemon loads it, with the run's daemon environment
// (configMapRolloutEnvLookup), and only on a cluster whose context is a kind cluster's: the acts
// create and read objects, so they run on the cluster the script made and never another.
func (r *configMapRolloutLive) config() config.Config {
	r.t.Helper()
	env, err := configMapRolloutEnvLookup(r.run.daemonEnv())
	if err != nil {
		r.t.Fatal(err)
	}
	path := r.run.legionYAML(r.stage)
	cfg, err := config.Load(path, env)
	if err != nil {
		r.t.Fatalf("load %s: %v", path, err)
	}
	if k := cfg.Runtime.Kubernetes; k == nil || !strings.HasPrefix(k.Context, "kind-") {
		r.t.Fatalf("%s names no kind cluster's context (kind-<name>); the proof runs only on the cluster its script creates", path)
	}
	return cfg
}

// kube is the stage's cluster, through the daemon's own client (kubeClient).
func (r *configMapRolloutLive) kube(cfg config.Config) (kubernetes.Interface, dynamic.Interface) {
	r.t.Helper()
	rc, err := kubeClient(*cfg.Runtime.Kubernetes)
	if err != nil {
		r.t.Fatal(err)
	}
	clients, err := kubernetes.NewForConfig(rc)
	if err != nil {
		r.t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		r.t.Fatal(err)
	}
	return clients, dyn
}

// ---- stage -------------------------------------------------------------------------------------

// writeStage writes the stage's files and holds them to every rule the untagged test holds them to,
// here on the run's own addresses and image: the loaded file is a `controller: daemon` deployment
// whose config_digest is the canonical digest of the records its pods consume, as the daemon loads
// its pods' volumes and mounts, the run's own bundle passes configdigest.ReadBundle at that digest,
// and the stage covers every route and family the proof reads (configMapRolloutCovers).
func (r *configMapRolloutLive) writeStage() {
	t := r.t
	for _, name := range configMapRolloutTokens {
		if _, err := os.Stat(filepath.Join(r.run.secretsDir(), name)); err != nil {
			t.Fatalf("the token file %s: %v; scripts/e2e/configmap-rollout-kind.sh writes it before the listener starts", name, err)
		}
	}
	if err := writeConfigMapRolloutDaemonEnv(r.run); err != nil {
		t.Fatal(err)
	}
	files, err := writeConfigMapRolloutStage(r.run, r.stage)
	if err != nil {
		t.Fatalf("write stage %s: %v", r.stage, err)
	}
	var written []string
	for _, stage := range configMapRolloutStages {
		if _, err := os.Stat(r.run.legionYAML(stage)); err == nil {
			written = append(written, stage)
		}
	}
	if err := writeConfigMapRolloutBundle(r.run, written); err != nil {
		t.Fatal(err)
	}
	cfg := r.config()
	if cfg.ControllerLaunch != config.ControllerLaunchDaemon {
		t.Fatalf("%s launches the controller as %q, want %q", files.LegionYAML, cfg.ControllerLaunch, config.ControllerLaunchDaemon)
	}
	k := cfg.Runtime.Kubernetes
	records, err := configdigest.Records(k.Namespace, k.Pod.Volumes, k.Pod.VolumeMounts, files.Objects)
	if err != nil {
		t.Fatalf("the records of the loaded file: %v", err)
	}
	digest, err := configdigest.Digest(records)
	if err != nil {
		t.Fatal(err)
	}
	if digest != k.Pod.ConfigDigest || digest != files.Digest {
		t.Fatalf("%s sets config_digest %q; the loaded file's records digest to %s, and the write digested %s", files.LegionYAML, k.Pod.ConfigDigest, digest, files.Digest)
	}
	if err := configMapRolloutCovers(cfg, files.Objects, records); err != nil {
		t.Fatalf("stage %s does not cover what the proof reads:\n%v", r.stage, err)
	}
	if r.stage != "before" {
		before, err := os.ReadFile(r.run.legionYAML("before"))
		if err != nil {
			t.Fatalf("stage %s is written against the before stage, which is not written: %v", r.stage, err)
		}
		beforeObjects, err := readConfigMapRolloutObjects(filepath.Join(r.run.stagesDir(), "before", "configmaps.json"))
		if err != nil {
			t.Fatal(err)
		}
		file, err := os.ReadFile(files.LegionYAML)
		if err != nil {
			t.Fatal(err)
		}
		if err := configMapRolloutSameShape(before, file, beforeObjects, files.Objects); err != nil {
			t.Fatalf("stage %s differs from before in more than its ConfigMap values and its config_digest line:\n%v", r.stage, err)
		}
	}
	bundle, err := configdigest.ReadBundle(r.run.manifest())
	if err != nil {
		t.Fatalf("the run's own bundle: %v", err)
	}
	payload, err := configMapRolloutPayload(bundle, r.stage)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Digest != digest {
		t.Fatalf("configdigest.ReadBundle reads stage %s at %s, and the file sets %s", r.stage, payload.Digest, digest)
	}
	type input struct {
		configdigest.Input
		SHA256 string `json:"sha256"`
		Bytes  int    `json:"bytes"`
	}
	inputs := make([]input, len(records))
	for i, record := range records {
		sum := sha256.Sum256(record.Value)
		inputs[i] = input{Input: record.Input, SHA256: hex.EncodeToString(sum[:]), Bytes: len(record.Value)}
		r.note("%s/%s key %s -> %s %s: %d bytes, sha256 %s", record.Namespace, record.ConfigMap, record.Key,
			record.DestinationKind, record.Destination, len(record.Value), inputs[i].SHA256[:12])
	}
	r.note("config_digest %s over %d consumed inputs, from configdigest.Records and configdigest.Digest; configdigest.ReadBundle accepts %s", digest, len(records), r.run.manifest())
	r.report("stage-files", map[string]any{
		"legionYaml": files.LegionYAML, "configMaps": files.ConfigMaps, "inputs": files.Inputs, "manifest": r.run.manifest(),
		"configDigest": digest, "records": inputs, "setup": k.Setup,
	})
}

// configMapRolloutPayload is the payload of stage in bundle: before, or the after case of the
// family the stage is named for.
func configMapRolloutPayload(bundle configdigest.Bundle, stage string) (configdigest.Payload, error) {
	if stage == "before" {
		return bundle.Before, nil
	}
	for i, after := range bundle.Manifest.After {
		if after.Family == stage {
			return bundle.After[i], nil
		}
	}
	return configdigest.Payload{}, fmt.Errorf("the run's bundle holds no stage %s", stage)
}

// ---- seed --------------------------------------------------------------------------------------

// seed writes what the daemon's first boot finds, before any daemon has run on the store: the
// store migrated, the issue a root handed to Legion, implementing on burstableLiveRepository, with
// its tree's experiments drawn as the operator's spawn draws them (the memory group and the rollout
// experiment, both mode on), its admission slot, its tree's lifecycle open under the workflow, its
// implementer's claim stored launching (a launch a previous daemon began and never recorded, which
// the boot launches again) with the start's task pending, the role's prompt, and the project's
// providers Secret, whose session database URL every pod's Oh My Pi keeps its sessions under.
func (r *configMapRolloutLive) seed(sessionDSN string) {
	t := r.t
	cfg := r.config()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(r.ctx, r.run.StoreDSN)
	if err != nil {
		t.Fatalf("open the daemon's store: %v", err)
	}
	defer st.Close()
	applied, err := st.Migrate(r.ctx)
	if err != nil {
		t.Fatalf("migrate the daemon's store: %v", err)
	}
	r.note("the daemon's store migrated: %d migrations applied", applied)
	key := configMapRolloutIssue
	token, err := claim.NewToken(project, key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	repo := burstableLiveRepository.String()
	var assignments []record.Assignment
	if err := store.Transact(r.ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, record.Issue{
			Key: key, Repo: repo, DefaultBranch: "master", GitHubRepo: repo, Tree: key, Project: cfg.Project,
			Title: "the ConfigMap rollout proof's issue", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
		}); err != nil {
			return err
		}
		if err := experiment.DrawAndRecord(ctx, tx, records, key, cfg.ExperimentsDeclared(), config.ExperimentTree, experiment.CryptoSource, time.Now()); err != nil {
			return err
		}
		drawn, err := records.AssignmentsOf(ctx, tx, key)
		if err != nil {
			return err
		}
		assignments = drawn
		taken, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		index := 0
		for _, slot := range taken {
			index = max(index, slot.Index+1)
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("seed the issue: %v", err)
	}
	if _, err := st.OpenTreeLifecycle(r.ctx, project, key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", key, err)
	}
	if _, err := st.AdmitClaim(r.ctx, supervise.Claim{
		Token: token, Project: project, Tree: key, Issue: key, Role: claim.RoleImplementer, Generation: 1,
		State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the implementer's unfinished launch: %v", err)
	}
	task := "Reply with the one word READY and nothing else. Call no tool."
	if err := st.PutDelivery(r.ctx, token, supervise.Delivery{
		ID: "seeded-start-" + randomSuffix(t), Task: task, Generation: 1, Phase: phase.Implementing, QueuedAt: time.Now(),
	}); err != nil {
		t.Fatalf("record the start's task pending on %s: %v", token, err)
	}
	writePrompt(t, cfg, token)
	secret, err := liveProvidersSecret(cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	dsnKey := cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()
	secret.Data[dsnKey] = []byte(sessionDSN)
	clients, _ := r.kube(cfg)
	secrets := clients.CoreV1().Secrets(secret.Namespace)
	verb := "created"
	if _, err = secrets.Create(r.ctx, secret, metav1.CreateOptions{}); apierrors.IsAlreadyExists(err) {
		var held *corev1.Secret
		if held, err = secrets.Get(r.ctx, secret.Name, metav1.GetOptions{}); err == nil {
			held.Data, held.StringData = secret.Data, nil
			_, err = secrets.Update(r.ctx, held, metav1.UpdateOptions{})
			verb = "updated"
		}
	}
	if err != nil {
		t.Fatalf("put the providers Secret %s/%s: %v", secret.Namespace, secret.Name, err)
	}
	draws := map[string]string{}
	for _, assignment := range assignments {
		draws[assignment.Experiment] = assignment.Variant
	}
	r.note("issue %s on %s, implementing, its slot taken and its tree's lifecycle open; draws %v", key, repo, draws)
	r.note("claim %s stored %s with the task %q pending; providers Secret %s/%s %s with %s",
		token, supervise.StateLaunching, task, secret.Namespace, secret.Name, verb, dsnKey)
	r.report("seed", map[string]any{
		"issue": key, "repository": repo, "phase": phase.Implementing, "claim": token, "claimState": supervise.StateLaunching,
		"task": task, "draws": draws, "providersSecret": secret.Namespace + "/" + secret.Name,
	})
}

// ---- stand-ins ---------------------------------------------------------------------------------

// configMapRolloutRequest is one request a stand-in answered, as its record keeps it: the model a
// Messages request named, never its body.
type configMapRolloutRequest struct {
	At     time.Time `json:"at"`
	Method string    `json:"method"`
	Host   string    `json:"host,omitempty"`
	Path   string    `json:"path"`
	Query  string    `json:"query,omitempty"`
	Status int       `json:"status"`
	Model  string    `json:"model,omitempty"`
}

// configMapRolloutRecorder is a stand-in's record: one JSON line a request, in the evidence, and the
// same requests in memory for the act's own summary.
type configMapRolloutRecorder struct {
	mu       sync.Mutex
	file     *os.File
	requests []configMapRolloutRequest
}

func newConfigMapRolloutRecorder(t *testing.T, path string) *configMapRolloutRecorder {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return &configMapRolloutRecorder{file: file}
}

func (c *configMapRolloutRecorder) record(request configMapRolloutRequest) {
	line, _ := json.Marshal(request)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, request)
	_, _ = c.file.Write(append(line, '\n'))
}

// answered is every request recorded so far whose status is status.
func (c *configMapRolloutRecorder) answered(status int) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var seen []string
	for _, request := range c.requests {
		if request.Status == status {
			seen = append(seen, request.Method+" "+request.Host+request.Path)
		}
	}
	return seen
}

func (c *configMapRolloutRecorder) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

// configMapRolloutStatus keeps the status a handler wrote, and passes a flush and a hijack through
// (http.NewResponseController reads Unwrap), so a streamed answer and a CONNECT tunnel still work.
type configMapRolloutStatus struct {
	http.ResponseWriter
	status int
}

func (w *configMapRolloutStatus) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *configMapRolloutStatus) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *configMapRolloutStatus) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *configMapRolloutStatus) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// recordedBy records each request next answers in recorder, with the model a request's JSON body
// names where model is set.
func recordedBy(recorder *configMapRolloutRecorder, model bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		request := configMapRolloutRequest{At: time.Now().UTC(), Method: req.Method, Host: req.Host, Path: req.URL.Path, Query: req.URL.RawQuery}
		if model && req.Body != nil {
			body, _ := io.ReadAll(req.Body)
			req.Body = io.NopCloser(bytes.NewReader(body))
			var named struct {
				Model string `json:"model"`
			}
			if json.Unmarshal(body, &named) == nil {
				request.Model = named.Model
			}
		}
		status := &configMapRolloutStatus{ResponseWriter: w}
		next.ServeHTTP(status, req)
		request.Status = cmp.Or(status.status, http.StatusOK)
		recorder.record(request)
	})
}

// configMapRolloutDispatch is the run's Dispatch as the pods read it: the package's board
// (liveDispatch), with the reads the worker image's Oh My Pi plugins make that the board does not
// model answered as Dispatch answers a session that has nothing for it and an issue with no
// reference, no spec and no coverage. Each answer is in the shape of the route's contract
// (packages/contracts, the Dispatch OpenAPI schema each names), and is one the client that reads
// it takes as a valid empty answer, not an error:
//
//   - GET /api/v1/agents/{session_id}/answers, the people's answers pi-envoy reads for every model
//     request (envoy-client's readSessionAnswers, through DispatchClient.sessionAnswers):
//     SessionAnswersResponse with no item, `{session_id, since, total: 0, items: []}`, since the
//     request's own since, else 72 hours back, as Dispatch's listSessionAnswers answers it. The
//     reader takes any answer whose items is an array and whose total is a number;
//   - GET /api/v1/asks/open?author_session=<id>, the session's own open asks, which pi-envoy's
//     turn-end check reads (stale-asks-stop.ts, through DispatchClient.openAsks): OpenAsksResponse
//     with no ask, as_of now, opened_since false and each count 0, as Dispatch's listOpenAsks
//     answers a session that asked nothing. The check reads asks and as_of;
//   - GET /api/v1/whoami, which `dispatch read` makes before any other request (envoy-client's
//     readAtCut, through DispatchClient.whoami): WhoamiAgent as Dispatch's whoami answers the
//     shared token, owner, service, session, project and cut null, scopes [] and
//     sign_in_required false. That is the credential the pods hold in this proof: the stage names
//     the run's dispatch-token in dispatch_token_file and sets no dispatch_token_broker, so the
//     Sandbox runtime gives every launch that one bearer (sandbox.DispatchCredential's Bearer),
//     which the launcher writes into the generation's private directory and the role's client
//     reads through DISPATCH_TOKEN_FILE. Its null cut is what lets the read go on, at the present;
//   - the reads `dispatch read --issue` makes beside the issue and its events, which stay the
//     board's (envoy-client's readCommand): GET /api/v1/issues/{key}/references?versions=latest
//     (issueReferencesOrUnavailable, through DispatchClient.getIssueReferences), IssueReferences
//     with no member and no link; GET /api/v1/references with to or from the issue's address
//     (graphReferences, through DispatchClient.getReferences), GraphReferences of the issue's
//     node with no edge; and GET /api/v1/issues/{key}/coverage (issueCoverageOrReason, through
//     DispatchClient.issueCoverage), IssueCoverage of an issue with no spec, whose one gap is
//     Dispatch's `the spec marks no requirements`. pi-legion's capability report makes that read
//     in each of its measurements, up to three in an idle session, 25 seconds apart, until every
//     row reads ok (capability-schedule.ts, and capability-report.ts's checkDispatchEnvoyTools).
//     It reads no live agent, since the board's issue names no claim and no route, and no
//     picture, since the board answers no event.
//
// The board keeps no record of who made its issue or when, so the node names nobody and no time
// (made_by and changed_by [], made_at and changed_at null), which the read prints as nobody
// recorded. Each of these answers takes its route's path and query exactly as those clients send
// them, and every other request is the board's own, so a request neither models still fails the
// test at the board's default arm. answered counts each route the front answered, for the act's
// result.
type configMapRolloutDispatch struct {
	board    *liveDispatch
	mu       sync.Mutex
	answered map[string]int
}

func (d *configMapRolloutDispatch) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	route, answer := configMapRolloutPluginAnswer(req)
	if route == "" {
		d.board.ServeHTTP(w, req)
		return
	}
	d.mu.Lock()
	d.answered[route]++
	d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
		d.board.t.Errorf("write the Dispatch answer to %s: %v", route, err)
	}
}

// reads is how many requests of each route the front has answered.
func (d *configMapRolloutDispatch) reads() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.answered)
}

// configMapRolloutPluginAnswer is the route req reads among configMapRolloutDispatch's, with
// Dispatch's answer to it, or "" for a request the board answers.
func configMapRolloutPluginAnswer(req *http.Request) (string, any) {
	if req.Method != http.MethodGet {
		return "", nil
	}
	path, raw, query := req.URL.Path, req.URL.RawQuery, req.URL.Query()
	issue, ref := "/api/v1/issues/"+configMapRolloutIssue, "dispatch://"+configMapRolloutIssue
	rest, agents := strings.CutPrefix(path, "/api/v1/agents/")
	session, answers := strings.CutSuffix(rest, "/answers")
	switch {
	case agents && answers && session != "" && !strings.Contains(session, "/"):
		since := time.Now().UTC().Add(-72 * time.Hour)
		if named, err := time.Parse(time.RFC3339, query.Get("since")); err == nil {
			since = named.UTC()
		}
		return "GET /api/v1/agents/{session_id}/answers", map[string]any{"session_id": session, "since": since, "total": 0, "items": []any{}}
	case path == "/api/v1/asks/open" && len(query["author_session"]) == 1 && query.Get("author_session") != "" && !query.Has("project"):
		return "GET /api/v1/asks/open", map[string]any{
			"session_id": query.Get("author_session"), "as_of": time.Now().UTC(), "opened_since": false,
			"count": 0, "waiting_on_human": 0, "waiting_on_agent": 0, "asks": []any{},
		}
	case path == "/api/v1/whoami" && raw == "":
		return "GET /api/v1/whoami", map[string]any{
			"kind": "agent", "owner": nil, "service": nil, "session": nil, "project": nil,
			"scopes": []string{}, "cut": nil, "sign_in_required": false,
		}
	case path == issue+"/references" && raw == "versions=latest":
		return "GET /api/v1/issues/{key}/references", map[string]any{"members": []any{}, "truncated": false, "links": []any{}, "linked_from": []any{}}
	case path == "/api/v1/references" && len(query) == 1 &&
		(slices.Equal(query["to"], []string{ref}) || slices.Equal(query["from"], []string{ref})):
		direction := "to"
		if query.Has("from") {
			direction = "from"
		}
		return "GET /api/v1/references?" + direction, map[string]any{"edges": []any{}, "node": map[string]any{
			"kind": "issue", "id": configMapRolloutIssue, "ref": ref, "issue_key": configMapRolloutIssue, "project": configMapRolloutProject,
			"made_by": []any{}, "made_at": nil, "changed_by": []any{}, "changed_at": nil, "parent": nil, "parent_version": nil,
		}}
	case path == issue+"/coverage" && raw == "":
		return "GET /api/v1/issues/{key}/coverage", map[string]any{
			"issue": configMapRolloutIssue, "spec_artifact_id": "", "has_plan": false, "requirements": []any{},
			"gaps": []string{"the spec marks no requirements"},
		}
	}
	return "", nil
}

// standIns serves the run's stand-ins on the services address until the script writes the stop
// file: Dispatch, as liveDispatch answers every whole-daemon proof's boot and workflow, holding the
// issue on the board in progress, behind configMapRolloutDispatch; the scripted model the operator
// route names, paneStandin, which answers every turn; and GitHub's REST root, served under a
// certificate of the act's own behind a CONNECT proxy that opens a tunnel to api.github.com and
// github.com alone, which the daemon's container reaches through HTTPS_PROXY under that
// certificate alone (configMapRolloutDaemonEnv). It checks the GitHub route through its own proxy
// before it writes the ready file the script waits on. The pods run the worker image's real Oh My
// Pi plugins, which read Dispatch for every model request, at each settled turn and in each
// capability report; liveDispatch, which other proofs share with stub agents that make none of
// those reads, models none of them, so the front answers them as Dispatch answers a session and an
// issue with nothing to show. A request neither the front nor the board models fails this test
// (the board's default arm), so the script's read of this act's --- PASS line is a check that one
// of them answered every Dispatch request the daemon and the pods made; the result names the
// front's reads apart, each route with its count (dispatchPluginReads), from the requests the
// board does not model (dispatchUnmodeled).
func (r *configMapRolloutLive) standIns() {
	t := r.t
	dir := filepath.Dir(r.run.gitHubCA())
	records := filepath.Join(r.evidence, "standins")
	for _, made := range []string{dir, records} {
		if err := os.MkdirAll(made, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dispatchLog := newConfigMapRolloutRecorder(t, filepath.Join(records, "dispatch-requests.jsonl"))
	modelLog := newConfigMapRolloutRecorder(t, filepath.Join(records, "model-requests.jsonl"))
	githubLog := newConfigMapRolloutRecorder(t, filepath.Join(records, "github-requests.jsonl"))
	board := newLiveDispatch(t, configMapRolloutProject)
	board.show(configMapRolloutIssue, "in_progress")
	front := &configMapRolloutDispatch{board: board, answered: map[string]int{}}
	model := &paneStandin{modelStandin: &modelStandin{name: configMapRolloutModelProvider}}
	github, ca := configMapRolloutGitHub(t, githubLog)
	if err := os.WriteFile(r.run.gitHubCA(), ca, 0o644); err != nil {
		t.Fatal(err)
	}
	servers := []*http.Server{
		r.serve(configMapRolloutDispatchPort, recordedBy(dispatchLog, false, front)),
		r.serve(configMapRolloutModelPort, recordedBy(modelLog, true, model)),
		r.serve(configMapRolloutProxyPort, recordedBy(githubLog, false, configMapRolloutProxy(github.Listener.Addr().String()))),
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		t.Fatal("the stand-in GitHub's certificate does not parse")
	}
	proxy, err := url.Parse(r.run.url(configMapRolloutProxyPort))
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: pool}}}
	response, err := client.Get("https://api.github.com/rate_limit")
	if err != nil {
		t.Fatalf("GitHub through the stand-in proxy: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GitHub through the stand-in proxy answered %d", response.StatusCode)
	}
	client.CloseIdleConnections()
	r.note("Dispatch at %s, the model at %s, GitHub's REST root through the CONNECT proxy %s under %s",
		r.run.url(configMapRolloutDispatchPort), r.run.url(configMapRolloutModelPort), proxy, r.run.gitHubCA())
	if err := os.WriteFile(filepath.Join(dir, "ready"), []byte("ready\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Hour)
	if limit, ok := t.Deadline(); ok {
		deadline = limit.Add(-time.Minute)
	}
	stop := filepath.Join(dir, "stop")
	for {
		if _, err := os.Stat(stop); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no stop file %s before the act's deadline", stop)
		}
		time.Sleep(time.Second)
	}
	for _, server := range servers {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = server.Shutdown(ctx)
		cancel()
	}
	unmodeled := dispatchLog.answered(http.StatusServiceUnavailable)
	pluginReads := front.reads()
	missing := githubLog.answered(http.StatusNotFound)
	r.note("Dispatch answered %d requests (the pods' plugin reads the front answered: %v; %d the board does not model: %v), the model %d, GitHub and its proxy %d (%d it does not serve: %v)",
		dispatchLog.count(), pluginReads, len(unmodeled), unmodeled, modelLog.count(), githubLog.count(), len(missing), missing)
	r.report("stand-ins", map[string]any{
		"dispatchRequests": dispatchLog.count(), "dispatchPluginReads": pluginReads, "dispatchUnmodeled": unmodeled,
		"modelRequests": modelLog.count(), "githubRequests": githubLog.count(), "githubUnserved": missing,
	})
}

// serve answers handler on the services address at port until the act shuts it down.
func (r *configMapRolloutLive) serve(port string, handler http.Handler) *http.Server {
	r.t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(r.run.Host, port))
	if err != nil {
		r.t.Fatalf("listen at %s:%s: %v", r.run.Host, port, err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = server.Serve(ln) }()
	return server
}

// configMapRolloutGitHub serves configMapRolloutGitHubAPI over TLS, on a loopback address of the
// services' network namespace, under a certificate of its own for api.github.com and github.com,
// and answers that certificate, the one root the daemon's container trusts. It is
// delivery_rank_base_live_test.go's baseGitHub on this proof's repository.
func configMapRolloutGitHub(t *testing.T, recorder *configMapRolloutRecorder) (*httptest.Server, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"api.github.com", "github.com"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(12 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(recordedBy(recorder, false, configMapRolloutGitHubAPI()))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// configMapRolloutGitHubAPI is GitHub's REST root as the daemon's App token mode and its
// repository preparation read it for burstableLiveRepository: GraphQL's viewer as the App whose
// fixture token the request carries, each App by its slug at the id the file configures, the Apps'
// bot users, the one installation's repositories, the repository with its default branch and its
// installation, master's head, the issue branch's create and the rate limit. Any other request is
// answered 404, which the record keeps, so a read the stand-in does not serve is named in the
// evidence rather than guessed at.
func configMapRolloutGitHubAPI() http.Handler {
	full := burstableLiveRepository.String()
	repo := "/repos/" + strings.ToLower(full)
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Host != "api.github.com" {
			http.Error(w, "the stand-in GitHub serves api.github.com alone", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		app := "implement"
		if strings.Contains(req.Header.Get("Authorization"), "ghs_review") {
			app = "review"
		}
		switch path := strings.ToLower(req.URL.Path); {
		case req.Method == http.MethodPost && path == "/graphql":
			fmt.Fprintf(w, `{"data":{"viewer":{"login":"legion-%s[bot]"},"repository":null}}`, app)
		case path == "/apps/legion-implement":
			fmt.Fprint(w, `{"id":1,"slug":"legion-implement","name":"legion-implement"}`)
		case path == "/apps/legion-review":
			fmt.Fprint(w, `{"id":2,"slug":"legion-review","name":"legion-review"}`)
		case path == "/users/legion-implement[bot]" || path == "/users/legion-review[bot]":
			fmt.Fprintf(w, `{"id":42,"login":%q,"type":"Bot"}`, strings.TrimPrefix(req.URL.Path, "/users/"))
		case path == "/installation/repositories":
			fmt.Fprintf(w, `{"total_count":1,"repositories":[{"full_name":%q,"default_branch":"master","private":false}]}`, full)
		case path == repo:
			fmt.Fprintf(w, `{"full_name":%q,"default_branch":"master","private":false}`, full)
		case path == repo+"/installation":
			fmt.Fprint(w, `{"id":77}`)
		case path == repo+"/git/ref/heads/master" || path == repo+"/branches/master":
			fmt.Fprintf(w, `{"ref":"refs/heads/master","object":{"sha":%q},"commit":{"sha":%q}}`, configMapRolloutHead, configMapRolloutHead)
		case req.Method == http.MethodPost && path == repo+"/git/refs":
			var ref struct {
				Ref string `json:"ref"`
				SHA string `json:"sha"`
			}
			if json.NewDecoder(req.Body).Decode(&ref) != nil || !strings.HasPrefix(ref.Ref, "refs/heads/legion/") {
				http.Error(w, "expected an issue branch", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, ref.Ref, ref.SHA)
		case path == "/rate_limit":
			fmt.Fprint(w, `{"resources":{"core":{"limit":5000,"remaining":4999},"graphql":{"limit":5000,"remaining":4999}}}`)
		default:
			http.Error(w, "the stand-in GitHub does not serve "+req.Method+" "+req.URL.Path, http.StatusNotFound)
		}
	})
}

// configMapRolloutProxy opens a CONNECT tunnel to upstream, the stand-in GitHub, for
// api.github.com:443 and github.com:443 alone, refuses every other request, and answers GET
// /healthz for the script's check of the address.
func configMapRolloutProxy(upstream string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/healthz" {
			_, _ = io.WriteString(w, "ok\n")
			return
		}
		if req.Method != http.MethodConnect || (req.Host != "api.github.com:443" && req.Host != "github.com:443") {
			http.Error(w, "only the stand-in GitHub's addresses are available", http.StatusBadGateway)
			return
		}
		tunnel, err := net.DialTimeout("tcp", upstream, 5*time.Second)
		if err != nil {
			http.Error(w, "the stand-in GitHub did not answer", http.StatusBadGateway)
			return
		}
		defer tunnel.Close()
		downstream, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer downstream.Close()
		if _, err = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || rw.Flush() != nil {
			return
		}
		done := make(chan struct{})
		go func() { _, _ = io.Copy(tunnel, rw); _ = tunnel.Close(); close(done) }()
		_, _ = io.Copy(downstream, tunnel)
		_ = downstream.Close()
		<-done
	})
}

// ---- observe -----------------------------------------------------------------------------------

// configMapRolloutClaims is the daemon's operator claim listing (GET /legion/v1/operator/claims):
// each claim with its locator, and what its last pod update sweep decided.
type configMapRolloutClaims struct {
	Claims          []configMapRolloutClaim `json:"claims"`
	PodUpdateRounds struct {
		Swept   bool     `json:"swept"`
		InRound []string `json:"in_round"`
	} `json:"pod_update_rounds"`
}

// configMapRolloutClaim is one claim of that listing, as the proof reads it.
type configMapRolloutClaim struct {
	Token      claim.Token      `json:"token"`
	Issue      string           `json:"issue"`
	Role       claim.Role       `json:"role"`
	Generation uint64           `json:"generation"`
	State      string           `json:"state"`
	Locator    *runtime.Locator `json:"locator,omitempty"`
}

// configMapRolloutState is what the proof reads of the daemon's state route (GET
// /legion/v1/state): each issue's workers' claims with their locators, and the controller's
// registration.
type configMapRolloutState struct {
	Issues map[string]struct {
		Workers map[claim.Role]struct {
			Claim json.RawMessage `json:"claim"`
		} `json:"workers"`
	} `json:"issues"`
	ControllerLocator json.RawMessage `json:"controllerLocator,omitempty"`
}

// configMapRolloutReadyPod is one target pod as pods-ready found it, and as every later check
// holds it.
type configMapRolloutReadyPod struct {
	Role         claim.Role      `json:"role"`
	Claim        claim.Token     `json:"claim"`
	ClaimState   string          `json:"claimState"`
	Generation   uint64          `json:"generation"`
	Pod          string          `json:"pod"`
	UID          string          `json:"uid"`
	StartTime    time.Time       `json:"startTime"`
	RuntimeClass string          `json:"runtimeClass"`
	Sandbox      string          `json:"sandbox"`
	SandboxUID   string          `json:"sandboxUid"`
	Container    string          `json:"container"`
	Locator      runtime.Locator `json:"locator"`
	StateRoute   json.RawMessage `json:"stateRoute"`
}

// getJSON decodes the 200 answer of request into into.
func (r *configMapRolloutLive) getJSON(request *http.Request, into any) error {
	response, err := configMapRolloutHTTP.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s answered %d: %.300s", request.Method, request.URL.Path, response.StatusCode, body)
	}
	return json.Unmarshal(body, into)
}

// claims reads the operator's claim listing with the operator's token.
func (r *configMapRolloutLive) claims(cfg config.Config) (configMapRolloutClaims, error) {
	var listed configMapRolloutClaims
	token, err := os.ReadFile(cfg.OperatorTokenFile)
	if err != nil {
		return listed, err
	}
	request, err := http.NewRequestWithContext(r.ctx, http.MethodGet, cfg.DaemonURL+"/legion/v1/operator/claims", nil)
	if err != nil {
		return listed, err
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	return listed, r.getJSON(request, &listed)
}

// state reads the daemon's state route, which authenticates nobody.
func (r *configMapRolloutLive) state(cfg config.Config) (configMapRolloutState, error) {
	var state configMapRolloutState
	request, err := http.NewRequestWithContext(r.ctx, http.MethodGet, cfg.DaemonURL+"/legion/v1/state", nil)
	if err != nil {
		return state, err
	}
	return state, r.getJSON(request, &state)
}

// configMapRolloutTarget is one pod the proof keeps: the issue's implementer's, in the issue pod's
// roles container, and the daemon-launched controller's, in its pod's one container.
type configMapRolloutTarget struct {
	role      claim.Role
	token     claim.Token
	container string
}

func (r *configMapRolloutLive) targets(cfg config.Config) []configMapRolloutTarget {
	r.t.Helper()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		r.t.Fatal(err)
	}
	implementer, err := claim.NewToken(project, configMapRolloutIssue, claim.RoleImplementer)
	if err != nil {
		r.t.Fatal(err)
	}
	return []configMapRolloutTarget{
		{role: claim.RoleImplementer, token: implementer, container: runtime.IssuePodContainer},
		{role: claim.RoleController, token: claim.ControllerToken(project), container: runtime.ControllerPodContainer},
	}
}

func configMapRolloutPodReady(pod *corev1.Pod) bool {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

// podsReady waits, up to 25 minutes, until the daemon's own supervision holds both target pods
// Ready under gVisor: each claim's locator, in the operator's listing, names a pod the API server
// holds Ready and not terminating, with runtimeClassName gvisor, in the Sandbox the locator names;
// the state route names the implementer's same pod; and the controller's session has registered
// (the state's controllerLocator). Nothing of the proof launched either: the seed's claim and the
// keeper's controller claim are the daemon's to launch. It keeps each pod's uid, start time,
// Sandbox and both routes' records of its claim as the case's baseline.
func (r *configMapRolloutLive) podsReady() {
	t := r.t
	cfg := r.config()
	clients, dyn := r.kube(cfg)
	deadline := time.Now().Add(25 * time.Minute)
	var why, last string
	var ready []configMapRolloutReadyPod
	for {
		if ready, why = r.readyPods(cfg, clients, dyn); why == "" {
			break
		}
		if why != last {
			r.note("waiting: %s", why)
			last = why
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon's supervision did not bring both pods to Ready within 25 minutes: %s", why)
		}
		time.Sleep(10 * time.Second)
	}
	for _, pod := range ready {
		r.note("%s: pod %s uid %s, started %s, Ready, runtimeClassName %s, Sandbox %s uid %s, claim %s %s at generation %d",
			pod.Role, pod.Pod, pod.UID, pod.StartTime.Format(time.RFC3339), pod.RuntimeClass, pod.Sandbox, pod.SandboxUID,
			pod.Claim, pod.ClaimState, pod.Generation)
		r.note("%s: the state route shows %s", pod.Role, pod.StateRoute)
	}
	r.report("pods-ready", map[string]any{"pods": ready})
}

// readyPods is both targets as podsReady holds them, or why not yet.
func (r *configMapRolloutLive) readyPods(cfg config.Config, clients kubernetes.Interface, dyn dynamic.Interface) ([]configMapRolloutReadyPod, string) {
	listed, err := r.claims(cfg)
	if err != nil {
		return nil, "the operator's claim listing: " + err.Error()
	}
	state, err := r.state(cfg)
	if err != nil {
		return nil, "the state route: " + err.Error()
	}
	namespace := cfg.Runtime.Kubernetes.Namespace
	pods, err := clients.CoreV1().Pods(namespace).List(r.ctx, metav1.ListOptions{})
	if err != nil {
		return nil, "the pods: " + err.Error()
	}
	var ready []configMapRolloutReadyPod
	for _, target := range r.targets(cfg) {
		at := slices.IndexFunc(listed.Claims, func(c configMapRolloutClaim) bool { return c.Token == target.token })
		if at < 0 {
			return nil, fmt.Sprintf("the daemon holds no claim %s", target.token)
		}
		held := listed.Claims[at]
		if held.Locator == nil || held.Locator.Sandbox == nil || held.Locator.Sandbox.PodUID == "" {
			return nil, fmt.Sprintf("claim %s is %s with no pod in its locator", held.Token, held.State)
		}
		uid := held.Locator.Sandbox.PodUID
		var pod *corev1.Pod
		for i := range pods.Items {
			if string(pods.Items[i].UID) == uid {
				pod = &pods.Items[i]
			}
		}
		switch {
		case pod == nil:
			return nil, fmt.Sprintf("claim %s names pod uid %s, which the API server does not hold", held.Token, uid)
		case pod.DeletionTimestamp != nil:
			return nil, fmt.Sprintf("claim %s's pod %s is terminating", held.Token, pod.Name)
		case !configMapRolloutPodReady(pod):
			return nil, fmt.Sprintf("claim %s's pod %s is %s and not Ready", held.Token, pod.Name, pod.Status.Phase)
		case liveString(pod.Spec.RuntimeClassName) != "gvisor":
			return nil, fmt.Sprintf("claim %s's pod %s runs under %q, not gvisor", held.Token, pod.Name, liveString(pod.Spec.RuntimeClassName))
		}
		sandbox, err := dyn.Resource(controllerSweepLiveSandboxes).Namespace(namespace).Get(r.ctx, held.Locator.Sandbox.Name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Sprintf("claim %s's Sandbox %s: %v", held.Token, held.Locator.Sandbox.Name, err)
		}
		var shown json.RawMessage
		if target.role == claim.RoleController {
			if len(state.ControllerLocator) == 0 || string(state.ControllerLocator) == "null" {
				return nil, "the state route shows no registered controller yet"
			}
			shown = state.ControllerLocator
		} else {
			worker, ok := state.Issues[configMapRolloutIssue].Workers[target.role]
			var seen struct {
				Locator *runtime.Locator `json:"locator"`
			}
			if !ok || json.Unmarshal(worker.Claim, &seen) != nil || seen.Locator == nil || seen.Locator.Sandbox == nil || seen.Locator.Sandbox.PodUID != uid {
				return nil, fmt.Sprintf("the state route does not show %s's %s in pod uid %s", configMapRolloutIssue, target.role, uid)
			}
			shown = worker.Claim
		}
		started := time.Time{}
		if pod.Status.StartTime != nil {
			started = pod.Status.StartTime.Time
		}
		ready = append(ready, configMapRolloutReadyPod{
			Role: target.role, Claim: held.Token, ClaimState: held.State, Generation: held.Generation, Pod: pod.Name, UID: uid,
			StartTime: started, RuntimeClass: liveString(pod.Spec.RuntimeClassName), Sandbox: sandbox.GetName(),
			SandboxUID: string(sandbox.GetUID()), Container: target.container, Locator: *held.Locator, StateRoute: shown,
		})
	}
	return ready, ""
}

// baseline is the case's pods as pods-ready kept them.
func (r *configMapRolloutLive) baseline() []configMapRolloutReadyPod {
	r.t.Helper()
	raw, err := os.ReadFile(r.resultPath("pods-ready"))
	if err != nil {
		r.t.Fatalf("pods-ready's result: %v; the script runs pods-ready first", err)
	}
	var kept struct {
		Observed struct {
			Pods []configMapRolloutReadyPod `json:"pods"`
		} `json:"observed"`
	}
	if err := json.Unmarshal(raw, &kept); err != nil {
		r.t.Fatalf("decode %s: %v", r.resultPath("pods-ready"), err)
	}
	if len(kept.Observed.Pods) != 2 {
		r.t.Fatalf("%s holds %d pods, want the issue pod and the controller's", r.resultPath("pods-ready"), len(kept.Observed.Pods))
	}
	return kept.Observed.Pods
}

// configMapRolloutOverlays is the overlays role is wired to name in PI_CONFIG_FILES: the pod
// environment's (the operator's and the project's), the role's own role_config_files, and, for an
// issue role, the files of the arm each experiment that reaches it gives every unit under mode on,
// the memory group's among them (config.Config.ExperimentsDeclared). The controller runs in no
// experiment.
func configMapRolloutOverlays(cfg config.Config, role claim.Role) []string {
	files := strings.Split(cfg.Runtime.Kubernetes.Pod.Env["PI_CONFIG_FILES"], ":")
	files = append(files, cfg.RoleConfigFiles[role]...)
	if role == claim.RoleController {
		return files
	}
	for _, declared := range cfg.ExperimentsDeclared() {
		if declared.Mode != config.ExperimentOn || !declared.Reaches(role) {
			continue
		}
		for _, variant := range declared.Variants {
			if variant.Name == declared.OnVariant {
				files = append(files, variant.ConfigFiles...)
			}
		}
	}
	return files
}

// configMapRolloutRead is what one role of one pod read of one consumed input at its starts.
type configMapRolloutRead struct {
	configdigest.Input
	SHA256      string   `json:"sha256"`
	Bytes       int      `json:"bytes"`
	Generations []string `json:"generations"`
}

// configMapRolloutReceipts is one pod's receipts as startup-receipts holds them.
type configMapRolloutReceipts struct {
	Role          claim.Role             `json:"role"`
	Pod           string                 `json:"pod"`
	UID           string                 `json:"uid"`
	Reads         []configMapRolloutRead `json:"reads"`
	PIConfigFiles []string               `json:"piConfigFiles"`
}

// startupReceipts waits, up to 15 minutes, for each target pod's role to have printed a receipt
// (configMapRolloutSetupScript) for every input the stage's pods consume, read from the pod's
// container log, and holds every receipt of that role in that pod to the stage's data as the run's
// own bundle carries it (configdigest.ReadBundle): the receipt names the pod's uid and its role, and
// its sha256 and its bytes are the input's. A receipt that names another pod, another role or other
// bytes fails at once, since waiting changes none of them. Each start's PI_CONFIG_FILES must name
// every overlay the configuration wires to that role (configMapRolloutOverlays). Then it waits for
// a Messages request at the scripted model naming configMapRolloutModelID, the model the operator
// route's overlay selects.
func (r *configMapRolloutLive) startupReceipts() {
	t := r.t
	cfg := r.config()
	pods := r.baseline()
	bundle, err := configdigest.ReadBundle(r.run.manifest())
	if err != nil {
		t.Fatalf("the run's own bundle: %v", err)
	}
	payload, err := configMapRolloutPayload(bundle, r.stage)
	if err != nil {
		t.Fatal(err)
	}
	clients, _ := r.kube(cfg)
	deadline := time.Now().Add(15 * time.Minute)
	var observed []configMapRolloutReceipts
	var why, last string
	for {
		if observed, why = r.receipts(cfg, clients, pods, payload.Records); why == "" {
			break
		}
		if why != last {
			r.note("waiting: %s", why)
			last = why
		}
		if time.Now().After(deadline) {
			t.Fatalf("the receipts were not all printed within 15 minutes: %s", why)
		}
		time.Sleep(10 * time.Second)
	}
	for _, pod := range observed {
		r.note("%s in pod %s (uid %s) read all %d consumed inputs as the stage holds them; PI_CONFIG_FILES %s",
			pod.Role, pod.Pod, pod.UID, len(pod.Reads), strings.Join(pod.PIConfigFiles, ":"))
	}
	var models map[string]int
	var turns int
	last = ""
	for {
		if models, turns, why = r.modelReached(); why == "" {
			break
		}
		if why != last {
			r.note("waiting: %s", why)
			last = why
		}
		if time.Now().After(deadline) {
			t.Fatalf("Oh My Pi did not reach the scripted model within 15 minutes: %s", why)
		}
		time.Sleep(10 * time.Second)
	}
	selected := configMapRolloutModelProvider + "/" + configMapRolloutModelID
	r.note("the scripted model answered %d Messages requests naming %s, the model the operator route selects (%s); requests by model %v",
		turns, configMapRolloutModelID, selected, models)
	r.report("startup-receipts", map[string]any{
		"pods": observed, "model": map[string]any{"selected": selected, "messagesRequests": turns, "byModel": models},
	})
}

// receipts is each target pod's receipts as startupReceipts holds them, or why not yet.
func (r *configMapRolloutLive) receipts(cfg config.Config, clients kubernetes.Interface, pods []configMapRolloutReadyPod, want []configdigest.Record) ([]configMapRolloutReceipts, string) {
	t := r.t
	namespace := cfg.Runtime.Kubernetes.Namespace
	var observed []configMapRolloutReceipts
	for _, pod := range pods {
		log, err := clients.CoreV1().Pods(namespace).GetLogs(pod.Pod, &corev1.PodLogOptions{Container: pod.Container}).DoRaw(r.ctx)
		if err != nil {
			return nil, fmt.Sprintf("the log of pod %s's %s container: %v", pod.Pod, pod.Container, err)
		}
		receipts, err := parseConfigMapRolloutReceipts(log)
		if err != nil {
			t.Fatalf("pod %s's log: %v", pod.Pod, err)
		}
		var mine []configMapRolloutReceipt
		for _, receipt := range receipts {
			if receipt.Role != string(pod.Role) {
				continue
			}
			if receipt.PodUID != pod.UID {
				t.Fatalf("pod %s's %s printed a receipt naming pod uid %q, not %s", pod.Pod, pod.Role, receipt.PodUID, pod.UID)
			}
			mine = append(mine, receipt)
		}
		held := configMapRolloutReceipts{Role: pod.Role, Pod: pod.Pod, UID: pod.UID}
		for _, record := range want {
			sum := sha256.Sum256(record.Value)
			read := configMapRolloutRead{Input: record.Input, SHA256: hex.EncodeToString(sum[:]), Bytes: len(record.Value)}
			for _, receipt := range mine {
				if receipt.Destination != record.Destination {
					continue
				}
				if receipt.SHA256 != read.SHA256 || !bytes.Equal(receipt.Bytes, record.Value) {
					t.Fatalf("%s in pod %s read %s at generation %s as sha256 %s (%d bytes); the stage holds %s/%s key %s there as sha256 %s (%d bytes)",
						pod.Role, pod.Pod, record.Destination, receipt.Generation, receipt.SHA256, len(receipt.Bytes),
						record.Namespace, record.ConfigMap, record.Key, read.SHA256, read.Bytes)
				}
				read.Generations = append(read.Generations, receipt.Generation)
			}
			if len(read.Generations) == 0 {
				return nil, fmt.Sprintf("%s in pod %s has printed no receipt of %s", pod.Role, pod.Pod, record.Destination)
			}
			held.Reads = append(held.Reads, read)
		}
		overlays := configMapRolloutOverlays(cfg, pod.Role)
		for _, receipt := range mine {
			if receipt.Files == nil {
				continue
			}
			for _, overlay := range overlays {
				if !slices.Contains(receipt.Files, overlay) {
					t.Fatalf("%s in pod %s started at generation %s with PI_CONFIG_FILES %q, which names no %s, an overlay the configuration wires to it",
						pod.Role, pod.Pod, receipt.Generation, strings.Join(receipt.Files, ":"), overlay)
				}
			}
			held.PIConfigFiles = receipt.Files
		}
		if held.PIConfigFiles == nil {
			return nil, fmt.Sprintf("%s in pod %s has printed no PI_CONFIG_FILES receipt", pod.Role, pod.Pod)
		}
		observed = append(observed, held)
	}
	return observed, ""
}

// modelReached reads the model stand-in's record: the Messages requests by the model each named,
// the count of those naming configMapRolloutModelID, and why not yet where none does.
func (r *configMapRolloutLive) modelReached() (map[string]int, int, string) {
	raw, err := os.ReadFile(filepath.Join(r.evidence, "standins", "model-requests.jsonl"))
	if err != nil {
		return nil, 0, "the model stand-in has recorded no request: " + err.Error()
	}
	models := map[string]int{}
	turns := 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var request configMapRolloutRequest
		if line == "" || json.Unmarshal([]byte(line), &request) != nil {
			continue
		}
		if request.Method == http.MethodPost && strings.HasSuffix(request.Path, "/v1/messages") {
			models[request.Model]++
			if request.Model == configMapRolloutModelID {
				turns++
			}
		}
	}
	if turns == 0 {
		return models, 0, fmt.Sprintf("no Messages request at the scripted model names %s yet (Messages requests by model: %v)", configMapRolloutModelID, models)
	}
	return models, turns, ""
}

// configMapRolloutSample is one read of the steady window: the pass witness's count, and each
// target pod's uid and its claim's state then.
type configMapRolloutSample struct {
	At     time.Time         `json:"at"`
	Reads  int64             `json:"podReplacementsReads"`
	Pods   map[string]string `json:"podUids"`
	Claims map[string]string `json:"claimStates"`
}

// steady holds both baseline pods through at least two of the daemon's own update passes: every 15
// seconds, up to 6 minutes, it reads the pass witness (configMapRolloutPassWitness) and holds each
// pod to its baseline (the same name and uid, not terminating, Ready, and its claim's locator naming
// that uid), until the witness has risen by two or more. Elapsed time alone proves no pass: the
// daemon's sweep runs once a minute, and the witness counts the passes it actually made.
func (r *configMapRolloutLive) steady() {
	t := r.t
	cfg := r.config()
	pods := r.baseline()
	clients, _ := r.kube(cfg)
	st, err := store.Open(r.ctx, r.run.StoreDSN)
	if err != nil {
		t.Fatalf("open the daemon's store: %v", err)
	}
	defer st.Close()
	reads := func() int64 {
		var n int64
		if err := st.Pool().QueryRow(r.ctx, configMapRolloutPassWitness).Scan(&n); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				t.Fatal("the daemon's store has no pod_replacements table to witness its passes by")
			}
			t.Fatalf("read the pass witness: %v", err)
		}
		return n
	}
	start := reads()
	r.note("the pass witness (reads of pod_replacements) stands at %d", start)
	deadline := time.Now().Add(6 * time.Minute)
	var samples []configMapRolloutSample
	var listed configMapRolloutClaims
	for {
		time.Sleep(15 * time.Second)
		sample := configMapRolloutSample{At: time.Now().UTC(), Reads: reads(), Pods: map[string]string{}, Claims: map[string]string{}}
		listed = r.holdBaseline(cfg, clients, pods, sample)
		samples = append(samples, sample)
		r.note("%s: %d passes since the window opened; pods %v unchanged, claims %v", sample.At.Format(time.TimeOnly), sample.Reads-start, sample.Pods, sample.Claims)
		if sample.Reads-start >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon made %d update passes in 6 minutes, where its sweep makes one a minute", sample.Reads-start)
		}
	}
	passes := samples[len(samples)-1].Reads - start
	if !listed.PodUpdateRounds.Swept || len(listed.PodUpdateRounds.InRound) > 0 {
		t.Fatalf("the daemon's last pod update sweep: swept %t, issues in a round %v; want a sweep with none", listed.PodUpdateRounds.Swept, listed.PodUpdateRounds.InRound)
	}
	r.note("%d update passes, by the store's reads of pod_replacements, replaced neither pod; the last sweep holds no issue in a round", passes)
	r.report("steady", map[string]any{
		"witness":      "pg_stat_user_tables reads of public.pod_replacements, which each update pass makes once",
		"readsAtStart": start, "passes": passes, "samples": samples,
		"podUpdateRounds": map[string]any{"swept": listed.PodUpdateRounds.Swept, "inRound": listed.PodUpdateRounds.InRound},
	})
}

// holdBaseline fails unless each baseline pod stands as pods-ready found it: the API server holds
// the pod of its name at its uid, not terminating and Ready, and its claim's locator names that uid.
// It writes each pod's uid and claim's state into sample, and answers the claim listing it read.
func (r *configMapRolloutLive) holdBaseline(cfg config.Config, clients kubernetes.Interface, pods []configMapRolloutReadyPod, sample configMapRolloutSample) configMapRolloutClaims {
	t := r.t
	listed, err := r.claims(cfg)
	if err != nil {
		t.Fatalf("the operator's claim listing: %v", err)
	}
	namespace := cfg.Runtime.Kubernetes.Namespace
	for _, pod := range pods {
		held, err := clients.CoreV1().Pods(namespace).Get(r.ctx, pod.Pod, metav1.GetOptions{})
		switch {
		case err != nil:
			t.Fatalf("%s's pod %s (uid %s): %v", pod.Role, pod.Pod, pod.UID, err)
		case string(held.UID) != pod.UID:
			t.Fatalf("%s's pod %s was replaced: uid %s, the baseline's %s", pod.Role, pod.Pod, held.UID, pod.UID)
		case held.DeletionTimestamp != nil:
			t.Fatalf("%s's pod %s (uid %s) is terminating", pod.Role, pod.Pod, pod.UID)
		case !configMapRolloutPodReady(held):
			t.Fatalf("%s's pod %s (uid %s) is %s and not Ready", pod.Role, pod.Pod, pod.UID, held.Status.Phase)
		}
		found := false
		for _, c := range listed.Claims {
			if c.Token != pod.Claim {
				continue
			}
			found = true
			if c.Locator == nil || c.Locator.Sandbox == nil || c.Locator.Sandbox.PodUID != pod.UID {
				t.Fatalf("claim %s's locator %+v no longer names pod uid %s", c.Token, c.Locator, pod.UID)
			}
			sample.Claims[string(pod.Role)] = c.State
		}
		if !found {
			t.Fatalf("the daemon no longer holds claim %s", pod.Claim)
		}
		sample.Pods[string(pod.Role)] = pod.UID
	}
	return listed
}
