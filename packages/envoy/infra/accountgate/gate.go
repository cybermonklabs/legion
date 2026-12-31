package accountgate

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

const (
	// NoAccounts is Request.Accounts for a hub whose file declares no accounts.
	NoAccounts = "none"
	// StoresHashAnnotation is the annotation of the pod template of the Job that makes stores which holds
	// StoresJob.Hash. A pod template cannot change in place, so a Job that shows a hash has run with it.
	StoresHashAnnotation = "envoy-infra.sjawhar.dev/stores-hash"
)

// Request is what a deploy says of its hub. Accounts is natslayout.DeclaredGraphDigestOf of the file that
// this deploy gives the hub, or NoAccounts, and FileConfigMap the name of the ConfigMap that holds it.
// RollPartition is the partition at which the stack's setting
// holds the roll of the StatefulSet, 0 where it holds none. Stores is nil where no Job makes stores.
//
// LoginPrograms are the names (KindsRequest.Program) of each login program that the stack deploys. Where it
// is empty, Gate leaves natsproof.ApartKey alone.
type Request struct {
	Hub
	Accounts      string
	FileConfigMap string
	RollPartition int
	Job           Job
	Stores        *StoresJob
	LoginPrograms []string
}

// StoresJob is the Job that makes the hub's stores. Hash changes with all that this Job is told to make.
type StoresJob struct{ Namespace, Name, Hash string }

// Passed is what the last comparison that passed was of: the hub's StatefulSet as it saw it, and
// Request.Stores, zero where that was nil. Run is the mark of its natsproof.Run, by which the next deploy
// knows its proof. UID is empty where no comparison has passed.
type Passed struct {
	UID        string
	Generation int64
	Run        string
	Stores     StoresJob
}

func (p Passed) sees(hub *appsv1.StatefulSet) bool {
	return p.UID == string(hub.UID) && p.Generation == hub.Generation
}

var (
	accountsForm = regexp.MustCompile(`^(?:[0-9a-f]{64}|` + NoAccounts + `)$`)
	imageForm    = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)
)

// AccountsOf is Request.Accounts for a hub whose file is authConf. A file with a login level alone declares
// no accounts.
func AccountsOf(authConf []byte) (string, error) {
	graph, err := natslayout.DeclaredGraphOf(authConf)
	if err != nil {
		return "", err
	}
	if len(graph.Accounts) == 0 {
		return NoAccounts, nil
	}
	return natslayout.DeclaredGraphDigestOf(authConf)
}

// Refusal is what is wrong with one input.
type Refusal struct{ Input, Problem string }

// Refusals are all that is wrong with r, before anything of the hub is read.
func (r Request) Refusals() (refusals []Refusal) {
	for _, rule := range []struct {
		wrong bool
		Refusal
	}{
		{!accountsForm.MatchString(r.Accounts), Refusal{"accounts", "it is the digest that declaredGraphDigest gives of the hub's file, or " + NoAccounts + " for a hub without accounts"}},
		{r.FileConfigMap == "", Refusal{"fileConfigMapName", "it is the output fileConfigMapName of the hub, and is not empty"}},
		{r.RollPartition < 0, Refusal{"rollPartition", "it is 0 or more"}},
		{!imageForm.MatchString(r.Job.Image), Refusal{"compareJob", "its image is pinned by digest, as <name>@sha256:<64 lowercase hex digits>"}},
		{r.Stores != nil && r.Stores.Hash == "", Refusal{"storesJob", "its hash is empty, and it changes with all that the Job is told to make"}},
	} {
		if rule.wrong {
			refusals = append(refusals, rule.Refusal)
		}
	}
	return refusals
}

type gate struct {
	cluster
	request Request
	proofs  proofs
	say     func(line string)
	wait    time.Duration
}

func (g gate) kept(lacks bool) keptProofs {
	return keptProofs{proofs: g.proofs, cluster: g.cluster, hub: g.request.Hub, ends: g.request.Accounts == NoAccounts, lacks: lacks}
}

