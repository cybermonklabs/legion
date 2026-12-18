package gcp

import (
	"strings"

	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	policyv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/policy/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	// clusteredHubListenerPreStopSeconds is the listener's preStop wait, the one gcp:Dispatch's
	// listener takes (sleepPreStop): it holds the pod open while its removal from its Service's
	// endpoints reaches every node's proxy, so a connection a node still forwards is still
	// answered. The 25 s it was existed only to outlast the tailscale container's drain in the
	// same pod; the listener has a pod of its own now.
	clusteredHubListenerPreStopSeconds = 5
	// clusteredHubListenerShutdownSeconds is the longest the session listener takes to stop on its
	// SIGTERM: the HTTP server's 10 s, the role lane's 5 s (a 3 s drain of the lane's own client,
	// and the 2 s it waits for the stream to acknowledge the forwards its handler handed over,
	// roleForwardTimeout, roleLane.drain) and the NATS connection's 13 s drain, run one after
	// another. The listener holds the three as stopHTTPGrace, stopLaneGrace and stopClientDrain,
	// summed as stopBudget
	// (packages/envoy/cmd/listener/main.go); this module is a Go module of its own and cannot
	// import them, so the number is written again here and the two listener pod goldens are held
	// to stopBudget by the listener's own TestListenerPodGracesCoverTheStopBudget.
	clusteredHubListenerShutdownSeconds = 10 + 5 + 13
	// clusteredHubListenerGraceSeconds is the listener pod's terminationGracePeriodSeconds: the
	// preStop wait and the listener's own stop (5 + 28 = 33 s) with the margin listenerGraceMargin
	// names (packages/envoy/cmd/listener/main.go), which is the + 7 below: this module cannot
	// import package main, so the listener's own TestListenerPodGracesCoverTheStopBudget holds
	// each rendered pod's grace, less its preStop wait, less the budget, equal to it. That 28 s is
	// clusteredHubListenerShutdownSeconds above, whose three deadlines (the HTTP stop, the role
	// lane's drain and the NATS drain) are hard, and the process exits after them. So the margin
	// covers the kubelet's own latency between the preStop hook's return and SIGTERM, the
	// container's teardown and a late tick on a loaded node, and not a listener that runs over
	// its own budget. The replacement pod stands by for the machine's delivery lease for as long
	// as it runs (packages/envoy/cmd/listener/lease.go), so no deadline of the listener's own ends
	// its wait for the durable this one holds. A longer grace costs nothing on a normal stop,
	// because the kubelet proceeds as soon as the container exits.
	clusteredHubListenerGraceSeconds = clusteredHubListenerPreStopSeconds + clusteredHubListenerShutdownSeconds + 7

	// clusteredHubListenerSeedMode is the mode of the seed file the listener's Secret volume holds
	// in the seeded mode, 0440, which the pod's fsGroup, clusteredHubTailnetUID, comes with: the
	// kubelet gives the file to root and to that group, the one the listener runs as, and adds
	// read for owner and group to the mode of a file of a read-only volume, which 0440 already
	// holds. So the file is root's, read by its owner and by the listener through its group alone,
	// and closed to group write and to others: the seed policy a reader that checks a seed file's
	// mode holds a root-owned file of a non-root reader to, the mask 0o027, accepts it, as
	// config.ReadGroupSecretPointer in packages/daemon/internal/config/files.go does. The listener
	// itself only reads the file.
	clusteredHubListenerSeedMode = 0o440
)

