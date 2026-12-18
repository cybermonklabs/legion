//go:build e2e

// The ConfigMap rollout live proof's driver (scripts/e2e/configmap-rollout-kind.sh, which builds it
// with `-tags e2e` and owns the throwaway kind cluster, the services and the daemon's container).
// The daemon is no part of this binary: the script runs `legion start` from the daemon image, in a
// container of its own, on a stage's legion.yaml, and stops it and starts another on the next
// stage's file as a Recreate deployment does. This binary makes the acts around it, one act a run,
// the one LEGION_E2E_PHASE names, each but bundle in a container that shares the services' network
// namespace on the kind network, so every act reaches each service at the run's one address:
//
//   - stage writes a stage's legion.yaml, ConfigMaps and the project's own bundle
//     (configmap_rollout_kind_test.go), and holds them to the loader, configdigest.Records,
//     configdigest.ReadBundle, the proof's coverage and its change rules before the script applies
//     them; in a published run on a producer's bundle (LEGION_E2E_BUNDLE) it derives the run's
//     fixture from that bundle instead (deriveConfigMapRolloutBundle) and keeps its substitution
//     record;
//   - bundle, a published run's first act, before any cluster or service exists, validates the
//     producer's bundle whole with configdigest.ReadBundle, naming a refusal's sentinel errors, and
//     reproduces both canonical vectors;
//   - control writes the stale-digest control of one after case once the bundle it is written over
//     has been validated (writeConfigMapRolloutControl);
//   - seed writes what the daemon's first boot finds: the issue record, its experiment draws, its
//     admission slot, its tree's lifecycle, its implementer's claim mid-launch with the start's
//     task pending (rig_live_test.go's rig.seed holds the same shape), the role's prompt, and the
//     project's providers Secret with the session database's URL;
//   - stand-ins serves what the daemon and the pods reach beside the real listener, NATS and
//     Postgres: each project's Dispatch (liveDispatch, behind configMapRolloutDispatch, which
//     answers the reads the pods' Oh My Pi plugins make that the board does not model), GitHub's
//     REST root behind an HTTPS CONNECT proxy, and the scripted model the operator route names
//     (paneStandin), recording every request, until the script asks it to stop;
//   - observe reads the cluster, the store, the daemon's state route, claim listing and log, the
//     pods' container logs and the stand-ins' records for the one check LEGION_E2E_CHECK names,
//     and prints and keeps one JSON object for it. Four of its checks act as well, each through a
//     route an operator has: bystanders creates the unrelated Pod and Job, hold-suspend and hold
//     suspend and resume the claims through the daemon's operator routes, and bundle-refusals
//     writes the invalid bundles it holds configdigest.ReadBundle to.
//
// What the proof stands in for: the GitHub Apps (a token command prints a fixture installation
// release, and the stand-in GitHub answers those tokens), Dispatch, and the model. The setup hook's
// command is the proof's own reader of what each role starts with. Everything else is production's:
// the daemon's boot, its image probe, its supervision and its rollout, the pods, the workers' Oh My
// Pi and plugins. Nothing of the proof replaces a pod: every replacement a check reads is one the
// daemon made on its own.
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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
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
// configMapRolloutOperatorHTTP posts the operator's suspend and resume, which the daemon answers
// once the claim's machine has taken them: a suspend waits for the role's process to stop.
var (
	configMapRolloutHTTP         = &http.Client{Timeout: 20 * time.Second}
	configMapRolloutOperatorHTTP = &http.Client{Timeout: 5 * time.Minute}
)

// configMapRolloutLive is one act of the proof against one run's files, cluster and services: the
// project's (run.Project), the stage it reads or writes, the case its results are kept under, and,
// for a check that reads a rollout, the result whose pods it starts from (from, "<case>/<check>"),
// the stage those pods were built under (fromStage) and the log of the daemon that runs now
// (daemonLog), which the script follows into the evidence. bundle is the manifest of the
// producer's bundle a published run deploys (--config-bundle), "" for the proof's own stages.
type configMapRolloutLive struct {
	t         *testing.T
	ctx       context.Context
	run       configMapRolloutRun
	stage     string
	caseName  string
	evidence  string
	from      string
	fromStage string
	daemonLog string
	bundle    string
}

