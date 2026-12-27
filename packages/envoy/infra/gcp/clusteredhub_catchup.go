package gcp

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pulumi/pulumi-go-provider/infer"
	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	apiextensions "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apiextensions"
	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	policyv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/policy/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// The rows of envoy-catchup's settings table (packages/envoy/internal/catchup/settings.go,
// Settings) the component renders, apart from the sender limit's two, which are bus's. This module
// cannot import the program's packages without making each edit of them cut a plugin release, so
// the names are written again here, and cmd/catchup's TestTheCatchupPodGraceCoversTheDrainLimit
// reads the rendered Deployment's golden with the program's own settings reader, which holds every
// name the pod renders to a row of that table.
const (
	catchupNATSURLsSetting          = "ENVOY_CATCHUP_NATS_URLS"
	catchupIdentitySetting          = "ENVOY_CATCHUP_IDENTITY"
	catchupNATSTokenFileSetting     = "ENVOY_CATCHUP_NATS_TOKEN_FILE"
	catchupHealthPortSetting        = "ENVOY_CATCHUP_HEALTH_PORT"
	catchupContextCapSetting        = "ENVOY_CATCHUP_CONTEXT_CAP"
	catchupReadBoundSetting         = "ENVOY_CATCHUP_READ_BOUND"
	catchupMaxQueueAgeSetting       = "ENVOY_CATCHUP_MAX_QUEUE_AGE"
	catchupResponseThresholdSetting = "ENVOY_CATCHUP_RESPONSE_THRESHOLD"
	catchupPageBytesSetting         = "ENVOY_CATCHUP_PAGE_BYTES"
	catchupDrainLimitSetting        = "ENVOY_CATCHUP_DRAIN_LIMIT"
	catchupLandingWaitSetting       = "ENVOY_CATCHUP_LANDING_WAIT"
	catchupDispatchHealthURLSetting = "ENVOY_CATCHUP_DISPATCH_HEALTH_URL"
)

const (
	// clusteredHubCatchupMinReplicas is the fewest catch-up replicas the hub runs: the service runs
	// as two or more, so the requests of a replica that stops are taken by another at once.
	clusteredHubCatchupMinReplicas = 2
	// clusteredHubCatchupMinContextCap is the least ENVOY_CATCHUP_CONTEXT_CAP envoy-catchup takes:
	// at least two contexts at once for each session.
	clusteredHubCatchupMinContextCap = 2

	// clusteredHubCatchupHealthPort is ENVOY_CATCHUP_HEALTH_PORT, the port of the program's
	// /healthz, /readyz and /metrics, which the probes ask and the scrape reads by the port's name,
	// clusteredHubCatchupMetricsPortName. The component renders the program's own default, so the
	// port it names is the one the program serves.
	clusteredHubCatchupHealthPort      = 8080
	clusteredHubCatchupMetricsPortName = "metrics"

	// clusteredHubCatchupCPU and clusteredHubCatchupMemory are the catch-up container's request and
	// limit, the whole of its pod's: at most 32 readers at once, each holding one page of a stored
	// read. They meet Autopilot's floors for a pod with no anti-affinity (clusteredHubPodMinCPU,
	// autopilotPodMinMemory) and its memory-per-CPU ratio, 2 GiB per CPU.
	clusteredHubCatchupCPU    = "500m"
	clusteredHubCatchupMemory = "1Gi"

	// clusteredHubCatchupDrainLimitSeconds is the ENVOY_CATCHUP_DRAIN_LIMIT the component renders:
	// the program's own default, request_time's default and the 5 seconds past it the program
	// requires, so a stored read admitted before a stop is answered within the drain. The
	// program's drain returns at this limit (serviceboot.Run) and the process exits, so the pod's
	// grace holds it.
	clusteredHubCatchupDrainLimitSeconds = 45
	// clusteredHubCatchupLandingWaitMax is the largest catchup.landingWait the component renders:
	// request_time's 40 s default, which the component leaves in force, less the stored read's 30 s
	// wait bound, since envoy-catchup refuses a request_time below their sum.
	clusteredHubCatchupLandingWaitMax = 10 * time.Second
	// clusteredHubCatchupGraceMarginSeconds is the grace the pod keeps past the drain limit: the
	// kubelet's own latency in sending SIGTERM, the process's exit and the container's teardown
	// after the limit, and a late tick on a loaded node. It does not cover a program that runs
	// over its own limit, which it never does.
	clusteredHubCatchupGraceMarginSeconds = 10
	// clusteredHubCatchupGraceSeconds is the catch-up pod's terminationGracePeriodSeconds: the
	// drain limit and the margin, with no preStop wait before them. The catch-up pods sit behind
	// no Service, so no node's proxy has an endpoint removal to learn before SIGTERM, and NATS
	// sends a replica's queue group no further request once its drain has unsubscribed it. This
	// module cannot import the program, so cmd/catchup's TestTheCatchupPodGraceCoversTheDrainLimit
	// holds the rendered grace, less any preStop sleep, less the drain limit the program takes from
	// the pod's environment, equal to this margin.
	clusteredHubCatchupGraceSeconds = clusteredHubCatchupDrainLimitSeconds + clusteredHubCatchupGraceMarginSeconds
)

