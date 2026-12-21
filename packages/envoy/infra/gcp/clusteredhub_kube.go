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

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/natsgrant"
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
	// clusteredHubMaxFileStoreAnnotation, on the hub's pod template, holds JetStream's
	// max_file_store (maxFileStoreGb). nats-server v2.15.4 refuses a reload that lowers it
	// (server/reload.go:2517-2557), and a reload is all or nothing against the options the server
	// runs with, so after one lower limit in nats.conf every later reload is refused too, a users
	// change in auth.conf among them. A store change therefore rolls the pods, each starting on the
	// new nats.conf (the StatefulSet is applied after the ConfigMap), as a session-user change does;
	// a raise rolls them as well, which costs a restart and keeps one rule. The pod template's other
	// annotations, but the websocket block's (clusteredHubWebsocketAnnotation), are the
	// authorization's own (core.PodTemplateAnnotations): the session user's key
	// (nats-server refuses a reload that changes no_auth_user), the SHA-256 of auth.conf's callout
	// lines with authCallout (it refuses a reload that changes the callout, CalloutLines; a user
	// added or removed changes auth_users among them, and clusteredhub_callout_live_test.go measures
	// the refused reload), the deny digest, which holds each static user's name and nonempty deny
	// set alone, so it changes when a render adds or drops a deny or renames a user with one, since
	// a reload proves neither that each server took the deny nor that each callout connection took
	// the new grant, and the held render's annotation, which only a render holding
	// core.HeldRenderMarker carries. A change of an allow alone leaves every annotation as it was,
	// and only reloads.
	clusteredHubMaxFileStoreAnnotation = "envoy-infra.sjawhar.dev/max-file-store"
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
)