// TestTheConfigMapRolloutLive makes the one act LEGION_E2E_PHASE names: stage, seed, stand-ins,
// observe, and for the published mode bundle and control (the file's header says what each does).
// LEGION_E2E_PROJECT names the project an act reads or writes, LEGION_E2E_STAGE the stage and
// LEGION_E2E_CASE the case its results are kept under: CMROLL, before and baseline when unset. A
// check that reads a rollout reads LEGION_E2E_FROM, the result whose pods it starts from
// (<case>/pods-ready when unset), LEGION_E2E_FROM_STAGE, the stage they were built under (before
// when unset), and LEGION_E2E_DAEMON_LOG, the log of the daemon that runs now. LEGION_E2E_BUNDLE
// names the manifest of a producer's bundle, whose project is then the one the act deploys and
// whose families are its stages after before.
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
	common := env("LEGION_E2E_PHASE", "LEGION_E2E_WORK", "LEGION_E2E_EVIDENCE")
	act := common["LEGION_E2E_PHASE"]
	r := &configMapRolloutLive{
		t: t, ctx: t.Context(), evidence: common["LEGION_E2E_EVIDENCE"], bundle: os.Getenv("LEGION_E2E_BUNDLE"),
		stage: cmp.Or(os.Getenv("LEGION_E2E_STAGE"), "before"), caseName: cmp.Or(os.Getenv("LEGION_E2E_CASE"), "baseline"),
		run:       configMapRolloutRun{Work: common["LEGION_E2E_WORK"], Project: cmp.Or(os.Getenv("LEGION_E2E_PROJECT"), configMapRolloutProject)},
		fromStage: cmp.Or(os.Getenv("LEGION_E2E_FROM_STAGE"), "before"), daemonLog: os.Getenv("LEGION_E2E_DAEMON_LOG"),
	}
	r.from = cmp.Or(os.Getenv("LEGION_E2E_FROM"), r.caseName+"/pods-ready")
	if act == "bundle" {
		// The genuine bundle, validated whole before the run makes any cluster: no service is up yet.
		r.validateBundle()
		return
	}
	r.run.Host = env("LEGION_E2E_SERVICES_HOST")["LEGION_E2E_SERVICES_HOST"]
	stages := configMapRolloutStages
	if r.bundle != "" {
		manifest := r.genuineManifest()
		if r.run.Project != manifest.Project {
			t.Fatalf("LEGION_E2E_PROJECT is %q, and the bundle %s is project %s", r.run.Project, r.bundle, manifest.Project)
		}
		stages = []string{"before"}
		for _, after := range manifest.After {
			stages = append(stages, after.Family)
		}
	} else if !slices.Contains(configMapRolloutProjects, r.run.Project) {
		t.Fatalf("LEGION_E2E_PROJECT is %q, want one of %v", r.run.Project, configMapRolloutProjects)
	}
	if !slices.Contains(stages, r.stage) {
		t.Fatalf("LEGION_E2E_STAGE is %q, want one of %v", r.stage, stages)
	}
	switch act {
	case "stage", "control":
		values := env("LEGION_E2E_IMAGE", "LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_KIND_NODE",
			"LEGION_E2E_COMMIT", "LEGION_E2E_STORE_DSN")
		r.run.Image, r.run.Kubeconfig, r.run.KubeContext = values["LEGION_E2E_IMAGE"], values["LEGION_E2E_KUBECONFIG"], values["LEGION_E2E_KUBE_CONTEXT"]
		r.run.KindNode, r.run.Commit, r.run.StoreDSN = values["LEGION_E2E_KIND_NODE"], values["LEGION_E2E_COMMIT"], values["LEGION_E2E_STORE_DSN"]
		switch {
		case act == "control":
			r.writeControl()
		case r.bundle != "":
			r.deriveStage()
		default:
			r.writeStage()
		}
	case "seed":
		values := env("LEGION_E2E_STORE_DSN", "LEGION_E2E_SESSION_DSN")
		r.run.StoreDSN = values["LEGION_E2E_STORE_DSN"]
		r.seed(values["LEGION_E2E_SESSION_DSN"])
	case "stand-ins":
		r.standIns()
	case "observe":
		values := env("LEGION_E2E_STORE_DSN", "LEGION_E2E_CHECK")
		r.run.StoreDSN = values["LEGION_E2E_STORE_DSN"]
		checks := map[string]func(){
			"pods-ready": r.podsReady, "startup-receipts": r.startupReceipts, "steady": r.steady,
			"bundle-refusals": r.bundleRefusals, "bystanders": r.bystanders, "after": r.after, "repeat": r.repeat,
			"hold-suspend": r.holdSuspend, "hold": r.hold, "bystanders-unchanged": r.bystandersUnchanged,
		}
		check, ok := checks[values["LEGION_E2E_CHECK"]]
		if !ok {
			t.Fatalf("LEGION_E2E_CHECK is %q, want one of %v", values["LEGION_E2E_CHECK"], slices.Sorted(maps.Keys(checks)))
		}
		check()
	default:
		t.Fatalf("LEGION_E2E_PHASE is %q, want stage, control, bundle, seed, stand-ins or observe", act)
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
// its pods' volumes and mounts, the project's own bundle passes configdigest.ReadBundle at that
// digest, the stage covers every route and family the proof reads (configMapRolloutCovers), and a
// stage after before differs from before in its ConfigMap values and its digest line alone and
// from the stage it is deployed over in exactly the values configMapRolloutChanges names.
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
		rule := configMapRolloutChanges[r.stage]
		over, err := readConfigMapRolloutObjects(filepath.Join(r.run.stagesDir(), rule.over, "configmaps.json"))
		if err != nil {
			t.Fatalf("stage %s is deployed over stage %s, which is not written: %v", r.stage, rule.over, err)
		}
		if err := configMapRolloutChangesFrom(r.run, r.stage, over, files.Objects); err != nil {
			t.Fatal(err)
		}
		r.note("stage %s changes %v over stage %s, and nothing else but its config_digest line", r.stage, rule.keys, rule.over)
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
	// The before stage's result is stage-files, and each later stage's stage-files-<stage>, so the
	// case keeps every stage it wrote.
	check := "stage-files"
	if r.stage != "before" {
		check += "-" + r.stage
	}
	r.report(check, map[string]any{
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

// ---- the published mode: the producer's bundle and the stale-digest control ---------------------

// genuineManifest is the manifest of the producer's bundle (LEGION_E2E_BUNDLE) as its file holds
// it, read for its project and its families alone: the bundle act validated the bundle whole.
func (r *configMapRolloutLive) genuineManifest() configdigest.Manifest {
	r.t.Helper()
	raw, err := os.ReadFile(r.bundle)
	if err != nil {
		r.t.Fatalf("the producer's bundle: %v", err)
	}
	var manifest configdigest.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		r.t.Fatalf("decode the manifest of the producer's bundle %s: %v", r.bundle, err)
	}
	return manifest
}

// validateBundle is the bundle act: before the run makes any cluster, configdigest.ReadBundle
// validates the producer's bundle whole, as it stands, and each family must name a stage
// (configMapRolloutFamilyRefused). A refused bundle ends the run here, its result naming the
// sentinel errors it is refused with (configMapRolloutSentinels). Both canonical vectors come out of
// configdigest.Digest. The result keeps names and digests alone, never a value: the bundle's
// project, producer commit and namespace, and each payload's digest and record count.
func (r *configMapRolloutLive) validateBundle() {
	t := r.t
	if r.bundle == "" {
		t.Fatal("LEGION_E2E_BUNDLE is unset; scripts/e2e/configmap-rollout-kind.sh sets it to --config-bundle")
	}
	bundle, err := configdigest.ReadBundle(r.bundle)
	if err != nil {
		sentinels := configMapRolloutSentinels(err)
		r.report("bundle", map[string]any{"manifest": r.bundle, "refused": true, "sentinels": sentinels, "error": err.Error()})
		t.Fatalf("configdigest.ReadBundle refuses the bundle %s with %v: %v", r.bundle, sentinels, err)
	}
	manifest := bundle.Manifest
	var refusals []string
	type payload struct {
		Family  string `json:"family,omitempty"`
		Digest  string `json:"digest"`
		Records int    `json:"records"`
	}
	after := []payload{}
	for i, files := range manifest.After {
		if err := configMapRolloutFamilyRefused(files.Family); err != nil {
			refusals = append(refusals, err.Error())
		}
		after = append(after, payload{Family: files.Family, Digest: bundle.After[i].Digest, Records: len(bundle.After[i].Records)})
		r.note("after case %s: config_digest %s over %d consumed inputs", files.Family, bundle.After[i].Digest, len(bundle.After[i].Records))
	}
	block, err := config.ReadKubernetesFile(filepath.Join(filepath.Dir(r.bundle), filepath.FromSlash(manifest.Before.LegionYAML)))
	if err != nil {
		t.Fatal(err)
	}
	vectors := configMapRolloutVectors()
	for _, vector := range vectors {
		r.note("configdigest.Digest over the %d-record canonical vector: %s, want %s %s", vector.Records, vector.Digest, vector.Want, vector.Error)
		if vector.Error != "" || vector.Digest != vector.Want {
			refusals = append(refusals, fmt.Sprintf("the %d-record vector is not reproduced", vector.Records))
		}
	}
	r.note("configdigest.ReadBundle accepts the bundle of project %s, producer commit %s, namespace %s: before config_digest %s over %d consumed inputs and %d after cases",
		manifest.Project, manifest.ProducerCommit, block.Namespace, bundle.Before.Digest, len(bundle.Before.Records), len(after))
	r.report("bundle", map[string]any{
		"manifest": r.bundle, "refused": false, "project": manifest.Project, "producerCommit": manifest.ProducerCommit, "namespace": block.Namespace,
		"before": payload{Digest: bundle.Before.Digest, Records: len(bundle.Before.Records)}, "after": after, "vectors": vectors, "failed": refusals,
	})
	if len(refusals) > 0 {
		t.Fatalf("the bundle %s cannot be run: %v", r.bundle, refusals)
	}
}

// deriveStage is the stage act of a published run on a producer's bundle: it writes the project's
// daemon environment, derives the run's fixture from the bundle (deriveConfigMapRolloutBundle),
// loads each payload's fixture with the daemon's loader and the run's environment and holds it to
// the fixture it set (configMapRolloutFixtureHolds). Its result keeps the substitution record, each
// payload's consumed inputs by name and digest and the setup hook, never a value of the bundle.
func (r *configMapRolloutLive) deriveStage() {
	t := r.t
	for _, name := range configMapRolloutTokens {
		if _, err := os.Stat(filepath.Join(r.run.secretsDir(), name)); err != nil {
			t.Fatalf("the token file %s: %v; scripts/e2e/configmap-rollout-kind.sh writes it before the listener starts", name, err)
		}
	}
	if err := writeConfigMapRolloutDaemonEnv(r.run); err != nil {
		t.Fatal(err)
	}
	derivation, err := deriveConfigMapRolloutBundle(r.run, r.bundle)
	if err != nil {
		t.Fatalf("derive the run's fixture from the bundle %s: %v", r.bundle, err)
	}
	bundle, err := configdigest.ReadBundle(r.run.manifest())
	if err != nil {
		t.Fatalf("the derived fixture's bundle: %v", err)
	}
	setup := configMapRolloutHashSetup(bundle)
	env, err := configMapRolloutEnvLookup(r.run.daemonEnv())
	if err != nil {
		t.Fatal(err)
	}
	type input struct {
		configdigest.Input
		SHA256 string `json:"sha256"`
		Bytes  int    `json:"bytes"`
	}
	inputs := map[string][]input{}
	namespace := ""
	stages := []string{"before"}
	for _, after := range bundle.Manifest.After {
		stages = append(stages, after.Family)
	}
	for _, stage := range stages {
		cfg, err := config.Load(r.run.legionYAML(stage), env)
		if err != nil {
			t.Fatalf("load the fixture of the %s payload: %v", stage, err)
		}
		if err := configMapRolloutFixtureHolds(r.run, cfg, setup); err != nil {
			t.Fatalf("the fixture of the %s payload:\n%v", stage, err)
		}
		namespace = cfg.Runtime.Kubernetes.Namespace
		payload, err := configMapRolloutPayload(bundle, stage)
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range payload.Records {
			inputs[stage] = append(inputs[stage], input{Input: record.Input, SHA256: configMapRolloutSHA256(record.Value), Bytes: len(record.Value)})
		}
		r.note("the %s payload's fixture loads as project %s, config_digest %s over %d consumed inputs", stage, cfg.Project, payload.Digest, len(payload.Records))
	}
	for _, substitution := range derivation.Substitutions {
		r.note("substituted %s: %s, the producer's value sha256 %s", substitution.Key, substitution.Action, cmp.Or(substitution.ProducerSHA256, "(none)"))
	}
	r.note("kept as the producer wrote them: %v; every payload's binding is the producer's (configdigest.ReadBundle reads the fixture at the producer's digests)", derivation.Kept)
	r.report("stage-files", map[string]any{
		"manifest": r.run.manifest(), "producerBundle": r.bundle, "namespace": namespace, "derivation": derivation, "setup": setup, "inputs": inputs,
	})
}

// writeControl is the control act: the stale-digest control of the after case LEGION_E2E_STAGE
// names (writeConfigMapRolloutControl), loaded with the daemon's loader and the run's environment
// at the before payload's digest.
func (r *configMapRolloutLive) writeControl() {
	t := r.t
	control, err := writeConfigMapRolloutControl(r.run, r.stage)
	if err != nil {
		t.Fatalf("the stale-digest control of %s: %v", r.stage, err)
	}
	env, err := configMapRolloutEnvLookup(r.run.daemonEnv())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(control.LegionYAML, env)
	if err != nil {
		t.Fatalf("load the stale-digest control %s: %v", control.LegionYAML, err)
	}
	if got := cfg.Runtime.Kubernetes.Pod.ConfigDigest; got != control.BeforeDigest {
		t.Fatalf("the stale-digest control %s loads at config_digest %s, not the before payload's %s", control.LegionYAML, got, control.BeforeDigest)
	}
	r.note("the stale-digest control of %s: %s, the after case's legion.yaml with line %d alone changed, config_digest %s (the before payload's) where the after case's is %s; it deploys %s",
		r.stage, control.LegionYAML, control.Line, control.BeforeDigest, control.AfterDigest, control.ConfigMaps)
	r.report("control-files", control)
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
	key := r.run.issue()
	token, err := claim.NewToken(project, key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	repo := burstableLiveRepository.String()
	var assignments []record.Assignment
	if err := store.Transact(r.ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{
			Key: key, Repo: repo, DefaultBranch: "master", GitHubRepo: repo, Tree: key, Project: cfg.Project,
			Title: "the ConfigMap rollout proof's issue", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
		}, phase.Implementing); err != nil {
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
//     with no member and no link; GET /api/v1/references with to or from the issue's address,
//     including to with kind=child_of,blocked_by (graphReferences, through
//     DispatchClient.getReferences), GraphReferences of the issue's node with no edge; and
//     GET /api/v1/issues/{key}/coverage (issueCoverageOrReason, through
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
// result. Each project a run deploys has a board and a front of its own (project, whose one issue
// the reads name), on a port of its own, since a board answers one project's boot
// (servedBootCall). A published run deploys its one project afresh for each of its cases, and each
// fresh deployment's daemon finds a fresh board (reset): resets counts them.
type configMapRolloutDispatch struct {
	board    *liveDispatch
	project  string
	mu       sync.Mutex
	answered map[string]int
	resets   int
}

func (d *configMapRolloutDispatch) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	d.mu.Lock()
	board := d.board
	d.mu.Unlock()
	route, answer := d.pluginAnswer(req)
	if route == "" {
		board.ServeHTTP(w, req)
		return
	}
	d.mu.Lock()
	d.answered[route]++
	d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
		board.t.Errorf("write the Dispatch answer to %s: %v", route, err)
	}
}

// reset puts board in the front's place, holding the project's issue in progress, as the board of
// a project Dispatch holds before any daemon of it has written anything.
func (d *configMapRolloutDispatch) reset(board *liveDispatch) {
	board.show(configMapRolloutRun{Project: d.project}.issue(), "in_progress")
	d.mu.Lock()
	defer d.mu.Unlock()
	d.board = board
	d.resets++
}

// resetCount is how many fresh boards the front has been given.
func (d *configMapRolloutDispatch) resetCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.resets
}

// reads is how many requests of each route the front has answered.
func (d *configMapRolloutDispatch) reads() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.answered)
}

// pluginAnswer is the route req reads among configMapRolloutDispatch's, with Dispatch's answer to
// it, or "" for a request the board answers.
func (d *configMapRolloutDispatch) pluginAnswer(req *http.Request) (string, any) {
	if req.Method != http.MethodGet {
		return "", nil
	}
	key := configMapRolloutRun{Project: d.project}.issue()
	path, raw, query := req.URL.Path, req.URL.RawQuery, req.URL.Query()
	issue, ref := "/api/v1/issues/"+key, "dispatch://"+key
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
	case path == "/api/v1/references" &&
		(len(query) == 1 && (slices.Equal(query["to"], []string{ref}) || slices.Equal(query["from"], []string{ref})) ||
			len(query) == 2 && slices.Equal(query["to"], []string{ref}) && slices.Equal(query["kind"], []string{"child_of,blocked_by"})):
		direction := "to"
		if query.Has("from") {
			direction = "from"
		}
		return "GET /api/v1/references?" + direction, map[string]any{"edges": []any{}, "node": map[string]any{
			"kind": "issue", "id": key, "ref": ref, "issue_key": key, "project": d.project,
			"made_by": []any{}, "made_at": nil, "changed_by": []any{}, "changed_at": nil, "parent": nil, "parent_version": nil,
		}}
	case path == issue+"/coverage" && raw == "":
		return "GET /api/v1/issues/{key}/coverage", map[string]any{
			"issue": key, "spec_artifact_id": "", "has_plan": false, "requirements": []any{},
			"gaps": []string{"the spec marks no requirements"},
		}
	}
	return "", nil
}