// ClusteredHubCatchupArgs are Envoy's catch-up service, envoy-catchup, which the hub runs as a
// workload of its own: the image that carries it, the catch-up builds the deployment lists beside
// that pin, its replicas, the audience of the token its ServiceAccount presents to NATS, and the
// rows of its settings table the deployment chooses. The service reaches NATS at the hub's client
// Service; the component renders that, its ServiceAccount and the token's file, its health port
// and its drain limit itself.
type ClusteredHubCatchupArgs struct {
	// A release's Envoy image, which carries envoy-catchup, pinned: <name>@sha256:<digest>, a
	// digest that an entry of builds names.
	Image string `pulumi:"image"`
	// The catch-up builds the deployment lists beside image, each an image digest and the commit it
	// was built from: from catch-up's first production build on, so a pin below that build names
	// none of them. The component renders only an image whose digest an entry names. Required and
	// not empty; the schema leaves it optional so that a stack without it reaches the component's
	// refusal, which names catchup.builds.
	Builds []ClusteredHubCatchupBuildArgs `pulumi:"builds,optional"`
	// The number of replicas, at least 2. The queue's durable takes 32 times this count as its
	// acknowledgement limit, so both read the one value the deployment gives.
	Replicas int `pulumi:"replicas"`
	// The audience of the projected token of the service's own ServiceAccount, <name>-catchup,
	// which each replica presents to the auth service as each kind's CONNECT user, from the file
	// ENVOY_CATCHUP_NATS_TOKEN_FILE names: the broker's BROKER_NATS_K8S_AUDIENCE, whose
	// BROKER_NATS_SERVICES lists that account as catch-up's two kinds. Required, and refused
	// without authCallout, whose auth service alone admits a token, and holding whitespace or a
	// control character anywhere, since the broker trims its own audience.
	NatsAudience string `pulumi:"natsAudience"`
	// The catch-up identity that the deployed grant of catchup-answer names,
	// ENVOY_CATCHUP_IDENTITY: the answering connection takes the answers to its own requests under
	// _INBOX_envoy.catchup.<identity>, the one inbox family that grant lets it subscribe, and a
	// replica whose identity the grant does not name serves nothing. Required, one NATS subject
	// token that an entry of BROKER_NATS_SERVICES can name; the deployment that first runs catch-up
	// gives it the identity its grant names.
	Identity string `pulumi:"identity"`
	// The cap must be from 2 to listenerwire.CatchupSlotsMax, as envoy-catchup requires.
	ContextCap int `pulumi:"contextCap"`
	// D, Q and R, each a Go duration such as 5m: ENVOY_CATCHUP_READ_BOUND (above 20s),
	// ENVOY_CATCHUP_MAX_QUEUE_AGE and ENVOY_CATCHUP_RESPONSE_THRESHOLD (each at least 1s). R cannot
	// exceed ENVOY_CATCHUP_REQUESTS's MaxAge. It is the session export's response threshold, so
	// the store account's export uses the same value. Unset variables keep the program's defaults.
	// envoy-catchup refuses to start, naming the setting, unless Q + 2S + D + 1 minute is below R,
	// where S is the program's 5-minute clock-skew bound, a constant and no setting.
	ReadBound         *string `pulumi:"readBound,optional"`
	MaxQueueAge       *string `pulumi:"maxQueueAge,optional"`
	ResponseThreshold *string `pulumi:"responseThreshold,optional"`
	// The byte bound of one stored-read page, ENVOY_CATCHUP_PAGE_BYTES, at least 1. Unset, the
	// program takes the page budget of one source at ENVOY_NOTIFICATIONS's source limit, and it
	// refuses a smaller value when it starts.
	PageBytes *int `pulumi:"pageBytes,optional"`
	// The limit on the messages each agent session sends, which the service's sender budget
	// keeps: how many a minute, from 1 to 60000, and how many at once, at least 1 and only with a
	// rate, as the session listener's. Unset, there is no limit, and a rate with no burst takes
	// the rate as its burst. The rate refills the burst in at most bus.MaxSenderRefillTime,
	// 1,000,000,000 seconds, since envoy-catchup refuses to start on a longer refill time.
	SenderMessagesPerMinute *int `pulumi:"senderMessagesPerMinute,optional"`
	SenderMessageBurst      *int `pulumi:"senderMessageBurst,optional"`
	// landing_wait, ENVOY_CATCHUP_LANDING_WAIT, a Go duration from 1ms to 10s: the component renders
	// no request_time, and envoy-catchup refuses a landing_wait that, beside the stored read's 30 s
	// wait, passes request_time's 40 s default. Unset, the variable is unset and the program takes
	// its default.
	LandingWait *string `pulumi:"landingWait,optional"`
	// The /healthz of the stack's Dispatch, ENVOY_CATCHUP_DISPATCH_HEALTH_URL, whose report of the
	// native removal step the program reads before it serves: an absolute http or https URL with a
	// host and no user, such as http://<hostname>.dispatch.svc.cluster.local:8766/healthz. Unset,
	// the variable is unset and the program takes the step as off.
	DispatchHealthUrl *string `pulumi:"dispatchHealthUrl,optional"`
}