// Gate lets a deploy go on, or fails it. It gives back what the next deploy names as last, and nothing
// beside an error. say gets each line that is for the person who deploys.
//
// It fails, and takes the proofs away, where the StatefulSet's pod template names another file than
// r.FileConfigMap: a deploy that did not end can have written it, and Pulumi's record does not show that.
//
// It compares, by a Job, where natsproof.LayoutKey is missing or is not r.Accounts, where the StatefulSet
// is not the one of last, where the proof is not the one of last, and where the Job that makes stores is
// not the one of last, shows another hash or has not succeeded. The key is gone before the Job starts, and
// stands again only after a pass.
//
// Where servers lack the pod template of now, it takes the proofs away. It waits for each to which the
// StatefulSet gives the template, whatever holds the roll, as long as a deploy of the StatefulSet may take
// (core.NATSDeploymentWait). It fails where the StatefulSet does not give one the template and nothing holds
// that server, and passes without a comparison where r.RollPartition or an entry of topology.LackingServers
// holds each such server, and names them. The Job that makes stores then has to ask for the key itself. Only
// where a comparison is due does a server lack the template that has no pod and comes back with it, or that
// has it and would come back without it. Where each server has the template and a comparison is due, it waits
// as long until the StatefulSet counts no more pods than it declares servers.
//
// On a hub without accounts it takes the proofs away where they still stand, and compares nothing.
func Gate(ctx context.Context, kubeconfig string, r Request, last Passed, now clock.Clock, say func(line string)) (Passed, error) {
	return letHubGo(ctx, kubeconfig, r, last, now, say, kindsWait)
}

func letHubGo(ctx context.Context, kubeconfig string, r Request, last Passed, now clock.Clock, say func(line string), wait time.Duration) (Passed, error) {
	if refusals := r.Refusals(); len(refusals) > 0 {
		return Passed{}, fmt.Errorf("%s: %s", refusals[0].Input, refusals[0].Problem)
	}
	client, err := kubeclient.Open(kubeconfig)
	if err != nil {
		return Passed{}, err
	}
	g := gate{cluster: cluster{client, now}, request: r, proofs: proofs{client.CoreV1().ConfigMaps(r.Namespace)}, say: say, wait: wait}
	passed, err := g.pass(ctx, last)
	if errors.Is(err, errAnotherFile) {
		return Passed{}, errors.Join(err, withdraw(ctx, g.kept(true)))
	}
	if err == nil && passed.UID != "" {
		err = g.closeGlobal(ctx)
	}
	return passed, err
}

func (g gate) pass(ctx context.Context, last Passed) (Passed, error) {
	if g.request.Accounts != NoAccounts {
		return g.ask(ctx, last)
	}
	if _, err := g.hub(ctx); err != nil {
		return Passed{}, err
	}
	return Passed{}, g.withdrawStanding(ctx)
}

func (g gate) withdrawStanding(ctx context.Context) error {
	held, err := g.kept(false).Get(ctx)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("the ConfigMap %s/%s: %w", g.request.Namespace, natsproof.ProofsConfigMap, err)
	}
	if !held.HoldsProof() {
		return nil
	}
	return withdraw(ctx, g.kept(false))
}

