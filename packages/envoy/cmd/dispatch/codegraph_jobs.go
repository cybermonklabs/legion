package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/builder"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/codegraphbases/testguard"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/container/v1"
	"google.golang.org/api/option"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	batchclient "k8s.io/client-go/kubernetes/typed/batch/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

const codegraphIOTimeout = 10 * time.Second

var codegraphRegions = [...]string{"us-west1", "us-central1"}

type codegraphBackend struct {
	config               codegraphConfig
	jobs                 batchclient.JobInterface
	workloads            dynamic.ResourceInterface
	store                codegraphbases.Store
	github               *githubapp.Client
	githubURL            string
	metrics              *codegraphMetrics
	queueCandidates      map[string]string
	jobsRead, queueKnown bool
	queueLate            map[string]bool
}

func (c codegraphConfig) managerConfig(ctx context.Context) (*rest.Config, error) {
	if c.kubeconfig != "" {
		loader := &clientcmd.ClientConfigLoadingRules{ExplicitPath: c.kubeconfig}
		return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loader, &clientcmd.ConfigOverrides{CurrentContext: c.managerContext}).ClientConfig()
	}
	tokens, err := google.DefaultTokenSource(ctx, container.CloudPlatformScope)
	if err != nil {
		return nil, err
	}
	client, err := container.NewService(ctx, option.WithTokenSource(tokens))
	if err != nil {
		return nil, err
	}
	requestCtx, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	cluster, err := client.Projects.Locations.Clusters.Get("projects/" + c.managerProject + "/locations/" + c.managerLocation + "/clusters/" + c.managerCluster).Context(requestCtx).Do()
	if err != nil {
		return nil, err
	}
	endpoint, ca, err := codegraphManagerEndpoint(cluster)
	if err != nil {
		return nil, err
	}
	return &rest.Config{
		Host:            "https://" + endpoint,
		TLSClientConfig: rest.TLSClientConfig{CAData: ca},
		WrapTransport: func(transport http.RoundTripper) http.RoundTripper {
			return &oauth2.Transport{Source: tokens, Base: transport}
		},
	}, nil
}

func codegraphManagerEndpoint(cluster *container.Cluster) (string, []byte, error) {
	if control := cluster.ControlPlaneEndpointsConfig; control != nil && control.DnsEndpointConfig != nil {
		endpoint := control.DnsEndpointConfig.Endpoint
		if strings.HasSuffix(endpoint, ".gke.goog") && !strings.ContainsAny(endpoint, "/:@?#") {
			return endpoint, nil, nil
		}
	}
	if net.ParseIP(cluster.Endpoint) == nil || cluster.MasterAuth == nil {
		return "", nil, errors.New("build manager discovery returned neither a GKE DNS endpoint nor an IP endpoint with a cluster CA")
	}
	ca, err := base64.StdEncoding.DecodeString(cluster.MasterAuth.ClusterCaCertificate)
	if err != nil || len(ca) == 0 {
		return "", nil, errors.New("build manager discovery returned an invalid cluster CA")
	}
	return cluster.Endpoint, ca, nil
}

type codegraphLeaseCheckKey struct{}

type codegraphLeaseTransport struct{ base http.RoundTripper }

func (t codegraphLeaseTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	// client-go can retry a throttled mutation. Check each outbound attempt.
	if ownsLease, ok := request.Context().Value(codegraphLeaseCheckKey{}).(func() error); ok {
		if err := ownsLease(); err != nil {
			if request.Body != nil {
				_ = request.Body.Close()
			}
			return nil, err
		}
		// Default HTTP/2 can otherwise replay the body below this guard after GOAWAY.
		request = request.Clone(request.Context())
		request.GetBody = nil
	}
	return t.base.RoundTrip(request)
}