// clusteredHubListenerEnv is the listener container's environment: the resolver's rendering of
// core.ListenerConfig, in its order, then natsCredential, the one variable naming the listener's
// NATS credential's file (clusteredHubListenerNATSCredential), and then how the API admits a
// caller. That is the seed file mounted from the operator's Secret (NATS_NKEY_SEED_FILE) in the
// seeded mode, and in the token mode, in the same place, the file of the projected token for
// natsAudience (bus.ServiceTokenFileEnvVar), which the listener presents to the auth service as
// user "service" (internal/bus, credential). No ENVOY_API_TOKEN either way.
// A listener with a credential renders its token check, ENVOY_OIDC_ISSUER, ENVOY_OIDC_AUDIENCE and
// ENVOY_OIDC_ACCOUNTS, and every caller presents a projected ServiceAccount token of a listed
// subject, whatever the NetworkPolicy admits. One without, a tailnet.listener with no
// clientNamespaces, renders the flag that lets the API serve /v1 with no credential: its
// NetworkPolicy admits the tailnet entry's pods alone, and that is what keeps /v1 to its callers,
// since the listener serves on every address of its pod, where its API refuses to start with no
// bearer unless ENVOY_API_ALLOW_UNAUTHENTICATED is set (packages/envoy/cmd/listener/apiauth.go).
// The two never render together.
func clusteredHubListenerEnv(l *clusteredHubListener, natsCredential corev1.EnvVarArgs) corev1.EnvVarArray {
	env := append(envVars(l.env), natsCredential)
	if c := l.credential; c != nil {
		return append(env, valueEnv("ENVOY_OIDC_ISSUER", c.issuer), valueEnv("ENVOY_OIDC_AUDIENCE", c.audience),
			valueEnv("ENVOY_OIDC_ACCOUNTS", strings.Join(c.accounts, ",")))
	}
	return append(env, valueEnv("ENVOY_API_ALLOW_UNAUTHENTICATED", "1"))
}

// clusteredHubListenerNATSCredential is the listener's one NATS credential: the variable naming its
// file, which clusteredHubListenerEnv renders, the container's read-only mount of it at
// natsCredentialDir, and the pod's volume holding it. In the seeded mode that is the seed from the
// operator's Secret, by reference, with the file's mode clusteredHubListenerSeedMode, and in the
// token mode a projected token of the pod's own ServiceAccount for natsAudience, which the kubelet
// keeps fresh (natsTokenCredential).
func clusteredHubListenerNATSCredential(l *clusteredHubListener) (corev1.EnvVarArgs, corev1.VolumeMountArgs, corev1.VolumeArgs) {
	var env corev1.EnvVarArgs
	var volume corev1.VolumeArgs
	if l.natsAudience != "" {
		env, volume = natsTokenCredential(l.natsAudience)
	} else {
		env = natsSeedEnv()
		volume = corev1.VolumeArgs{Name: pulumi.String(natsSeedFile), Secret: &corev1.SecretVolumeSourceArgs{
			SecretName:  pulumi.String(l.seedSecretName),
			DefaultMode: pulumi.Int(clusteredHubListenerSeedMode),
			Items: corev1.KeyToPathArray{corev1.KeyToPathArgs{
				Key: pulumi.String(l.seedSecretKey), Path: pulumi.String(natsSeedFile),
			}},
		}}
	}
	return env, natsCredentialMount(volume), volume
}

// clusteredHubListenerSelector is the selector labels of the hub's session listener, the pod the
// tailnet hosts forward the Service's listener port to and the pods of clientNamespaces dial:
// what its workload selects, what its Service sends to and what its NetworkPolicy fences. They
// share no value of app.kubernetes.io/name or app.kubernetes.io/component with
// clusteredHubSelector or clusteredHubTailnetSelector, so no workload's selector adopts another's
// pods.
func clusteredHubListenerSelector(release string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "nats-listener",
		"app.kubernetes.io/instance":  release,
		"app.kubernetes.io/component": "listener",
	}
}

// clusteredHubListenerName is the name of the session listener's Deployment, Service,
// ServiceAccount, NetworkPolicy and PodDisruptionBudget.
func clusteredHubListenerName(release string) string {
	return release + "-listener"
}