// standIns serves the run's stand-ins on the services address until the script writes the stop
// file: each project's Dispatch, as liveDispatch answers every whole-daemon proof's boot and
// workflow, holding the project's issue on the board in progress, behind configMapRolloutDispatch,
// at the project's own port; the scripted model every project's operator route names, paneStandin,
// which answers every turn; and GitHub's REST root, served under a certificate of the act's own
// behind a CONNECT proxy that opens a tunnel to api.github.com and github.com alone, which the
// daemon's container reaches through HTTPS_PROXY under that certificate alone
// (configMapRolloutDaemonEnv). It checks the GitHub route through its own proxy before it writes
// the ready file the script waits on. The pods run the worker image's real Oh My Pi plugins, which
// read Dispatch for every model request, at each settled turn and in each capability report;
// liveDispatch, which other proofs share with stub agents that make none of those reads, models
// none of them, so the front answers them as Dispatch answers a session and an issue with nothing
// to show. A request neither a front nor its board models fails this test (the board's default
// arm), so the script's read of this act's --- PASS line is a check that one of them answered
// every Dispatch request the daemons and the pods made; the result names each front's reads
// apart, by project and each route with its count (dispatchPluginReads), from the requests no
// board models (dispatchUnmodeled). The projects are the proof's own and, in a published run on a
// producer's bundle, that bundle's (LEGION_E2E_BUNDLE_PROJECT). While it serves, the script's
// reset-<project> file gives that project's front a fresh board, which the act answers with
// reset-<project>.done: a published run's fresh deployment of its project.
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
	model := &paneStandin{modelStandin: &modelStandin{name: configMapRolloutModelProvider}}
	github, ca := configMapRolloutGitHub(t, githubLog)
	if err := os.WriteFile(r.run.gitHubCA(), ca, 0o644); err != nil {
		t.Fatal(err)
	}
	servers := []*http.Server{
		r.serve(configMapRolloutModelPort, recordedBy(modelLog, true, model)),
		r.serve(configMapRolloutProxyPort, recordedBy(githubLog, false, configMapRolloutProxy(github.Listener.Addr().String()))),
	}
	fronts := map[string]*configMapRolloutDispatch{}
	var served []string
	projects := configMapRolloutProjects
	if named := os.Getenv("LEGION_E2E_BUNDLE_PROJECT"); named != "" && !slices.Contains(projects, named) {
		projects = append(slices.Clone(projects), named)
	}
	for _, project := range projects {
		run := configMapRolloutRun{Host: r.run.Host, Project: project}
		board := newLiveDispatch(t, project)
		board.show(run.issue(), "in_progress")
		fronts[project] = &configMapRolloutDispatch{board: board, project: project, answered: map[string]int{}}
		servers = append(servers, r.serve(run.dispatchPort(), recordedBy(dispatchLog, false, fronts[project])))
		served = append(served, project+" at "+run.url(run.dispatchPort()))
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
	r.note("Dispatch of %s, the model at %s, GitHub's REST root through the CONNECT proxy %s under %s",
		strings.Join(served, " and "), r.run.url(configMapRolloutModelPort), proxy, r.run.gitHubCA())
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
		for project, front := range fronts {
			reset := filepath.Join(dir, "reset-"+project)
			if _, err := os.Stat(reset); err != nil {
				continue
			}
			front.reset(newLiveDispatch(t, project))
			if err := os.Remove(reset); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(reset+".done", []byte("reset\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			r.note("the Dispatch of %s: a fresh board, its issue %s in progress (fresh board %d)", project, configMapRolloutRun{Project: project}.issue(), front.resetCount())
		}
		time.Sleep(time.Second)
	}
	for _, server := range servers {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = server.Shutdown(ctx)
		cancel()
	}
	unmodeled := dispatchLog.answered(http.StatusServiceUnavailable)
	pluginReads := map[string]map[string]int{}
	resets := map[string]int{}
	for project, front := range fronts {
		pluginReads[project] = front.reads()
		resets[project] = front.resetCount()
	}
	missing := githubLog.answered(http.StatusNotFound)
	r.note("Dispatch answered %d requests (the pods' plugin reads the front answered: %v; %d the board does not model: %v; fresh boards %v), the model %d, GitHub and its proxy %d (%d it does not serve: %v)",
		dispatchLog.count(), pluginReads, len(unmodeled), unmodeled, resets, modelLog.count(), githubLog.count(), len(missing), missing)
	r.report("stand-ins", map[string]any{
		"dispatchRequests": dispatchLog.count(), "dispatchPluginReads": pluginReads, "dispatchUnmodeled": unmodeled, "dispatchBoardResets": resets,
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

// configMapRolloutClaim is one claim of that listing, as the proof reads it: its locator, the
// update round it is in (absent when none is open), and who suspended it while it is suspended.
type configMapRolloutClaim struct {
	Token       claim.Token      `json:"token"`
	Issue       string           `json:"issue"`
	Role        claim.Role       `json:"role"`
	Generation  uint64           `json:"generation"`
	State       string           `json:"state"`
	Locator     *runtime.Locator `json:"locator,omitempty"`
	UpdateRound string           `json:"updateRound,omitempty"`
	SuspendedBy string           `json:"suspendedBy,omitempty"`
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

// state reads the daemon's state route with the operator's token, one of the bearers the route
// takes.
func (r *configMapRolloutLive) state(cfg config.Config) (configMapRolloutState, error) {
	var state configMapRolloutState
	token, err := os.ReadFile(cfg.OperatorTokenFile)
	if err != nil {
		return state, err
	}
	request, err := http.NewRequestWithContext(r.ctx, http.MethodGet, cfg.DaemonURL+"/legion/v1/state", nil)
	if err != nil {
		return state, err
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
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
	implementer, err := claim.NewToken(project, r.run.issue(), claim.RoleImplementer)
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

// reading is one reading of what the proof holds the target pods to: the operator's claim listing,
// the state route and the pods of the namespace, or why it could not be read.
func (r *configMapRolloutLive) reading(cfg config.Config, clients kubernetes.Interface) (configMapRolloutClaims, configMapRolloutState, []corev1.Pod, string) {
	listed, err := r.claims(cfg)
	if err != nil {
		return listed, configMapRolloutState{}, nil, "the operator's claim listing: " + err.Error()
	}
	state, err := r.state(cfg)
	if err != nil {
		return listed, state, nil, "the state route: " + err.Error()
	}
	pods, err := clients.CoreV1().Pods(cfg.Runtime.Kubernetes.Namespace).List(r.ctx, metav1.ListOptions{})
	if err != nil {
		return listed, state, nil, "the pods: " + err.Error()
	}
	return listed, state, pods.Items, ""
}

// readyPods is both targets as podsReady holds them, or why not yet.
func (r *configMapRolloutLive) readyPods(cfg config.Config, clients kubernetes.Interface, dyn dynamic.Interface) ([]configMapRolloutReadyPod, string) {
	listed, state, pods, why := r.reading(cfg, clients)
	if why != "" {
		return nil, why
	}
	var ready []configMapRolloutReadyPod
	for _, target := range r.targets(cfg) {
		pod, why := r.readyPod(cfg, dyn, listed, state, pods, target)
		if why != "" {
			return nil, why
		}
		ready = append(ready, pod)
	}
	return ready, ""
}

// readyPod is target's pod as podsReady holds it, or why not yet, from one reading (reading): the
// claim's locator names a pod the API server holds Ready and not terminating, with
// runtimeClassName gvisor, in the Sandbox the locator names; the state route names the
// implementer's same pod, and shows the controller registered.
func (r *configMapRolloutLive) readyPod(cfg config.Config, dyn dynamic.Interface, listed configMapRolloutClaims, state configMapRolloutState,
	pods []corev1.Pod, target configMapRolloutTarget) (configMapRolloutReadyPod, string) {
	at := slices.IndexFunc(listed.Claims, func(c configMapRolloutClaim) bool { return c.Token == target.token })
	if at < 0 {
		return configMapRolloutReadyPod{}, fmt.Sprintf("the daemon holds no claim %s", target.token)
	}
	held := listed.Claims[at]
	if held.Locator == nil || held.Locator.Sandbox == nil || held.Locator.Sandbox.PodUID == "" {
		return configMapRolloutReadyPod{}, fmt.Sprintf("claim %s is %s with no pod in its locator", held.Token, held.State)
	}
	uid := held.Locator.Sandbox.PodUID
	var pod *corev1.Pod
	for i := range pods {
		if string(pods[i].UID) == uid {
			pod = &pods[i]
		}
	}
	switch {
	case pod == nil:
		return configMapRolloutReadyPod{}, fmt.Sprintf("claim %s names pod uid %s, which the API server does not hold", held.Token, uid)
	case pod.DeletionTimestamp != nil:
		return configMapRolloutReadyPod{}, fmt.Sprintf("claim %s's pod %s is terminating", held.Token, pod.Name)
	case !configMapRolloutPodReady(pod):
		return configMapRolloutReadyPod{}, fmt.Sprintf("claim %s's pod %s is %s and not Ready", held.Token, pod.Name, pod.Status.Phase)
	case liveString(pod.Spec.RuntimeClassName) != "gvisor":
		return configMapRolloutReadyPod{}, fmt.Sprintf("claim %s's pod %s runs under %q, not gvisor", held.Token, pod.Name, liveString(pod.Spec.RuntimeClassName))
	}
	namespace := cfg.Runtime.Kubernetes.Namespace
	sandbox, err := dyn.Resource(controllerSweepLiveSandboxes).Namespace(namespace).Get(r.ctx, held.Locator.Sandbox.Name, metav1.GetOptions{})
	if err != nil {
		return configMapRolloutReadyPod{}, fmt.Sprintf("claim %s's Sandbox %s: %v", held.Token, held.Locator.Sandbox.Name, err)
	}
	var shown json.RawMessage
	if target.role == claim.RoleController {
		if len(state.ControllerLocator) == 0 || string(state.ControllerLocator) == "null" {
			return configMapRolloutReadyPod{}, "the state route shows no registered controller yet"
		}
		shown = state.ControllerLocator
	} else {
		worker, ok := state.Issues[r.run.issue()].Workers[target.role]
		var seen struct {
			Locator *runtime.Locator `json:"locator"`
		}
		if !ok || json.Unmarshal(worker.Claim, &seen) != nil || seen.Locator == nil || seen.Locator.Sandbox == nil || seen.Locator.Sandbox.PodUID != uid {
			return configMapRolloutReadyPod{}, fmt.Sprintf("the state route does not show %s's %s in pod uid %s", r.run.issue(), target.role, uid)
		}
		shown = worker.Claim
	}
	started := time.Time{}
	if pod.Status.StartTime != nil {
		started = pod.Status.StartTime.Time
	}
	return configMapRolloutReadyPod{
		Role: target.role, Claim: held.Token, ClaimState: held.State, Generation: held.Generation, Pod: pod.Name, UID: uid,
		StartTime: started, RuntimeClass: liveString(pod.Spec.RuntimeClassName), Sandbox: sandbox.GetName(),
		SandboxUID: string(sandbox.GetUID()), Container: target.container, Locator: *held.Locator, StateRoute: shown,
	}, ""
}

// keptPods is the target pods the result name ("<case>/<check>") kept under `pods`: pods-ready's
// baseline, or the pods a rollout's check left, which the next check of the case starts from.
func (r *configMapRolloutLive) keptPods(name string) []configMapRolloutReadyPod {
	r.t.Helper()
	caseName, check, ok := strings.Cut(name, "/")
	if !ok {
		r.t.Fatalf("the result %q names no <case>/<check>", name)
	}
	path := filepath.Join(r.evidence, "results", caseName, check+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatalf("%s's result: %v; the script runs %s before this check", name, err, check)
	}
	var kept struct {
		Observed struct {
			Pods []configMapRolloutReadyPod `json:"pods"`
		} `json:"observed"`
	}
	if err := json.Unmarshal(raw, &kept); err != nil {
		r.t.Fatalf("decode %s: %v", path, err)
	}
	if len(kept.Observed.Pods) != 2 {
		r.t.Fatalf("%s holds %d pods, want the issue pod and the controller's", path, len(kept.Observed.Pods))
	}
	return kept.Observed.Pods
}

// configMapRolloutOverlays is the overlays role is wired to name in PI_CONFIG_FILES: the pod
// environment's (the operator's and the project's, none where a producer's bundle sets none), the
// role's own role_config_files, and, for an issue role, the files of the arm each experiment that
// reaches it gives every unit under mode on, the memory group's among them
// (config.Config.ExperimentsDeclared). The controller runs in no experiment.
func configMapRolloutOverlays(cfg config.Config, role claim.Role) []string {
	files := slices.DeleteFunc(strings.Split(cfg.Runtime.Kubernetes.Pod.Env["PI_CONFIG_FILES"], ":"), func(file string) bool { return file == "" })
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
// container log, and holds every receipt of that role in that pod to the stage's data as the
// project's own bundle carries it (configdigest.ReadBundle): the receipt names the pod's uid and
// its role, and its sha256 and its bytes are the input's. A receipt that names another pod, another
// role or other bytes fails at once, since waiting changes none of them. Each start's
// PI_CONFIG_FILES must name every overlay the configuration wires to that role
// (configMapRolloutOverlays). Then it waits for a Messages request at the scripted model naming the
// model the stage's operator route serves and selects (configMapRolloutRun.model).
func (r *configMapRolloutLive) startupReceipts() {
	t := r.t
	cfg := r.config()
	pods := r.keptPods(r.from)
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
	var wrong bool
	for {
		if observed, why, wrong = r.receipts(cfg, clients, pods, payload.Records); why == "" {
			break
		}
		if wrong {
			t.Fatal(why)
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
	if r.bundle != "" {
		// The producer's operator route names its own provider and models, which the run does not
		// serve: no Messages request reaches the scripted model under a model the run can name.
		r.note("the producer's operator route names its own provider, which the run does not serve, so no model is required here")
		r.report("startup-receipts", map[string]any{
			"pods": observed, "model": map[string]any{"required": false, "why": "the producer's operator route names its own provider"},
		})
		return
	}
	var models map[string]int
	var turns int
	last = ""
	for {
		if models, turns, why = r.modelReached(r.run.model(r.stage)); why == "" {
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
	selected := configMapRolloutModelProvider + "/" + r.run.model(r.stage)
	r.note("the scripted model answered %d Messages requests naming %s, the model the operator route selects (%s); requests by model %v",
		turns, r.run.model(r.stage), selected, models)
	r.report("startup-receipts", map[string]any{
		"pods": observed, "model": map[string]any{"selected": selected, "messagesRequests": turns, "byModel": models},
	})
}

// receipts is each target pod's receipts as startupReceipts holds them, or why not: wrong is true
// where a receipt shows other bytes than the stage's, or a start's PI_CONFIG_FILES lacks an
// overlay wired to its role, which no wait changes for that pod, and false where a receipt is not
// printed yet. A receipt that names another pod's uid fails the act: the setup hook printed what
// its own role's environment holds.
func (r *configMapRolloutLive) receipts(cfg config.Config, clients kubernetes.Interface, pods []configMapRolloutReadyPod,
	want []configdigest.Record) ([]configMapRolloutReceipts, string, bool) {
	t := r.t
	namespace := cfg.Runtime.Kubernetes.Namespace
	var observed []configMapRolloutReceipts
	for _, pod := range pods {
		log, err := clients.CoreV1().Pods(namespace).GetLogs(pod.Pod, &corev1.PodLogOptions{Container: pod.Container}).DoRaw(r.ctx)
		if err != nil {
			return nil, fmt.Sprintf("the log of pod %s's %s container: %v", pod.Pod, pod.Container, err), false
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
				// On a producer's bundle the hook prints hashes alone (configMapRolloutHashSetupScript).
				if receipt.SHA256 != read.SHA256 || (r.bundle == "" && !bytes.Equal(receipt.Bytes, record.Value)) {
					return observed, fmt.Sprintf("%s in pod %s read %s at generation %s as sha256 %s (%d bytes); the stage holds %s/%s key %s there as sha256 %s (%d bytes)",
						pod.Role, pod.Pod, record.Destination, receipt.Generation, receipt.SHA256, len(receipt.Bytes),
						record.Namespace, record.ConfigMap, record.Key, read.SHA256, read.Bytes), true
				}
				read.Generations = append(read.Generations, receipt.Generation)
			}
			if len(read.Generations) == 0 {
				return observed, fmt.Sprintf("%s in pod %s has printed no receipt of %s", pod.Role, pod.Pod, record.Destination), false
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
					return observed, fmt.Sprintf("%s in pod %s started at generation %s with PI_CONFIG_FILES %q, which names no %s, an overlay the configuration wires to it",
						pod.Role, pod.Pod, receipt.Generation, strings.Join(receipt.Files, ":"), overlay), true
				}
			}
			held.PIConfigFiles = receipt.Files
		}
		if held.PIConfigFiles == nil {
			return observed, fmt.Sprintf("%s in pod %s has printed no PI_CONFIG_FILES receipt", pod.Role, pod.Pod), false
		}
		observed = append(observed, held)
	}
	return observed, "", false
}

// modelReached reads the model stand-in's record: the Messages requests by the model each named,
// the count of those naming model, and why not yet where none does. Each project's stage's model is
// its own (configMapRolloutRun.model), so a request naming it came from a role that read that
// stage's operator route.
func (r *configMapRolloutLive) modelReached(model string) (map[string]int, int, string) {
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
			if request.Model == model {
				turns++
			}
		}
	}
	if turns == 0 {
		return models, 0, fmt.Sprintf("no Messages request at the scripted model names %s yet (Messages requests by model: %v)", model, models)
	}
	return models, turns, ""
}

// configMapRolloutSample is one read of a window the proof holds pods through: the pass witness's
// count, and each target pod's uid and its claim's state then.
type configMapRolloutSample struct {
	At     time.Time         `json:"at"`
	Reads  int64             `json:"podReplacementsReads"`
	Pods   map[string]string `json:"podUids"`
	Claims map[string]string `json:"claimStates"`
}

// passWitness opens the project's store and answers a read of the pass witness
// (configMapRolloutPassWitness), with the close of the store.
func (r *configMapRolloutLive) passWitness() (func() int64, func()) {
	t := r.t
	st, err := store.Open(r.ctx, r.run.StoreDSN)
	if err != nil {
		t.Fatalf("open the daemon's store: %v", err)
	}
	return func() int64 {
		var n int64
		if err := st.Pool().QueryRow(r.ctx, configMapRolloutPassWitness).Scan(&n); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				t.Fatal("the daemon's store has no pod_replacements table to witness its passes by")
			}
			t.Fatalf("read the pass witness: %v", err)
		}
		return n
	}, st.Close
}

// steady holds both baseline pods through at least two of the daemon's own update passes: every 15
// seconds, up to 6 minutes, it reads the pass witness (configMapRolloutPassWitness) and holds each
// pod to its baseline (the same name and uid, not terminating, Ready, and its claim's locator naming
// that uid), until the witness has risen by two or more. Elapsed time alone proves no pass: the
// daemon's sweep runs once a minute, and the witness counts the passes it actually made.
func (r *configMapRolloutLive) steady() {
	t := r.t
	cfg := r.config()
	pods := r.keptPods(r.from)
	clients, _ := r.kube(cfg)
	reads, closeStore := r.passWitness()
	defer closeStore()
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

// ---- the rollout cases ---------------------------------------------------------------------------

// configMapRolloutRepointLine is the line supervise's Machine.repoint (internal/supervise/
// repoint.go) writes, with the claim and the observation's detail, where the runtime observed a
// claim's process alive at an address a process launched now is not handed (runtime.StaleAddress)
// and the supervisor relaunches the claim. A controller pod built under another config_digest is
// observed so (the sandbox runtime's movedConfigDigest, read in observe.go's evaluate), and the
// detail names the pod, the moved key, the digest the pod was built under and the one the daemon
// holds (configMapRolloutDigestKey).
const configMapRolloutRepointLine = "supervise: the process is alive at a stale address; replacing it with one at the current address"

// configMapRolloutDigestKey is the key a moved config_digest is named under in an observation's
// detail: the sandbox runtime's configDigestKey, as movedAddress.String names it, `<key> <held>,
// now <want>`.
const configMapRolloutDigestKey = "runtime.kubernetes.pod.config_digest"

// configMapRolloutLaunchLines are the lines a launch of a claim's process writes: supervise's
// launch ("supervise: launched", Machine's launch in internal/supervise/machine.go) and the start
// of a role's process in its issue pod (internal/supervise/podstart.go's podStartedLine).
var configMapRolloutLaunchLines = []string{"supervise: launched", "supervise: started a role's process in its issue pod"}

// configMapRolloutRolloutBound is how long a rollout's check waits for every assertion it requires.
// It is twice the sum of the baseline run's own steps (e2e run 48500532378): the daemon's boot to
// /readyz (21 s), the first update pass, which the sweep makes once a minute (60 s), the round's
// bound, pod_update_grace_minutes (60 s), the pass that replaces the pod past it (60 s), a pod's
// start to its role's registration under gVisor (the baseline's Sandbox to a registered
// implementer took 22 s; 60 s), and the role's first Messages request (the baseline's came within
// a second of the controller's registration; 30 s): 291 s, so 10 minutes. The controller's relaunch
// comes at the boot's first observation of its claim, well inside the issue pod's.
const configMapRolloutRolloutBound = 10 * time.Minute

// The assertions a rollout's check reads (readRollout), each named as its result names it.
const (
	configMapRolloutNewIssuePod       = "new-issue-pod"
	configMapRolloutNewControllerPod  = "new-controller-pod"
	configMapRolloutClaimLocators     = "claim-locators"
	configMapRolloutIssueRound        = "issue-round"
	configMapRolloutControllerRepoint = "controller-repoint"
	configMapRolloutReceiptsHeld      = "receipts"
	configMapRolloutModelHeld         = "model"
)

var (
	// configMapRolloutAfterAssertions are the after check's: a new issue pod and a new controller pod,
	// each Ready under gVisor, the claims' locators naming them, the issue pod's update round opened
	// over config_digest alone, the controller's relaunch naming the digest key, each new pod's
	// receipts of the stage's bytes, and Oh My Pi reaching the model the stage's route selects.
	configMapRolloutAfterAssertions = []string{configMapRolloutNewIssuePod, configMapRolloutNewControllerPod, configMapRolloutClaimLocators,
		configMapRolloutIssueRound, configMapRolloutControllerRepoint, configMapRolloutReceiptsHeld, configMapRolloutModelHeld}
	// configMapRolloutHoldAssertions are the hold check's, once the claims are resumed: the two new
	// pods, the locators naming them and their receipts of the hold stage's bytes. The controller's
	// claim is suspended when the daemon restarts, so no observation repoints it: its resume's launch
	// replaces its pod (the sandbox runtime's relaunch, configDigestDrift).
	configMapRolloutHoldAssertions = []string{configMapRolloutNewIssuePod, configMapRolloutNewControllerPod, configMapRolloutClaimLocators,
		configMapRolloutReceiptsHeld}
	// configMapRolloutValueAssertions are the UID and new-value assertions the approved negative
	// control holds a mutant to: its daemon must fail each.
	configMapRolloutValueAssertions = []string{configMapRolloutNewIssuePod, configMapRolloutNewControllerPod, configMapRolloutReceiptsHeld}
)

// configMapRolloutAssertion is one assertion of a rollout as its result keeps it: its name, whether
// it held at the check's last reading, and what that reading observed.
type configMapRolloutAssertion struct {
	Name     string `json:"name"`
	Held     bool   `json:"held"`
	Observed any    `json:"observed"`
}

// configMapRolloutReconciling is the daemon's own evidence that it ran and reconciled over a
// check's window: the update passes the pass witness counted, its /readyz answer, the controller's
// registration on its state route, both target claims holding a pod in their locators, and its last
// pod update sweep having run. Healthy is all of them, with two passes or more.
type configMapRolloutReconciling struct {
	Witness              string `json:"witness"`
	ReadsAtStart         int64  `json:"readsAtStart"`
	Passes               int64  `json:"passes"`
	Readyz               string `json:"readyz"`
	ControllerRegistered bool   `json:"controllerRegistered"`
	ClaimsLocated        bool   `json:"claimsLocated"`
	Swept                bool   `json:"swept"`
	Healthy              bool   `json:"healthy"`
}

// configMapRolloutRollout is a rollout check's result: the pods it began from (the result from
// names) under the digest of fromStage, the stage's digest and model, the assertions it required
// and the UID and new-value ones among every assertion, each assertion as its last reading found
// it, the required ones that did not hold, its verdict (passed or assertions-failed), how long it
// took, the new pods where both stand, and the daemon's reconciliation over its window.
type configMapRolloutRollout struct {
	From            string                      `json:"from"`
	FromStage       string                      `json:"fromStage"`
	FromPods        map[string]string           `json:"fromPods"`
	FromDigest      string                      `json:"fromDigest"`
	Digest          string                      `json:"digest"`
	Model           string                      `json:"model"`
	DaemonLog       string                      `json:"daemonLog"`
	Bound           string                      `json:"bound"`
	Required        []string                    `json:"required"`
	ValueAssertions []string                    `json:"valueAssertions"`
	Assertions      []configMapRolloutAssertion `json:"assertions"`
	Failed          []string                    `json:"failed"`
	Verdict         string                      `json:"verdict"`
	Took            string                      `json:"took"`
	Pods            []configMapRolloutReadyPod  `json:"pods,omitempty"`
	Reconciling     configMapRolloutReconciling `json:"reconciling"`
}

// daemonLines is every line of the daemon's log (LEGION_E2E_DAEMON_LOG, which the script follows
// from the daemon's container into the evidence) that is a JSON object, as the daemon's slog
// handler writes each; a line still being written is read at the next call.
func (r *configMapRolloutLive) daemonLines() []map[string]any {
	r.t.Helper()
	if r.daemonLog == "" {
		r.t.Fatal("LEGION_E2E_DAEMON_LOG is unset; scripts/e2e/configmap-rollout-kind.sh names the log of the daemon that runs")
	}
	raw, err := os.ReadFile(r.daemonLog)
	if err != nil {
		r.t.Fatalf("the daemon's log: %v", err)
	}
	var lines []map[string]any
	for _, line := range strings.Split(string(raw), "\n") {
		var entry map[string]any
		if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &entry) == nil {
			lines = append(lines, entry)
		}
	}
	return lines
}

// configMapRolloutLogString is the string attribute key of a log line, "" where it has none.
func configMapRolloutLogString(entry map[string]any, key string) string {
	value, _ := entry[key].(string)
	return value
}

// configMapRolloutLogKinds is the kinds attribute of a round's line (runtime.DriftReasons.Kinds),
// each kind's word.
func configMapRolloutLogKinds(entry map[string]any) []string {
	listed, _ := entry["kinds"].([]any)
	kinds := []string{}
	for _, kind := range listed {
		if word, ok := kind.(string); ok {
			kinds = append(kinds, word)
		}
	}
	return kinds
}

// issueRound is the issue-round assertion: the daemon's log holds the line the sweep writes where
// it opens an update round (podupdate.go's roundOpensLine, written by reconcileIssuePodUpdate) for
// the project's issue over the pod fromUID, with its reasons' kinds (runtime.DriftReasons.Kinds)
// config_digest alone (runtime.DriftConfigDigest). It observes every such line of the issue and
// every other line naming that pod's round (supervise.PodRound), the replacement's among them.
func (r *configMapRolloutLive) issueRound(lines []map[string]any, fromUID string) configMapRolloutAssertion {
	round := supervise.PodRound(fromUID)
	opened, after := []map[string]any{}, []map[string]any{}
	held := false
	for _, entry := range lines {
		msg := configMapRolloutLogString(entry, "msg")
		switch {
		case msg == roundOpensLine && configMapRolloutLogString(entry, "issue") == r.run.issue():
			opened = append(opened, map[string]any{"time": entry["time"], "round": entry["round"], "pod": entry["pod"], "kinds": entry["kinds"], "reasons": entry["reasons"]})
			if configMapRolloutLogString(entry, "pod") == fromUID && slices.Equal(configMapRolloutLogKinds(entry), []string{string(runtime.DriftConfigDigest)}) {
				held = true
			}
		case configMapRolloutLogString(entry, "round") == round:
			after = append(after, map[string]any{"time": entry["time"], "msg": msg, "atTheBound": entry["atTheBound"]})
		}
	}
	return configMapRolloutAssertion{Name: configMapRolloutIssueRound, Held: held, Observed: map[string]any{
		"line": roundOpensLine, "writtenBy": "internal/daemon/podupdate.go reconcileIssuePodUpdate", "round": round,
		"wantKinds": []string{string(runtime.DriftConfigDigest)}, "opened": opened, "roundLines": after,
	}}
}

// controllerRepoint is the controller-repoint assertion: the daemon's log holds the line
// supervise's Machine.repoint writes for the controller's claim (configMapRolloutRepointLine),
// whose detail names the pod fromUID and the config_digest key moved from the from stage's digest
// to the stage's (configMapRolloutDigestKey).
func (r *configMapRolloutLive) controllerRepoint(lines []map[string]any, token claim.Token, fromUID, fromDigest, digest string) configMapRolloutAssertion {
	want := configMapRolloutDigestKey + " " + fromDigest + ", now " + digest
	seen := []map[string]any{}
	held := false
	for _, entry := range lines {
		if configMapRolloutLogString(entry, "msg") != configMapRolloutRepointLine || configMapRolloutLogString(entry, "claim") != string(token) {
			continue
		}
		detail := configMapRolloutLogString(entry, "detail")
		seen = append(seen, map[string]any{"time": entry["time"], "incarnation": entry["incarnation"], "detail": detail})
		if strings.Contains(detail, "(uid "+fromUID+")") && strings.Contains(detail, want) {
			held = true
		}
	}
	return configMapRolloutAssertion{Name: configMapRolloutControllerRepoint, Held: held, Observed: map[string]any{
		"line": configMapRolloutRepointLine, "writtenBy": "internal/supervise/repoint.go Machine.repoint", "claim": token,
		"wantDetail": want, "lines": seen,
	}}
}

// readRollout is one reading of every assertion of a rollout (configMapRolloutAfterAssertions):
// for each target, its claim's locator names a pod other than the one from holds for its role,
// Ready under gVisor with the state route agreeing (readyPod); the locators name both; the
// receipts of the pods the locators name now show the stage's bytes of every consumed input
// (receipts, payload); the daemon's log holds the issue's round over config_digest alone and the
// controller's relaunch naming the digest key moved from fromDigest; and a Messages request names
// the model the stage's route selects. It answers the assertions and, where both pods are new, the
// pods.
func (r *configMapRolloutLive) readRollout(cfg config.Config, clients kubernetes.Interface, dyn dynamic.Interface,
	from map[claim.Role]configMapRolloutReadyPod, payload configdigest.Payload, fromDigest string) ([]configMapRolloutAssertion, []configMapRolloutReadyPod) {
	var assertions []configMapRolloutAssertion
	listed, state, pods, why := r.reading(cfg, clients)
	var current []configMapRolloutReadyPod
	fresh := 0
	locators := map[string]any{}
	for _, target := range r.targets(cfg) {
		was := from[target.role]
		observed := map[string]any{"fromPod": was.Pod, "fromUid": was.UID}
		held := false
		if why != "" {
			observed["why"] = why
		} else if pod, podWhy := r.readyPod(cfg, dyn, listed, state, pods, target); podWhy != "" {
			observed["why"] = podWhy
		} else {
			current = append(current, pod)
			observed["pod"], observed["uid"], observed["runtimeClass"], observed["generation"] = pod.Pod, pod.UID, pod.RuntimeClass, pod.Generation
			if pod.UID == was.UID {
				observed["why"] = "the claim's locator names the pod the case began from, Ready"
			} else {
				held = true
				fresh++
			}
		}
		name := configMapRolloutNewIssuePod
		if target.role == claim.RoleController {
			name = configMapRolloutNewControllerPod
		}
		assertions = append(assertions, configMapRolloutAssertion{Name: name, Held: held, Observed: observed})
		for _, c := range listed.Claims {
			if c.Token == target.token {
				locators[string(target.role)] = map[string]any{"claim": c.Token, "state": c.State, "generation": c.Generation,
					"locator": c.Locator, "updateRound": c.UpdateRound}
			}
		}
	}
	assertions = append(assertions, configMapRolloutAssertion{Name: configMapRolloutClaimLocators, Held: fresh == 2, Observed: locators})
	receipts := configMapRolloutAssertion{Name: configMapRolloutReceiptsHeld, Observed: map[string]any{"why": "the target pods do not both stand Ready to be read"}}
	if len(current) == 2 {
		read, why, _ := r.receipts(cfg, clients, current, payload.Records)
		receipts.Held, receipts.Observed = why == "", map[string]any{"pods": read, "why": why}
	}
	assertions = append(assertions, receipts)
	lines := r.daemonLines()
	assertions = append(assertions, r.issueRound(lines, from[claim.RoleImplementer].UID))
	assertions = append(assertions, r.controllerRepoint(lines, from[claim.RoleController].Claim, from[claim.RoleController].UID, fromDigest, payload.Digest))
	if r.bundle == "" {
		// A producer's operator route names its own provider, which the run does not serve.
		models, turns, modelWhy := r.modelReached(r.run.model(r.stage))
		assertions = append(assertions, configMapRolloutAssertion{Name: configMapRolloutModelHeld, Held: modelWhy == "", Observed: map[string]any{
			"model": configMapRolloutModelProvider + "/" + r.run.model(r.stage), "messagesRequests": turns, "byModel": models, "why": modelWhy,
		}})
	}
	if fresh < 2 {
		return assertions, nil
	}
	return assertions, current
}

// readyz is the daemon's /readyz answer: its status and its body.
func (r *configMapRolloutLive) readyz(cfg config.Config) string {
	request, err := http.NewRequestWithContext(r.ctx, http.MethodGet, cfg.DaemonURL+"/readyz", nil)
	if err != nil {
		return err.Error()
	}
	response, err := configMapRolloutHTTP.Do(request)
	if err != nil {
		return err.Error()
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 300))
	return fmt.Sprintf("%d %s", response.StatusCode, strings.TrimSpace(string(body)))
}

// reconciling is the daemon's evidence of reconciling (configMapRolloutReconciling) over a window
// whose pass witness read start at its start and now at its end.
func (r *configMapRolloutLive) reconciling(cfg config.Config, start, now int64) configMapRolloutReconciling {
	seen := configMapRolloutReconciling{Witness: "pg_stat_user_tables reads of public.pod_replacements, which each update pass makes once",
		ReadsAtStart: start, Passes: now - start, Readyz: r.readyz(cfg)}
	if listed, err := r.claims(cfg); err == nil {
		seen.Swept = listed.PodUpdateRounds.Swept
		located := 0
		for _, target := range r.targets(cfg) {
			for _, c := range listed.Claims {
				if c.Token == target.token && c.Locator != nil && c.Locator.Sandbox != nil && c.Locator.Sandbox.PodUID != "" {
					located++
				}
			}
		}
		seen.ClaimsLocated = located == 2
	}
	if state, err := r.state(cfg); err == nil {
		seen.ControllerRegistered = len(state.ControllerLocator) > 0 && string(state.ControllerLocator) != "null"
	}
	seen.Healthy = seen.Passes >= 2 && strings.HasPrefix(seen.Readyz, "200 ") && seen.ControllerRegistered && seen.ClaimsLocated && seen.Swept
	return seen
}

// awaitRollout reads the rollout of the stage over the pods the result r.from kept, built under
// r.fromStage, every 10 seconds (readRollout) until every assertion of required holds, or until
// the bound has passed, and answers the last reading as the check's result, with the daemon's
// reconciliation over the window. The bound is configMapRolloutRolloutBound, which counts a round's
// grace (pod_update_grace_minutes) as one minute, the proof's own stages' grace, and longer by
// twice the rest of a grace the configuration sets above a minute, as a producer's bundle may. On a
// producer's bundle the model assertion is neither read nor required: its operator route names its
// own provider, which the run does not serve. It fails the act only where something the check needs
// cannot be read: an assertion that does not hold is the result's to name.
func (r *configMapRolloutLive) awaitRollout(cfg config.Config, required []string) configMapRolloutRollout {
	t := r.t
	bound := configMapRolloutRolloutBound + 2*max(0, cfg.PodUpdateGrace-time.Minute)
	model := configMapRolloutModelProvider + "/" + r.run.model(r.stage)
	if r.bundle != "" {
		required = slices.DeleteFunc(slices.Clone(required), func(name string) bool { return name == configMapRolloutModelHeld })
		model = "the producer's operator route's, which the run does not serve"
	}
	result := configMapRolloutRollout{From: r.from, FromStage: r.fromStage, FromPods: map[string]string{},
		Model: model, DaemonLog: r.daemonLog, Bound: bound.String(),
		Required: required, ValueAssertions: configMapRolloutValueAssertions}
	from := map[claim.Role]configMapRolloutReadyPod{}
	for _, pod := range r.keptPods(r.from) {
		from[pod.Role] = pod
		result.FromPods[string(pod.Role)] = pod.UID
	}
	bundle, err := configdigest.ReadBundle(r.run.manifest())
	if err != nil {
		t.Fatalf("the run's own bundle: %v", err)
	}
	payload, err := configMapRolloutPayload(bundle, r.stage)
	if err != nil {
		t.Fatal(err)
	}
	fromPayload, err := configMapRolloutPayload(bundle, r.fromStage)
	if err != nil {
		t.Fatal(err)
	}
	result.Digest, result.FromDigest = payload.Digest, fromPayload.Digest
	r.note("the rollout of stage %s (config_digest %s, model %s) over the pods %v of %s, built under stage %s (config_digest %s), within %s",
		r.stage, payload.Digest, result.Model, result.FromPods, r.from, r.fromStage, fromPayload.Digest, result.Bound)
	clients, dyn := r.kube(cfg)
	reads, closeStore := r.passWitness()
	defer closeStore()
	start, began := reads(), time.Now()
	deadline := began.Add(bound)
	last := ""
	for {
		assertions, pods := r.readRollout(cfg, clients, dyn, from, payload, fromPayload.Digest)
		failed := []string{}
		for _, assertion := range assertions {
			if slices.Contains(required, assertion.Name) && !assertion.Held {
				failed = append(failed, assertion.Name)
			}
		}
		result.Assertions, result.Failed, result.Pods = assertions, failed, pods
		if len(failed) == 0 {
			result.Verdict = "passed"
			break
		}
		if time.Now().After(deadline) {
			result.Verdict = "assertions-failed"
			break
		}
		if waiting := strings.Join(failed, ", "); waiting != last {
			r.note("%s: waiting on %s", time.Now().UTC().Format(time.TimeOnly), waiting)
			last = waiting
		}
		time.Sleep(10 * time.Second)
	}
	result.Took = time.Since(began).Round(time.Second).String()
	result.Reconciling = r.reconciling(cfg, start, reads())
	for _, assertion := range result.Assertions {
		verdict := "held"
		if !assertion.Held {
			verdict = "did not hold"
		}
		if !slices.Contains(required, assertion.Name) {
			verdict += " (not required here)"
		}
		observed, _ := json.Marshal(assertion.Observed)
		r.note("%s %s: %.900s", assertion.Name, verdict, observed)
	}
	r.note("the daemon over the check's %s: %d update passes, /readyz %q, controller registered %t, both claims located %t, swept %t",
		result.Took, result.Reconciling.Passes, result.Reconciling.Readyz, result.Reconciling.ControllerRegistered,
		result.Reconciling.ClaimsLocated, result.Reconciling.Swept)
	return result
}

// after is case 2's check, and the mutant's and the restored daemon's: with the stage's
// ConfigMaps applied and a new daemon started on its legion.yaml, as a Recreate deployment does,
// the daemon's own reconciliation replaces the issue pod and the controller's pod the case began
// from (configMapRolloutAfterAssertions), within configMapRolloutRolloutBound. The result is kept
// before the act fails, so a run whose assertions did not hold still names each one and what it
// observed, beside the daemon's reconciliation over the window: the evidence the script reads a
// mutant's run by.
func (r *configMapRolloutLive) after() {
	cfg := r.config()
	result := r.awaitRollout(cfg, configMapRolloutAfterAssertions)
	r.report("after", result)
	if result.Verdict != "passed" {
		r.t.Fatalf("within %s, the rollout of stage %s over the pods of %s did not hold %v", result.Bound, r.stage, r.from, result.Failed)
	}
}

// relaunches is every line of the daemon's log that records an update round's opening
// (roundOpensLine), a repoint (configMapRolloutRepointLine) or a launch of a claim's process
// (configMapRolloutLaunchLines).
func (r *configMapRolloutLive) relaunches() []map[string]any {
	found := []map[string]any{}
	for _, entry := range r.daemonLines() {
		if msg := configMapRolloutLogString(entry, "msg"); msg == roundOpensLine || msg == configMapRolloutRepointLine || slices.Contains(configMapRolloutLaunchLines, msg) {
			found = append(found, map[string]any{"time": entry["time"], "msg": msg, "claim": entry["claim"], "issue": entry["issue"], "detail": entry["detail"]})
		}
	}
	return found
}

// repeat is case 3's check: a new daemon on the unchanged stage replaces nothing. Every 15
// seconds it holds both pods the result r.from kept to that result (holdBaseline: the same name
// and uid, Ready, not terminating, and the claim's locator naming that uid) and each claim to the
// generation it ran there, and the daemon's log (daemonLines) to no round, repoint or launch
// (relaunches), until the pass witness has risen by two or more and two of the daemon's probe
// intervals (probe_interval_seconds, how often it observes every recorded process, the controller's
// among them) have passed; then its last sweep holds no issue in a round and no claim records one.
func (r *configMapRolloutLive) repeat() {
	t := r.t
	cfg := r.config()
	pods := r.keptPods(r.from)
	clients, _ := r.kube(cfg)
	reads, closeStore := r.passWitness()
	defer closeStore()
	start, began := reads(), time.Now()
	window := 2 * cfg.ProbeInterval
	deadline := began.Add(8 * time.Minute)
	r.note("the pods %s and %s of %s, through two update passes and %s (twice probe_interval_seconds); the pass witness stands at %d",
		pods[0].UID, pods[1].UID, r.from, window, start)
	var samples []configMapRolloutSample
	var listed configMapRolloutClaims
	for {
		time.Sleep(15 * time.Second)
		sample := configMapRolloutSample{At: time.Now().UTC(), Reads: reads(), Pods: map[string]string{}, Claims: map[string]string{}}
		listed = r.holdBaseline(cfg, clients, pods, sample)
		for _, pod := range pods {
			for _, c := range listed.Claims {
				if c.Token == pod.Claim && c.Generation != pod.Generation {
					t.Fatalf("claim %s runs generation %d, where %s kept generation %d: the daemon launched it again", c.Token, c.Generation, r.from, pod.Generation)
				}
			}
		}
		if found := r.relaunches(); len(found) > 0 {
			t.Fatalf("the daemon on the unchanged stage recorded a round, a repoint or a launch: %v", found)
		}
		samples = append(samples, sample)
		r.note("%s: %d passes since the window opened; pods %v unchanged, claims %v", sample.At.Format(time.TimeOnly), sample.Reads-start, sample.Pods, sample.Claims)
		if sample.Reads-start >= 2 && time.Since(began) >= window {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon made %d update passes in 8 minutes, where its sweep makes one a minute", sample.Reads-start)
		}
	}
	if !listed.PodUpdateRounds.Swept || len(listed.PodUpdateRounds.InRound) > 0 {
		t.Fatalf("the daemon's last pod update sweep: swept %t, issues in a round %v; want a sweep with none", listed.PodUpdateRounds.Swept, listed.PodUpdateRounds.InRound)
	}
	for _, c := range listed.Claims {
		if c.UpdateRound != "" {
			t.Fatalf("claim %s records the update round %s", c.Token, c.UpdateRound)
		}
	}
	passes := samples[len(samples)-1].Reads - start
	r.note("%d update passes and %s on the unchanged stage replaced, relaunched and repointed nothing, and opened no round", passes, time.Since(began).Round(time.Second))
	r.report("repeat", map[string]any{
		"from": r.from, "pods": pods, "witness": "pg_stat_user_tables reads of public.pod_replacements, which each update pass makes once",
		"readsAtStart": start, "passes": passes, "window": window.String(), "probeInterval": cfg.ProbeInterval.String(),
		"samples": samples, "daemonLog": r.daemonLog, "relaunches": []any{},
		"forbiddenLines":  append([]string{roundOpensLine, configMapRolloutRepointLine}, configMapRolloutLaunchLines...),
		"podUpdateRounds": map[string]any{"swept": listed.PodUpdateRounds.Swept, "inRound": listed.PodUpdateRounds.InRound},
	})
}

// operatorPost posts to the daemon's operator route path with the operator's token, as `legion
// claims` does, and answers its status and body.
func (r *configMapRolloutLive) operatorPost(cfg config.Config, path string) (int, string, error) {
	token, err := os.ReadFile(cfg.OperatorTokenFile)
	if err != nil {
		return 0, "", err
	}
	request, err := http.NewRequestWithContext(r.ctx, http.MethodPost, cfg.DaemonURL+path, nil)
	if err != nil {
		return 0, "", err
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	response, err := configMapRolloutOperatorHTTP.Do(request)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, string(body), err
}

// operate posts the operator's request (suspend or resume) of each pod's claim
// (internal/api's `POST /legion/v1/operator/claims/{token}/<request>`) and fails the act unless the
// daemon took each: 200, or 202 for a request it holds for the agent's turn or a start under way.
func (r *configMapRolloutLive) operate(cfg config.Config, request string, pods []configMapRolloutReadyPod) map[string]string {
	answered := map[string]string{}
	for _, pod := range pods {
		path := "/legion/v1/operator/claims/" + url.PathEscape(string(pod.Claim)) + "/" + request
		status, body, err := r.operatorPost(cfg, path)
		if err != nil {
			r.t.Fatalf("POST %s: %v", path, err)
		}
		if status != http.StatusOK && status != http.StatusAccepted {
			r.t.Fatalf("POST %s answered %d: %.400s", path, status, body)
		}
		answered[string(pod.Role)] = fmt.Sprintf("POST %s %d", path, status)
		r.note("POST %s answered %d", path, status)
	}
	return answered
}

// configMapRolloutSuspendedWhy is why not every claim of pods stands suspended by the operator in
// listed, "" once each does.
func configMapRolloutSuspendedWhy(listed configMapRolloutClaims, pods []configMapRolloutReadyPod) string {
	for _, pod := range pods {
		at := slices.IndexFunc(listed.Claims, func(c configMapRolloutClaim) bool { return c.Token == pod.Claim })
		switch {
		case at < 0:
			return fmt.Sprintf("the daemon holds no claim %s", pod.Claim)
		case listed.Claims[at].State != string(supervise.StateSuspended) || listed.Claims[at].SuspendedBy != string(supervise.SuspendedByOperator):
			return fmt.Sprintf("claim %s is %s, suspended by %q", pod.Claim, listed.Claims[at].State, listed.Claims[at].SuspendedBy)
		}
	}
	return ""
}

// holdPods fails unless each pod of pods is the pod of its name the API server holds, at its uid
// and not terminating, and writes each uid and its claim's state into sample. It reads no
// readiness and no locator: a suspended claim records no process.
func (r *configMapRolloutLive) holdPods(cfg config.Config, clients kubernetes.Interface, pods []configMapRolloutReadyPod, sample configMapRolloutSample) configMapRolloutClaims {
	t := r.t
	listed, err := r.claims(cfg)
	if err != nil {
		t.Fatalf("the operator's claim listing: %v", err)
	}
	for _, pod := range pods {
		held, err := clients.CoreV1().Pods(cfg.Runtime.Kubernetes.Namespace).Get(r.ctx, pod.Pod, metav1.GetOptions{})
		switch {
		case err != nil:
			t.Fatalf("%s's pod %s (uid %s): %v", pod.Role, pod.Pod, pod.UID, err)
		case string(held.UID) != pod.UID:
			t.Fatalf("%s's pod %s was replaced while its claim was held: uid %s, the held pod's %s", pod.Role, pod.Pod, held.UID, pod.UID)
		case held.DeletionTimestamp != nil:
			t.Fatalf("%s's pod %s (uid %s) is terminating while its claim is held", pod.Role, pod.Pod, pod.UID)
		}
		sample.Pods[string(pod.Role)] = pod.UID
		for _, c := range listed.Claims {
			if c.Token == pod.Claim {
				sample.Claims[string(pod.Role)] = c.State
			}
		}
	}
	return listed
}

// holdSuspend is the first half of case 4's hold: before the hold stage is deployed, the operator
// suspends both claims of the pods the result r.from kept, through the routes the daemon serves
// (operate), and it waits, up to 5 minutes, for both to stand suspended by the operator, with both
// pods unchanged. It keeps those pods as its own, for hold to start from.
func (r *configMapRolloutLive) holdSuspend() {
	t := r.t
	cfg := r.config()
	pods := r.keptPods(r.from)
	clients, _ := r.kube(cfg)
	answered := r.operate(cfg, "suspend", pods)
	deadline := time.Now().Add(5 * time.Minute)
	sample := configMapRolloutSample{Pods: map[string]string{}, Claims: map[string]string{}}
	for {
		sample.At = time.Now().UTC()
		listed := r.holdPods(cfg, clients, pods, sample)
		why := configMapRolloutSuspendedWhy(listed, pods)
		if why == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the operator's suspensions did not stand within 5 minutes: %s", why)
		}
		time.Sleep(5 * time.Second)
	}
	r.note("both claims stand suspended by the operator, their pods %v unchanged", sample.Pods)
	r.report("hold-suspend", map[string]any{"from": r.from, "suspended": answered, "claims": sample.Claims, "pods": pods})
}

// hold is the rest of case 4: with both claims suspended (hold-suspend) and the hold stage
// deployed, both pods the result r.from kept stand unchanged past the round's bound
// (pod_update_grace_minutes, cfg.PodUpdateGrace) from the act's start plus two update passes past
// it (the pass witness), every 15 seconds, and both claims stay suspended. Then the operator
// resumes both claims (operate), and the daemon replaces both pods with pods whose receipts show
// the hold stage's bytes (configMapRolloutHoldAssertions), within configMapRolloutRolloutBound. It
// keeps the new pods as its own.
func (r *configMapRolloutLive) hold() {
	t := r.t
	cfg := r.config()
	pods := r.keptPods(r.from)
	clients, _ := r.kube(cfg)
	reads, closeStore := r.passWitness()
	defer closeStore()
	start, began := reads(), time.Now()
	bound := cfg.PodUpdateGrace
	deadline := began.Add(bound + 8*time.Minute)
	r.note("the held pods %s and %s, through the round's bound %s and two update passes past it; the pass witness stands at %d",
		pods[0].UID, pods[1].UID, bound, start)
	var samples []configMapRolloutSample
	atBound := int64(-1)
	for {
		time.Sleep(15 * time.Second)
		sample := configMapRolloutSample{At: time.Now().UTC(), Reads: reads(), Pods: map[string]string{}, Claims: map[string]string{}}
		listed := r.holdPods(cfg, clients, pods, sample)
		if why := configMapRolloutSuspendedWhy(listed, pods); why != "" {
			t.Fatalf("the hold did not stand: %s", why)
		}
		samples = append(samples, sample)
		if atBound < 0 && time.Since(began) >= bound {
			atBound = sample.Reads
		}
		r.note("%s: %d passes since the window opened; pods %v unchanged, claims %v", sample.At.Format(time.TimeOnly), sample.Reads-start, sample.Pods, sample.Claims)
		if atBound >= 0 && sample.Reads-atBound >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon made %d update passes in %s, where its sweep makes one a minute", sample.Reads-start, bound+8*time.Minute)
		}
	}
	held := map[string]any{"bound": bound.String(), "readsAtStart": start, "readsAtBound": atBound,
		"passesPastBound": samples[len(samples)-1].Reads - atBound, "took": time.Since(began).Round(time.Second).String(), "samples": samples}
	r.note("both pods stood unchanged and both claims suspended for %s, past the round's bound and two passes", held["took"])
	resumed := r.operate(cfg, "resume", pods)
	result := r.awaitRollout(cfg, configMapRolloutHoldAssertions)
	r.report("hold", map[string]any{"held": held, "resumed": resumed, "replacement": result, "pods": result.Pods})
	if result.Verdict != "passed" {
		t.Fatalf("within %s of the resume, the replacement of the pods of %s by pods of stage %s did not hold %v", result.Bound, r.from, r.stage, result.Failed)
	}
}

// ---- the bystanders ----------------------------------------------------------------------------

// The bystanders: a bare Pod and a once-only Job in the project's namespace that carry none of
// the project's labels (legion.dev/*), and mount the operator route's ConfigMap, which the after
// and hold stages change, through a sub_path at configMapRolloutBystanderPath. Nothing of the
// daemon's owns or reads them, so nothing it does to the project's pods may change them.
const (
	configMapRolloutBystanderPod  = "cmroll-bystander"
	configMapRolloutBystanderJob  = "cmroll-bystander-once"
	configMapRolloutBystanderPath = "/etc/bystander/models.yml"
)

// configMapRolloutJobs is batch/v1 Jobs, read and written through the dynamic client.
var configMapRolloutJobs = schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}

// configMapRolloutBystanders is the bystanders' snapshot: what bystanders-unchanged requires to be
// exactly as bystanders found it.
type configMapRolloutBystanders struct {
	Pod struct {
		Name         string            `json:"name"`
		UID          string            `json:"uid"`
		Created      string            `json:"creationTimestamp"`
		StartTime    string            `json:"startTime"`
		RestartCount int32             `json:"restartCount"`
		StartedAt    string            `json:"containerStartedAt"`
		Phase        string            `json:"phase"`
		Terminating  bool              `json:"terminating"`
		Labels       map[string]string `json:"labels"`
	} `json:"pod"`
	Job struct {
		Name           string            `json:"name"`
		UID            string            `json:"uid"`
		Created        string            `json:"creationTimestamp"`
		StartTime      string            `json:"startTime"`
		CompletionTime string            `json:"completionTime"`
		Succeeded      int64             `json:"succeeded"`
		Failed         int64             `json:"failed"`
		Labels         map[string]string `json:"labels"`
		Pods           []struct {
			UID          string `json:"uid"`
			Phase        string `json:"phase"`
			RestartCount int32  `json:"restartCount"`
		} `json:"pods"`
	} `json:"job"`
}

// configMapRolloutStamp is a timestamp as the snapshot holds it, "" for none.
func configMapRolloutStamp(at metav1.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339)
}

// bystanderSpec is a bystander's pod: the worker image, which the node holds, running script under
// restart, with the operator route's provider file mounted by sub_path.
func (r *configMapRolloutLive) bystanderSpec(cfg config.Config, restart corev1.RestartPolicy, script string) corev1.PodSpec {
	grace := int64(5)
	return corev1.PodSpec{
		RestartPolicy: restart, TerminationGracePeriodSeconds: &grace,
		Volumes: []corev1.Volume{{Name: "route", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: r.run.mapName(configMapRolloutRoutePart)},
			Items:                []corev1.KeyToPath{{Key: configMapRolloutModelsKey, Path: "models.yml"}},
		}}}},
		Containers: []corev1.Container{{
			Name: "bystander", Image: cfg.Runtime.Kubernetes.Image, ImagePullPolicy: corev1.PullIfNotPresent,
			Command:      []string{"/bin/sh", "-c", script},
			VolumeMounts: []corev1.VolumeMount{{Name: "route", MountPath: configMapRolloutBystanderPath, SubPath: "models.yml"}},
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("32Mi")},
				Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi")},
			},
		}},
	}
}