func codegraphManagerHTTPClient(config *rest.Config) (*http.Client, error) {
	config = rest.CopyConfig(config)
	wrap := config.WrapTransport
	config.WrapTransport = func(base http.RoundTripper) http.RoundTripper {
		guarded := codegraphLeaseTransport{base: base}
		if wrap != nil {
			return wrap(guarded)
		}
		return guarded
	}
	client, err := rest.HTTPClientFor(config)
	if err != nil {
		return nil, err
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client, nil
}

func openCodegraphBackend(ctx context.Context, config codegraphConfig, github *githubapp.Client, githubURL string, metrics *codegraphMetrics) (*codegraphBackend, error) {
	if github == nil {
		public, err := githubapp.NewRepositoryReader(githubURL, func(context.Context, string, string) (string, int64, time.Time, error) {
			return "", 0, time.Time{}, githubapp.ErrNoInstallation
		})
		if err != nil {
			return nil, err
		}
		github = public
	}
	restConfig, err := config.managerConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("discover build manager: %w", err)
	}
	httpClient, err := codegraphManagerHTTPClient(restConfig)
	if err != nil {
		return nil, fmt.Errorf("configure build manager transport: %w", err)
	}
	client, err := batchclient.NewForConfigAndClient(restConfig, httpClient)
	if err != nil {
		return nil, fmt.Errorf("open build manager Jobs: %w", err)
	}
	workloads, err := dynamic.NewForConfigAndClient(restConfig, httpClient)
	if err != nil {
		return nil, fmt.Errorf("open build manager Workloads: %w", err)
	}
	objects, err := storage.NewClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("open Cloud Storage: %w", err)
	}
	return &codegraphBackend{config: config, jobs: client.Jobs(config.namespace),
		workloads: workloads.Resource(codegraphWorkloadResource).Namespace(config.namespace),
		store:     codegraphbases.Store{Client: objects}, github: github, githubURL: githubURL, metrics: metrics}, nil
}

func (b *codegraphBackend) buckets(test bool) (codegraphbases.BucketPair, error) {
	if test {
		return b.config.test, nil
	}
	if b.config.testOnly {
		return nil, fmt.Errorf("%w: production resources are disabled for this scheduler", codegraphsched.ErrJobRefused)
	}
	return b.config.production, nil
}

func (b *codegraphBackend) PrepareProbe(ctx context.Context, request codegraphsched.JobRequest) (codegraphsched.JobRequest, error) {
	worker, found := b.config.probeWorkers[request.Worker]
	if !found {
		return request, fmt.Errorf("%w: no CodeGraph probe worker named %q", codegraphsched.ErrJobRefused, request.Worker)
	}
	if !request.Test || !slices.Contains(b.config.privateSources, request.Source.Repo) {
		return request, fmt.Errorf("%w: probe requires an enabled test source with a broker grant", codegraphsched.ErrJobRefused)
	}
	target, err := b.Head(ctx, request.Source)
	if err != nil {
		return request, err
	}
	request.Target = target
	request.ComputeClass = worker.ComputeClass
	request.ExpectedCluster = worker.Cluster
	return request, nil
}

func (c codegraphConfig) matchesProbeWorker(request codegraphsched.JobRequest) bool {
	worker, found := c.probeWorkers[request.Worker]
	return found && worker.Cluster == request.ExpectedCluster && worker.ComputeClass == request.ComputeClass
}

