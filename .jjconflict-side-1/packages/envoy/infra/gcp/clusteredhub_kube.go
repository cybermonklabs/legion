package gcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"time"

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
	clusteredHubClusterPort            = 6222
	clusteredHubWebsocketPort          = 8080
	clusteredHubExporterPort           = 7777
	clusteredHubExporterPortName       = "prom-metrics"
	clusteredHubKeptConsumerMark       = "__tmp_kept_consumer"
	clusteredHubMaxFileStoreAnnotation = "envoy-infra.sjawhar.dev/max-file-store"
	clusteredHubWebsocketAnnotation    = "envoy-infra.sjawhar.dev/websocket"
	clusteredHubAuthConf               = "auth.conf"
	statefulSetType                    = "kubernetes:apps/v1:StatefulSet"
	clusteredHubDependsOnAnnotation    = "config.kubernetes.io/depends-on"
)

// clusteredHubMargin is what of the hub's render catch-up's margin M rests on: the nats container's
// liveness probe and the pod's termination grace, which stop a server that stays stalled within
// the stall term, periodSeconds × failureThreshold + timeoutSeconds + terminationGracePeriodSeconds;
// the write deadline, which bounds each of the two batches of a closing connection's flush that
// the flush term counts; and the log levels, since at debug or trace a server logs synchronously in
// a connection's expiry callback before it closes the connection (nats-server server/client.go,
// authExpired's sendErrAndDebug and sendErr's trace), a wait M does not count.
type clusteredHubMargin struct {
	livenessPeriodSeconds, livenessTimeoutSeconds, livenessFailureThreshold int
	terminationGracePeriodSeconds                                           int
	writeDeadline                                                           time.Duration
	debug, trace                                                            bool
}

// marginOfM is the terms M is derived from, the nats chart 2.15.1's defaults: a stall term of
// 30 × 3 + 5 + 60 = 155 seconds, nats-server's default write deadline of 10 seconds, and neither
// debug nor trace.
var marginOfM = clusteredHubMargin{
	livenessPeriodSeconds:         30,
	livenessTimeoutSeconds:        5,
	livenessFailureThreshold:      3,
	terminationGracePeriodSeconds: 60,
	writeDeadline:                 10 * time.Second,
}

// clusteredHubMarginSettings is the terms the hub renders, held to marginOfM by checkHubMargin.
// It is a variable of its own so that a test can render other terms (export_test.go) and see the
// hub refuse them.
var clusteredHubMarginSettings = marginOfM

// stallSeconds is m's stall term: the kubelet stops a server that stays stalled after
// failureThreshold failed probes, each up to periodSeconds apart, the last taking timeoutSeconds,
// and kills it once terminationGracePeriodSeconds have passed after its SIGTERM.
func (m clusteredHubMargin) stallSeconds() int {
	return m.livenessPeriodSeconds*m.livenessFailureThreshold + m.livenessTimeoutSeconds + m.terminationGracePeriodSeconds
}

// checkHubMargin refuses terms that break marginOfM's, as a core.InputError naming the chart
// setting: a stall term above marginOfM's 155 seconds, a write deadline other than its 10 seconds,
// or debug or trace logging. The stall term grows with each of its settings and marginOfM's sum
// to 155, so a stall term above it has a setting above marginOfM's own, and the refusal names the
// first such setting.
func checkHubMargin(m clusteredHubMargin) error {
	if stall, limit := m.stallSeconds(), marginOfM.stallSeconds(); stall > limit {
		setting, value := "container.livenessProbe.periodSeconds", m.livenessPeriodSeconds
		for _, term := range []struct {
			setting   string
			value, of int
		}{
			{"container.livenessProbe.periodSeconds", m.livenessPeriodSeconds, marginOfM.livenessPeriodSeconds},
			{"container.livenessProbe.failureThreshold", m.livenessFailureThreshold, marginOfM.livenessFailureThreshold},
			{"container.livenessProbe.timeoutSeconds", m.livenessTimeoutSeconds, marginOfM.livenessTimeoutSeconds},
			{"podTemplate.terminationGracePeriodSeconds", m.terminationGracePeriodSeconds, marginOfM.terminationGracePeriodSeconds},
		} {
			if term.value > term.of {
				setting, value = term.setting, term.value
				break
			}
		}
		return core.InputErrorf(setting, "%s %d makes the hub's stall term, periodSeconds × failureThreshold + timeoutSeconds + terminationGracePeriodSeconds, %d × %d + %d + %d = %d s, above the %d s that catch-up's margin M counts for a server that stays stalled",
			setting, value, m.livenessPeriodSeconds, m.livenessFailureThreshold, m.livenessTimeoutSeconds, m.terminationGracePeriodSeconds, stall, limit)
	}
	if m.writeDeadline != marginOfM.writeDeadline {
		return core.InputErrorf("config.merge.write_deadline", "config.merge.write_deadline %s must be %s: catch-up's margin M counts two batches of a closing connection's flush at that deadline",
			m.writeDeadline, marginOfM.writeDeadline)
	}
	if m.debug {
		return core.InputErrorf("config.merge.debug", "config.merge.debug must be false: at debug a server logs in a connection's expiry callback before it closes the connection, a wait catch-up's margin M does not count")
	}
	if m.trace {
		return core.InputErrorf("config.merge.trace", "config.merge.trace must be false: at trace a server logs in a connection's expiry callback before it closes the connection, a wait catch-up's margin M does not count")
	}
	return nil
}
func clusteredHubConfigMapRef(namespace, release string) string {
	return "/namespaces/" + namespace + "/ConfigMap/" + release + "-config"
}

