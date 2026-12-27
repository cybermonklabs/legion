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
)

const (
	clusteredHubClusterPort            = 6222
	clusteredHubWebsocketPort          = 8080
	clusteredHubExporterPort           = 7777
	clusteredHubExporterPortName       = "prom-metrics"
	clusteredHubKeptConsumerMark       = "__tmp_kept_consumer"
	clusteredHubNoAuthUserAnnotation   = "envoy-infra.sjawhar.dev/no-auth-user"
	clusteredHubMaxFileStoreAnnotation = "envoy-infra.sjawhar.dev/max-file-store"
	clusteredHubAuthCalloutAnnotation  = "envoy-infra.sjawhar.dev/auth-callout"
	clusteredHubWebsocketAnnotation    = "envoy-infra.sjawhar.dev/websocket"
	clusteredHubAuthConf               = "auth.conf"
	statefulSetType                    = "kubernetes:apps/v1:StatefulSet"
	clusteredHubDependsOnAnnotation    = "config.kubernetes.io/depends-on"
)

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
	ingress = append(ingress, ingressFrom(clusteredHubExporterPort, namespacePeers(s.metricsNamespaces)))
	if s.floorCensus != nil {
		ingress = append(ingress, ingressFrom(clusteredHubFloorCensusPort, namespacePeers(s.floorCensus.Namespaces)))
	}
	return ingress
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
		"configChecksumAnnotation": pulumi.Bool(false),
		"topologySpreadConstraints": pulumi.Map{"topology.kubernetes.io/zone": pulumi.Map{
			"maxSkew": pulumi.Int(1), "whenUnsatisfiable": pulumi.String("DoNotSchedule"), "minDomains": pulumi.Int(clusteredHubServers),
		}},
	}
	podMerge := pulumi.Map{}
	if s.priorityClassName != "" {
		podMerge["spec"] = pulumi.Map{"priorityClassName": pulumi.String(s.priorityClassName)}
	}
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
	if s.floorCensus != nil {
		podTemplate["patch"] = pulumi.Array{pulumi.Map{
			"op": pulumi.String("add"), "path": pulumi.String("/spec/containers/-"), "value": clusteredHubFloorCensusReader(s.floorCensus.Image),
		}}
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
	if s.sessionNKey != "" {
		merge["no_auth_user"] = pulumi.String(s.sessionNKey)
	}
	return pulumi.Map{
		"enabled": pulumi.Bool(true), "port": pulumi.Int(clusteredHubWebsocketPort),
		"tls":   pulumi.Map{"enabled": pulumi.Bool(true), "secretName": pulumi.String(s.websocket.TLSSecretName)},
		"merge": merge,
	}
}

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

func chartResources(cpu, memory string) pulumi.Map {
	size := pulumi.Map{"cpu": pulumi.String(cpu), "memory": pulumi.String(memory)}
	return pulumi.Map{"requests": size, "limits": size}
}

func gibibytes(n int) pulumi.String {
	return pulumi.String(fmt.Sprintf("%dGi", n))
}
