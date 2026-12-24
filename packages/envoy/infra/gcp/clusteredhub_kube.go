package gcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"

	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	apiextensions "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apiextensions"
	helmv4 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/helm/v4"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	schedulingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/scheduling/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/startgate"
)

const (
	// clusteredHubClusterPort is the chart's route port (config.cluster.port), on which the hub's
	// servers reach one another.
	clusteredHubClusterPort   = 6222
	clusteredHubWebsocketPort = 8080
	// clusteredHubExporterPort and clusteredHubExporterPortName are the chart's Prometheus exporter
	// port (promExporter.port) and the name its container gives it
	// (files/stateful-set/prom-exporter-container.yaml).
	clusteredHubExporterPort     = 7777
	clusteredHubExporterPortName = "prom-metrics"
	// clusteredHubKeptConsumerMark is the label the scrape's metricRelabeling sets on each series
	// of a consumer it keeps, drops every consumer series without, and then removes
	// (clusteredHubMetricRelabeling).
	clusteredHubKeptConsumerMark = "__tmp_kept_consumer"
	// clusteredHubNoAuthUserAnnotation, on the hub's pod template, holds the session user's public
	// key. nats-server refuses a reload that changes no_auth_user, so a session-user change must
	// restart each server: the annotation changes the template, and the StatefulSet rolls its pods
	// one at a time. Without authCallout any other users change rewrites only auth.conf, which the
	// reloader applies; with it, a user added or removed also changes auth_users, which rolls the
	// pods (clusteredHubAuthCalloutAnnotation).
	clusteredHubNoAuthUserAnnotation = "envoy-infra.sjawhar.dev/no-auth-user"
	// clusteredHubMaxFileStoreAnnotation, on the hub's pod template, holds JetStream's
	// max_file_store (maxFileStoreGb). nats-server v2.15.1 refuses a reload that lowers it
	// (server/reload.go:1845-1885), and a reload is all or nothing against the options the server
	// runs with, so after one lower limit in nats.conf every later reload is refused too, a users
	// change in auth.conf among them. A store change therefore rolls the pods, each starting on the
	// new nats.conf (the StatefulSet is applied after the ConfigMap), as a session-user change does;
	// a raise rolls them as well, which costs a restart and keeps one rule.
	clusteredHubMaxFileStoreAnnotation = "envoy-infra.sjawhar.dev/max-file-store"
	// clusteredHubAuthCalloutAnnotation, on the hub's pod template, holds the SHA-256 of auth.conf's
	// callout lines, the auth_callout block, the ping lines and, beside privateProjects, the server
	// tag (core.Authorization.CalloutLines), and is absent without authCallout. A change of any of
	// them, a user added to or removed from auth_users or privateProjects set or removed among
	// them, rolls the pods as a session-user change does; a change of a grant
	// alone leaves the lines as they were. CalloutLines' doc comment says why a change rolls the
	// pods rather than reloads, and why the routes' ping pin (clusteredHubCluster) arrives with that
	// roll; clusteredhub_callout_live_test.go measures the refused reload.
	clusteredHubAuthCalloutAnnotation = "envoy-infra.sjawhar.dev/auth-callout"
	// nats-server refuses to reload a changed websocket block, so the SHA-256 of the rendered
	// block rolls the pods; the static users' connection types arrive with the same roll.
	clusteredHubWebsocketAnnotation = "envoy-infra.sjawhar.dev/websocket"
	// clusteredHubAuthConf is the file of the chart's ConfigMap holding the users' authorization,
	// which nats.conf includes and the reloader watches.
	clusteredHubAuthConf = "auth.conf"
	// statefulSetType is the type of the chart's StatefulSet, the one child the hub protects.
	statefulSetType = "kubernetes:apps/v1:StatefulSet"
	// clusteredHubDependsOnAnnotation orders one object of a helm v4 Chart after others of the
	// same chart: pulumi-kubernetes reads it as a comma-separated list of references,
	// <group>/namespaces/<namespace>/<kind>/<name>, the core group's empty.
	clusteredHubDependsOnAnnotation = "config.kubernetes.io/depends-on"
	// clusteredHubStoreDir is JetStream's store_dir in each hub pod, where the chart mounts the
	// pod's claim: config.jetstream.fileStore.dir, which the chart renders into nats.conf as
	// store_dir (files/config/jetstream.yaml) and as the nats container's mount of the claim
	// (files/stateful-set/nats-container.yaml). The hub sets it, at the chart's own default, so
	// the start gate's store argument and its mount of the claim are the server's store_dir by
	// one value.
	clusteredHubStoreDir = "/data"
	// clusteredHubStartGateRelease is the hub pod's annotation that releases its server from the
	// start gate: kubectl annotate pod <pod> envoy-start-gate-release=<recovery id>. The gate
	// reads it from a downward API file of the pod (clusteredHubStartGateVolumes).
	clusteredHubStartGateRelease = "envoy-start-gate-release"
	// clusteredHubBootstrapReleaseKey is the chart ConfigMap's key holding
	// startGateBootstrapRelease, absent while that input is empty.
	clusteredHubBootstrapReleaseKey = "bootstrap-release"
	// The start gate's two release volumes and the directories it mounts them at: the pod's own
	// release, from its annotation, and the hub's bootstrap release, from its ConfigMap.
	clusteredHubPodReleaseVolume       = "start-gate-pod-release"
	clusteredHubPodReleaseDir          = "/etc/start-gate/pod"
	clusteredHubBootstrapReleaseVolume = "start-gate-bootstrap-release"
	clusteredHubBootstrapReleaseDir    = "/etc/start-gate/bootstrap"
	// clusteredHubStartupFailures is the failureThreshold of nats-server's startup probe, in
	// place of the chart's 90. The chart's probe GETs /healthz on the monitoring port every 10 s
	// after a first 10 s (values.yaml, container.startupProbe), and the kubelet restarts
	// nats-server after failureThreshold failures in a row; the hub keeps the chart's path,
	// period, delay and timeout. nats-server 2.15.3's /healthz fails while JetStream has no meta
	// leader (server/monitor.go:3936-3960). In a recovery from the loss of two servers' stores,
	// the writer hold's recovery mode restarts the surviving server by a pod delete and releases
	// the two servers the start gate holds only after it has recorded them and read the
	// connection lists, so until that release the survivor has no meta leader and fails /healthz.
	// That recovery accepts writes again within 1 hour of the fault (docs/nats-hub.md,
	// Recovering the clustered hub), and the survivor restarts after the fault, so 360 failures,
	// 1 hour at the 10 s period, outlast every release made within that bound; at the chart's 90
	// the kubelet would restart the survivor 15 minutes into the wait, and again under its
	// back-off. A server held at the start gate runs no probe, since the kubelet probes
	// nats-server only once the init container has ended. The probe bounds a server's start
	// alone: once it has passed, the chart's liveness and readiness probes run as they did.
	clusteredHubStartupFailures = 360
)