// bystanderState is the bystanders' snapshot, or why not yet: the Pod running its container, and
// the Job complete with its one pod succeeded.
func (r *configMapRolloutLive) bystanderState(clients kubernetes.Interface, dyn dynamic.Interface, namespace string) (configMapRolloutBystanders, string) {
	var state configMapRolloutBystanders
	pod, err := clients.CoreV1().Pods(namespace).Get(r.ctx, configMapRolloutBystanderPod, metav1.GetOptions{})
	if err != nil {
		return state, "the bystander pod: " + err.Error()
	}
	state.Pod.Name, state.Pod.UID, state.Pod.Created = pod.Name, string(pod.UID), configMapRolloutStamp(pod.CreationTimestamp)
	state.Pod.Phase, state.Pod.Terminating, state.Pod.Labels = string(pod.Status.Phase), pod.DeletionTimestamp != nil, pod.Labels
	if pod.Status.StartTime != nil {
		state.Pod.StartTime = configMapRolloutStamp(*pod.Status.StartTime)
	}
	if len(pod.Status.ContainerStatuses) != 1 || pod.Status.ContainerStatuses[0].State.Running == nil {
		return state, fmt.Sprintf("the bystander pod %s is %s, its container not running", pod.Name, pod.Status.Phase)
	}
	status := pod.Status.ContainerStatuses[0]
	state.Pod.RestartCount, state.Pod.StartedAt = status.RestartCount, configMapRolloutStamp(status.State.Running.StartedAt)
	job, err := dyn.Resource(configMapRolloutJobs).Namespace(namespace).Get(r.ctx, configMapRolloutBystanderJob, metav1.GetOptions{})
	if err != nil {
		return state, "the bystander Job: " + err.Error()
	}
	state.Job.Name, state.Job.UID, state.Job.Created = job.GetName(), string(job.GetUID()), configMapRolloutStamp(job.GetCreationTimestamp())
	state.Job.Labels = job.GetLabels()
	state.Job.StartTime, _, _ = unstructured.NestedString(job.Object, "status", "startTime")
	state.Job.CompletionTime, _, _ = unstructured.NestedString(job.Object, "status", "completionTime")
	state.Job.Succeeded, _, _ = unstructured.NestedInt64(job.Object, "status", "succeeded")
	state.Job.Failed, _, _ = unstructured.NestedInt64(job.Object, "status", "failed")
	selector, _, _ := unstructured.NestedStringMap(job.Object, "spec", "selector", "matchLabels")
	var terms []string
	for key, value := range selector {
		terms = append(terms, key+"="+value)
	}
	if len(terms) == 0 {
		return state, "the bystander Job names no selector of its pods yet"
	}
	slices.Sort(terms)
	jobPods, err := clients.CoreV1().Pods(namespace).List(r.ctx, metav1.ListOptions{LabelSelector: strings.Join(terms, ",")})
	if err != nil {
		return state, "the bystander Job's pods: " + err.Error()
	}
	for _, jobPod := range jobPods.Items {
		restarts := int32(0)
		for _, status := range jobPod.Status.ContainerStatuses {
			restarts += status.RestartCount
		}
		state.Job.Pods = append(state.Job.Pods, struct {
			UID          string `json:"uid"`
			Phase        string `json:"phase"`
			RestartCount int32  `json:"restartCount"`
		}{string(jobPod.UID), string(jobPod.Status.Phase), restarts})
	}
	if state.Job.CompletionTime == "" || state.Job.Succeeded != 1 {
		return state, fmt.Sprintf("the bystander Job %s has not completed: succeeded %d, failed %d", state.Job.Name, state.Job.Succeeded, state.Job.Failed)
	}
	return state, ""
}