// clusteredHubListenerPod is the session listener's pod: the listener container, with its one NATS
// credential mounted read-only (clusteredHubListenerNATSCredential): the seed from the operator's
// Secret by reference in the seeded mode, and in the token mode a projected token of the pod's own
// ServiceAccount for natsAudience, with no Secret at all. It runs as clusteredHubTailnetUID, the
// uid its image's own user has, and stops inside clusteredHubListenerGraceSeconds, which holds the
// preStop wait and the listener's own stop. In the seeded mode the pod's fsGroup is that uid too,
// which the Secret's file takes as its group (clusteredHubListenerSeedMode), and seed-stat runs
// before the listener (seedStatContainer), so the pod's log shows the seed file's attributes as
// the listener finds them. Its three probes read two routes. Startup and liveness are
// answersProbe, curl -sS of /livez, which the listener answers 204 from its first answer on without
// touching NATS: they are status-blind, so only a listener that answers nothing at all is
// restarted. A listener whose NATS does not answer, answers from its cluster's state or refuses a
// grant at its start stays up and not ready for as long as that lasts
// (packages/envoy/cmd/listener/README.md, "Start: what ends it and what it waits out"), and these
// probes leave it running, with no restart and no restart backoff, so it serves the moment its
// NATS lets it; one whose bus goes down later keeps its warm caches and repairs itself. Readiness
// is readyProbe, curl -fsS of /healthz, which reads the HTTP status and never the body, and is the
// pod's gate into its Service: the listener answers /healthz 503 "starting" until its /v1 gate is
// open, its receive loop has started and its interest copy has completed its first read
// (listenerHealth and interestCopyRead, packages/envoy/cmd/listener/healthz.go). So a new pod stays
// out of its Service until its /v1 serves its interest list, and the rolling update
// newClusteredHubListener sets while replaceUnderHold is unset or false (maxSurge 1,
// maxUnavailable 0) keeps the old pod serving until the new one is Ready, which the Deployment
// controller holds. The new pod opens /v1 without waiting for the delivery lease the old pod
// holds, and answers /healthz 200 as its standby, so the rolling update never waits for the lease.
// The listener's own TestHubListenerIsReadyOnlyOnceItsV1Serves runs this readiness probe, as the
// pod golden renders it, on a listener, and
// TestHubListenerProbesNeverRestartAListenerWhoseNATSRefusesItsStart runs the startup and liveness
// probes through a refusal.
func clusteredHubListenerPod(s clusteredHubSettings) corev1.PodSpecArgs {
	l := s.listener
	natsCredential, mount, volume := clusteredHubListenerNATSCredential(l)
	container := corev1.ContainerArgs{
		Name: pulumi.String("listener"), Image: pulumi.String(l.image),
		Env:          clusteredHubListenerEnv(l, natsCredential),
		Resources:    resources(l.cpu, l.memory),
		VolumeMounts: corev1.VolumeMountArray{mount},
		// The pod keeps answering while its removal from the Service reaches every node's
		// proxy, then stops on its SIGTERM; the image (debian:bookworm-slim) carries
		// /bin/sleep.
		Lifecycle: sleepPreStop(clusteredHubListenerPreStopSeconds),
		// Up to two minutes for the first answer, then one minute of no answer at all
		// restarts it (answersProbe says why any answer is alive).
		StartupProbe:    answersProbe(core.DefaultListenerPort, 5, 24),
		LivenessProbe:   answersProbe(core.DefaultListenerPort, 10, 6),
		ReadinessProbe:  readyProbe(core.DefaultListenerPort, 5, 6, 2),
		SecurityContext: restrictedContainerSecurity(),
	}
	security := restrictedPodSecurity(clusteredHubTailnetUID)
	pod := corev1.PodSpecArgs{
		ServiceAccountName:            pulumi.String(clusteredHubListenerName(s.name)),
		EnableServiceLinks:            pulumi.Bool(false),
		TerminationGracePeriodSeconds: pulumi.Int(clusteredHubListenerGraceSeconds),
		SecurityContext:               security,
		Containers:                    corev1.ContainerArray{container},
		Volumes:                       corev1.VolumeArray{volume},
	}
	if l.natsAudience == "" {
		security.FsGroup = pulumi.Int(clusteredHubTailnetUID)
		pod.InitContainers = corev1.ContainerArray{seedStatContainer(container, mount)}
	}
	// One pod, so there is nothing to spread: no topology spread constraint and no affinity.
	if s.priorityClassName != "" {
		pod.PriorityClassName = pulumi.String(s.priorityClassName)
	}
	return pod
}