// Annotate names the type gcp:ClusteredHubCatchup in the schema, for the reason NATSUserArgs's
// gives.
func (c *ClusteredHubCatchupArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubCatchup")
}

// ClusteredHubCatchupBuildArgs is one catch-up build of catchup.builds: the digest of its image and
// the commit it was built from.
type ClusteredHubCatchupBuildArgs struct {
	// The image's digest, sha256:<64 lowercase hex digits>, as it follows the @ of a pin.
	Digest string `pulumi:"digest"`
	// The commit the image was built from.
	Commit string `pulumi:"commit"`
}

// Annotate names the type gcp:ClusteredHubCatchupBuild in the schema, for the reason
// NATSUserArgs's gives.
func (b *ClusteredHubCatchupBuildArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubCatchupBuild")
}

// clusteredHubCatchup is the resolved catch-up service, nil without one: its image, its replicas,
// the audience of its projected token, and env, its environment as NAME=value in the table's
// order.
type clusteredHubCatchup struct {
	image        string
	replicas     int
	natsAudience string
	env          []string
}

// catchupSeedFields are the paths and values of the catch-up service's plain string inputs, none
// without it, for clusteredHubSeededInput: the strings that reach the Deployment or a refusal that
// quotes them, and each entry of builds, by its index, as catchup.builds[<i>].digest and
// catchup.builds[<i>].commit.
func catchupSeedFields(c *ClusteredHubCatchupArgs) []struct{ path, value string } {
	if c == nil {
		return nil
	}
	fields := []struct{ path, value string }{
		{"catchup.image", c.Image}, {"catchup.natsAudience", c.NatsAudience}, {"catchup.identity", c.Identity},
	}
	for i, b := range c.Builds {
		fields = append(fields, struct{ path, value string }{fmt.Sprintf("catchup.builds[%d].digest", i), b.Digest},
			struct{ path, value string }{fmt.Sprintf("catchup.builds[%d].commit", i), b.Commit})
	}
	for _, d := range []struct {
		path  string
		value *string
	}{
		{"catchup.readBound", c.ReadBound},
		{"catchup.maxQueueAge", c.MaxQueueAge}, {"catchup.responseThreshold", c.ResponseThreshold},
		{"catchup.landingWait", c.LandingWait}, {"catchup.dispatchHealthUrl", c.DispatchHealthUrl},
	} {
		if d.value != nil {
			fields = append(fields, struct{ path, value string }{d.path, *d.value})
		}
	}
	return fields
}

