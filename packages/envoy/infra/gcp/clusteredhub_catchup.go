package gcp

import (
	"cmp"
	"fmt"
	"strconv"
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
)

// The rows of envoy-catchup's settings table (packages/envoy/internal/catchup/settings.go,
// Settings) the component renders, apart from the sender limit's two, which are bus's. This module
// cannot import the program's packages without making each edit of them cut a plugin release, so
// the names are written again here, and cmd/catchup's TestTheCatchupPodGraceCoversTheDrainLimit
// reads the rendered Deployment's golden with the program's own settings reader, which holds every
// name the pod renders to a row of that table.
const (
	catchupNATSURLsSetting              = "ENVOY_CATCHUP_NATS_URLS"
	catchupAnswerCredentialsFileSetting = "ENVOY_CATCHUP_ANSWER_CREDENTIALS_FILE"
	catchupStoreCredentialsFileSetting  = "ENVOY_CATCHUP_STORE_CREDENTIALS_FILE"
	catchupHealthPortSetting            = "ENVOY_CATCHUP_HEALTH_PORT"
	catchupContextCapSetting            = "ENVOY_CATCHUP_CONTEXT_CAP"
	catchupClockSkewSetting             = "ENVOY_CATCHUP_CLOCK_SKEW"
	catchupReadBoundSetting             = "ENVOY_CATCHUP_READ_BOUND"
	catchupMaxQueueAgeSetting           = "ENVOY_CATCHUP_MAX_QUEUE_AGE"
	catchupResponseThresholdSetting     = "ENVOY_CATCHUP_RESPONSE_THRESHOLD"
	catchupPageBytesSetting             = "ENVOY_CATCHUP_PAGE_BYTES"
	catchupDrainLimitSetting            = "ENVOY_CATCHUP_DRAIN_LIMIT"
	catchupNotificationsSoftLimit       = "ENVOY_CATCHUP_NOTIFICATIONS_SOFT_LIMIT"
	catchupReadingAgeSetting            = "ENVOY_CATCHUP_READING_AGE"
	catchupWriterBytesSetting           = "ENVOY_CATCHUP_WRITER_BYTES"
	catchupLandingWaitSetting           = "ENVOY_CATCHUP_LANDING_WAIT"
)

