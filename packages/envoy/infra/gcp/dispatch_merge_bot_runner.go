package gcp

// The merge bot's runner (cmd/merge-bot-runner), only with mergeBotRunnerImage: one runner for each
// architecture, which tests the merge bot's staging pushes with Bazel on the executor service the
// operator's file names. This file holds its inputs' refusals (resolveDispatchMergeBotRunner), its
// names, and each architecture's StatefulSet, Service and policy rules (dispatchMergeBotRunner's
// methods); newDispatchKubernetes registers them beside the merge window's conflict worker.

import (
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const (
	// dispatchMergeBotRunnerAPIPort is the runner's private API (MERGE_BOT_RUNNER_LISTEN), which
	// the merge bot calls from the app's pods, and dispatchMergeBotRunnerPublicPort its public
	// archive listener (MERGE_BOT_RUNNER_PUBLIC_LISTEN), which the deployment's entrance reaches.
	// The component renders both settings, since its Service, its policy and its probes name these
	// ports.
	dispatchMergeBotRunnerAPIPort    = 8790
	dispatchMergeBotRunnerPublicPort = 8791
	// dispatchMergeBotRunnerWorkdir is where each runner mounts its volume,
	// MERGE_BOT_RUNNER_WORKDIR: its checkout, Bazel's output base, its run records and its spool.
	dispatchMergeBotRunnerWorkdir = "/var/lib/merge-bot-runner"
	// The operator's file and the URL key, each the one key of its Secret mounted read-only in a
	// directory of its own, as the file MERGE_BOT_RUNNER_BAZELRC and MERGE_BOT_RUNNER_URL_KEY_FILE
	// name. The key is fixed, so an input names a Secret alone.
	dispatchMergeBotRunnerBazelrcDir = "/etc/merge-bot-runner/bazelrc"
	dispatchMergeBotRunnerBazelrcKey = "bazelrc"
	dispatchMergeBotRunnerURLKeyDir  = "/etc/merge-bot-runner/url-key"
	dispatchMergeBotRunnerURLKeyKey  = "key"
	// dispatchMergeBotRunnerSecretMode lets the files' owner, root, and the pod's fsGroup, the
	// runner's own group, read each mounted Secret, and nobody write it.
	dispatchMergeBotRunnerSecretMode = 0o440
	// dispatchMergeBotRunnerUID is the image's own user and group
	// (merge-bot-runner.Dockerfile's USER 10001:10001), which the container runs as
	// (restrictedPodSecurity) and which owns the volume (fsGroup).
	dispatchMergeBotRunnerUID = 10001
	// dispatchMergeBotRunnerEphemeralStorage bounds what the container writes outside its volume:
	// /tmp, an emptyDir the scripts the runner runs make their scratch files in, since the root
	// filesystem is read-only, and the container's log. Everything a run keeps is on the volume.
	dispatchMergeBotRunnerEphemeralStorage = "4Gi"
	// The three sizes' defaults, the plan's (INFRA-6469, t-re-runner): those of the client pod the
	// runner's timing was measured on.
	defaultDispatchMergeBotRunnerVolumeGiB = 200
	defaultDispatchMergeBotRunnerCPU       = 16
	defaultDispatchMergeBotRunnerMemoryGiB = 48
	// maxDispatchMergeBotRunnerVolumeGiB is a persistent disk's largest size, 64 TiB.
	maxDispatchMergeBotRunnerVolumeGiB = 65536
)

// dispatchMergeBotRunnerArch is one architecture's runner: arch, the runner's own name for it
// (MERGE_BOT_RUNNER_ARCH, which it holds to the host's uname -m), node, Kubernetes' name for it
// (kubernetes.io/arch), and suffix, the end of its objects' names, a DNS label's part.
type dispatchMergeBotRunnerArch struct{ arch, node, suffix string }

// dispatchMergeBotRunnerArches are the two runners, in the order they register.
var dispatchMergeBotRunnerArches = []dispatchMergeBotRunnerArch{
	{arch: "x86_64", node: "amd64", suffix: "x86-64"},
	{arch: "arm64", node: "arm64", suffix: "arm64"},
}

// mergeBotRunnerProjectTokenRule is a Legion project token as Legion writes it in its subjects:
// lower-case letters and digits (claim.ProjectToken, contracts' legionTokenProject).
var mergeBotRunnerProjectTokenRule = regexp.MustCompile(`^[a-z0-9]+$`)

// dispatchMergeBotRunner is the runner as the resolver took it, nil without mergeBotRunnerImage.
type dispatchMergeBotRunner struct {
	repo, bazelrcSecret, urlKeySecret, projectToken string
	// images is each running architecture's image, by arch: x86_64's always, arm64's only where
	// mergeBotRunnerArm64Image names one, so no arm64 runner rolls an image that holds no proven
	// arm64 build.
	images map[string]string
	// publicURLs is each running architecture's public base URL, by arch.
	publicURLs map[string]string
	// peerNamespace or peerCIDRs, exactly one of them, is the archive peer.
	peerNamespace string
	peerCIDRs     []string
	excludeTags   []string
	volumeGiB     int
	cpu           int
	memoryGiB     int
}

// dispatchMergeBotRunnerAccount is the ServiceAccount both runners run under, whose projected
// token for natsAudience is the runners' NATS identity: one account, so the broker lists one
// entry of kind merge-bot-runner.
func dispatchMergeBotRunnerAccount(s dispatchSettings) string {
	return s.hostname + "-merge-bot-runner"
}

// dispatchMergeBotRunnerName is one architecture's StatefulSet, Service and NetworkPolicy, and its
// pod's app label: <hostname>-merge-bot-runner-<suffix>. At most 48 characters with the
// hostname's 26, so the StatefulSet's revision label and its claim's name stay within 63.
func dispatchMergeBotRunnerName(s dispatchSettings, a dispatchMergeBotRunnerArch) string {
	return dispatchMergeBotRunnerAccount(s) + "-" + a.suffix
}

// arches are the architectures whose runner the component registers, in the order they register:
// x86_64, and arm64 where its image is set.
func (r *dispatchMergeBotRunner) arches() []dispatchMergeBotRunnerArch {
	var out []dispatchMergeBotRunnerArch
	for _, a := range dispatchMergeBotRunnerArches {
		if r.images[a.arch] != "" {
			out = append(out, a)
		}
	}
	return out
}

// resolveDispatchMergeBotRunner holds the runner's inputs to what the runner, Kubernetes and the
// broker take, before anything registers, each refusal a core.InputError naming the input. Without
// mergeBotRunnerImage every other input of the runner is refused, since nothing reads it. With it,
// each image must be pinned by digest; natsAudience is required, since the runner's NATS identity
// is its ServiceAccount's projected token for that audience; the repository, both Secrets, a
// public URL for each running architecture, the archive peer and the project token are required;
// and each value is held to its reader's rule. The x86_64 runner runs with mergeBotRunnerImage,
// and the arm64 runner only with mergeBotRunnerArm64Image: a release's arm64 build is proven only
// by the release workflow's arm64 job, so the deployment names its digest once that job built it,
// and until then no arm64 StatefulSet rolls an image that may hold no arm64 build. A public URL
// is never quoted: it could carry a credential.
func resolveDispatchMergeBotRunner(args *DispatchArgs) (*dispatchMergeBotRunner, error) {
	if args.MergeBotRunnerImage == "" {
		for _, in := range []dispatchInput{
			{"mergeBotRunnerArm64Image", args.MergeBotRunnerArm64Image != ""},
			{"mergeBotRunnerRepo", args.MergeBotRunnerRepo != ""},
			{"mergeBotRunnerBazelrcSecret", args.MergeBotRunnerBazelrcSecret != ""},
			{"mergeBotRunnerURLKeySecret", args.MergeBotRunnerURLKeySecret != ""},
			{"mergeBotRunnerPublicURLs", len(args.MergeBotRunnerPublicURLs) > 0},
			{"mergeBotRunnerArchivePeer", args.MergeBotRunnerArchivePeer != nil},
			{"mergeBotRunnerProjectToken", args.MergeBotRunnerProjectToken != ""},
			{"mergeBotRunnerExcludeTags", len(args.MergeBotRunnerExcludeTags) > 0},
			{"mergeBotRunnerVolumeGiB", args.MergeBotRunnerVolumeGiB != nil},
			{"mergeBotRunnerCPU", args.MergeBotRunnerCPU != nil},
			{"mergeBotRunnerMemoryGiB", args.MergeBotRunnerMemoryGiB != nil},
		} {
			if in.set {
				return nil, core.InputErrorf(in.input, "%s configures the merge bot's runner, which only mergeBotRunnerImage runs: set mergeBotRunnerImage, or unset %s", in.input, in.input)
			}
		}
		return nil, nil
	}
	for _, image := range []struct{ input, value string }{
		{"mergeBotRunnerImage", args.MergeBotRunnerImage},
		{"mergeBotRunnerArm64Image", args.MergeBotRunnerArm64Image},
	} {
		if image.value != "" && !imageRule.MatchString(image.value) {
			return nil, core.InputErrorf(image.input, "%s %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", image.input, image.value)
		}
	}
	if args.NatsAudience == "" {
		return nil, core.InputErrorf("natsAudience", "natsAudience is required when mergeBotRunnerImage is set: each runner publishes its run events as its own NATS identity, the projected token of ServiceAccount <hostname>-merge-bot-runner for that audience, which the NATS auth service admits")
	}
	for _, in := range []dispatchInput{
		{"mergeBotRunnerRepo", args.MergeBotRunnerRepo != ""},
		{"mergeBotRunnerBazelrcSecret", args.MergeBotRunnerBazelrcSecret != ""},
		{"mergeBotRunnerURLKeySecret", args.MergeBotRunnerURLKeySecret != ""},
		{"mergeBotRunnerPublicURLs", len(args.MergeBotRunnerPublicURLs) > 0},
		{"mergeBotRunnerArchivePeer", args.MergeBotRunnerArchivePeer != nil},
		{"mergeBotRunnerProjectToken", args.MergeBotRunnerProjectToken != ""},
	} {
		if !in.set {
			return nil, core.InputErrorf(in.input, "%s is required when mergeBotRunnerImage is set", in.input)
		}
	}
	r := &dispatchMergeBotRunner{
		images:        map[string]string{"x86_64": args.MergeBotRunnerImage, "arm64": args.MergeBotRunnerArm64Image},
		repo:          args.MergeBotRunnerRepo,
		bazelrcSecret: args.MergeBotRunnerBazelrcSecret, urlKeySecret: args.MergeBotRunnerURLKeySecret,
		projectToken: args.MergeBotRunnerProjectToken, publicURLs: map[string]string{},
		excludeTags: args.MergeBotRunnerExcludeTags,
	}
	if err := conflicts.CheckRepo(strings.ToLower(r.repo)); err != nil {
		return nil, core.InputErrorf("mergeBotRunnerRepo", "mergeBotRunnerRepo %q %v", r.repo, err)
	}
	for _, secret := range []struct{ input, name string }{
		{"mergeBotRunnerBazelrcSecret", r.bazelrcSecret},
		{"mergeBotRunnerURLKeySecret", r.urlKeySecret},
	} {
		if !dnsSubdomain(secret.name) {
			return nil, core.InputErrorf(secret.input, "%s %q must be a DNS subdomain", secret.input, secret.name)
		}
	}
	if err := r.takePublicURLs(args.MergeBotRunnerPublicURLs); err != nil {
		return nil, err
	}
	if err := r.takeArchivePeer(args.MergeBotRunnerArchivePeer); err != nil {
		return nil, err
	}
	if !mergeBotRunnerProjectTokenRule.MatchString(r.projectToken) {
		return nil, core.InputErrorf("mergeBotRunnerProjectToken", "mergeBotRunnerProjectToken %q must be a Legion project token: lowercase letters and digits, as the project's Legion deployment writes it in its subjects", r.projectToken)
	}
	for i, tag := range r.excludeTags {
		if tag == "" || strings.Contains(tag, ",") || holdsSpaceOrControl(tag) {
			return nil, core.InputErrorf("mergeBotRunnerExcludeTags", "mergeBotRunnerExcludeTags[%d] %q must be one Bazel tag: not empty, with no comma, whitespace or control character, since MERGE_BOT_RUNNER_EXCLUDE_TAGS joins them with commas", i, tag)
		}
	}
	var err error
	if r.volumeGiB, err = dispatchMergeBotRunnerSize("mergeBotRunnerVolumeGiB", args.MergeBotRunnerVolumeGiB, defaultDispatchMergeBotRunnerVolumeGiB); err != nil {
		return nil, err
	}
	if r.volumeGiB < 2 || r.volumeGiB > maxDispatchMergeBotRunnerVolumeGiB {
		return nil, core.InputErrorf("mergeBotRunnerVolumeGiB", "mergeBotRunnerVolumeGiB %d must be from 2 to %d: the spool takes half the volume, at least 1 GiB, and a persistent disk holds at most 64 TiB", r.volumeGiB, maxDispatchMergeBotRunnerVolumeGiB)
	}
	if r.cpu, err = dispatchMergeBotRunnerSize("mergeBotRunnerCPU", args.MergeBotRunnerCPU, defaultDispatchMergeBotRunnerCPU); err != nil {
		return nil, err
	}
	if r.memoryGiB, err = dispatchMergeBotRunnerSize("mergeBotRunnerMemoryGiB", args.MergeBotRunnerMemoryGiB, defaultDispatchMergeBotRunnerMemoryGiB); err != nil {
		return nil, err
	}
	return r, nil
}

// dispatchMergeBotRunnerSize is the size input names: fallback unset, the value given otherwise,
// refused below 1.
func dispatchMergeBotRunnerSize(input string, value *int, fallback int) (int, error) {
	if value == nil {
		return fallback, nil
	}
	if *value < 1 {
		return 0, core.InputErrorf(input, "%s %d is below 1; leave it unset for %d", input, *value, fallback)
	}
	return *value, nil
}

// takePublicURLs holds urls to one https origin for each running architecture and no other key:
// a host and an optional port, no path, since the public listener serves /a/<digest> at its root,
// and no user, password, query or fragment. A URL of an architecture that runs no runner is
// refused, since nothing reads it. The two must differ, since each runner serves only its own
// archives. No refusal quotes a URL.
func (r *dispatchMergeBotRunner) takePublicURLs(urls map[string]string) error {
	for arch := range urls {
		if !slices.ContainsFunc(dispatchMergeBotRunnerArches, func(a dispatchMergeBotRunnerArch) bool { return a.arch == arch }) {
			return core.InputErrorf("mergeBotRunnerPublicURLs", "mergeBotRunnerPublicURLs names %q, which is no runner's architecture: x86_64 or arm64", arch)
		}
		if r.images[arch] == "" {
			return core.InputErrorf("mergeBotRunnerPublicURLs", "mergeBotRunnerPublicURLs names %s, whose runner runs only with mergeBotRunnerArm64Image: set it, or unset that URL", arch)
		}
	}
	for _, a := range r.arches() {
		raw, ok := urls[a.arch]
		if !ok {
			return core.InputErrorf("mergeBotRunnerPublicURLs", "mergeBotRunnerPublicURLs names no URL for %s: each runner gives the merge bot archive URLs under its own public base URL", a.arch)
		}
		u, err := url.Parse(raw)
		if holdsSpaceOrControl(raw) || err != nil || u.Scheme != "https" || u.Hostname() == "" {
			return core.InputErrorf("mergeBotRunnerPublicURLs", "mergeBotRunnerPublicURLs[%s] must be an https URL with a host, and no whitespace or control character (not echoed)", a.arch)
		}
		if urlCarriesExtras(raw, u) {
			return core.InputErrorf("mergeBotRunnerPublicURLs", "mergeBotRunnerPublicURLs[%s] must carry no user, password, query or fragment (not echoed)", a.arch)
		}
		if u.Path != "" || u.RawPath != "" {
			return core.InputErrorf("mergeBotRunnerPublicURLs", "mergeBotRunnerPublicURLs[%s] must have no path, a trailing / included: the runner's public listener serves /a/<digest> at its root (not echoed)", a.arch)
		}
		r.publicURLs[a.arch] = raw
	}
	if len(r.publicURLs) == 2 && r.publicURLs["x86_64"] == r.publicURLs["arm64"] {
		return core.InputErrorf("mergeBotRunnerPublicURLs", "mergeBotRunnerPublicURLs gives x86_64 and arm64 the same URL: each runner serves only its own archives, so each needs a route of its own")
	}
	return nil
}

// takeArchivePeer holds the archive peer to exactly one of its two forms: a namespace, a DNS label,
// or CIDRs, each written as the network it names and longer than /0, as loadBalancerSourceRanges
// is held (refuseDispatchEntrance), since 0.0.0.0/0 would admit every address to the listener.
func (r *dispatchMergeBotRunner) takeArchivePeer(peer *DispatchMergeBotRunnerArchivePeerArgs) error {
	if (peer.Namespace == "") == (len(peer.Cidrs) == 0) {
		return core.InputErrorf("mergeBotRunnerArchivePeer", "mergeBotRunnerArchivePeer must set exactly one of namespace and cidrs: the namespace of the deployment's in-cluster entrance, or the ranges its load balancer reaches the runners from")
	}
	if peer.Namespace != "" {
		if !dnsLabel(peer.Namespace) {
			return core.InputErrorf("mergeBotRunnerArchivePeer.namespace", "mergeBotRunnerArchivePeer.namespace %q must be a DNS label", peer.Namespace)
		}
		r.peerNamespace = peer.Namespace
		return nil
	}
	for i, cidr := range peer.Cidrs {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			return core.InputErrorf("mergeBotRunnerArchivePeer.cidrs", "mergeBotRunnerArchivePeer.cidrs[%d] %q must be a CIDR, such as 130.211.0.0/22", i, cidr)
		}
		if network.String() != cidr {
			return core.InputErrorf("mergeBotRunnerArchivePeer.cidrs", "mergeBotRunnerArchivePeer.cidrs[%d] %q must be written as the network it names, %s", i, cidr, network)
		}
		if ones, _ := network.Mask.Size(); ones == 0 {
			return core.InputErrorf("mergeBotRunnerArchivePeer.cidrs", "mergeBotRunnerArchivePeer.cidrs[%d] %q admits every address to the public archive listener: name the entrance's own ranges", i, cidr)
		}
	}
	r.peerCIDRs = peer.Cidrs
	return nil
}