// newClusteredHubCatchup resolves the catch-up service: nil without catchup. It refuses, each a
// core.InputError naming the input, an empty or absent builds, an image not pinned by digest, an
// image whose digest no entry of builds names, so that no pin goes below catch-up's first
// production build, fewer than two replicas, no natsAudience, one without authCallout or one
// checkNatsAudience refuses, no identity, one the role chain's builder refuses
// (native.RoleChainReplyPrefix), as envoy-catchup does at its start, or one that no entry of
// BROKER_NATS_SERVICES can name (natsgrant.ServiceMachineID), a context cap below two
// or above listenerwire.CatchupSlotsMax, a duration that is not a Go duration at or above its row's
// minimum, a page bound below one byte, the sender limit core.CheckSenderLimit refuses, and a
// dispatchHealthUrl that is not an absolute http or https URL with a host and no user. The rule
// across rows, Q + 2S + D + 1 minute below R, is the program's to hold when it starts: it reads its
// defaults for the rows left unset, and R's is the export list's, which this module does not
// import. A seed in any plain string input is clusteredHubSeededInput's to refuse, before any of
// these.
//
// The environment holds the rows in the table's order: the hub's client Service as the store
// account's servers, the identity, the token file at natsTokenFile, the health port, the context
// cap and the drain limit the pod's grace holds, and each optional row exactly when it is given.
func newClusteredHubCatchup(args *ClusteredNatsHubArgs, s clusteredHubSettings) (*clusteredHubCatchup, error) {
	c := args.Catchup
	if c == nil {
		return nil, nil
	}
	if len(c.Builds) == 0 {
		return nil, core.InputErrorf("catchup.builds", "catchup.builds lists no build: the component renders only a catchup.image whose digest an entry of catchup.builds names, each entry an image digest and the commit it was built from, from catch-up's first production build on")
	}
	if !imageRule.MatchString(c.Image) {
		return nil, core.InputErrorf("catchup.image", "catchup.image %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", c.Image)
	}
	_, digest, _ := strings.Cut(c.Image, "@")
	if !slices.ContainsFunc(c.Builds, func(b ClusteredHubCatchupBuildArgs) bool { return b.Digest == digest }) {
		return nil, core.InputErrorf("catchup.image", "catchup.image %q names no build that catchup.builds lists: the list starts at catch-up's first production build, so a pin it does not name may be below that build", c.Image)
	}
	if c.Replicas < clusteredHubCatchupMinReplicas {
		return nil, core.InputErrorf("catchup.replicas", "catchup.replicas %d must be at least %d: the catch-up service runs as two or more replicas, so the requests of a replica that stops are taken by another at once",
			c.Replicas, clusteredHubCatchupMinReplicas)
	}
	if c.NatsAudience == "" {
		return nil, core.InputErrorf("catchup.natsAudience", "catchup.natsAudience is required: each catch-up replica connects to NATS with a projected token of its ServiceAccount %s for that audience, the broker's BROKER_NATS_K8S_AUDIENCE, and holds no seed",
			clusteredHubCatchupName(s.name))
	}
	if args.AuthCallout == nil {
		return nil, core.InputErrorf("catchup.natsAudience", "catchup.natsAudience is set without authCallout: catch-up presents its projected ServiceAccount token for natsAudience to the auth service, which only a hub with authCallout asks about a connection")
	}
	if err := checkNatsAudience("catchup.natsAudience", c.NatsAudience); err != nil {
		return nil, err
	}
	if c.Identity == "" {
		return nil, core.InputErrorf("catchup.identity", "catchup.identity is required: the catch-up identity the deployed grant of catchup-answer names, under whose reply prefix envoy-catchup takes the answers to its own requests as %s", catchupIdentitySetting)
	}
	if _, err := native.RoleChainReplyPrefix(native.RoleChainCallerCatchup, c.Identity); err != nil {
		return nil, core.InputErrorf("catchup.identity", "catchup.identity %q must be one NATS subject token of at most %d bytes, with no dot, wildcard, white space or control character: envoy-catchup builds its reply prefix from %s with the role chain's builder and refuses to start on any identity that builder refuses",
			c.Identity, native.RoleChainIdentityMaxBytes, catchupIdentitySetting)
	}
	if !natsgrant.ServiceMachineID(c.Identity) {
		return nil, core.InputErrorf("catchup.identity", "catchup.identity %q holds '/' or '=', or is '-', which no BROKER_NATS_SERVICES entry can name: "+
			"the auth service admits catch-up's answering connections by its entry catchup-answer/<identity>", c.Identity)
	}
	if c.ContextCap < clusteredHubCatchupMinContextCap {
		return nil, core.InputErrorf("catchup.contextCap", "catchup.contextCap %d must be at least %d: %s, the most contexts one session holds at once, which envoy-catchup requires",
			c.ContextCap, clusteredHubCatchupMinContextCap, catchupContextCapSetting)
	}
	if c.ContextCap > listenerwire.CatchupSlotsMax {
		return nil, core.InputErrorf("catchup.contextCap", "catchup.contextCap %d must be at most %d: %s, the cap at which the slot record's largest case is asserted, which envoy-catchup requires",
			c.ContextCap, listenerwire.CatchupSlotsMax, catchupContextCapSetting)
	}
	env := []string{
		catchupNATSURLsSetting + "=" + s.serviceURL,
		catchupIdentitySetting + "=" + c.Identity,
		catchupNATSTokenFileSetting + "=" + natsCredentialDir + "/" + natsTokenFile,
		catchupHealthPortSetting + "=" + strconv.Itoa(clusteredHubCatchupHealthPort),
		catchupContextCapSetting + "=" + strconv.Itoa(c.ContextCap),
	}
	// envoy-catchup refuses to start on a duration outside its row's rule, so the component refuses
	// it rather than render pods that exit at start.
	if c.ReadBound != nil {
		const minReadBoundAbove = 20 * time.Second
		if parsed, err := time.ParseDuration(*c.ReadBound); err != nil || parsed <= minReadBoundAbove {
			return nil, core.InputErrorf("catchup.readBound", "catchup.readBound %q must be a Go duration such as 5m, above %s: envoy-catchup reads it as %s and refuses to start on any other",
				*c.ReadBound, minReadBoundAbove, catchupReadBoundSetting)
		}
		env = append(env, catchupReadBoundSetting+"="+*c.ReadBound)
	}
	for _, d := range []struct {
		input, setting string
		value          *string
		minimum        time.Duration
	}{
		{"catchup.maxQueueAge", catchupMaxQueueAgeSetting, c.MaxQueueAge, time.Second},
		{"catchup.responseThreshold", catchupResponseThresholdSetting, c.ResponseThreshold, time.Second},
	} {
		if d.value == nil {
			continue
		}
		parsed, err := time.ParseDuration(*d.value)
		if err != nil || parsed < d.minimum {
			return nil, core.InputErrorf(d.input, "%s %q must be a Go duration such as 5m, at least %s: envoy-catchup reads it as %s and refuses to start on any other",
				d.input, *d.value, d.minimum, d.setting)
		}
		if d.setting == catchupResponseThresholdSetting && parsed > topology.CatchupRequestsMaxAge {
			return nil, core.InputErrorf(d.input, "%s %q must be at most %s, the MaxAge of %s: envoy-catchup reads it as %s",
				d.input, *d.value, topology.CatchupRequestsMaxAge, topology.CatchupRequestsStream, d.setting)
		}
		env = append(env, d.setting+"="+*d.value)
	}
	if c.PageBytes != nil {
		if *c.PageBytes < 1 {
			return nil, core.InputErrorf("catchup.pageBytes", "catchup.pageBytes %d must be at least 1; leave it unset for the page budget of one source at ENVOY_NOTIFICATIONS's source limit, which envoy-catchup reads when it starts",
				*c.PageBytes)
		}
		env = append(env, catchupPageBytesSetting+"="+strconv.Itoa(*c.PageBytes))
	}
	env = append(env, fmt.Sprintf("%s=%ds", catchupDrainLimitSetting, clusteredHubCatchupDrainLimitSeconds))
	rate, burst, err := core.CheckSenderLimit("catchup.", c.SenderMessagesPerMinute, c.SenderMessageBurst)
	if err != nil {
		return nil, err
	}
	if rate > 0 {
		env = append(env, bus.SenderMessagesPerMinuteEnvVar+"="+strconv.Itoa(rate))
	}
	if burst > 0 {
		// envoy-catchup refuses to start on a burst the rate refills in more than the longest refill
		// time, so the component refuses it rather than render pods that exit at start. An unset
		// burst is the rate, which refills in a minute.
		if _, ok := bus.SenderRefillTime(rate, burst); !ok {
			return nil, core.InputErrorf("catchup.senderMessageBurst", "catchup.senderMessageBurst %d takes more than %d seconds to refill at catchup.senderMessagesPerMinute %d, which envoy-catchup refuses to start on: set a lower burst or a higher rate",
				burst, bus.MaxSenderRefillTime/time.Second, rate)
		}
		env = append(env, bus.SenderMessageBurstEnvVar+"="+strconv.Itoa(burst))
	}
	if c.LandingWait != nil {
		if parsed, err := time.ParseDuration(*c.LandingWait); err != nil || parsed < time.Millisecond {
			return nil, core.InputErrorf("catchup.landingWait", "catchup.landingWait %q must be a Go duration of at least 1ms: envoy-catchup reads it as %s and refuses to start on any other",
				*c.LandingWait, catchupLandingWaitSetting)
		} else if parsed > clusteredHubCatchupLandingWaitMax {
			return nil, core.InputErrorf("catchup.landingWait", "catchup.landingWait %q must be at most %s: the component renders no request_time, and envoy-catchup refuses a landing wait that, beside the stored read's 30s wait, passes request_time's 40s default",
				*c.LandingWait, clusteredHubCatchupLandingWaitMax)
		}
		env = append(env, catchupLandingWaitSetting+"="+*c.LandingWait)
	}
	// envoy-catchup refuses to start on any other address, so the component refuses it rather than
	// render pods that exit at start. The refusal does not quote the value: a URL with a user can
	// carry a password.
	if c.DispatchHealthUrl != nil {
		address, err := url.Parse(*c.DispatchHealthUrl)
		if err != nil || (address.Scheme != "http" && address.Scheme != "https") || address.Hostname() == "" || address.User != nil {
			return nil, core.InputErrorf("catchup.dispatchHealthUrl", "catchup.dispatchHealthUrl must be an absolute http or https URL with a host and no user, such as http://<hostname>.dispatch.svc.cluster.local:8766/healthz: envoy-catchup reads it as %s and refuses to start on any other",
				catchupDispatchHealthURLSetting)
		}
		if port := address.Port(); port != "" {
			if parsed, err := strconv.ParseUint(port, 10, 16); err != nil || parsed == 0 {
				return nil, core.InputErrorf("catchup.dispatchHealthUrl", "catchup.dispatchHealthUrl must be an absolute http or https URL with a host and no user, and any port must be from 1 to 65535: envoy-catchup reads it as %s and refuses to start on any other",
					catchupDispatchHealthURLSetting)
			}
		}
		env = append(env, catchupDispatchHealthURLSetting+"="+*c.DispatchHealthUrl)
	}
	return &clusteredHubCatchup{image: c.Image, replicas: c.Replicas, natsAudience: c.NatsAudience, env: env}, nil
}