const (
	// clusteredHubCatchupMinReplicas is the fewest catch-up replicas the hub runs: the service runs
	// as two or more, so the requests of a replica that stops are taken by another at once.
	clusteredHubCatchupMinReplicas = 2
	// clusteredHubCatchupMinContextCap is the least ENVOY_CATCHUP_CONTEXT_CAP envoy-catchup takes:
	// at least two contexts at once for each session.
	clusteredHubCatchupMinContextCap = 2
	// clusteredHubCatchupMaxClockSkew is the S envoy-catchup refuses to start at or above, its
	// maxClockSkew, which this module cannot import.
	clusteredHubCatchupMaxClockSkew = time.Hour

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

	// The pod's one volume, which holds the two identities' seeds, each from its own Secret by
	// reference, and the names of their files in it, which the two credential settings name at
	// natsCredentialDir.
	clusteredHubCatchupSeedVolume     = "catchup-seeds"
	clusteredHubCatchupAnswerSeedFile = "answer-seed"
	clusteredHubCatchupStoreSeedFile  = "store-seed"

	// clusteredHubCatchupDrainLimitSeconds is the ENVOY_CATCHUP_DRAIN_LIMIT the component renders:
	// the program's own default, the stored read's longest wait, which a drain ends at once, and
	// the time to answer the requests in flight. The program's drain returns at this limit
	// (serviceboot.Run) and the process exits, so the pod's grace holds it.
	clusteredHubCatchupDrainLimitSeconds = 30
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
// workload of its own: the image that carries it, its replicas, the two identities of the store
// account it connects as, and the rows of its settings table the deployment chooses. The service
// reaches NATS at the hub's client Service; the component renders that, the identities' seed
// files, its health port and its drain limit itself.
type ClusteredHubCatchupArgs struct {
	// A release's Envoy image, which carries envoy-catchup, pinned: <name>@sha256:<digest>.
	Image string `pulumi:"image"`
	// The number of replicas, at least 2. The queue's durable takes 32 times this count as its
	// acknowledgement limit, so both read the one value the deployment gives.
	Replicas int `pulumi:"replicas"`
	// The answering identity, which takes the endpoints' requests and publishes only their answers,
	// and the storage identity, which reads and writes the stores and publishes the frames: each
	// the existing Secret in the hub's namespace, and the key in it, holding that user's nkey seed,
	// which the component mounts by reference and never reads.
	AnswerIdentity ClusteredHubCatchupIdentityArgs `pulumi:"answerIdentity"`
	StoreIdentity  ClusteredHubCatchupIdentityArgs `pulumi:"storeIdentity"`
	// The cap must be at least 2 and fit native.SessionContextsMaxIDs in the mailbox header.
	ContextCap int `pulumi:"contextCap"`
	// S, D, Q and R, each a Go duration such as 5m: ENVOY_CATCHUP_CLOCK_SKEW (at least 0s and
	// below 1h), ENVOY_CATCHUP_READ_BOUND, ENVOY_CATCHUP_MAX_QUEUE_AGE and
	// ENVOY_CATCHUP_RESPONSE_THRESHOLD (each at least 1s). R is the session export's response
	// threshold, so it is the value the store account's export is rendered with. Unset, each
	// variable is unset and the program takes its default; envoy-catchup refuses to start, naming
	// the setting, unless Q + 2S + D + 1 minute is below R.
	ClockSkew         *string `pulumi:"clockSkew,optional"`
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
	// the rate as its burst. The effective burst is at most listenerwire.CatchupSenderBurstMax,
	// 2000, since envoy-catchup refuses to start above it.
	SenderMessagesPerMinute *int `pulumi:"senderMessagesPerMinute,optional"`
	SenderMessageBurst      *int `pulumi:"senderMessageBurst,optional"`
	// The soft-limit admission of the service's ordinary writes, whose head writes the bucket's
	// source stores in ENVOY_NOTIFICATIONS: S of ENVOY_NOTIFICATIONS in bytes
	// (ENVOY_CATCHUP_NOTIFICATIONS_SOFT_LIMIT), τ, the oldest stream-byte reading under which a write is
	// admitted (ENVOY_CATCHUP_READING_AGE, a Go duration above 0), and B_w, the most unreflected
	// bytes each replica's writes hold (ENVOY_CATCHUP_WRITER_BYTES). envoy-catchup has no default
	// for any of them.
	NotificationsSoftLimit int    `pulumi:"notificationsSoftLimit"`
	ReadingAge             string `pulumi:"readingAge"`
	WriterBytes            int    `pulumi:"writerBytes"`
	// landing_wait, ENVOY_CATCHUP_LANDING_WAIT, a Go duration of at least 1ms. Unset, the variable is
	// unset and the program takes its default.
	LandingWait *string `pulumi:"landingWait,optional"`
}

// Annotate names the type gcp:ClusteredHubCatchup in the schema, for the reason NATSUserArgs's
// gives.
func (c *ClusteredHubCatchupArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubCatchup")
}

// ClusteredHubCatchupIdentityArgs is one identity of the catch-up service: the existing Kubernetes
// Secret in the hub's namespace, and the key in it, holding that NATS user's nkey seed. It is a
// reference, so no input of the stack holds the seed, and a seed written in either field is
// refused, naming the field.
type ClusteredHubCatchupIdentityArgs struct {
	SeedSecretName string `pulumi:"seedSecretName"`
	SeedSecretKey  string `pulumi:"seedSecretKey"`
}

// Annotate names the type gcp:ClusteredHubCatchupIdentity in the schema, for the reason
// NATSUserArgs's gives.
func (i *ClusteredHubCatchupIdentityArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubCatchupIdentity")
}

// clusteredHubCatchup is the resolved catch-up service, nil without one: its image, its replicas,
// its two identities' Secrets, and env, its environment as NAME=value in the table's order.
type clusteredHubCatchup struct {
	image         string
	replicas      int
	answer, store ClusteredHubCatchupIdentityArgs
	env           []string
}

// catchupSeedFields are the paths and values of the catch-up service's plain string inputs, none
// without it, for clusteredHubSeededInput: each reaches the Deployment or a refusal that quotes it.
func catchupSeedFields(c *ClusteredHubCatchupArgs) []struct{ path, value string } {
	if c == nil {
		return nil
	}
	fields := []struct{ path, value string }{
		{"catchup.image", c.Image},
		{"catchup.answerIdentity.seedSecretName", c.AnswerIdentity.SeedSecretName},
		{"catchup.answerIdentity.seedSecretKey", c.AnswerIdentity.SeedSecretKey},
		{"catchup.storeIdentity.seedSecretName", c.StoreIdentity.SeedSecretName},
		{"catchup.storeIdentity.seedSecretKey", c.StoreIdentity.SeedSecretKey},
		{"catchup.readingAge", c.ReadingAge},
	}
	for _, d := range []struct {
		path  string
		value *string
	}{
		{"catchup.clockSkew", c.ClockSkew}, {"catchup.readBound", c.ReadBound},
		{"catchup.maxQueueAge", c.MaxQueueAge}, {"catchup.responseThreshold", c.ResponseThreshold},
		{"catchup.landingWait", c.LandingWait},
	} {
		if d.value != nil {
			fields = append(fields, struct{ path, value string }{d.path, *d.value})
		}
	}
	return fields
}

// newClusteredHubCatchup resolves the catch-up service: nil without catchup. It refuses, each a
// core.InputError naming the input, an image not pinned by digest, fewer than two replicas, an
// identity's Secret name that is no DNS subdomain or key that is no Secret's key, a context cap
// below two or above native.SessionContextsMaxIDs, a duration that is not a Go duration at or above
// its row's minimum and, for clockSkew, below one hour, a page bound, soft limit or writer bytes below one byte, a reading
// age that is no Go duration above 0, and the sender limit core.CheckSenderLimit refuses. The rule
// across rows, Q + 2S + D + 1 minute below R, is the program's to hold when it starts: it reads its
// defaults for the rows left unset, and R's is the export list's, which this module does not
// import. A seed in any plain string input is clusteredHubSeededInput's to refuse, before any of
// these.
//
// The environment holds the rows in the table's order: the hub's client Service as the store
// account's servers, the two seed files, the health port, the context cap, the drain limit the
// pod's grace holds and the three soft-limit rows, which have no default, and each optional row
// exactly when it is given.
func newClusteredHubCatchup(args *ClusteredNatsHubArgs, s clusteredHubSettings) (*clusteredHubCatchup, error) {
	c := args.Catchup
	if c == nil {
		return nil, nil
	}
	if !imageRule.MatchString(c.Image) {
		return nil, core.InputErrorf("catchup.image", "catchup.image %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", c.Image)
	}
	if c.Replicas < clusteredHubCatchupMinReplicas {
		return nil, core.InputErrorf("catchup.replicas", "catchup.replicas %d must be at least %d: the catch-up service runs as two or more replicas, so the requests of a replica that stops are taken by another at once",
			c.Replicas, clusteredHubCatchupMinReplicas)
	}
	for _, id := range []struct {
		path     string
		identity ClusteredHubCatchupIdentityArgs
	}{{"catchup.answerIdentity", c.AnswerIdentity}, {"catchup.storeIdentity", c.StoreIdentity}} {
		if !dnsSubdomain(id.identity.SeedSecretName) {
			return nil, core.InputErrorf(id.path+".seedSecretName", "%s.seedSecretName %q must be a DNS subdomain, the name of a Secret in namespace %s", id.path, id.identity.SeedSecretName, s.namespace)
		}
		if !isSecretKey(id.identity.SeedSecretKey) {
			return nil, core.InputErrorf(id.path+".seedSecretKey", "%s.seedSecretKey %q must match %s", id.path, id.identity.SeedSecretKey, secretKeyRule)
		}
	}
	if c.ContextCap < clusteredHubCatchupMinContextCap {
		return nil, core.InputErrorf("catchup.contextCap", "catchup.contextCap %d must be at least %d: %s, the most contexts one session holds at once, which envoy-catchup requires",
			c.ContextCap, clusteredHubCatchupMinContextCap, catchupContextCapSetting)
	}
	if c.ContextCap > native.SessionContextsMaxIDs {
		return nil, core.InputErrorf("catchup.contextCap", "catchup.contextCap %d must be at most %d: the shared mailbox context-header bound",
			c.ContextCap, native.SessionContextsMaxIDs)
	}
	env := []string{
		catchupNATSURLsSetting + "=" + s.serviceURL,
		catchupAnswerCredentialsFileSetting + "=" + natsCredentialDir + "/" + clusteredHubCatchupAnswerSeedFile,
		catchupStoreCredentialsFileSetting + "=" + natsCredentialDir + "/" + clusteredHubCatchupStoreSeedFile,
		catchupHealthPortSetting + "=" + strconv.Itoa(clusteredHubCatchupHealthPort),
		catchupContextCapSetting + "=" + strconv.Itoa(c.ContextCap),
	}
	// envoy-catchup refuses to start on a duration outside its row's rule, so the component refuses
	// it rather than render pods that exit at start. A maximum of 0 is none.
	for _, d := range []struct {
		input, setting   string
		value            *string
		minimum, maximum time.Duration
	}{
		{"catchup.clockSkew", catchupClockSkewSetting, c.ClockSkew, 0, clusteredHubCatchupMaxClockSkew},
		{"catchup.readBound", catchupReadBoundSetting, c.ReadBound, time.Second, 0},
		{"catchup.maxQueueAge", catchupMaxQueueAgeSetting, c.MaxQueueAge, time.Second, 0},
		{"catchup.responseThreshold", catchupResponseThresholdSetting, c.ResponseThreshold, time.Second, 0},
	} {
		if d.value == nil {
			continue
		}
		rule := fmt.Sprintf("at least %s", d.minimum)
		if d.maximum > 0 {
			rule += fmt.Sprintf(" and below %s", d.maximum)
		}
		if parsed, err := time.ParseDuration(*d.value); err != nil || parsed < d.minimum || (d.maximum > 0 && parsed >= d.maximum) {
			return nil, core.InputErrorf(d.input, "%s %q must be a Go duration such as 5m, %s: envoy-catchup reads it as %s and refuses to start on any other",
				d.input, *d.value, rule, d.setting)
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
	// envoy-catchup refuses to start on an effective burst above the budget's largest, an unset
	// burst being the rate, so the component refuses it rather than render pods that exit at start.
	if effective := cmp.Or(burst, rate); effective > listenerwire.CatchupSenderBurstMax {
		input, given := "catchup.senderMessageBurst", strconv.Itoa(burst)
		if burst == 0 {
			input, given = "catchup.senderMessagesPerMinute", "unset, which takes the rate"
		}
		return nil, core.InputErrorf(input, "catchup.senderMessagesPerMinute %d with catchup.senderMessageBurst %s is an effective burst of %d, above %d, which envoy-catchup refuses to start on: set a burst of %d or less",
			rate, given, effective, listenerwire.CatchupSenderBurstMax, listenerwire.CatchupSenderBurstMax)
	}
	if rate > 0 {
		env = append(env, bus.SenderMessagesPerMinuteEnvVar+"="+strconv.Itoa(rate))
	}
	if burst > 0 {
		env = append(env, bus.SenderMessageBurstEnvVar+"="+strconv.Itoa(burst))
	}
	if c.NotificationsSoftLimit < 1 {
		return nil, core.InputErrorf("catchup.notificationsSoftLimit", "catchup.notificationsSoftLimit %d must be at least 1: %s, S of ENVOY_NOTIFICATIONS in bytes, which envoy-catchup requires",
			c.NotificationsSoftLimit, catchupNotificationsSoftLimit)
	}
	if parsed, err := time.ParseDuration(c.ReadingAge); err != nil || parsed <= 0 {
		return nil, core.InputErrorf("catchup.readingAge", "catchup.readingAge %q must be a Go duration above 0: envoy-catchup reads it as %s and refuses to start on any other",
			c.ReadingAge, catchupReadingAgeSetting)
	}
	if c.WriterBytes < 1 {
		return nil, core.InputErrorf("catchup.writerBytes", "catchup.writerBytes %d must be at least 1: %s, B_w in bytes, which envoy-catchup requires",
			c.WriterBytes, catchupWriterBytesSetting)
	}
	env = append(env,
		catchupNotificationsSoftLimit+"="+strconv.Itoa(c.NotificationsSoftLimit),
		catchupReadingAgeSetting+"="+c.ReadingAge,
		catchupWriterBytesSetting+"="+strconv.Itoa(c.WriterBytes),
	)
	if c.LandingWait != nil {
		if parsed, err := time.ParseDuration(*c.LandingWait); err != nil || parsed < time.Millisecond {
			return nil, core.InputErrorf("catchup.landingWait", "catchup.landingWait %q must be a Go duration of at least 1ms: envoy-catchup reads it as %s and refuses to start on any other",
				*c.LandingWait, catchupLandingWaitSetting)
		}
		env = append(env, catchupLandingWaitSetting+"="+*c.LandingWait)
	}
	return &clusteredHubCatchup{image: c.Image, replicas: c.Replicas, answer: c.AnswerIdentity, store: c.StoreIdentity, env: env}, nil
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

// clusteredHubCatchupName is the name of the catch-up service's Deployment, PodMonitoring and
// PodDisruptionBudget.
func clusteredHubCatchupName(release string) string {
	return release + "-catchup"
}

// clusteredHubCatchupSeed is the projection of one identity's seed into the pod's seed volume:
// key of the identity's Secret as file.
func clusteredHubCatchupSeed(identity ClusteredHubCatchupIdentityArgs, file string) corev1.VolumeProjectionArgs {
	return corev1.VolumeProjectionArgs{Secret: &corev1.SecretProjectionArgs{
		Name:  pulumi.String(identity.SeedSecretName),
		Items: corev1.KeyToPathArray{corev1.KeyToPathArgs{Key: pulumi.String(identity.SeedSecretKey), Path: pulumi.String(file)}},
	}}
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
// as clusteredHubTailnetUID, the uid the Envoy image's own user has, under the pod's own fsGroup,
// which the seed volume's files take as their group with mode clusteredHubListenerSeedMode, for
// the reason that mode gives; the settings table as its environment; its health port named for
// the scrape; liveness on /healthz after a minute of failures and readiness on /readyz after 30
// s; and a grace of clusteredHubCatchupGraceSeconds. The pod mounts no ServiceAccount token: the
// program calls no Kubernetes API. The replicas spread one per node and one per zone, held hard,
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
	security := restrictedPodSecurity(clusteredHubTailnetUID)
	security.FsGroup = pulumi.Int(clusteredHubTailnetUID)
	pod := corev1.PodSpecArgs{
		AutomountServiceAccountToken:  pulumi.Bool(false),
		EnableServiceLinks:            pulumi.Bool(false),
		TerminationGracePeriodSeconds: pulumi.Int(clusteredHubCatchupGraceSeconds),
		SecurityContext:               security,
		TopologySpreadConstraints:     corev1.TopologySpreadConstraintArray{zone, spread("kubernetes.io/hostname")},
		Containers: corev1.ContainerArray{corev1.ContainerArgs{
			Name: pulumi.String("catchup"), Image: pulumi.String("example/envoy:latest"),
			Command: pulumi.StringArray{pulumi.String("/usr/local/bin/envoy-catchup")},
			Env:     envVars(c.env),
			Ports: corev1.ContainerPortArray{corev1.ContainerPortArgs{
				Name: pulumi.String(clusteredHubCatchupMetricsPortName), ContainerPort: pulumi.Int(clusteredHubCatchupHealthPort),
			}},
			Resources: resources(clusteredHubCatchupCPU, clusteredHubCatchupMemory),
			VolumeMounts: corev1.VolumeMountArray{corev1.VolumeMountArgs{
				Name: pulumi.String(clusteredHubCatchupSeedVolume), MountPath: pulumi.String(natsCredentialDir), ReadOnly: pulumi.Bool(true),
			}},
			LivenessProbe:   clusteredHubCatchupProbe("/healthz", 6),
			ReadinessProbe:  clusteredHubCatchupProbe("/readyz", 3),
			SecurityContext: restrictedContainerSecurity(),
		}},
		Volumes: corev1.VolumeArray{corev1.VolumeArgs{
			Name: pulumi.String(clusteredHubCatchupSeedVolume),
			Projected: &corev1.ProjectedVolumeSourceArgs{
				DefaultMode: pulumi.Int(clusteredHubListenerSeedMode),
				Sources: corev1.VolumeProjectionArray{
					clusteredHubCatchupSeed(c.answer, clusteredHubCatchupAnswerSeedFile),
					clusteredHubCatchupSeed(c.store, clusteredHubCatchupStoreSeedFile),
				},
			},
		}},
	}
	if s.priorityClassName != "" {
		pod.PriorityClassName = pulumi.String(s.priorityClassName)
	}
	return pod
}

// registerClusteredHubCatchup registers the catch-up service, each object the component's child
// on its Kubernetes provider (opts), in the hub's namespace and all under one name
// (clusteredHubCatchupName): the Deployment, rolled with maxUnavailable 0 and maxSurge 1, so a
// rollout never runs fewer replicas than the input gives, waiting on classRead, the priority class
// read, when there is one; the PodMonitoring through which Google Managed Prometheus scrapes each
// pod's metrics port every 30 s; and the PodDisruptionBudget, which lets one replica go at a time.
// The hub pods' NetworkPolicy admits the catch-up pods to NATS (clusteredHubIngress).
func registerClusteredHubCatchup(ctx *pulumi.Context, s clusteredHubSettings, classRead []pulumi.Resource, opts ...pulumi.ResourceOption) error {
	name := clusteredHubCatchupName(s.name)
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
	}, append(opts, pulumi.DependsOn(classRead))...); err != nil {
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
	_, err := policyv1.NewPodDisruptionBudget(ctx, name, &policyv1.PodDisruptionBudgetArgs{
		Metadata: objectMeta(name, s.namespace),
		Spec: &policyv1.PodDisruptionBudgetSpecArgs{
			MaxUnavailable: pulumi.Int(1),
			Selector:       &metav1.LabelSelectorArgs{MatchLabels: pods},
		},
	}, opts...)
	return err
}