// bystanders is case 1's check: before any change, it creates a bare Pod that reads the operator
// route's provider file through its sub_path and then sleeps, and a once-only Job (completions 1,
// backoffLimit 0, restartPolicy Never) that reads it and exits, neither carrying the project's
// labels, waits, up to 5 minutes, for the Pod to run and the Job to complete with its one pod, and
// keeps their snapshot (configMapRolloutBystanders).
func (r *configMapRolloutLive) bystanders() {
	t := r.t
	cfg := r.config()
	clients, dyn := r.kube(cfg)
	namespace := cfg.Runtime.Kubernetes.Namespace
	labels := map[string]string{"app.kubernetes.io/name": "configmap-rollout-bystander"}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: configMapRolloutBystanderPod, Namespace: namespace, Labels: labels},
		Spec: r.bystanderSpec(cfg, corev1.RestartPolicyAlways, "cat "+configMapRolloutBystanderPath+" >/dev/null && exec sleep infinity")}
	if _, err := clients.CoreV1().Pods(namespace).Create(r.ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create the bystander pod: %v", err)
	}
	encoded, err := json.Marshal(r.bystanderSpec(cfg, corev1.RestartPolicyNever, "cat "+configMapRolloutBystanderPath))
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err := json.Unmarshal(encoded, &spec); err != nil {
		t.Fatal(err)
	}
	unstructuredLabels := map[string]any{}
	for key, value := range labels {
		unstructuredLabels[key] = value
	}
	job := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "batch/v1", "kind": "Job",
		"metadata": map[string]any{"name": configMapRolloutBystanderJob, "namespace": namespace, "labels": unstructuredLabels},
		"spec": map[string]any{
			"completions": int64(1), "parallelism": int64(1), "backoffLimit": int64(0),
			"template": map[string]any{"metadata": map[string]any{"labels": unstructuredLabels}, "spec": spec},
		},
	}}
	if _, err := dyn.Resource(configMapRolloutJobs).Namespace(namespace).Create(r.ctx, job, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create the bystander Job: %v", err)
	}
	deadline := time.Now().Add(5 * time.Minute)
	var state configMapRolloutBystanders
	var why, last string
	for {
		if state, why = r.bystanderState(clients, dyn, namespace); why == "" {
			break
		}
		if why != last {
			r.note("waiting: %s", why)
			last = why
		}
		if time.Now().After(deadline) {
			t.Fatalf("the bystanders did not settle within 5 minutes: %s", why)
		}
		time.Sleep(5 * time.Second)
	}
	if len(state.Job.Pods) != 1 || state.Job.Pods[0].Phase != string(corev1.PodSucceeded) {
		t.Fatalf("the once-only Job %s ran %+v, not one pod that succeeded", state.Job.Name, state.Job.Pods)
	}
	snapshot, _ := json.Marshal(state)
	r.note("the bystanders, unlabelled for the project, each reading %s/%s by sub_path at %s: %s",
		r.run.mapName(configMapRolloutRoutePart), configMapRolloutModelsKey, configMapRolloutBystanderPath, snapshot)
	r.report("bystanders", map[string]any{
		"snapshot": state, "configMap": r.run.mapName(configMapRolloutRoutePart), "key": configMapRolloutModelsKey,
		"mountPath": configMapRolloutBystanderPath, "subPath": "models.yml",
	})
}