func (b *codegraphBackend) render(request codegraphsched.JobRequest, dryRun bool) (*batchv1.Job, error) {
	buckets, err := b.buckets(request.Test)
	if err != nil {
		return nil, err
	}
	if request.Fault.Kind != "" && !request.Test {
		return nil, fmt.Errorf("%w: fault is only valid on a test Job", codegraphsched.ErrJobRefused)
	}
	var brokerURL, brokerProfile string
	switch request.Kind {
	case codegraphsched.KindFetchProbe:
		if !request.Test || (!dryRun && !slices.Contains(b.config.privateSources, request.Source.Repo)) {
			return nil, fmt.Errorf("%w: fetch probe requires a pinned worker and a test source with a broker grant", codegraphsched.ErrJobRefused)
		}
		if !dryRun && !b.config.matchesProbeWorker(request) {
			return nil, fmt.Errorf("%w: fetch probe pin for worker %q differs from the current inventory", codegraphsched.ErrJobRefused, request.Worker)
		}
		brokerURL = b.config.brokerURL
		brokerProfile = b.config.brokerProfile
	case codegraphsched.KindUpdate, codegraphsched.KindFull:
		if slices.Contains(b.config.privateSources, request.Source.Repo) {
			brokerURL = b.config.brokerURL
			brokerProfile = b.config.brokerProfile
		}
	}
	var bundle *builder.SourceBundle
	if request.Bundle != nil {
		if err := b.validateSourceBundle(request); err != nil {
			return nil, err
		}
		bundle = &builder.SourceBundle{Bucket: request.Bundle.Bucket, Object: request.Bundle.Object}
		brokerURL, brokerProfile = "", ""
	}
	sources := make([]codegraphbases.Source, 0, len(request.List.Sources))
	for _, source := range request.List.Sources {
		if source.Test != request.Test {
			return nil, fmt.Errorf("%w: list and Job scopes differ", codegraphsched.ErrJobRefused)
		}
		sources = append(sources, codegraphbases.Source{Repo: source.Repo, DefaultBranch: source.DefaultBranch})
	}
	input := builder.Request{
		Repo: request.Source.Repo, Attempt: request.Attempt,
		Engine:  codegraphbases.Engine{Hash: request.Engine.Hash, Release: request.Engine.Release, Settings: request.Engine.Settings},
		Sources: codegraphbases.Sources{Revision: request.List.Revision, Sources: sources},
		Buckets: buckets, Test: request.Test, TestBuckets: b.config.test, ProductionBuckets: b.config.production,
		DefaultBranch: request.Source.DefaultBranch, Commit: request.Target, Run: request.RunID, RunSequence: request.RunSequence,
		Predecessor: request.Predecessor, WithdrawGeneration: request.Generation, ArchiveSHA256: request.Engine.ArchiveSHA256,
		Bundle: bundle, BrokerURL: brokerURL, BrokerProfile: brokerProfile,
	}
	body, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	return jobspec.Render(jobspec.Options{
		Kind: jobspec.Kind(request.Kind), Name: request.Name, Chain: request.ChainID, Attempt: request.Attempt,
		Namespace: b.config.namespace, Image: b.config.image, ServiceAccount: b.config.serviceAccount,
		Queue: b.config.queue, SpotClass: b.config.spotClass, OnDemandClass: b.config.onDemandClass,
		BrokerEgressLabel: b.config.brokerEgressLabel,
		WorkerCluster:     request.ExpectedCluster,
		ComputeClass:      request.ComputeClass, Fault: request.Fault.String(), Request: body,
	})
}