// newClusteredHubListener registers the session listener, each object the component's child on
// its Kubernetes provider (opts), in the hub's namespace and all under one name
// (clusteredHubListenerName): ServiceAccount, which automounts no token, since the listener calls
// no Kubernetes API, and of which the pod projects one token in the token mode, for natsAudience,
// its NATS credential, which no Kubernetes API takes (clusteredHubListenerNATSCredential);
// Deployment, which waits on the account and on classRead, the priority class read, when there is
// one; the Service the tailnet hosts forward to and the pods of clientNamespaces dial; the
// NetworkPolicy fencing that Service's port; and the PodDisruptionBudget.
func newClusteredHubListener(ctx *pulumi.Context, s clusteredHubSettings, classRead []pulumi.Resource, opts ...pulumi.ResourceOption) error {
	name := clusteredHubListenerName(s.name)
	account, err := corev1.NewServiceAccount(ctx, name, &corev1.ServiceAccountArgs{
		Metadata:                     objectMeta(name, s.namespace),
		AutomountServiceAccountToken: pulumi.Bool(false),
	}, opts...)
	if err != nil {
		return err
	}
	pods := pulumi.ToStringMap(clusteredHubListenerSelector(s.name))
	// One pod, and the component writes the count with no input behind it. A further copy of a
	// listener with the delivery lease stands by and takes delivery over within seconds of the
	// first pod's stop, where a copy of a pre-lease build waits the durable out, gives up and
	// restarts; raising the count is the deployment's change. With
	// replaceUnderHold unset or false, the new pod is surged in before the old one goes, so the
	// rollout is a handover rather than a gap. Under the writer hold the hold refuses the new pod's
	// NATS connection, so its readiness probe (readyProbe) never passes and it never becomes Ready,
	// and a surge would keep the old pod for as long as the hold lasts: with replaceUnderHold true,
	// which the operator sets for that window, the Deployment is recreated and not waited for
	// instead (heldReplacement).
	meta := objectMeta(name, s.namespace)
	strategy := dispatchStrategy{
		strategyType:  dispatchStrategyRollingUpdate,
		rollingUpdate: &dispatchRollingUpdate{maxUnavailable: 0, maxSurge: 1},
	}
	if s.listener.replaceUnderHold {
		strategy = heldReplacement(meta)
	}
	if _, err := appsv1.NewDeployment(ctx, name, &appsv1.DeploymentArgs{
		Metadata: meta,
		Spec: appsv1.DeploymentSpecArgs{
			Replicas: pulumi.Int(1),
			Strategy: deploymentStrategy(strategy),
			Selector: &metav1.LabelSelectorArgs{MatchLabels: pods},
			Template: corev1.PodTemplateSpecArgs{
				Metadata: &metav1.ObjectMetaArgs{Labels: pods},
				Spec:     clusteredHubListenerPod(s),
			},
		},
	}, append(opts, pulumi.DependsOn(append([]pulumi.Resource{account}, classRead...)))...); err != nil {
		return err
	}
	// The listener's own cluster Service, which each tailnet host's serve config forwards the
	// Tailscale Service's listener port to (clusteredHubServeConfig) and the pods of
	// clientNamespaces dial.
	if _, err := corev1.NewService(ctx, name, &corev1.ServiceArgs{
		Metadata: objectMeta(name, s.namespace),
		Spec: &corev1.ServiceSpecArgs{
			Selector: pods,
			Ports: corev1.ServicePortArray{corev1.ServicePortArgs{
				Port: pulumi.Int(core.DefaultListenerPort), TargetPort: pulumi.Int(core.DefaultListenerPort),
			}},
		},
	}, opts...); err != nil {
		return err
	}
	// The listener's port from the tailnet hosts and the pods of clientNamespaces alone; every
	// other port of the pod is then admitted to nobody, which is what is wanted. With the tailnet
	// hosts alone this policy is what lets the listener serve /v1 with no credential; with
	// clientNamespaces the listener also requires each caller's token (clusteredHubListenerEnv).
	// Each source is a rule of its own, the tailnet hosts' first, and the resolver refuses a
	// listener with neither, whose policy would admit nobody.
	var ingress networkingv1.NetworkPolicyIngressRuleArray
	if s.tailnet != nil {
		ingress = append(ingress, ingressFrom(core.DefaultListenerPort, networkingv1.NetworkPolicyPeerArray{labelPeer(clusteredHubTailnetSelector(s.name))}))
	}
	if namespaces := s.listener.clientNamespaces; len(namespaces) > 0 {
		ingress = append(ingress, ingressFrom(core.DefaultListenerPort, namespacePeers(namespaces)))
	}
	if _, err := networkPolicy(ctx, name, s.namespace, clusteredHubListenerSelector(s.name), ingress, opts...); err != nil {
		return err
	}
	// The workload is one pod, so a budget of one unavailable allows its eviction: a node drain
	// or an Autopilot upgrade moves it rather than stalling on it, and no tighter budget could be
	// met at all.
	_, err = policyv1.NewPodDisruptionBudget(ctx, name, &policyv1.PodDisruptionBudgetArgs{
		Metadata: objectMeta(name, s.namespace),
		Spec: &policyv1.PodDisruptionBudgetSpecArgs{
			MaxUnavailable: pulumi.Int(1),
			Selector:       &metav1.LabelSelectorArgs{MatchLabels: pods},
		},
	}, opts...)
	return err
}