// clusteredHubConfigMapName is the chart's ConfigMap, which holds nats.conf, auth.conf and, with
// startGateBootstrapRelease, bootstrap-release: the chart names it <fullname>-config (values.yaml
// configMap.name), and the hub's fullname is its release name.
func clusteredHubConfigMapName(release string) string {
	return release + "-config"
}

// clusteredHubConfigMapRef is the depends-on reference of the chart's ConfigMap.
func clusteredHubConfigMapRef(namespace, release string) string {
	return "/namespaces/" + namespace + "/ConfigMap/" + clusteredHubConfigMapName(release)
}

// clusteredHubDataVolume is the volume name of each hub pod's claim: the chart's
// config.jetstream.fileStore.pvc.name, <fullname>-js when unset (templates/_helpers.tpl,
// nats.defaultValues), and the hub's fullname is its release name.
func clusteredHubDataVolume(release string) string {
	return release + "-js"
}

// clusteredHubStartGate is each hub pod's start gate, an init container, so the kubelet starts
// nats-server only once it has ended (startgate.Script's header says when it passes). The chart's
// pod template has no initContainers, so it goes in podTemplate.merge. It runs the script with
// the nats image's own /bin/sh, so the gate adds no image pin and an Envoy release does not roll
// the hub. Its arguments are the four the script's header names: the store directory,
// clusteredHubStoreDir; the server's name, its pod's name, as the chart names nats-server
// (SERVER_NAME, with no config.serverNamePrefix); the pod's release file; and the bootstrap
// release file. It mounts the pod's claim read-only, since the gate never writes the store, and
// the two release volumes (clusteredHubStartGateVolumes). The kubelet expands $(VAR) in a
// container's command from the container's env, and $$ to $ (Kubernetes, "Define a Command and
// Arguments for a Container"): POD_NAME is the one variable, and the script holds no $$ and no
// $(POD_NAME), so it reaches sh as written (TestClusteredHubServersWaitAtTheStartGate).
func clusteredHubStartGate(s clusteredHubSettings) pulumi.Map {
	mount := func(name, dir string) pulumi.Map {
		return pulumi.Map{"name": pulumi.String(name), "mountPath": pulumi.String(dir), "readOnly": pulumi.Bool(true)}
	}
	return pulumi.Map{
		"name":  pulumi.String("start-gate"),
		"image": pulumi.String(s.images.nats),
		"command": pulumi.ToStringArray([]string{
			"/bin/sh", "-c", startgate.Script, "start-gate",
			clusteredHubStoreDir,
			"$(POD_NAME)",
			clusteredHubPodReleaseDir + "/" + clusteredHubStartGateRelease,
			clusteredHubBootstrapReleaseDir + "/" + clusteredHubBootstrapReleaseKey,
		}),
		"env": pulumi.Array{pulumi.Map{
			"name":      pulumi.String("POD_NAME"),
			"valueFrom": pulumi.Map{"fieldRef": pulumi.Map{"fieldPath": pulumi.String("metadata.name")}},
		}},
		"resources": chartResources(clusteredHubStartGateCPU, clusteredHubStartGateMemory),
		"volumeMounts": pulumi.Array{
			mount(clusteredHubDataVolume(s.name), clusteredHubStoreDir),
			mount(clusteredHubPodReleaseVolume, clusteredHubPodReleaseDir),
			mount(clusteredHubBootstrapReleaseVolume, clusteredHubBootstrapReleaseDir),
		},
	}
}