func (b *codegraphBackend) checkAdmission(ctx context.Context) error {
	const engineHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const generation = "0b6f4c1e-2d0d-4f7e-9a51-3c8e7d2b9f10"
	var problems []error
	for _, kind := range []codegraphsched.JobKind{
		codegraphsched.KindUpdate, codegraphsched.KindFull, codegraphsched.KindList, codegraphsched.KindWithdraw,
		codegraphsched.KindBucketGC, codegraphsched.KindRetire, codegraphsched.KindFetchProbe,
	} {
		request := codegraphsched.JobRequest{
			Kind: kind, Name: "cgb-admission-" + string(kind), ChainID: "admission-probe", RunID: "admission-probe", Attempt: 1, RunSequence: 1, Test: true,
			Source: codegraphsched.Source{Repo: "github.com/example/admission-probe", DefaultBranch: "main", Test: true},
			Engine: codegraphsched.Engine{Hash: engineHash, Release: "v1.0.0-fork.1", ArchiveSHA256: engineHash, Test: true},
			Target: strings.Repeat("1", 40), Generation: generation,
		}
		if kind == codegraphsched.KindUpdate {
			request.Predecessor = generation
		}
		if kind == codegraphsched.KindFetchProbe && len(b.config.probeWorkers) > 0 {
			worker := slices.Sorted(maps.Keys(b.config.probeWorkers))[0]
			request.ComputeClass = b.config.probeWorkers[worker].ComputeClass
			request.ExpectedCluster = b.config.probeWorkers[worker].Cluster
		}
		job, err := b.render(request, true)
		if err == nil {
			attempt, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
			_, err = b.jobs.Create(attempt, job, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
			cancel()
		}
		if err == nil {
			slog.InfoContext(ctx, "dispatch codegraph bases: builder admission accepted", "kind", kind, "job", request.Name)
		} else {
			problems = append(problems, fmt.Errorf("%s: %w", kind, err))
			slog.ErrorContext(ctx, "dispatch codegraph bases: builder admission refused", "kind", kind, "job", request.Name, "error", err)
		}
	}
	return errors.Join(problems...)
}

func (b *codegraphBackend) ListJobs(ctx context.Context) (map[string]struct{}, error) {
	b.jobsRead = false
	b.queueCandidates = make(map[string]string)
	cutoff := time.Now().Add(-codegraphMaxQueueWait)
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	options := metav1.ListOptions{LabelSelector: jobspec.ChainLabel + "," + jobspec.AttemptLabel, Limit: 500}
	found := make(map[string]struct{})
	for {
		list, err := b.jobs.List(read, options)
		if err != nil {
			return nil, err
		}
		for _, job := range list.Items {
			if job.Spec.Template.Spec.ServiceAccountName != b.config.serviceAccount {
				continue
			}
			found[job.Name] = struct{}{}
			if !codegraphJobFinished(&job) && job.CreationTimestamp.Time.Before(cutoff) {
				b.queueCandidates[string(job.UID)] = job.Labels[jobspec.ChainLabel]
			}
		}
		if list.Continue == "" {
			b.jobsRead = true
			return found, nil
		}
		options.Continue = list.Continue
	}
}

func codegraphJobFinished(job *batchv1.Job) bool {
	return slices.ContainsFunc(job.Status.Conditions, func(condition batchv1.JobCondition) bool {
		return condition.Status == corev1.ConditionTrue && (condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed)
	})
}

func (b *codegraphBackend) CreateJob(ctx context.Context, request codegraphsched.JobRequest, ownsLease func() error) error {
	if request.HasLegacySourceBundle() {
		return fmt.Errorf("%w: creating a Job requires a source bundle key tied to the pinned inputs", codegraphsched.ErrJobRefused)
	}
	job, err := b.render(request, false)
	if err != nil {
		return err
	}
	create, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	if request.Test {
		if err := testguard.VerifyMarkers(create, b.store.Client, b.config.test); err != nil {
			return fmt.Errorf("verify test buckets before creating %s: %w", request.Name, err)
		}
	}
	if err := ownsLease(); err != nil {
		return err
	}
	_, err = b.jobs.Create(context.WithValue(create, codegraphLeaseCheckKey{}, ownsLease), job, metav1.CreateOptions{})
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	existing, err := b.jobs.Get(create, job.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	_, err = b.adoptJob(create, job, existing, ownsLease)
	return err
}

func (b *codegraphBackend) AdoptJob(ctx context.Context, request codegraphsched.JobRequest, ownsLease func() error) (codegraphsched.Job, error) {
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	existing, err := b.jobs.Get(read, request.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return codegraphsched.Job{}, codegraphsched.ErrJobMissing
	}
	if err != nil {
		return codegraphsched.Job{}, err
	}
	job, err := b.render(request, false)
	if err != nil {
		return codegraphsched.Job{}, err
	}
	return b.adoptJob(read, job, existing, ownsLease)
}

func (b *codegraphBackend) adoptJob(ctx context.Context, job, existing *batchv1.Job, ownsLease func() error) (codegraphsched.Job, error) {
	if existing.Name != job.Name || existing.Namespace != job.Namespace ||
		existing.Labels[jobspec.ChainLabel] != job.Labels[jobspec.ChainLabel] ||
		existing.Labels[jobspec.AttemptLabel] != job.Labels[jobspec.AttemptLabel] ||
		existing.Spec.Template.Spec.ServiceAccountName != b.config.serviceAccount {
		return codegraphsched.Job{}, fmt.Errorf("%w: Job %s exists with another owner", codegraphsched.ErrJobRefused, job.Name)
	}
	want, err := codegraphJobSpecHash(job)
	if err != nil {
		return codegraphsched.Job{}, err
	}
	observed, err := b.normalizeCodegraphAdmission(ctx, existing)
	if err != nil {
		return codegraphsched.Job{}, err
	}
	found, err := codegraphJobSpecHash(observed)
	if err != nil {
		return codegraphsched.Job{}, err
	}
	if found != want {
		slog.WarnContext(ctx, "job-spec-mismatch", "job", job.Name, "uid", existing.UID,
			"expected", fmt.Sprintf("%x", want), "observed", fmt.Sprintf("%x", found))
		if existing.UID == "" || existing.ResourceVersion == "" {
			return codegraphsched.Job{}, fmt.Errorf("cannot delete mismatched Job %s without its UID and resource version", job.Name)
		}
		if err := ownsLease(); err != nil {
			return codegraphsched.Job{}, err
		}
		remove := context.WithValue(ctx, codegraphLeaseCheckKey{}, ownsLease)
		err := b.jobs.Delete(remove, existing.Name, metav1.DeleteOptions{
			Preconditions:     &metav1.Preconditions{UID: &existing.UID, ResourceVersion: &existing.ResourceVersion},
			PropagationPolicy: new(metav1.DeletePropagationBackground),
		})
		if err != nil && !apierrors.IsNotFound(err) {
			return codegraphsched.Job{}, fmt.Errorf("delete mismatched Job %s: %w", job.Name, err)
		}
		return codegraphsched.Job{}, fmt.Errorf("%w: job-spec-mismatch: Job %s expected=%x observed=%x", codegraphsched.ErrJobRefused, job.Name, want, found)
	}
	return codegraphsched.Job{Finished: codegraphJobFinished(existing)}, nil
}

func codegraphJobSpecHash(job *batchv1.Job) ([sha256.Size]byte, error) {
	spec := job.Spec.DeepCopy()
	if spec.ManagedBy != nil && *spec.ManagedBy == codegraphMultiKueue {
		spec.ManagedBy = nil
	}
	spec.Suspend = nil
	if spec.Completions == nil && spec.Parallelism == nil {
		spec.Completions = new(int32(1))
	}
	if spec.Parallelism == nil {
		spec.Parallelism = new(int32(1))
	}
	if spec.CompletionMode == nil {
		spec.CompletionMode = new(batchv1.NonIndexedCompletion)
	}
	if spec.ManualSelector == nil || !*spec.ManualSelector {
		spec.ManualSelector = nil
		if job.UID != "" {
			if spec.Selector != nil && len(spec.Selector.MatchExpressions) == 0 &&
				len(spec.Selector.MatchLabels) == 1 && spec.Selector.MatchLabels[batchv1.ControllerUidLabel] == string(job.UID) {
				spec.Selector = nil
			}
			for _, label := range []string{"controller-uid", batchv1.ControllerUidLabel} {
				if spec.Template.Labels[label] == string(job.UID) {
					delete(spec.Template.Labels, label)
				}
			}
			for _, label := range []string{"job-name", batchv1.JobNameLabel} {
				if spec.Template.Labels[label] == job.Name {
					delete(spec.Template.Labels, label)
				}
			}
		}
	}
	pod := &spec.Template.Spec
	if pod.ServiceAccountName == "" {
		pod.ServiceAccountName = pod.DeprecatedServiceAccount
	}
	pod.DeprecatedServiceAccount = ""
	if pod.DNSPolicy == "" {
		pod.DNSPolicy = corev1.DNSClusterFirst
	}
	if pod.SecurityContext == nil {
		pod.SecurityContext = &corev1.PodSecurityContext{}
	}
	if pod.SchedulerName == "" {
		pod.SchedulerName = corev1.DefaultSchedulerName
	}
	for i := range pod.Containers {
		fillCodegraphContainerDefaults(&pod.Containers[i])
	}
	var prebuiltWorkload *string
	if name, exists := job.Labels[codegraphPrebuiltWorkloadLabel]; exists {
		prebuiltWorkload = &name
	}
	body, err := json.Marshal(struct {
		Queue            string
		PrebuiltWorkload *string
		Spec             *batchv1.JobSpec
	}{job.Labels[codegraphQueueLabel], prebuiltWorkload, spec})
	if err != nil {
		return [sha256.Size]byte{}, fmt.Errorf("encode Job %s spec: %w", job.Name, err)
	}
	return sha256.Sum256(body), nil
}

func fillCodegraphContainerDefaults(container *corev1.Container) {
	if container.ImagePullPolicy == "" {
		image, _, digest := strings.Cut(container.Image, "@")
		tag := image[strings.LastIndexByte(image, '/')+1:]
		container.ImagePullPolicy = corev1.PullIfNotPresent
		if strings.HasSuffix(tag, ":latest") || !digest && !strings.Contains(tag, ":") {
			container.ImagePullPolicy = corev1.PullAlways
		}
	}
	if container.TerminationMessagePath == "" {
		container.TerminationMessagePath = corev1.TerminationMessagePathDefault
	}
	if container.TerminationMessagePolicy == "" {
		container.TerminationMessagePolicy = corev1.TerminationMessageReadFile
	}
	for i := range container.Env {
		if value := container.Env[i].ValueFrom; value != nil && value.FieldRef != nil && value.FieldRef.APIVersion == "" {
			value.FieldRef.APIVersion = "v1"
		}
	}
}