func (g gate) ask(ctx context.Context, last Passed) (Passed, error) {
	hub, err := g.settled(ctx)
	if err != nil {
		return Passed{}, err
	}
	lacking, err := g.lacking(ctx, hub)
	if err != nil {
		return Passed{}, err
	}
	held, err := g.proofs.Get(ctx)
	if err != nil && (len(lacking) == 0 || !apierrors.IsNotFound(err)) {
		return Passed{}, fmt.Errorf("the ConfigMap %s/%s: %w", g.request.Namespace, natsproof.ProofsConfigMap, err)
	}
	why := "a server lacked the pod template of " + g.name()
	if !slices.ContainsFunc(lacking, func(s server) bool { return !s.onlyIfDue() }) {
		if why, err = g.due(ctx, held, last, hub); err != nil {
			return Passed{}, err
		}
		if why == "" {
			return g.passed(hub, last.Run), nil
		}
	}
	waits := len(lacking) > 0 || statusGap(hub) != ""
	if !last.sees(hub) || waits {
		if !last.sees(hub) && last.UID != "" && held.HoldsProof() {
			g.say("The proofs of the hub's accounts still stood after " + g.name() + " had changed. Either something outside this deploy changed it, such as a restart by hand, or the hook that takes them away before did not run: a transform of this stack that gives the StatefulSet other options drops the hooks of those that it got.")
		}
		if err := withdraw(ctx, g.kept(len(lacking) > 0)); err != nil {
			return Passed{}, err
		}
	}
	if waits {
		var serversHeld bool
		if hub, serversHeld, err = g.rolled(ctx); err != nil || serversHeld {
			return Passed{}, err
		}
	}
	now, err := g.prove(ctx, hub)
	if err != nil {
		return Passed{}, fmt.Errorf("the deploy ends here, before a store opens in a new account or a kind of client changes over. The accounts of the servers were compared because %s: %w", why, err)
	}
	g.say("Each server of the hub runs the accounts of its file. They were compared because " + why + ".")
	return now, nil
}

func (g gate) prove(ctx context.Context, hub *appsv1.StatefulSet) (Passed, error) {
	var run natsproof.Run
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() (err error) {
		run, err = natsproof.Remove(ctx, g.kept(false))
		return err
	}); err != nil {
		return Passed{}, err
	}
	now := g.passed(hub, run.Mark)
	digest, err := g.compare(ctx)
	if err != nil {
		return Passed{}, err
	}
	if digest != g.request.Accounts {
		return Passed{}, errors.New("each server runs the accounts of the hub's file, and that file is not the one of this deploy: its digest is not the input accounts")
	}
	after, err := g.hub(ctx)
	if err != nil {
		return Passed{}, err
	}
	if !now.sees(after) {
		return Passed{}, fmt.Errorf("%s changed while its servers were compared", g.name())
	}
	return now, retry.RetryOnConflict(retry.DefaultRetry, func() error { return natsproof.Write(ctx, g.proofs, run, digest) })
}

func (g gate) due(ctx context.Context, held natsproof.ConfigMap, last Passed, hub *appsv1.StatefulSet) (why string, err error) {
	switch layout, stands := held.Data[natsproof.LayoutKey]; {
	case !stands:
		return "no proof of them stands", nil
	case layout != g.request.Accounts:
		return "the proof of them is of another file", nil
	case !last.sees(hub):
		return g.name() + " is not the one of the last comparison that passed in a deploy", nil
	case held.Data[natsproof.LayoutRunKey] != last.Run:
		return "the proof of them is not from the last comparison that passed in a deploy", nil
	case g.request.Stores == nil:
		return "", nil
	}
	stores := *g.request.Stores
	name := fmt.Sprintf("the Job %s/%s, which makes the stores,", stores.Namespace, stores.Name)
	job, err := g.client.BatchV1().Jobs(stores.Namespace).Get(ctx, stores.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return name + " is not there", nil
	}
	if err != nil {
		return "", fmt.Errorf("the Job %s/%s: %w", stores.Namespace, stores.Name, kubeclient.WithoutAddress(err))
	}
	if ended, _ := kubeclient.EndOf(job); ended.Type != batchv1.JobComplete {
		return name + " has not succeeded", nil
	}
	if job.Spec.Template.Annotations[StoresHashAnnotation] != stores.Hash {
		return name + " changes in this deploy", nil
	}
	if last.Stores != stores {
		return name + " is not the one of the last comparison that passed in a deploy", nil
	}
	return "", nil
}