// clusteredHubStartGateVolumes is podTemplate.patch: it adds the start gate's two release volumes
// at the end of the pod's volumes. They go in the patch, not the merge, because the chart merges
// podTemplate.merge with mergeOverwrite (templates/_helpers.tpl, nats.loadMergePatch), which
// replaces a list whole, so a merged spec.volumes would drop the chart's own config and pid
// volumes. The pod's release is a downward API file of its envoy-start-gate-release annotation,
// empty while the pod has none. The bootstrap release is the ConfigMap's bootstrap-release key,
// optional, so the volume mounts with no file while the key is absent: the kubelet skips an
// optional key the ConfigMap lacks. The kubelet rewrites both files on a running pod when the
// annotation or the key changes (Kubernetes, "Expose Pod Information to Containers Through
// Files" and "ConfigMaps"), so an annotation releases a waiting server, and a recreated pod
// carries no release. Neither is mounted with a subPath, which the kubelet would not rewrite.
func clusteredHubStartGateVolumes(release string) pulumi.Array {
	add := func(volume pulumi.Map) pulumi.Map {
		return pulumi.Map{"op": pulumi.String("add"), "path": pulumi.String("/spec/volumes/-"), "value": volume}
	}
	return pulumi.Array{
		add(pulumi.Map{
			"name": pulumi.String(clusteredHubPodReleaseVolume),
			"downwardAPI": pulumi.Map{"items": pulumi.Array{pulumi.Map{
				"path":     pulumi.String(clusteredHubStartGateRelease),
				"fieldRef": pulumi.Map{"fieldPath": pulumi.String("metadata.annotations['" + clusteredHubStartGateRelease + "']")},
			}}},
		}),
		add(pulumi.Map{
			"name": pulumi.String(clusteredHubBootstrapReleaseVolume),
			"configMap": pulumi.Map{
				"name":     pulumi.String(clusteredHubConfigMapName(release)),
				"optional": pulumi.Bool(true),
				"items": pulumi.Array{pulumi.Map{
					"key": pulumi.String(clusteredHubBootstrapReleaseKey), "path": pulumi.String(clusteredHubBootstrapReleaseKey),
				}},
			},
		}),
	}
}

// clusteredHubTailnetSelector is the selector labels of the hub's tailnet hosts, the pods that
// forward the tailnet's NATS port to the hub's client Service: what their workload selects and
// what the hub's NetworkPolicy admits to NATS's client port. They share no value of
// app.kubernetes.io/name or app.kubernetes.io/component with clusteredHubSelector, so neither
// selector matches the other's pods.
func clusteredHubTailnetSelector(release string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "nats-tailnet",
		"app.kubernetes.io/instance":  release,
		"app.kubernetes.io/component": "tailnet",
	}
}

// clusteredHubTailnetName is the name of the hub's tailnet hosts' Deployment, ConfigMap,
// ServiceAccount and PodDisruptionBudget, and the stem of their auth key Secret's.
func clusteredHubTailnetName(release string) string {
	return release + "-tailnet"
}

// refuseClusteredHubSecret is value, gcp:ClusteredNatsHub's secret Input input (kubeconfig or
// tailnetAuthKey), as the hub named name reads it once it resolves: blank and seed refused by the
// rule gcp:Dispatch's credentials run, refuseDispatchSeedInSecret.
func refuseClusteredHubSecret(value pulumi.StringInput, name, input string) pulumi.StringOutput {
	return refuseDispatchSeedInSecret(value, clusteredHubType+" "+name, input)
}