// clusteredHubConfigMapRef is the depends-on reference of the chart's ConfigMap, which holds
// nats.conf and auth.conf: the chart names it <fullname>-config (values.yaml configMap.name), and
// the hub's fullname is its release name.
func clusteredHubConfigMapRef(namespace, release string) string {
	return "/namespaces/" + namespace + "/ConfigMap/" + release + "-config"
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
	if err := newClusteredHubChart(ctx, s, clusteredHubChartValues(s), chartOpts...); err != nil {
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

// newClusteredHubChart registers the hub's nats chart, the component's child, from values, once
// the chart's values pass the JetStream domain rule (core.ChartJetStreamDomainRefusal): the
// flow-control deny names the domain token a server with no domain writes, so values the bundled
// chart would give a domain, or that the rule cannot read, are refused, naming the path, and no
// chart registers. It passes values to the chart unchanged.
func newClusteredHubChart(ctx *pulumi.Context, s clusteredHubSettings, values pulumi.Map, opts ...pulumi.ResourceOption) error {
	plain, err := plainChartValues(values)
	if err == nil {
		err = core.ChartJetStreamDomainRefusal(plain)
	}
	if err != nil {
		return fmt.Errorf("%s %s: the chart's values: %w", clusteredHubType, s.name, err)
	}
	archivePath, err := natschart.Path()
	if err != nil {
		return err
	}
	_, err = helmv4.NewChart(ctx, s.name, &helmv4.ChartArgs{
		Chart:     pulumi.String(archivePath),
		Name:      pulumi.String(s.name),
		Namespace: pulumi.String(s.namespace),
		Values:    values,
	}, opts...)
	return err
}

// plainChartValues is values, the chart's values the hub builds, as the plain values the chart
// reads (plainChartValue).
func plainChartValues(values pulumi.Map) (map[string]any, error) {
	plain, err := plainChartValue(values, "")
	if err != nil {
		return nil, err
	}
	return plain.(map[string]any), nil
}

// plainChartValue is value, a chart value at path, as the plain value the chart reads: a map, a
// list, a string, a bool or a number. Any other input, an unknown or computed one among them, is
// refused as opaque, since the domain rule cannot read what it holds.
func plainChartValue(value pulumi.Input, path string) (any, error) {
	at := func(key string) string {
		if path == "" {
			return key
		}
		return path + "." + key
	}
	switch v := value.(type) {
	case pulumi.String:
		return string(v), nil
	case pulumi.Bool:
		return bool(v), nil
	case pulumi.Int:
		return int(v), nil
	case pulumi.Float64:
		return float64(v), nil
	case pulumi.Map:
		plain := make(map[string]any, len(v))
		for key, entry := range v {
			p, err := plainChartValue(entry, at(key))
			if err != nil {
				return nil, err
			}
			plain[key] = p
		}
		return plain, nil
	case pulumi.Array:
		plain := make([]any, 0, len(v))
		for i, entry := range v {
			p, err := plainChartValue(entry, fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return nil, err
			}
			plain = append(plain, p)
		}
		return plain, nil
	}
	return nil, fmt.Errorf("%s is %T, which is opaque until the chart renders it, so the JetStream domain rule cannot read it", path, value)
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
// (clusteredHubRoute.env), which roll the pods when they first appear.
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
	}
	podMerge := pulumi.Map{}
	if s.priorityClassName != "" {
		podMerge["spec"] = pulumi.Map{"priorityClassName": pulumi.String(s.priorityClassName)}
	}
	annotations := pulumi.Map{clusteredHubMaxFileStoreAnnotation: gibibytes(s.size.maxFileStoreGb)}
	for key, value := range s.podAnnotations {
		annotations[key] = pulumi.String(value)
	}
	websocket := clusteredHubWebsocketValues(s)
	if websocket != nil {
		annotations[clusteredHubWebsocketAnnotation] = pulumi.String(chartValuesDigest(websocket))
	}
	podMerge["metadata"] = pulumi.Map{"annotations": annotations}
	podTemplate["merge"] = podMerge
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
		"config":           config,
		"configMap":        pulumi.Map{"merge": pulumi.Map{"data": pulumi.Map{clusteredHubAuthConf: pulumi.String(s.authConf)}}},
		"container": pulumi.Map{
			"image":     pulumi.Map{"fullImageName": pulumi.String(s.images.nats)},
			"resources": chartResources(s.size.natsCPU, s.size.natsMemory),
			"env":       env,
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
		// auth.conf, is. The pod annotations roll the pods for a value nats-server cannot reload
		// or that a reload does not prove taken: no-auth-user for a new no_auth_user in auth.conf,
		// max-file-store for a lower max_file_store in nats.conf, auth-callout for a changed
		// auth_callout block in auth.conf, deny-render for a changed deny, held-render for entering
		// or leaving the held render and websocket for a changed websocket block in nats.conf. Each
		// pod they roll must start on the new ConfigMap: a pod restarted on the old files keeps the
		// old value, the reload that later brings the new one is refused, and so is every reload
		// after it.
		// Applied in parallel, a pod could restart on the old files, and a failed ConfigMap update
		// could leave the pods rolled on the old values with nothing left to roll them again. So
		// the order holds always, with or without a session user or a callout.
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
	if key := s.podAnnotations[core.NoAuthUserAnnotation]; key != "" {
		merge["no_auth_user"] = pulumi.String(key)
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
	plain, err := plainChartValues(values)
	if err != nil {
		panic(fmt.Sprintf("chart values have no plain form: %v", err))
	}
	encoded, err := json.Marshal(plain)
	if err != nil {
		panic(fmt.Sprintf("chart values do not encode: %v", err))
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// clusteredHubCluster is the chart's cluster values: three servers that advertise no pod address
// and, beside a callout, whose routes keep their own ping, and with routeAuthorization, the route
// credential its stage has reached (clusteredHubRoute.merge). The settings carry a callout exactly
// when the pods carry the callout lines' annotation (core.AuthCalloutAnnotation).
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
	if s.podAnnotations[core.AuthCalloutAnnotation] != "" {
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
