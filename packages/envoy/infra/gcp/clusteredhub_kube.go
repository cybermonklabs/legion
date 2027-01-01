package gcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"strings"
	"time"

	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	apiextensions "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apiextensions"
	helmv4 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/helm/v4"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	schedulingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/scheduling/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/natschart"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const (
	clusteredHubClusterPort            = 6222
	clusteredHubWebsocketPort          = 8080
	clusteredHubExporterPort           = 7777
	clusteredHubExporterPortName       = "prom-metrics"
	clusteredHubWaitingMetricsPort     = 7778
	clusteredHubWaitingMetricsPortName = "waiting-metrics"
	clusteredHubKeptConsumerMark       = "__tmp_kept_consumer"
	clusteredHubMaxFileStoreAnnotation = "envoy-infra.sjawhar.dev/max-file-store"
	clusteredHubSyncIntervalAnnotation = "envoy-infra.sjawhar.dev/sync-interval"
	clusteredHubWebsocketAnnotation    = "envoy-infra.sjawhar.dev/websocket"
	clusteredHubAuthConf               = "auth.conf"
	statefulSetType                    = "kubernetes:apps/v1:StatefulSet"
	clusteredHubDependsOnAnnotation    = "config.kubernetes.io/depends-on"
)

func clusteredHubConfigMapRef(namespace, release string) string {
	return "/namespaces/" + namespace + "/ConfigMap/" + hubfile.SharedConfigMapName(release)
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

func clusteredHubKubeconfig(name string, args *ClusteredNatsHubArgs) pulumi.StringOutput {
	if g := args.GkeCluster; g != nil {
		return clusteredHubGkeKubeconfig(clusteredHubType+" "+name, g)
	}
	return refuseClusteredHubSecret(args.Kubeconfig, name, "kubeconfig")
}

func clusteredHubGkeKubeconfig(hub string, g *ClusteredHubGkeClusterArgs) pulumi.StringOutput {
	kubeconfig := pulumi.All(g.Endpoint, g.ClusterCaCertificate, g.Name).ApplyT(func(values []any) (string, error) {
		parts, err := outputStrings(hub, values, "gkeCluster.endpoint", "gkeCluster.clusterCaCertificate", "gkeCluster.name")
		if err != nil {
			return "", err
		}
		if err := refuseGkeCluster(parts[0], parts[1], parts[2]); err != nil {
			return "", fmt.Errorf("%s: %w", hub, err)
		}
		return renderKubeconfig(parts[0], parts[1], parts[2]), nil
	})
	return pulumi.Unsecret(kubeconfig).(pulumi.StringOutput)
}

func refuseGkeCluster(endpoint, ca, name string) error {
	for _, in := range []struct{ input, value string }{
		{"gkeCluster.endpoint", endpoint}, {"gkeCluster.clusterCaCertificate", ca}, {"gkeCluster.name", name},
	} {
		if bus.HoldsSeed(in.value) {
			return core.InputErrorf(in.input, "%w", core.SeedRefusal(in.input))
		}
	}
	if !gkeEndpoint(endpoint) {
		return core.InputErrorf("gkeCluster.endpoint",
			"gkeCluster.endpoint must be the cluster's endpoint as GKE gives it, a host name or an IPv4 address, or an IPv6 address in brackets, with no scheme, user, port, path, query or fragment (not echoed)")
	}
	if why := gkeCACertificateRefusal(ca); why != "" {
		return core.InputErrorf("gkeCluster.clusterCaCertificate",
			"gkeCluster.clusterCaCertificate must be base64 of PEM CERTIFICATE blocks and nothing else, as GKE gives masterAuth.clusterCaCertificate, but %s (not echoed)", why)
	}
	if !gkeClusterName(name) {
		return core.InputErrorf("gkeCluster.name", "gkeCluster.name %s (not echoed)", gkeClusterNameRule)
	}
	return nil
}

func gkeEndpoint(endpoint string) bool {
	if inner, ok := strings.CutPrefix(endpoint, "["); ok {
		inner, ok = strings.CutSuffix(inner, "]")
		addr, err := netip.ParseAddr(inner)
		return ok && err == nil && addr.Is6() && addr.Zone() == ""
	}
	if addr, err := netip.ParseAddr(endpoint); err == nil {
		return addr.Is4()
	}
	topLabel := endpoint[strings.LastIndex(endpoint, ".")+1:]
	return dispatchDomainShaped(endpoint) && strings.Trim(topLabel, "0123456789") != ""
}

var gkeCACertificateRule = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,2}$`)

func gkeCACertificateRefusal(ca string) string {
	data, err := base64.StdEncoding.Strict().DecodeString(ca)
	if !gkeCACertificateRule.MatchString(ca) || err != nil {
		return "it is not base64"
	}
	begin := []byte("-----BEGIN ")
	for n := 1; ; n++ {
		trimmed := bytes.TrimLeft(data, " \t\r\n")
		switch {
		case len(trimmed) == 0 && n == 1:
			return "it holds no PEM block"
		case len(trimmed) == 0:
			return ""
		case !bytes.HasPrefix(trimmed, begin):
			return fmt.Sprintf("it holds bytes outside a PEM block before block %d", n)
		case len(trimmed) < len(data) && data[len(data)-len(trimmed)-1] != '\n':
			return fmt.Sprintf("block %d does not start a line, so a PEM reader skips it", n)
		}
		data = trimmed
		block, rest := pem.Decode(data)
		switch {
		case block == nil || bytes.Count(data[:len(data)-len(rest)], begin) != 1:
			return fmt.Sprintf("block %d is not a whole PEM block", n)
		case block.Type != "CERTIFICATE":
			return fmt.Sprintf("block %d is not a CERTIFICATE", n)
		case len(block.Headers) > 0:
			return fmt.Sprintf("block %d carries PEM headers", n)
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return fmt.Sprintf("block %d is not an X.509 certificate", n)
		}
		data = rest
	}
}

func newClusteredHubKubernetes(ctx *pulumi.Context, comp *ClusteredNatsHub, name string, args *ClusteredNatsHubArgs, s clusteredHubSettings) error {
	kubeconfig := clusteredHubKubeconfig(name, args)
	if s.dropSharedAuthConf {
		kubeconfig = kubeconfig.ApplyTWithContext(ctx.Context(), func(ctx context.Context, text string) (string, error) {
			return text, refuseEarlyDrop(ctx, text, s)
		}).(pulumi.StringOutput)
	}
	provider, err := kubernetes.NewProvider(ctx, s.name+"-kubernetes", &kubernetes.ProviderArgs{
		Kubeconfig:             kubeconfig,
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
	withdraw, err := withdrawProofsFirst(ctx, name, s.namespace, kubeconfig)
	if err != nil {
		return err
	}
	chartOpts = append(chartOpts, pulumi.Transforms([]pulumi.ResourceTransform{withdraw}))
	if s.fileConfigMap != "" {
		file, err := newClusteredHubFile(ctx, comp, kubeconfig, s)
		if err != nil {
			return err
		}
		chartOpts = append(chartOpts, pulumi.DependsOn([]pulumi.Resource{file}))
	}
	chart, err := newClusteredHubChart(ctx, s, clusteredHubChartValues(s), chartOpts...)
	if err != nil {
		return err
	}

	_, err = apiextensions.NewCustomResource(ctx, s.name, &apiextensions.CustomResourceArgs{
		ApiVersion: pulumi.String("monitoring.googleapis.com/v1"), Kind: pulumi.String("PodMonitoring"),
		Metadata: objectMeta(s.name, s.namespace),
		OtherFields: kubernetes.UntypedArgs{"spec": pulumi.Map{
			"selector":  pulumi.Map{"matchLabels": pulumi.ToStringMap(hubPods)},
			"endpoints": clusteredHubMetricEndpoints(s),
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
	if s.bucketProvisioning == nil {
		_, err := newClusteredHubListener(ctx, comp, s, classRead, child...)
		return err
	}
	jobWaits := append([]pulumi.Resource{chart, policy}, classRead...)
	job, err := newClusteredHubBucketJob(ctx, s, append(child, pulumi.DependsOn(jobWaits))...)
	if err != nil {
		return err
	}
	listener, err := newClusteredHubListener(ctx, comp, s, append(classRead, job), child...)
	if err != nil {
		return err
	}
	comp.ServiceUrl = listener.URN().ApplyT(func(pulumi.URN) string { return s.serviceURL }).(pulumi.StringOutput)
	return nil
}

func newClusteredHubChart(ctx *pulumi.Context, s clusteredHubSettings, values pulumi.Map, opts ...pulumi.ResourceOption) (*helmv4.Chart, error) {
	plain, err := plainChartValues(values)
	if err == nil {
		err = core.ChartJetStreamDomainRefusal(plain, clusteredHubNatsConfTemplate)
	}
	if err != nil {
		return nil, fmt.Errorf("%s %s: the chart's values: %w", clusteredHubType, s.name, err)
	}
	archivePath, err := natschart.Path()
	if err != nil {
		return nil, err
	}
	opts = append(opts, pulumi.Transforms([]pulumi.ResourceTransform{clusteredHubChartTransform(s)}))
	return helmv4.NewChart(ctx, s.name, &helmv4.ChartArgs{
		Chart:     pulumi.String(archivePath),
		Name:      pulumi.String(s.name),
		Namespace: pulumi.String(s.namespace),
		Values:    values,
	}, opts...)
}

func plainChartValues(values pulumi.Map) (map[string]any, error) {
	plain, err := plainChartValue(values, "")
	if err != nil {
		return nil, err
	}
	return plain.(map[string]any), nil
}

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
	if s.bucketProvisioning != nil {
		ingress = append(ingress, ingressFrom(natsPort, networkingv1.NetworkPolicyPeerArray{labelPeer(clusteredHubBucketSelector(s.name))}))
	}
	if s.websocket != nil {
		ingress = append(ingress, ingressFrom(clusteredHubWebsocketPort, nil))
	}
	ingress = append(ingress, ingressFrom(clusteredHubClusterPort, networkingv1.NetworkPolicyPeerArray{labelPeer(clusteredHubSelector(s.name))}))
	if len(s.monitorNamespaces) > 0 {
		ingress = append(ingress, ingressFrom(monitorPort, namespacePeers(s.monitorNamespaces)))
	}
	if s.waitingItemsMetricsImage != "" {
		ingress = append(ingress, ingressFrom(clusteredHubWaitingMetricsPort, namespacePeers(s.metricsNamespaces)))
	}
	return append(ingress, ingressFrom(clusteredHubExporterPort, namespacePeers(s.metricsNamespaces)))
}

func clusteredHubMetricEndpoints(s clusteredHubSettings) pulumi.Array {
	endpoints := pulumi.Array{pulumi.Map{
		"port": pulumi.String(clusteredHubExporterPortName), "interval": pulumi.String("30s"),
		"metricRelabeling": clusteredHubMetricRelabeling(),
	}}
	if s.waitingItemsMetricsImage != "" {
		endpoints = append(endpoints, pulumi.Map{"port": pulumi.String(clusteredHubWaitingMetricsPortName), "interval": pulumi.String("30s")})
	}
	return endpoints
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
	wait := core.NATSDeploymentWait.String()
	opts.CustomTimeouts = &pulumi.CustomTimeouts{Create: wait, Update: wait}
	return &pulumi.ResourceTransformResult{Props: args.Props, Opts: opts}
}

func clusteredHubChartTransform(s clusteredHubSettings) pulumi.ResourceTransform {
	configMapName := hubfile.SharedConfigMapName(s.name)
	return func(ctx context.Context, args *pulumi.ResourceTransformArgs) *pulumi.ResourceTransformResult {
		if args.Type != "kubernetes:core/v1:ConfigMap" {
			return protectClusteredHubStatefulSet(ctx, args)
		}
		if meta, ok := args.Props["metadata"].(pulumi.Map); ok {
			if name, ok := meta["name"].(pulumi.String); ok && string(name) != configMapName {
				return nil
			}
		}
		metadata := pulumi.ToOutput(args.Props["metadata"])
		props := maps.Clone(args.Props)
		props["data"] = pulumi.All(metadata, args.Props["data"]).ApplyT(func(values []any) (any, error) {
			name, ok := stringMapValue(values[0], "name")
			if !ok || name != configMapName {
				return values[1], nil
			}
			config, ok := stringMapValue(values[1], clusteredHubNatsConf)
			if !ok {
				return nil, &core.RenderedHubConfigError{Unreadable: errors.New("the chart's ConfigMap data holds no nats.conf text")}
			}
			auth, held := s.authConf, map[string]string{clusteredHubNatsConf: config}
			if s.fileConfigMap == "" {
				if auth, ok = stringMapValue(values[1], clusteredHubAuthConf); !ok {
					return nil, &core.RenderedHubConfigError{Unreadable: errors.New("the chart's ConfigMap data holds no " + clusteredHubAuthConf + " text")}
				}
				held[clusteredHubAuthConf] = auth
			}
			if err := core.RenderedHubConfigRefusal(config, map[string]string{clusteredHubAuthConf: auth}); err != nil {
				return nil, err
			}
			return values[1], refuseConfigMapSize(configMapName, held)
		})
		return &pulumi.ResourceTransformResult{Props: props, Opts: sharedConfigMapOptions(s, args.Opts)}
	}
}

func stringMapValue(raw any, key string) (string, bool) {
	switch m := raw.(type) {
	case map[string]any:
		v, ok := m[key].(string)
		return v, ok
	case map[string]string:
		v, ok := m[key]
		return v, ok
	default:
		return "", false
	}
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
	podMerge, podSpec := pulumi.Map{}, pulumi.Map{}
	if s.priorityClassName != "" {
		podSpec["priorityClassName"] = pulumi.String(s.priorityClassName)
	}
	if s.natsComputeClassName != "" {
		podSpec["nodeSelector"] = pulumi.Map{"cloud.google.com/compute-class": pulumi.String(s.natsComputeClassName)}
	}
	if len(podSpec) > 0 {
		podMerge["spec"] = podSpec
	}
	annotations := pulumi.Map{clusteredHubMaxFileStoreAnnotation: gibibytes(s.size.maxFileStoreGb)}
	for key, value := range s.podAnnotations {
		annotations[key] = pulumi.String(value)
	}
	websocket := clusteredHubWebsocketValues(s)
	if websocket != nil {
		annotations[clusteredHubWebsocketAnnotation] = pulumi.String(chartValuesDigest(websocket))
	}
	configMap, container := pulumi.Map{}, pulumi.Map{}
	if s.fileConfigMap == "" {
		configMap["merge"] = pulumi.Map{"data": pulumi.Map{clusteredHubAuthConf: pulumi.String(s.authConf)}}
	} else {
		annotations[clusteredHubNatsConfAnnotation] = pulumi.Map{"$tplYaml": pulumi.String(clusteredHubNatsConfTemplate)}
		container["patch"] = clusteredHubFileMount()
	}
	jetstream := pulumi.Map{
		"enabled":     pulumi.Bool(true),
		"fileStore":   pulumi.Map{"pvc": jetstreamPVC, "maxSize": gibibytes(s.size.maxFileStoreGb)},
		"memoryStore": pulumi.Map{"enabled": pulumi.Bool(false)},
	}
	if s.syncAlways {
		jetstream["merge"] = pulumi.Map{"sync_interval": pulumi.String("always")}
		annotations[clusteredHubSyncIntervalAnnotation] = pulumi.String("always")
	}
	podMerge["metadata"] = pulumi.Map{"annotations": annotations}
	podTemplate["merge"] = podMerge
	if patch := clusteredHubPodPatch(s); len(patch) > 0 {
		podTemplate["patch"] = patch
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
		"cluster":   clusteredHubCluster(s),
		"jetstream": jetstream,
		"monitor":   pulumi.Map{"enabled": pulumi.Bool(true), "port": pulumi.Int(monitorPort)},
		"merge":     pulumi.Map{"$include": pulumi.String(clusteredHubAuthConf)},
	}
	if websocket != nil {
		config["websocket"] = websocket
	}
	maps.Copy(container, pulumi.Map{
		"startupProbe": pulumi.Map{
			"periodSeconds": pulumi.Int(10), "failureThreshold": pulumi.Int(int(core.NATSStoreStartup / (10 * time.Second))),
		},
		"image":     pulumi.Map{"fullImageName": pulumi.String(s.images.nats)},
		"resources": chartResources(s.size.natsCPU, s.size.natsMemory),
		"env":       env,
	})
	return pulumi.Map{
		"fullnameOverride": pulumi.String(s.name),
		"natsBox":          pulumi.Map{"enabled": pulumi.Bool(false)},
		"config":           config,
		"configMap":        configMap,
		"container":        container,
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

func clusteredHubPodPatch(s clusteredHubSettings) pulumi.Array {
	patch := pulumi.Array{}
	if s.waitingItemsMetricsImage != "" {
		patch = append(patch, pulumi.Map{
			"op": pulumi.String("add"), "path": pulumi.String("/spec/containers/-"),
			"value": pulumi.Map{
				"name": pulumi.String("waiting-items-metrics"), "image": pulumi.String(s.waitingItemsMetricsImage),
				"command": pulumi.Array{pulumi.String("/usr/local/bin/envoy-infra")},
				"args": pulumi.Array{
					pulumi.String("waiting-items-metrics"), pulumi.String("--monitor"), pulumi.String(fmt.Sprintf("http://127.0.0.1:%d", monitorPort)),
					pulumi.String("--account"), pulumi.String(s.waitingItemsAccount),
					pulumi.String("--listen"), pulumi.String(fmt.Sprintf(":%d", clusteredHubWaitingMetricsPort)),
				},
				"ports":     pulumi.Array{pulumi.Map{"name": pulumi.String(clusteredHubWaitingMetricsPortName), "containerPort": pulumi.Int(clusteredHubWaitingMetricsPort)}},
				"resources": chartResources(clusteredHubWaitingMetricsCPU, clusteredHubWaitingMetricsMemory),
				"securityContext": pulumi.Map{
					"allowPrivilegeEscalation": pulumi.Bool(false),
					"readOnlyRootFilesystem":   pulumi.Bool(true),
					"runAsNonRoot":             pulumi.Bool(true),
					"runAsUser":                pulumi.Int(65532),
					"runAsGroup":               pulumi.Int(65532),
					"capabilities":             pulumi.Map{"drop": pulumi.Array{pulumi.String("ALL")}},
					"seccompProfile":           pulumi.Map{"type": pulumi.String("RuntimeDefault")},
				},
			},
		})
	}
	if s.fileConfigMap != "" {
		patch = append(patch, clusteredHubFileVolume(s)...)
	}
	return patch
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
		merge["ping_interval"], merge["ping_max"] = pulumi.String(core.RoutePingInterval), pulumi.Int(core.RoutePingMax)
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