// newClusteredHubKubernetes registers the hub's Kubernetes children, each the component's child
// on the Kubernetes provider it builds from kubeconfig: the priority class read, the hub pods'
// NetworkPolicy, the nats chart and the pods' PodMonitoring, with tailnet the tailnet hosts
// (newClusteredHubTailnetHosts), and with a session listener that listener
// (newClusteredHubListener).
func newClusteredHubKubernetes(ctx *pulumi.Context, comp *ClusteredNatsHub, name string, args *ClusteredNatsHubArgs, s clusteredHubSettings) error {
	// The provider is the component's own, so it can promise mutable ConfigMaps: pulumi-kubernetes
	// replaces a ConfigMap whose data changes otherwise, deleting it first, and a hub pod
	// scheduled in that window fails to mount its configuration.
	provider, err := kubernetes.NewProvider(ctx, s.name+"-kubernetes", &kubernetes.ProviderArgs{
		Kubeconfig:             refuseClusteredHubSecret(args.Kubeconfig, name, "kubeconfig"),
		EnableServerSideApply:  pulumi.Bool(true),
		EnableConfigMapMutable: pulumi.Bool(true),
	}, pulumi.Parent(comp))
	if err != nil {
		return err
	}
	child := []pulumi.ResourceOption{pulumi.Parent(comp), pulumi.Provider(provider)}
	chartOpts := []pulumi.ResourceOption{
		pulumi.Parent(comp), pulumi.Providers(provider),
		pulumi.Transforms([]pulumi.ResourceTransform{protectClusteredHubStatefulSet}),
	}
	// Kubernetes refuses every pod naming a class that does not exist, so the class is read first
	// and the chart, the tailnet hosts and the session listener wait on the read: a missing class
	// fails the preview rather than the rollout.
	var classRead []pulumi.Resource
	if s.priorityClassName != "" {
		class, err := schedulingv1.GetPriorityClass(ctx, s.name+"-priority-class", pulumi.ID(s.priorityClassName), nil, child...)
		if err != nil {
			return err
		}
		classRead = []pulumi.Resource{class}
		chartOpts = append(chartOpts, pulumi.DependsOn(classRead))
	}
	// With privateProjects the chart also waits on the hub pods' NetworkPolicy: it is registered,
	// and so renders and applies its ConfigMap and StatefulSet, only once the policy's own update
	// has completed, and not at all when that update fails. Setting privateProjects closes the
	// monitoring port, 8222, to every namespace (monitorBesidePrivateProjects refuses
	// monitorNamespaces beside it) and adds the server tag to auth.conf, which a pod takes from the
	// ConfigMap by its reloader or at its restart. So no server takes the tag before the policy
	// that closes 8222 is applied. Without privateProjects nothing orders the two, as before (R9):
	// the hub's docs (The auth service) turn privateProjects off only after every project is
	// public, and give monitorNamespaces back only in a later apply.
	hubPods := clusteredHubSelector(s.name)
	policy, err := networkPolicy(ctx, s.name, s.namespace, hubPods, clusteredHubIngress(s), child...)
	if err != nil {
		return err
	}
	if s.privateProjects {
		chartOpts = append(chartOpts, pulumi.DependsOn([]pulumi.Resource{policy}))
	}
	archivePath, err := natschart.Path()
	if err != nil {
		return err
	}
	if _, err := helmv4.NewChart(ctx, s.name, &helmv4.ChartArgs{
		Chart:     pulumi.String(archivePath),
		Name:      pulumi.String(s.name),
		Namespace: pulumi.String(s.namespace),
		Values:    clusteredHubChartValues(s),
	}, chartOpts...); err != nil {
		return err
	}

	_, err = apiextensions.NewCustomResource(ctx, s.name, &apiextensions.CustomResourceArgs{
		ApiVersion: pulumi.String("monitoring.googleapis.com/v1"), Kind: pulumi.String("PodMonitoring"),
		Metadata: objectMeta(s.name, s.namespace),
		OtherFields: kubernetes.UntypedArgs{"spec": pulumi.Map{
			"selector": pulumi.Map{"matchLabels": pulumi.ToStringMap(hubPods)},
			"endpoints": pulumi.Array{pulumi.Map{
				"port": pulumi.String(clusteredHubExporterPortName), "interval": pulumi.String("30s"),
				"metricRelabeling": clusteredHubMetricRelabeling(),
			}},
		}},
	}, child...)
	if err != nil {
		return err
	}
	if s.tailnet != nil {
		if err := newClusteredHubTailnetHosts(ctx, name, args.TailnetAuthKey, s, classRead, child...); err != nil {
			return err
		}
	}
	if s.listener == nil {
		return nil
	}
	return newClusteredHubListener(ctx, s, classRead, child...)
}