// archivePeers is the policy's sources on the public port: every pod of the peer's namespace, or
// one ipBlock for each of its CIDRs.
func (r *dispatchMergeBotRunner) archivePeers() networkingv1.NetworkPolicyPeerArray {
	if r.peerNamespace != "" {
		return namespacePeers([]string{r.peerNamespace})
	}
	return ipBlockPeers(r.peerCIDRs)
}

// statefulSet is one architecture's StatefulSet: one pod (pod), placed on a node of that
// architecture, and its volume from the claim template work, mergeBotRunnerVolumeGiB of
// ReadWriteOnce storage of the cluster's default class, which outlives the pod, so a restarted
// runner keeps its checkout, its Bazel output base, its run records and its spool. The template
// carries safe-to-evict false, since no budget covers the pod and an eviction ends the run it
// holds (safeToEvictAnnotation). Kubernetes keeps the claim when the StatefulSet is deleted.
func (r *dispatchMergeBotRunner) statefulSet(meta *metav1.ObjectMetaArgs, name string, pod corev1.PodSpecArgs) *appsv1.StatefulSetArgs {
	selector := &metav1.LabelSelectorArgs{MatchLabels: pulumi.StringMap{"app": pulumi.String(name)}}
	return &appsv1.StatefulSetArgs{
		Metadata: meta,
		Spec: appsv1.StatefulSetSpecArgs{
			Replicas:    pulumi.Int(1),
			ServiceName: pulumi.String(name),
			Selector:    selector,
			Template: corev1.PodTemplateSpecArgs{
				Metadata: &metav1.ObjectMetaArgs{
					Labels:      pulumi.StringMap{"app": pulumi.String(name)},
					Annotations: pulumi.StringMap{safeToEvictAnnotation: pulumi.String("false")},
				},
				Spec: pod,
			},
			VolumeClaimTemplates: corev1.PersistentVolumeClaimTypeArray{corev1.PersistentVolumeClaimTypeArgs{
				Metadata: &metav1.ObjectMetaArgs{Name: pulumi.String("work")},
				Spec: &corev1.PersistentVolumeClaimSpecArgs{
					AccessModes: pulumi.StringArray{pulumi.String("ReadWriteOnce")},
					Resources:   &corev1.VolumeResourceRequirementsArgs{Requests: pulumi.StringMap{"storage": pulumi.String(strconv.Itoa(r.volumeGiB) + "Gi")}},
				},
			}},
		},
	}
}