// clusteredHubCatchupSelector is the selector labels of the catch-up pods: what their Deployment
// selects, what their PodMonitoring scrapes, what their budget counts and what the hub pods'
// NetworkPolicy admits to NATS. They share no value of app.kubernetes.io/name or
// app.kubernetes.io/component with the hub pods', the tailnet hosts' or the listener's, so no
// workload's selector adopts another's pods.
func clusteredHubCatchupSelector(release string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "nats-catchup",
		"app.kubernetes.io/instance":  release,
		"app.kubernetes.io/component": "catchup",
	}
}

// clusteredHubCatchupName is the name of the catch-up service's ServiceAccount, Deployment,
// PodMonitoring and PodDisruptionBudget.
func clusteredHubCatchupName(release string) string {
	return release + "-catchup"
}

// clusteredHubCatchupProbe is an HTTP probe of the program's path on its health port, which
// answers listenerwire.Health with 200 or 503: /healthz 503 only once the service refused to
// start, /readyz 200 only while it is healthy, so a starting, disconnected or draining replica is
// unready and is never restarted for it. failures probes 10 s apart, each given 5 s, fail it.
func clusteredHubCatchupProbe(path string, failures int) *corev1.ProbeArgs {
	return &corev1.ProbeArgs{
		HttpGet:       &corev1.HTTPGetActionArgs{Path: pulumi.String(path), Port: pulumi.Int(clusteredHubCatchupHealthPort)},
		PeriodSeconds: pulumi.Int(10), TimeoutSeconds: pulumi.Int(5), FailureThreshold: pulumi.Int(failures),
	}
}