// clusteredHubIngress is what the hub pods' NetworkPolicy admits, by TCP port: NATS's client port
// from every pod of each client namespace, with tailnet from the component's tailnet hosts, which
// forward the tailnet's NATS port to it, and with a session listener from that listener, which is
// a pod of neither kind: it carried the tailnet hosts' labels while it was a container of their
// pods, and without a rule of its own it would reach NATS only while clientNamespaces happened to
// name the hub's namespace; with websocket, its port from any source, including a load balancer;
// the route port from the hub pods alone, which is
// all that keeps anything else from joining the cluster, since routes carry no credential unless
// routeAuthorization has reached authorization; the
// monitoring port from each monitor namespace, and from none without one, as an empty from would
// admit every pod; and the exporter's port from each metrics namespace.
func clusteredHubIngress(s clusteredHubSettings) networkingv1.NetworkPolicyIngressRuleArray {
	ingress := networkingv1.NetworkPolicyIngressRuleArray{ingressFrom(natsPort, namespacePeers(s.clientNamespaces))}
	if s.tailnet != nil {
		ingress = append(ingress, ingressFrom(natsPort, networkingv1.NetworkPolicyPeerArray{labelPeer(clusteredHubTailnetSelector(s.name))}))
	}
	if s.listener != nil {
		ingress = append(ingress, ingressFrom(natsPort, networkingv1.NetworkPolicyPeerArray{labelPeer(clusteredHubListenerSelector(s.name))}))
	}
	if s.websocket != nil {
		ingress = append(ingress, ingressFrom(clusteredHubWebsocketPort, nil))
	}
	ingress = append(ingress, ingressFrom(clusteredHubClusterPort, networkingv1.NetworkPolicyPeerArray{labelPeer(clusteredHubSelector(s.name))}))
	if len(s.monitorNamespaces) > 0 {
		ingress = append(ingress, ingressFrom(monitorPort, namespacePeers(s.monitorNamespaces)))
	}
	return append(ingress, ingressFrom(clusteredHubExporterPort, namespacePeers(s.metricsNamespaces)))
}

// clusteredHubMetricRelabeling is the metricRelabeling of the hub's PodMonitoring, on its one
// endpoint, the exporter's port.
//
// The scrape keeps the consumer series of the OSS Verify find-index runner's one durable
// (natsgrant.OSSVFindDurable), whose nats_consumer_num_pending and nats_consumer_num_ack_pending
// an alert reads, and drops every other consumer series. The exporter runs the chart's -jsz=all,
// which serves a series of each JetStream consumer labelled with its consumer_name and
// consumer_desc (prometheus-nats-exporter 0.20.2, collector/jsz.go:111-115, :430-431), either of
// which can hold a private project's text, and Managed Prometheus would keep each one for every
// holder of monitoring.timeSeries.list in its project. -jsz=streams would serve none of them, but
// it reads /jsz?streams=true, which carries no stream configuration (:432-433; nats-server v2.15.1
// server/monitor.go:3187), so the exporter would serve no nats_stream_limit_bytes or
// nats_stream_limit_messages either (:540-543), the divisor of a stream's byte-limit alert.
//
// A rule's regex is RE2, which has no negative lookahead, so no one drop can name every consumer
// but one, and the metricRelabeling is three rules, applied in order, each matching the values of
// its source labels, joined by the default separator ";", with its regex anchored at both ends
// (Google's Prometheus fork, v2.53.5-gmp.7, model/relabel/relabel.go:34, :173-175, :232-251):
//   - The replace sets __tmp_kept_consumer to "kept" on each series whose name and consumer_name
//     match nats_consumer_[^;]+;ossv-find-builder (:270-285), the name quoted from
//     natsgrant.OSSVFindDurable, so it has one source. It marks a consumer_name that is the
//     durable's whole, and none that only begins or ends with it. The name's part takes no ";", as
//     no metric name holds one: nats-server takes a ";" in a consumer name
//     (server/jetstream.go:2879-2884), so nats_consumer_.+ would also mark a consumer named
//     <anything>;ossv-find-builder.
//   - The drop removes each series whose name and __tmp_kept_consumer match nats_consumer_.+;
//     (:254-257), each consumer series without the mark, an absent label's value being empty
//     (:249).
//   - The labeldrop removes the mark, and consumer_desc from each kept series (:302-307): a
//     description is the one free-text label left on a kept series, which the creator of a
//     consumer of that name chooses, so no kept series carries text the durable's name does not.
//     Only nats_consumer_ series carry consumer_desc (collector/jsz.go:111-115), and the drop
//     removed every other one, so it leaves every other series as the exporter served it.
//
// Managed Prometheus's PodMonitoring takes the actions replace, keep, drop and labeldrop
// (GoogleCloudPlatform/prometheus-engine, pkg/operator/apis/monitoring/v1/pod_types.go,
// RelabelingRule's Action enum), and refuses a replace onto a protected label (project_id,
// location, cluster, namespace, job, instance, __address__) and a labeldrop whose regex matches
// one (pod_config.go, convertRelabelingRule): __tmp_kept_consumer and consumer_desc are none of
// them. Prometheus's labeldrop takes regex alone and no other field (model/relabel/relabel.go,
// Config.Validate, :153-161). clusteredhub_relabel_test.go applies the rules to written series,
// and clusteredhub_exporter_live_test.go to what the exporter serves.
func clusteredHubMetricRelabeling() pulumi.Array {
	return pulumi.Array{
		pulumi.Map{
			"action":       pulumi.String("replace"),
			"sourceLabels": pulumi.StringArray{pulumi.String("__name__"), pulumi.String("consumer_name")},
			"regex":        pulumi.String("nats_consumer_[^;]+;" + regexp.QuoteMeta(natsgrant.OSSVFindDurable)),
			"targetLabel":  pulumi.String(clusteredHubKeptConsumerMark),
			"replacement":  pulumi.String("kept"),
		},
		pulumi.Map{
			"action":       pulumi.String("drop"),
			"sourceLabels": pulumi.StringArray{pulumi.String("__name__"), pulumi.String(clusteredHubKeptConsumerMark)},
			"regex":        pulumi.String("nats_consumer_.+;"),
		},
		pulumi.Map{
			"action": pulumi.String("labeldrop"),
			"regex":  pulumi.String(clusteredHubKeptConsumerMark + "|consumer_desc"),
		},
	}
}