// service is one architecture's Service: the API port and the public port, each named, which a
// Service of two ports requires.
func (r *dispatchMergeBotRunner) service(meta *metav1.ObjectMetaArgs, name string) *corev1.ServiceArgs {
	return &corev1.ServiceArgs{
		Metadata: meta,
		Spec: &corev1.ServiceSpecArgs{
			Selector: pulumi.StringMap{"app": pulumi.String(name)},
			Ports: corev1.ServicePortArray{
				corev1.ServicePortArgs{Name: pulumi.String("api"), Port: pulumi.Int(dispatchMergeBotRunnerAPIPort), TargetPort: pulumi.Int(dispatchMergeBotRunnerAPIPort)},
				corev1.ServicePortArgs{Name: pulumi.String("public"), Port: pulumi.Int(dispatchMergeBotRunnerPublicPort), TargetPort: pulumi.Int(dispatchMergeBotRunnerPublicPort)},
			},
		},
	}
}

// pod is one architecture's pod, under ServiceAccount account: the image's own non-root user with
// a read-only root filesystem, on a node of the architecture a, with no automounted token. Its
// volumes are the claim template's work at MERGE_BOT_RUNNER_WORKDIR, the operator's file and the
// URL key, each the one key of its Secret mounted read-only, the projected token of the pod's own
// ServiceAccount for natsAudience (natsTokenCredential), which MERGE_BOT_RUNNER_NATS_TOKEN_FILE
// names, and an emptyDir at /tmp. The volume's ownership is changed only when its root's does not
// match (OnRootMismatch), since a recursive change over a warm checkout at every start would take
// minutes. Its probes only ask that the API port accepts a connection: GET /v1/health asks the
// executor service, and an executor's outage must not restart a runner. Its NATS settings are the
// app's (newDispatchKubernetes): natsURL, the remote opt-in, and socks5Proxy, the front door's
// proxy, where it is not "".
func (r *dispatchMergeBotRunner) pod(s dispatchSettings, a dispatchMergeBotRunnerArch, account string, natsURL pulumi.StringOutput, socks5Proxy string) corev1.PodSpecArgs {
	_, token := natsTokenCredential(s.natsAudience)
	env := corev1.EnvVarArray{
		valueEnv("MERGE_BOT_RUNNER_REPO", r.repo),
		valueEnv("MERGE_BOT_RUNNER_ARCH", a.arch),
		valueEnv("MERGE_BOT_RUNNER_WORKDIR", dispatchMergeBotRunnerWorkdir),
		valueEnv("MERGE_BOT_RUNNER_BAZELRC", dispatchMergeBotRunnerBazelrcDir+"/"+dispatchMergeBotRunnerBazelrcKey),
		valueEnv("MERGE_BOT_RUNNER_URL_KEY_FILE", dispatchMergeBotRunnerURLKeyDir+"/"+dispatchMergeBotRunnerURLKeyKey),
		valueEnv("MERGE_BOT_RUNNER_PUBLIC_URL", r.publicURLs[a.arch]),
		valueEnv("MERGE_BOT_RUNNER_SPOOL_LIMIT_GIB", strconv.Itoa(r.volumeGiB/2)),
	}
	if len(r.excludeTags) > 0 {
		env = append(env, valueEnv("MERGE_BOT_RUNNER_EXCLUDE_TAGS", strings.Join(r.excludeTags, ",")))
	}
	env = append(env,
		valueEnv("MERGE_BOT_RUNNER_LISTEN", ":"+strconv.Itoa(dispatchMergeBotRunnerAPIPort)),
		valueEnv("MERGE_BOT_RUNNER_PUBLIC_LISTEN", ":"+strconv.Itoa(dispatchMergeBotRunnerPublicPort)),
		valueEnv("MERGE_BOT_RUNNER_PROJECT_TOKEN", r.projectToken),
		valueEnv("MERGE_BOT_RUNNER_NATS_TOKEN_FILE", natsCredentialDir+"/"+natsTokenFile),
		// The runner reads NATS_URLS and ENVOY_NATS_SOCKS5_PROXY; its publisher allows the remote
		// bus in the environment of its own connection, so the pod needs no
		// ENVOY_ALLOW_REMOTE_NATS.
		corev1.EnvVarArgs{Name: pulumi.String("NATS_URLS"), Value: natsURL},
	)
	if socks5Proxy != "" {
		env = append(env, valueEnv("ENVOY_NATS_SOCKS5_PROXY", socks5Proxy))
	}
	probe := func(periodSeconds, failureThreshold int) *corev1.ProbeArgs {
		return &corev1.ProbeArgs{
			TcpSocket:     &corev1.TCPSocketActionArgs{Port: pulumi.Int(dispatchMergeBotRunnerAPIPort)},
			PeriodSeconds: pulumi.Int(periodSeconds), FailureThreshold: pulumi.Int(failureThreshold),
		}
	}
	secretVolume := func(name, secret, key string) corev1.VolumeArgs {
		return corev1.VolumeArgs{Name: pulumi.String(name), Secret: &corev1.SecretVolumeSourceArgs{
			SecretName:  pulumi.String(secret),
			DefaultMode: pulumi.Int(dispatchMergeBotRunnerSecretMode),
			Items:       corev1.KeyToPathArray{corev1.KeyToPathArgs{Key: pulumi.String(key), Path: pulumi.String(key)}},
		}}
	}
	podSecurity := restrictedPodSecurity(dispatchMergeBotRunnerUID)
	podSecurity.FsGroup = pulumi.Int(dispatchMergeBotRunnerUID)
	podSecurity.FsGroupChangePolicy = pulumi.String("OnRootMismatch")
	containerSecurity := restrictedContainerSecurity()
	containerSecurity.ReadOnlyRootFilesystem = pulumi.Bool(true)
	return corev1.PodSpecArgs{
		ServiceAccountName:           pulumi.String(account),
		AutomountServiceAccountToken: pulumi.Bool(false),
		EnableServiceLinks:           pulumi.Bool(false),
		NodeSelector:                 pulumi.StringMap{"kubernetes.io/arch": pulumi.String(a.node)},
		SecurityContext:              podSecurity,
		Containers: corev1.ContainerArray{corev1.ContainerArgs{
			Name: pulumi.String("merge-bot-runner"), Image: pulumi.String(r.images[a.arch]),
			Resources: sizedResources(strconv.Itoa(r.cpu), strconv.Itoa(r.memoryGiB)+"Gi", dispatchMergeBotRunnerEphemeralStorage),
			Env:       env,
			Ports: corev1.ContainerPortArray{
				corev1.ContainerPortArgs{Name: pulumi.String("api"), ContainerPort: pulumi.Int(dispatchMergeBotRunnerAPIPort)},
				corev1.ContainerPortArgs{Name: pulumi.String("public"), ContainerPort: pulumi.Int(dispatchMergeBotRunnerPublicPort)},
			},
			StartupProbe: probe(5, 60), LivenessProbe: probe(10, 6), ReadinessProbe: probe(5, 2),
			VolumeMounts: corev1.VolumeMountArray{
				corev1.VolumeMountArgs{Name: pulumi.String("work"), MountPath: pulumi.String(dispatchMergeBotRunnerWorkdir)},
				corev1.VolumeMountArgs{Name: pulumi.String("bazelrc"), MountPath: pulumi.String(dispatchMergeBotRunnerBazelrcDir), ReadOnly: pulumi.Bool(true)},
				corev1.VolumeMountArgs{Name: pulumi.String("url-key"), MountPath: pulumi.String(dispatchMergeBotRunnerURLKeyDir), ReadOnly: pulumi.Bool(true)},
				natsCredentialMount(token),
				corev1.VolumeMountArgs{Name: pulumi.String("tmp"), MountPath: pulumi.String("/tmp")},
			},
			SecurityContext: containerSecurity,
		}},
		Volumes: corev1.VolumeArray{
			secretVolume("bazelrc", r.bazelrcSecret, dispatchMergeBotRunnerBazelrcKey),
			secretVolume("url-key", r.urlKeySecret, dispatchMergeBotRunnerURLKeyKey),
			token,
			corev1.VolumeArgs{Name: pulumi.String("tmp"), EmptyDir: &corev1.EmptyDirVolumeSourceArgs{}},
		},
	}
}