// clusteredHubCatchupPod is a catch-up pod: envoy-catchup, which the image's entrypoint is not,
// as clusteredHubTailnetUID, the uid the Envoy image's own user has, and as the service's own
// ServiceAccount (clusteredHubCatchupName), of which the pod projects one token, for natsAudience,
// read-only at natsCredentialDir (natsTokenCredential), which ENVOY_CATCHUP_NATS_TOKEN_FILE names
// and which each replica presents to the auth service as each kind's CONNECT user. The pod
// automounts no API token, since the program calls no Kubernetes API, and takes nothing from a
// Secret, since while a project is private the hub refuses every static user. It takes the
// settings table as its environment, names its health port for the scrape, fails liveness on
// /healthz after a minute of failures and readiness on /readyz after 30 s, and has a grace of
// clusteredHubCatchupGraceSeconds. The replicas spread one per node and one per zone, held hard,
// with minDomains the lesser of the replicas and 3, so a node or zone outage takes one replica,
// as the tailnet hosts spread.
func clusteredHubCatchupPod(s clusteredHubSettings) corev1.PodSpecArgs {
	c := s.catchup
	pods := clusteredHubCatchupSelector(s.name)
	spread := func(key string) corev1.TopologySpreadConstraintArgs {
		return corev1.TopologySpreadConstraintArgs{
			TopologyKey: pulumi.String(key), MaxSkew: pulumi.Int(1), WhenUnsatisfiable: pulumi.String("DoNotSchedule"),
			LabelSelector: &metav1.LabelSelectorArgs{MatchLabels: pulumi.ToStringMap(pods)},
		}
	}
	zone := spread("topology.kubernetes.io/zone")
	zone.MinDomains = pulumi.Int(min(c.replicas, 3))
	// natsTokenCredential's variable is the listener's NATS_SERVICE_TOKEN_FILE; envoy-catchup reads
	// the same file through ENVOY_CATCHUP_NATS_TOKEN_FILE, which c.env holds.
	_, token := natsTokenCredential(c.natsAudience)
	pod := corev1.PodSpecArgs{
		ServiceAccountName:            pulumi.String(clusteredHubCatchupName(s.name)),
		AutomountServiceAccountToken:  pulumi.Bool(false),
		EnableServiceLinks:            pulumi.Bool(false),
		TerminationGracePeriodSeconds: pulumi.Int(clusteredHubCatchupGraceSeconds),
		SecurityContext:               restrictedPodSecurity(clusteredHubTailnetUID),
		TopologySpreadConstraints:     corev1.TopologySpreadConstraintArray{zone, spread("kubernetes.io/hostname")},
		Containers: corev1.ContainerArray{corev1.ContainerArgs{
			Name: pulumi.String("catchup"), Image: pulumi.String(c.image),
			Command: pulumi.StringArray{pulumi.String("/usr/local/bin/envoy-catchup")},
			Env:     envVars(c.env),
			Ports: corev1.ContainerPortArray{corev1.ContainerPortArgs{
				Name: pulumi.String(clusteredHubCatchupMetricsPortName), ContainerPort: pulumi.Int(clusteredHubCatchupHealthPort),
			}},
			Resources:       resources(clusteredHubCatchupCPU, clusteredHubCatchupMemory),
			VolumeMounts:    corev1.VolumeMountArray{natsCredentialMount(token)},
			LivenessProbe:   clusteredHubCatchupProbe("/healthz", 6),
			ReadinessProbe:  clusteredHubCatchupProbe("/readyz", 3),
			SecurityContext: restrictedContainerSecurity(),
		}},
		Volumes: corev1.VolumeArray{token},
	}
	if s.priorityClassName != "" {
		pod.PriorityClassName = pulumi.String(s.priorityClassName)
	}
	return pod
}