// bystandersUnchanged is case 6's check: the bystanders' snapshot is exactly the one bystanders
// kept, after every case that changed the project's ConfigMaps and replaced its pods.
func (r *configMapRolloutLive) bystandersUnchanged() {
	t := r.t
	cfg := r.config()
	clients, dyn := r.kube(cfg)
	raw, err := os.ReadFile(r.resultPath("bystanders"))
	if err != nil {
		t.Fatalf("the bystanders' result: %v; the script runs bystanders first", err)
	}
	var kept struct {
		Observed struct {
			Snapshot configMapRolloutBystanders `json:"snapshot"`
		} `json:"observed"`
	}
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatal(err)
	}
	now, why := r.bystanderState(clients, dyn, cfg.Runtime.Kubernetes.Namespace)
	if why != "" {
		t.Fatalf("the bystanders do not stand as they did: %s", why)
	}
	before, err := json.Marshal(kept.Observed.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(now)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("the bystanders changed:\nkept %s\nnow  %s", before, after)
	}
	r.note("the bystanders stand exactly as case 1 kept them: %s", after)
	r.report("bystanders-unchanged", map[string]any{"kept": kept.Observed.Snapshot, "now": now, "unchanged": true})
}

// ---- the bundle refusals -----------------------------------------------------------------------