func clusteredHubTailnetSelector(release string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "nats-tailnet",
		"app.kubernetes.io/instance":  release,
		"app.kubernetes.io/component": "tailnet",
	}
}

func clusteredHubTailnetName(release string) string {
	return release + "-tailnet"
}

func refuseClusteredHubSecret(value pulumi.StringInput, name, input string) pulumi.StringOutput {
	return refuseDispatchSeedInSecret(value, clusteredHubType+" "+name, input)
}

func newClusteredHubKubernetes(ctx *pulumi.Context, comp *ClusteredNatsHub, name string, args *ClusteredNatsHubArgs, s clusteredHubSettings) error {
	provider, err := kubernetes.NewProvider(ctx, s.name+"-kubernetes", &kubernetes.ProviderArgs{
		Kubeconfig:             refuseClusteredHubSecret(args.Kubeconfig, name, "kubeconfig"),
		EnableServerSideApply:  pulumi.Bool(true),
		EnableConfigMapMutable: pulumi.Bool(true),
		EnableSecretMutable:    pulumi.Bool(true),
	}, pulumi.Parent(comp))
	if err != nil {
		return err
	}
	child := []pulumi.ResourceOption{pulumi.Parent(comp), pulumi.Provider(provider)}
	chartOpts := []pulumi.ResourceOption{
		pulumi.Parent(comp), pulumi.Providers(provider),
		pulumi.Transforms([]pulumi.ResourceTransform{protectClusteredHubStatefulSet}),
	}
	var classRead []pulumi.Resource
	if s.priorityClassName != "" {
		class, err := schedulingv1.GetPriorityClass(ctx, s.name+"-priority-class", pulumi.ID(s.priorityClassName), nil, child...)
		if err != nil {
			return err
		}
		classRead = []pulumi.Resource{class}
		chartOpts = append(chartOpts, pulumi.DependsOn(classRead))
	}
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
	if s.listener != nil {
		if err := newClusteredHubListener(ctx, s, classRead, child...); err != nil {
			return err
		}
	}
	if s.catchup == nil {
		return nil
	}
	return registerClusteredHubCatchup(ctx, s, classRead, child...)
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

func clusteredHubIngress(s clusteredHubSettings) networkingv1.NetworkPolicyIngressRuleArray {
	ingress := networkingv1.NetworkPolicyIngressRuleArray{ingressFrom(natsPort, namespacePeers(s.clientNamespaces))}
	if s.tailnet != nil {
		ingress = append(ingress, ingressFrom(natsPort, networkingv1.NetworkPolicyPeerArray{labelPeer(clusteredHubTailnetSelector(s.name))}))
	}
	if s.listener != nil {
		ingress = append(ingress, ingressFrom(natsPort, networkingv1.NetworkPolicyPeerArray{labelPeer(clusteredHubListenerSelector(s.name))}))
	}
	if s.catchup != nil {
		ingress = append(ingress, ingressFrom(natsPort, networkingv1.NetworkPolicyPeerArray{labelPeer(clusteredHubCatchupSelector(s.name))}))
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

func protectClusteredHubStatefulSet(_ context.Context, args *pulumi.ResourceTransformArgs) *pulumi.ResourceTransformResult {
	if args.Type != statefulSetType {
		return nil
	}
	opts := args.Opts
	opts.Protect = true
	return &pulumi.ResourceTransformResult{Props: args.Props, Opts: opts}
}

func clusteredHubChartValues(s clusteredHubSettings) pulumi.Map {
	jetstreamPVC := pulumi.Map{"size": gibibytes(s.size.diskSizeGb)}
	if s.storageClassName != "" {
		jetstreamPVC["storageClassName"] = pulumi.String(s.storageClassName)
	}
	podTemplate := pulumi.Map{
		"configChecksumAnnotation":      pulumi.Bool(false),
		"terminationGracePeriodSeconds": pulumi.Int(s.margin.terminationGracePeriodSeconds),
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
		"merge": pulumi.Map{
			"$include":       pulumi.String(clusteredHubAuthConf),
			"write_deadline": pulumi.String(s.margin.writeDeadline.String()),
			"debug":          pulumi.Bool(s.margin.debug),
			"trace":          pulumi.Bool(s.margin.trace),
		},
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
			"livenessProbe": pulumi.Map{
				"httpGet":          pulumi.Map{"path": pulumi.String("/healthz?js-enabled-only=true")},
				"periodSeconds":    pulumi.Int(s.margin.livenessPeriodSeconds),
				"timeoutSeconds":   pulumi.Int(s.margin.livenessTimeoutSeconds),
				"failureThreshold": pulumi.Int(s.margin.livenessFailureThreshold),
			},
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
		"statefulSet": pulumi.Map{"merge": pulumi.Map{"metadata": pulumi.Map{"annotations": pulumi.Map{
			clusteredHubDependsOnAnnotation: pulumi.String(clusteredHubConfigMapRef(s.namespace, s.name)),
		}}}},
	}
}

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

func chartResources(cpu, memory string) pulumi.Map {
	size := pulumi.Map{"cpu": pulumi.String(cpu), "memory": pulumi.String(memory)}
	return pulumi.Map{"requests": size, "limits": size}
}

func gibibytes(n int) pulumi.String {
	return pulumi.String(fmt.Sprintf("%dGi", n))
}