// registerClusteredHubCatchup registers the catch-up service, each object the component's child
// on its Kubernetes provider (opts), in the hub's namespace and all under one name
// (clusteredHubCatchupName): the ServiceAccount the pods run as, which automounts no token and of
// which each pod projects one, its NATS credential (clusteredHubCatchupPod); the Deployment,
// rolled with maxUnavailable 0 and maxSurge 1, so a rollout never runs fewer replicas than the
// input gives, waiting on the account and on classRead, the priority class read, when there is
// one; the PodMonitoring through which Google Managed Prometheus scrapes each pod's metrics port
// every 30 s; and the PodDisruptionBudget, which lets one replica go at a time. The hub pods'
// NetworkPolicy admits the catch-up pods to NATS (clusteredHubIngress).
func registerClusteredHubCatchup(ctx *pulumi.Context, s clusteredHubSettings, classRead []pulumi.Resource, opts ...pulumi.ResourceOption) error {
	name := clusteredHubCatchupName(s.name)
	account, err := corev1.NewServiceAccount(ctx, name, &corev1.ServiceAccountArgs{
		Metadata:                     objectMeta(name, s.namespace),
		AutomountServiceAccountToken: pulumi.Bool(false),
	}, opts...)
	if err != nil {
		return err
	}
	pods := pulumi.ToStringMap(clusteredHubCatchupSelector(s.name))
	if _, err := appsv1.NewDeployment(ctx, name, &appsv1.DeploymentArgs{
		Metadata: objectMeta(name, s.namespace),
		Spec: appsv1.DeploymentSpecArgs{
			Replicas: pulumi.Int(s.catchup.replicas),
			Strategy: deploymentStrategy(dispatchStrategy{
				strategyType:  dispatchStrategyRollingUpdate,
				rollingUpdate: &dispatchRollingUpdate{maxUnavailable: 0, maxSurge: 1},
			}),
			Selector: &metav1.LabelSelectorArgs{MatchLabels: pods},
			Template: corev1.PodTemplateSpecArgs{
				Metadata: &metav1.ObjectMetaArgs{Labels: pods},
				Spec:     clusteredHubCatchupPod(s),
			},
		},
	}, append(opts, pulumi.DependsOn(append([]pulumi.Resource{account}, classRead...)))...); err != nil {
		return err
	}
	if _, err := apiextensions.NewCustomResource(ctx, name, &apiextensions.CustomResourceArgs{
		ApiVersion: pulumi.String("monitoring.googleapis.com/v1"), Kind: pulumi.String("PodMonitoring"),
		Metadata: objectMeta(name, s.namespace),
		OtherFields: kubernetes.UntypedArgs{"spec": pulumi.Map{
			"selector": pulumi.Map{"matchLabels": pods},
			"endpoints": pulumi.Array{pulumi.Map{
				"port": pulumi.String(clusteredHubCatchupMetricsPortName), "interval": pulumi.String("30s"),
			}},
		}},
	}, opts...); err != nil {
		return err
	}
	_, err = policyv1.NewPodDisruptionBudget(ctx, name, &policyv1.PodDisruptionBudgetArgs{
		Metadata: objectMeta(name, s.namespace),
		Spec: &policyv1.PodDisruptionBudgetSpecArgs{
			MaxUnavailable: pulumi.Int(1),
			Selector:       &metav1.LabelSelectorArgs{MatchLabels: pods},
		},
	}, opts...)
	return err
}