// protectClusteredHubStatefulSet is the chart's transform: it protects the chart's StatefulSet and
// leaves every other child as the chart renders it. A change to the StatefulSet's volume claim
// templates, selector, service name or pod management policy replaces it, which stops all three
// servers at once; protected, such a change fails the preview instead.
func protectClusteredHubStatefulSet(_ context.Context, args *pulumi.ResourceTransformArgs) *pulumi.ResourceTransformResult {
	if args.Type != statefulSetType {
		return nil
	}
	opts := args.Opts
	opts.Protect = true
	return &pulumi.ResourceTransformResult{Props: args.Props, Opts: opts}
}

// clusteredHubChartValues is the nats chart's values for the hub (chart 2.15.1's values.yaml and
// templates). The reloader and the exporter take no resources value in this chart version, so
// their fixed sizes are merged into their containers (reloader.merge, promExporter.merge).
// nats-server's GOMEMLIMIT is a container.env entry, which the chart renders as a plain env var
// of the nats container (files/stateful-set/nats-container.yaml, templates/_helpers.tpl nats.env);
// with routeAuthorization, so are the route password, from its Secret, and the route URLs
// (clusteredHubRoute.env), which roll the pods when they first appear. Each pod runs the start
// gate before nats-server (clusteredHubStartGate, clusteredHubStartGateVolumes), and the chart's
// startup probe waits for the recovery mode's release (clusteredHubStartupFailures);
// startGateBootstrapRelease, when set, is the ConfigMap's bootstrap-release key.
func clusteredHubChartValues(s clusteredHubSettings) pulumi.Map {
	jetstreamPVC := pulumi.Map{"size": gibibytes(s.size.diskSizeGb)}
	if s.storageClassName != "" {
		jetstreamPVC["storageClassName"] = pulumi.String(s.storageClassName)
	}
	podTemplate := pulumi.Map{
		"configChecksumAnnotation": pulumi.Bool(false),
		// One server per zone, held hard: minDomains keeps two servers from sharing a zone when
		// only two zones have nodes.
		"topologySpreadConstraints": pulumi.Map{"topology.kubernetes.io/zone": pulumi.Map{
			"maxSkew": pulumi.Int(1), "whenUnsatisfiable": pulumi.String("DoNotSchedule"), "minDomains": pulumi.Int(clusteredHubServers),
		}},
		"patch": clusteredHubStartGateVolumes(s.name),
	}
	podSpec := pulumi.Map{"initContainers": pulumi.Array{clusteredHubStartGate(s)}}
	if s.priorityClassName != "" {
		podSpec["priorityClassName"] = pulumi.String(s.priorityClassName)
	}
	podMerge := pulumi.Map{"spec": podSpec}
	annotations := pulumi.Map{clusteredHubMaxFileStoreAnnotation: gibibytes(s.size.maxFileStoreGb)}
	if s.sessionNKey != "" {
		annotations[clusteredHubNoAuthUserAnnotation] = pulumi.String(s.sessionNKey)
	}
	if s.calloutDigest != "" {
		annotations[clusteredHubAuthCalloutAnnotation] = pulumi.String(s.calloutDigest)
	}
	websocket := clusteredHubWebsocketValues(s)
	if websocket != nil {
		annotations[clusteredHubWebsocketAnnotation] = pulumi.String(chartValuesDigest(websocket))
	}
	podMerge["metadata"] = pulumi.Map{"annotations": annotations}
	podTemplate["merge"] = podMerge
	configData := pulumi.Map{clusteredHubAuthConf: pulumi.String(s.authConf)}
	if s.startGateBootstrapRelease != "" {
		configData[clusteredHubBootstrapReleaseKey] = pulumi.String(s.startGateBootstrapRelease)
	}
	servicePorts := pulumi.Map{}
	for _, port := range []string{"nats", "leafnodes", "websocket", "mqtt", "cluster", "gateway", "monitor", "profiling"} {
		servicePorts[port] = pulumi.Map{"enabled": pulumi.Bool(port == "nats" || port == "websocket" && s.websocket != nil)}
	}
	env := pulumi.Map{"GOMEMLIMIT": pulumi.String(s.size.goMemLimit)}
	if s.route != nil {
		maps.Copy(env, s.route.env(s.name, s.namespace))
	}
	config := pulumi.Map{
		"cluster": clusteredHubCluster(s),
		"jetstream": pulumi.Map{
			"enabled":     pulumi.Bool(true),
			"fileStore":   pulumi.Map{"pvc": jetstreamPVC, "maxSize": gibibytes(s.size.maxFileStoreGb)},
			"memoryStore": pulumi.Map{"enabled": pulumi.Bool(false)},
		},
		"monitor": pulumi.Map{"enabled": pulumi.Bool(true), "port": pulumi.Int(monitorPort)},
		"merge":   pulumi.Map{"$include": pulumi.String(clusteredHubAuthConf)},
	}
	if websocket != nil {
		config["websocket"] = websocket
	}
	return pulumi.Map{
		"fullnameOverride": pulumi.String(s.name),
		"natsBox":          pulumi.Map{"enabled": pulumi.Bool(false)},
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		"config":           config,
		"configMap":        pulumi.Map{"merge": pulumi.Map{"data": pulumi.Map{clusteredHubAuthConf: pulumi.String(s.authConf)}}},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		"config": pulumi.Map{
			"cluster": clusteredHubCluster(s),
			"jetstream": pulumi.Map{
				"enabled":     pulumi.Bool(true),
				"fileStore":   pulumi.Map{"pvc": jetstreamPVC, "maxSize": gibibytes(s.size.maxFileStoreGb)},
				"memoryStore": pulumi.Map{"enabled": pulumi.Bool(false)},
			},
			"monitor": pulumi.Map{"enabled": pulumi.Bool(true), "port": pulumi.Int(monitorPort)},
			"merge":   pulumi.Map{"$include": pulumi.String(clusteredHubAuthConf)},
		},
		"configMap": pulumi.Map{"merge": pulumi.Map{"data": pulumi.Map{clusteredHubAuthConf: pulumi.String(s.authConf)}}},
=======
		"config": pulumi.Map{
			"cluster": clusteredHubCluster(s),
			"jetstream": pulumi.Map{
				"enabled": pulumi.Bool(true),
				"fileStore": pulumi.Map{
					"dir": pulumi.String(clusteredHubStoreDir), "pvc": jetstreamPVC, "maxSize": gibibytes(s.size.maxFileStoreGb),
				},
				"memoryStore": pulumi.Map{"enabled": pulumi.Bool(false)},
			},
			"monitor": pulumi.Map{"enabled": pulumi.Bool(true), "port": pulumi.Int(monitorPort)},
			"merge":   pulumi.Map{"$include": pulumi.String(clusteredHubAuthConf)},
		},
		"configMap": pulumi.Map{"merge": pulumi.Map{"data": configData}},
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		"container": pulumi.Map{
			"image":     pulumi.Map{"fullImageName": pulumi.String(s.images.nats)},
			"resources": chartResources(s.size.natsCPU, s.size.natsMemory),
			"env":       env,
			// The chart's startup probe, its path, period, delay and timeout kept: Helm merges
			// these values over the chart's own.
			"startupProbe": pulumi.Map{"failureThreshold": pulumi.Int(clusteredHubStartupFailures)},
		},
		"reloader": pulumi.Map{
			"image": pulumi.Map{"fullImageName": pulumi.String(s.images.reloader)},
			"merge": pulumi.Map{"resources": chartResources(clusteredHubReloaderCPU, clusteredHubReloaderMemory)},
		},
		"promExporter": pulumi.Map{
			"enabled":    pulumi.Bool(true),
			"image":      pulumi.Map{"fullImageName": pulumi.String(s.images.exporter)},
			"podMonitor": pulumi.Map{"enabled": pulumi.Bool(false)},
			"merge":      pulumi.Map{"resources": chartResources(clusteredHubExporterCPU, clusteredHubExporterMemory)},
		},
		"service":             pulumi.Map{"enabled": pulumi.Bool(true), "name": pulumi.String(s.serviceName), "ports": servicePorts},
		"podTemplate":         podTemplate,
		"podDisruptionBudget": pulumi.Map{"enabled": pulumi.Bool(true)},
		// The StatefulSet is applied only once the chart's ConfigMap, holding nats.conf and
		// auth.conf, is. Pod annotations roll the pods for values nats-server cannot reload:
		// no-auth-user, max-file-store, auth-callout, and websocket. Each pod they roll must start
		// on the new ConfigMap: a pod restarted on the old
		// files keeps the old value, the reload that later brings the new one is refused, and so is
		// every reload after it. Applied in parallel, a pod could restart on the old files, and a
		// failed ConfigMap update could leave the pods rolled on the old values with nothing left to
		// roll them again. So the order holds always, with or without a session user or a callout.
		// pulumi-kubernetes orders a helm v4 Chart's objects by this annotation (references within
		// the chart only).
		"statefulSet": pulumi.Map{"merge": pulumi.Map{"metadata": pulumi.Map{"annotations": pulumi.Map{
			clusteredHubDependsOnAnnotation: pulumi.String(clusteredHubConfigMapRef(s.namespace, s.name)),
		}}}},
	}
}