// bundleRefusals is case 7's check, which touches no cluster: each invalid bundle
// configMapRolloutRefusals builds from the project's own genuine bundle, in the evidence, must be
// refused by configdigest.ReadBundle with the sentinel error of its cause (errors.Is), Digest must
// refuse a duplicate record, and configdigest.Digest must reproduce both canonical vectors.
func (r *configMapRolloutLive) bundleRefusals() {
	t := r.t
	refusals, err := configMapRolloutRefusals(r.run, filepath.Join(r.evidence, "refusals", r.run.key()))
	if err != nil {
		t.Fatal(err)
	}
	failed := []string{}
	for _, refusal := range refusals {
		verdict := "refused with " + refusal.Want
		if !refusal.Refused {
			verdict = "NOT refused with " + refusal.Want
			failed = append(failed, refusal.Case)
		}
		r.note("%s (%s): %s: %.400s", refusal.Case, refusal.Cause, verdict, refusal.Error)
	}
	vectors := configMapRolloutVectors()
	for _, vector := range vectors {
		r.note("configdigest.Digest over the %d-record canonical vector: %s, want %s %s", vector.Records, vector.Digest, vector.Want, vector.Error)
		if vector.Error != "" || vector.Digest != vector.Want {
			failed = append(failed, fmt.Sprintf("the %d-record vector", vector.Records))
		}
	}
	r.report("bundle-refusals", map[string]any{"genuine": r.run.manifest(), "refusals": refusals, "vectors": vectors, "failed": failed})
	if len(failed) > 0 {
		t.Fatalf("not refused or not reproduced: %v", failed)
	}
}