// clusteredHubWebsocketValues is the chart's config.websocket for s, nil without websocket.
func clusteredHubWebsocketValues(s clusteredHubSettings) pulumi.Map {
	if s.websocket == nil {
		return nil
	}
	merge := pulumi.Map{
		"advertise":         pulumi.String(s.websocket.Hostname + ":443"),
		"handshake_timeout": pulumi.String("2s"),
	}
	if s.sessionNKey != "" {
		merge["no_auth_user"] = pulumi.String(s.sessionNKey)
	}
	return pulumi.Map{
		"enabled": pulumi.Bool(true), "port": pulumi.Int(clusteredHubWebsocketPort),
		"tls":   pulumi.Map{"enabled": pulumi.Bool(true), "secretName": pulumi.String(s.websocket.TLSSecretName)},
		"merge": merge,
	}
}

// chartValuesDigest is the hex SHA-256 of values as JSON with sorted keys. Taken over the whole
// rendered block, a change to any of its values, constants included, rolls the pods.
func chartValuesDigest(values pulumi.Map) string {
	encoded, err := json.Marshal(plainChartValue(values))
	if err != nil {
		panic(fmt.Sprintf("chart values do not encode: %v", err))
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func plainChartValue(value pulumi.Input) any {
	switch v := value.(type) {
	case pulumi.Map:
		plain := make(map[string]any, len(v))
		for key, item := range v {
			plain[key] = plainChartValue(item)
		}
		return plain
	case pulumi.String:
		return string(v)
	case pulumi.Int:
		return int(v)
	case pulumi.Bool:
		return bool(v)
	default:
		panic(fmt.Sprintf("chart value %T has no plain form", value))
	}
}

// clusteredHubCluster is the chart's cluster values: three servers that advertise no pod address
// and, beside a callout, whose routes keep their own ping, and with routeAuthorization, the route
// credential its stage has reached (clusteredHubRoute.merge). The settings carry a callout exactly
// when calloutDigest is set.
//
// The merge pins the routes' own ping_interval and ping_max at what routes used before the
// callout. A route reads cluster.ping_interval first and the top-level ping_interval otherwise
// (server/client.go:5957-5964, :6042-6049, :7124), so the callout's top-level 20 s would govern
// routes too. A route is pinged on every tick whether or not it carries traffic (:5968-5970), and a
// PING queues behind pending data, so a route whose queue takes longer than 2 to 3 intervals to
// drain is closed as stale and loses what was in transit. Without a callout, the 2-minute default
// (server/const.go:120) is capped for routes at routeMaxPingInterval, 30 s (server/route.go:144,
// :152; client.go:6005-6010), and a route takes the top-level ping_max, 2 (const.go:123;
// client.go:5983-5986). Pinned, only client connections get the 20 s ping. Without a callout or a
// routeAuthorization past env, the cluster block is as it was (R9).
func clusteredHubCluster(s clusteredHubSettings) pulumi.Map {
	cluster := pulumi.Map{"enabled": pulumi.Bool(true), "replicas": pulumi.Int(clusteredHubServers), "noAdvertise": pulumi.Bool(true)}
	merge := pulumi.Map{}
	if s.calloutDigest != "" {
		merge["ping_interval"], merge["ping_max"] = pulumi.String("30s"), pulumi.Int(2)
	}
	if s.route != nil {
		s.route.merge(merge)
	}
	if len(merge) > 0 {
		cluster["merge"] = merge
	}
	return cluster
}

// chartResources is a container's resources as chart values: the request and the limit equal.
func chartResources(cpu, memory string) pulumi.Map {
	size := pulumi.Map{"cpu": pulumi.String(cpu), "memory": pulumi.String(memory)}
	return pulumi.Map{"requests": size, "limits": size}
}

// gibibytes is n GiB as a Kubernetes quantity, which nats-server also reads as a size.
func gibibytes(n int) pulumi.String {
	return pulumi.String(fmt.Sprintf("%dGi", n))
}
