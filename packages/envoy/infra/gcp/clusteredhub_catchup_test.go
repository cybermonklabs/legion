package gcp_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// clusteredCatchupName is the catch-up service's name under clusteredArgs, <name>-catchup: its
// Deployment's, PodMonitoring's and budget's.
const clusteredCatchupName = "envoy-nats-catchup"

// catchupPodLabels are the catch-up pods' labels: what their Deployment selects, what their
// PodMonitoring scrapes, what their budget counts and what the hub pods' NetworkPolicy admits to
// NATS.
var catchupPodLabels = map[string]any{
	"app.kubernetes.io/name":      "nats-catchup",
	"app.kubernetes.io/instance":  "envoy-nats",
	"app.kubernetes.io/component": "catchup",
}

// withCatchup gives args the catch-up service at two replicas, with its two identities' seeds in
// two Secrets of the hub's namespace and the context cap, the inputs it requires, unless args
// already has one, and returns it for the rows that edit it.
func withCatchup(args *gcp.ClusteredNatsHubArgs) *gcp.ClusteredHubCatchupArgs {
	if args.Catchup == nil {
		args.Catchup = &gcp.ClusteredHubCatchupArgs{
			Image:                  listenerImage,
			Replicas:               2,
			AnswerIdentity:         gcp.ClusteredHubCatchupIdentityArgs{SeedSecretName: "envoy-catchup-answer-seed", SeedSecretKey: "seed"},
			StoreIdentity:          gcp.ClusteredHubCatchupIdentityArgs{SeedSecretName: "envoy-catchup-store-seed", SeedSecretKey: "seed"},
			ContextCap:             8,
			NotificationsSoftLimit: 1 << 30,
			ReadingAge:             "2s",
			WriterBytes:            1 << 20,
		}
	}
	return args.Catchup
}

// withEveryCatchupSetting sets every optional setting of c, each to a value envoy-catchup takes:
// Q + 2S + D + 1 minute is 8 minutes, below R's 30.
func withEveryCatchupSetting(c *gcp.ClusteredHubCatchupArgs) *gcp.ClusteredHubCatchupArgs {
	c.ClockSkew, c.ReadBound, c.MaxQueueAge = pulumi.StringRef("1m"), pulumi.StringRef("2m"), pulumi.StringRef("3m")
	c.ResponseThreshold = pulumi.StringRef("30m")
	c.PageBytes = pulumi.IntRef(1048576)
	c.SenderMessagesPerMinute, c.SenderMessageBurst = pulumi.IntRef(600), pulumi.IntRef(20)
	c.LandingWait = pulumi.StringRef("15s")
	return c
}

// catchupDeployment is the catch-up Deployment's inputs as the mocks recorded them, whole, as the
// golden holds them.
func catchupDeployment(t *testing.T, m *pulumitest.Mocks) string {
	t.Helper()
	deployment := normalizedProperty(resource.NewObjectProperty(m.Named(t, deploymentType, clusteredCatchupName).Inputs))
	b, err := json.MarshalIndent(deployment, "", "  ")
	require.NoError(t, err)
	return string(b) + "\n"
}

// The catch-up Deployment, whole: envoy-catchup from the pinned image, at the replicas the input
// gives and never fewer than two, spread one per node and one per zone, rolled without a gap, its
// two identities' seeds from their Secrets by reference in one read-only volume, mode 0440 under
// the pod's fsGroup, the settings table as its environment, its /healthz and /readyz probes on
// its health port, which it names for the scrape, and its grace, the drain limit it renders and a
// margin. cmd/catchup's TestTheCatchupPodGraceCoversTheDrainLimit reads this golden and holds that
// grace to the drain limit the program takes from this environment. A three-replica hub renders
// three and spreads them over three zones.
func TestTheCatchupDeploymentRunsAtLeastTwoReplicasWithItsTwoIdentities(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	withEveryCatchupSetting(withCatchup(args))
	m := runClusteredHub(t, args)
	r := m.Named(t, deploymentType, clusteredCatchupName)
	requireClusteredKubernetesChild(t, r)
	require.Equal(t, readGolden(t, "clustered-hub-catchup-deployment.golden"), catchupDeployment(t, m))

	spec := r.Inputs.Mappable()["spec"].(map[string]any)
	require.Equal(t, 2.0, spec["replicas"])
	template := deploymentPodTemplate(t, m, clusteredCatchupName)
	catchup := podContainer(t, template, "catchup")
	env := containerEnv(t, catchup)
	require.Equal(t, "/var/run/secrets/envoy/answer-seed", env["ENVOY_CATCHUP_ANSWER_CREDENTIALS_FILE"])
	require.Equal(t, "/var/run/secrets/envoy/store-seed", env["ENVOY_CATCHUP_STORE_CREDENTIALS_FILE"])
	volumes := template["spec"].(map[string]any)["volumes"].([]any)
	require.Len(t, volumes, 1, "one volume, the two seeds'")
	sources := volumes[0].(map[string]any)["projected"].(map[string]any)["sources"].([]any)
	require.Equal(t, []any{
		map[string]any{"secret": map[string]any{"name": "envoy-catchup-answer-seed", "items": []any{map[string]any{"key": "seed", "path": "answer-seed"}}}},
		map[string]any{"secret": map[string]any{"name": "envoy-catchup-store-seed", "items": []any{map[string]any{"key": "seed", "path": "store-seed"}}}},
	}, sources, "each identity's seed from its own Secret")

	args = clusteredArgs()
	withCatchup(args).Replicas = 3
	m = runClusteredHub(t, args)
	require.Equal(t, 3.0, m.Named(t, deploymentType, clusteredCatchupName).Inputs.Mappable()["spec"].(map[string]any)["replicas"])
	spread := deploymentPodTemplate(t, m, clusteredCatchupName)["spec"].(map[string]any)["topologySpreadConstraints"].([]any)
	require.Equal(t, 3.0, spread[0].(map[string]any)["minDomains"], "three replicas spread over three zones")
	t.Logf("%d objects rendered, %d environment variable(s) in the catch-up container", len(m.Registrations()), len(env))
}

// Fewer than two replicas is refused, naming catchup.replicas, before the hub registers anything:
// the service runs as two or more, so a stopped replica's requests are taken by another at once.
// Two is taken.
func TestACatchupInputOfOneReplicaIsRefusedByName(t *testing.T) {
	t.Parallel()
	for _, replicas := range []int{1, 0} {
		args := clusteredArgs()
		withCatchup(args).Replicas = replicas
		_, err := gcp.ResolveClusteredNatsHub(args)
		requireInputError(t, err, "catchup.replicas")
		require.ErrorContains(t, err, fmt.Sprintf("catchup.replicas %d must be at least 2", replicas))

		m, err := runClustered(t, "example-clustered-hub", args, nil)
		require.ErrorContains(t, err, fmt.Sprintf("envoy-infra:gcp:ClusteredNatsHub example-clustered-hub: catchup.replicas %d must be at least 2", replicas))
		require.Empty(t, m.Types(), "a refused input registers nothing")
	}
	args := clusteredArgs()
	withCatchup(args).Replicas = 2
	_, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err, "two replicas are taken")
}

// catchupSeedRows are the catch-up service's plain string inputs, each holding a seed: the image,
// each identity's Secret name and key, the reading age and the optional durations.
// clusteredSeedRows holds them among the hub's, so
// TestClusteredNatsHubHasASeedRowForEveryStringInput counts them.
func catchupSeedRows() []clusteredSeedRow {
	type A = gcp.ClusteredNatsHubArgs
	str := pulumi.StringRef
	digest := "@sha256:" + strings.Repeat("0", 64)
	return []clusteredSeedRow{
		{"catchup.image", "catchup.image", "catchup.image", func(a *A, s string) { withCatchup(a).Image = "example.invalid/" + s + digest }},
		{"catchup.answerIdentity.seedSecretName", "catchup.answerIdentity.seedSecretName", "catchup.answerIdentity.seedSecretName", func(a *A, s string) {
			withCatchup(a).AnswerIdentity.SeedSecretName = strings.ToLower(s)
		}},
		{"catchup.answerIdentity.seedSecretKey", "catchup.answerIdentity.seedSecretKey", "catchup.answerIdentity.seedSecretKey", func(a *A, s string) {
			withCatchup(a).AnswerIdentity.SeedSecretKey = s
		}},
		{"catchup.storeIdentity.seedSecretName", "catchup.storeIdentity.seedSecretName", "catchup.storeIdentity.seedSecretName", func(a *A, s string) {
			withCatchup(a).StoreIdentity.SeedSecretName = strings.ToLower(s)
		}},
		{"catchup.storeIdentity.seedSecretKey", "catchup.storeIdentity.seedSecretKey", "catchup.storeIdentity.seedSecretKey", func(a *A, s string) {
			withCatchup(a).StoreIdentity.SeedSecretKey = s
		}},
		{"catchup.clockSkew", "catchup.clockSkew", "catchup.clockSkew", func(a *A, s string) { withCatchup(a).ClockSkew = str(s) }},
		{"catchup.readBound", "catchup.readBound", "catchup.readBound", func(a *A, s string) { withCatchup(a).ReadBound = str(s) }},
		{"catchup.maxQueueAge", "catchup.maxQueueAge", "catchup.maxQueueAge", func(a *A, s string) { withCatchup(a).MaxQueueAge = str(s) }},
		{"catchup.responseThreshold", "catchup.responseThreshold", "catchup.responseThreshold", func(a *A, s string) {
			withCatchup(a).ResponseThreshold = str(s)
		}},
		{"catchup.readingAge", "catchup.readingAge", "catchup.readingAge", func(a *A, s string) {
			withCatchup(a).ReadingAge = s
		}},
		{"catchup.landingWait", "catchup.landingWait", "catchup.landingWait", func(a *A, s string) {
			withCatchup(a).LandingWait = str(s)
		}},
	}
}

// A seed in either identity's Secret name or key is refused, naming the field by its path and
// never quoting the seed, before any other refusal of that field could quote it: a Secret's name
// is lower case, so the lowered seed would otherwise be quoted as no DNS subdomain. Each identity
// holds only a reference to the Secret its seed is in, so no input of the stack holds the seed.
func TestACatchupIdentityHoldingASeedIsRefusedByPath(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	read := 0
	for _, row := range catchupSeedRows() {
		if !strings.Contains(row.path, "Identity.") {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			row.edit(args, seed)
			_, err := gcp.ResolveClusteredNatsHub(args)
			require.EqualError(t, err, row.path+" holds an nkey seed (not echoed)")
			requireInputError(t, err, row.input)
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
		})
		read++
	}
	require.Equal(t, 4, read, "two fields of each of the two identities")
}

func TestTheCatchupContextCapFitsTheSharedMailboxHeaderBound(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	withCatchup(args).ContextCap = native.SessionContextsMaxIDs
	m := runClusteredHub(t, args)
	container := podContainer(t, deploymentPodTemplate(t, m, clusteredCatchupName), "catchup")
	require.Equal(t, fmt.Sprint(native.SessionContextsMaxIDs), containerEnv(t, container)["ENVOY_CATCHUP_CONTEXT_CAP"])
}

// Every other catch-up input outside its rule is refused, naming it: an image not pinned by
// digest, an identity's Secret name or key of another shape, a context cap below two, a duration
// envoy-catchup would refuse, a page bound below one byte, and the sender limit core holds the
// listener's to.
func TestACatchupSettingOutsideItsRuleIsRefusedByName(t *testing.T) {
	t.Parallel()
	type A = gcp.ClusteredNatsHubArgs
	str := pulumi.StringRef
	requireClusteredRefusals(t, []clusteredRefusal{
		{"an image by tag", func(a *A) { withCatchup(a).Image = "example.invalid/envoy:latest" }, "catchup.image",
			[]string{`catchup.image "example.invalid/envoy:latest" must be pinned by digest`}},
		{"no answering identity", func(a *A) { withCatchup(a).AnswerIdentity = gcp.ClusteredHubCatchupIdentityArgs{} }, "catchup.answerIdentity.seedSecretName",
			[]string{`catchup.answerIdentity.seedSecretName ""`}},
		{"a store Secret name with an underscore", func(a *A) { withCatchup(a).StoreIdentity.SeedSecretName = "seed_secret" }, "catchup.storeIdentity.seedSecretName",
			[]string{`catchup.storeIdentity.seedSecretName "seed_secret"`}},
		{"an answer Secret key with a slash", func(a *A) { withCatchup(a).AnswerIdentity.SeedSecretKey = "a/b" }, "catchup.answerIdentity.seedSecretKey",
			[]string{`catchup.answerIdentity.seedSecretKey "a/b"`}},
		{"a context cap of one", func(a *A) { withCatchup(a).ContextCap = 1 }, "catchup.contextCap", []string{"catchup.contextCap 1 must be at least 2"}},
		{"no context cap", func(a *A) { withCatchup(a).ContextCap = 0 }, "catchup.contextCap", []string{"catchup.contextCap 0 must be at least 2"}},
		{"a context cap above the shared header bound", func(a *A) { withCatchup(a).ContextCap = native.SessionContextsMaxIDs + 1 }, "catchup.contextCap",
			[]string{fmt.Sprintf("catchup.contextCap %d must be at most %d", native.SessionContextsMaxIDs+1, native.SessionContextsMaxIDs)}},
		{"a clock skew that is no duration", func(a *A) { withCatchup(a).ClockSkew = str("five minutes") }, "catchup.clockSkew",
			[]string{`catchup.clockSkew "five minutes" must be a Go duration`, "at least 0s"}},
		{"a negative clock skew", func(a *A) { withCatchup(a).ClockSkew = str("-1s") }, "catchup.clockSkew", []string{`catchup.clockSkew "-1s"`}},
		{"a clock skew of one hour", func(a *A) { withCatchup(a).ClockSkew = str("1h") }, "catchup.clockSkew",
			[]string{`catchup.clockSkew "1h" must be a Go duration`, "at least 0s and below 1h0m0s"}},
		{"a read bound below a second", func(a *A) { withCatchup(a).ReadBound = str("500ms") }, "catchup.readBound",
			[]string{`catchup.readBound "500ms"`, "at least 1s"}},
		{"a queue age below a second", func(a *A) { withCatchup(a).MaxQueueAge = str("0s") }, "catchup.maxQueueAge", []string{`catchup.maxQueueAge "0s"`}},
		{"an empty response threshold", func(a *A) { withCatchup(a).ResponseThreshold = str("") }, "catchup.responseThreshold",
			[]string{`catchup.responseThreshold ""`}},
		{"a page bound of no byte", func(a *A) { withCatchup(a).PageBytes = pulumi.IntRef(0) }, "catchup.pageBytes", []string{"catchup.pageBytes 0 must be at least 1"}},
		{"a sender rate of none", func(a *A) { withCatchup(a).SenderMessagesPerMinute = pulumi.IntRef(0) }, "catchup.senderMessagesPerMinute",
			[]string{"catchup.senderMessagesPerMinute 0 is outside 1-60000"}},
		{"a sender burst with no rate", func(a *A) { withCatchup(a).SenderMessageBurst = pulumi.IntRef(5) }, "catchup.senderMessageBurst",
			[]string{"catchup.senderMessageBurst is given without catchup.senderMessagesPerMinute"}},
		{"an effective burst above 2,000", func(a *A) {
			c := withCatchup(a)
			c.SenderMessagesPerMinute, c.SenderMessageBurst = pulumi.IntRef(60), pulumi.IntRef(2001)
		}, "catchup.senderMessageBurst",
			[]string{"catchup.senderMessagesPerMinute 60 with catchup.senderMessageBurst 2001 is an effective burst of 2001", "set a burst of 2000 or less"}},
		{"a sender rate above 2,000 with no burst", func(a *A) { withCatchup(a).SenderMessagesPerMinute = pulumi.IntRef(2001) }, "catchup.senderMessagesPerMinute",
			[]string{"catchup.senderMessagesPerMinute 2001 with catchup.senderMessageBurst unset", "set a burst of 2000 or less"}},
		{"no notifications soft limit", func(a *A) { withCatchup(a).NotificationsSoftLimit = 0 }, "catchup.notificationsSoftLimit",
			[]string{"catchup.notificationsSoftLimit 0 must be at least 1"}},
		{"a negative notifications soft limit", func(a *A) { withCatchup(a).NotificationsSoftLimit = -1 }, "catchup.notificationsSoftLimit",
			[]string{"catchup.notificationsSoftLimit -1 must be at least 1"}},
		{"no reading age", func(a *A) { withCatchup(a).ReadingAge = "" }, "catchup.readingAge",
			[]string{`catchup.readingAge "" must be a Go duration above 0`}},
		{"a zero reading age", func(a *A) { withCatchup(a).ReadingAge = "0s" }, "catchup.readingAge",
			[]string{`catchup.readingAge "0s" must be a Go duration above 0`}},
		{"a negative reading age", func(a *A) { withCatchup(a).ReadingAge = "-1s" }, "catchup.readingAge",
			[]string{`catchup.readingAge "-1s" must be a Go duration above 0`}},
		{"no writer bytes", func(a *A) { withCatchup(a).WriterBytes = 0 }, "catchup.writerBytes",
			[]string{"catchup.writerBytes 0 must be at least 1"}},
		{"negative writer bytes", func(a *A) { withCatchup(a).WriterBytes = -1 }, "catchup.writerBytes",
			[]string{"catchup.writerBytes -1 must be at least 1"}},
		{"an invalid landing wait", func(a *A) { withCatchup(a).LandingWait = str("soon") }, "catchup.landingWait",
			[]string{`catchup.landingWait "soon" must be a Go duration of at least 1ms`}},
		{"a landing wait below a millisecond", func(a *A) { withCatchup(a).LandingWait = str("500us") }, "catchup.landingWait",
			[]string{`catchup.landingWait "500us" must be a Go duration of at least 1ms`}},
	})
}

// Only the settings the component decides, the context cap and the three required soft-limit
// settings are rendered without the optional inputs, in the table's order: the hub's client
// Service as the store account's servers, the two seed files, the health port and the drain
// limit, which the pod's grace holds. Each optional setting is rendered exactly when given, in the
// table's order (TestTheCatchupDeploymentRunsAtLeastTwoReplicasWithItsTwoIdentities's golden holds
// them all).
func TestTheCatchupRendersEachOptionalSettingOnlyWhenGiven(t *testing.T) {
	t.Parallel()
	names := func(c *gcp.ClusteredHubCatchupArgs) ([]string, map[string]any) {
		args := clusteredArgs()
		args.Catchup = c
		container := podContainer(t, deploymentPodTemplate(t, runClusteredHub(t, args), clusteredCatchupName), "catchup")
		var order []string
		for _, item := range container["env"].([]any) {
			order = append(order, item.(map[string]any)["name"].(string))
		}
		return order, containerEnv(t, container)
	}
	order, env := names(withCatchup(&gcp.ClusteredNatsHubArgs{}))
	require.Equal(t, []string{
		"ENVOY_CATCHUP_NATS_URLS", "ENVOY_CATCHUP_ANSWER_CREDENTIALS_FILE", "ENVOY_CATCHUP_STORE_CREDENTIALS_FILE",
		"ENVOY_CATCHUP_HEALTH_PORT", "ENVOY_CATCHUP_CONTEXT_CAP", "ENVOY_CATCHUP_DRAIN_LIMIT",
		"ENVOY_CATCHUP_NOTIFICATIONS_SOFT_LIMIT", "ENVOY_CATCHUP_READING_AGE", "ENVOY_CATCHUP_WRITER_BYTES",
	}, order)
	require.Equal(t, map[string]any{
		"ENVOY_CATCHUP_NATS_URLS":                "nats://envoy-nats.envoy.svc.cluster.local:4222",
		"ENVOY_CATCHUP_ANSWER_CREDENTIALS_FILE":  "/var/run/secrets/envoy/answer-seed",
		"ENVOY_CATCHUP_STORE_CREDENTIALS_FILE":   "/var/run/secrets/envoy/store-seed",
		"ENVOY_CATCHUP_HEALTH_PORT":              "8080",
		"ENVOY_CATCHUP_CONTEXT_CAP":              "8",
		"ENVOY_CATCHUP_DRAIN_LIMIT":              "30s",
		"ENVOY_CATCHUP_NOTIFICATIONS_SOFT_LIMIT": "1073741824",
		"ENVOY_CATCHUP_READING_AGE":              "2s",
		"ENVOY_CATCHUP_WRITER_BYTES":             "1048576",
	}, env)

	order, env = names(withEveryCatchupSetting(withCatchup(&gcp.ClusteredNatsHubArgs{})))
	require.Equal(t, []string{
		"ENVOY_CATCHUP_NATS_URLS", "ENVOY_CATCHUP_ANSWER_CREDENTIALS_FILE", "ENVOY_CATCHUP_STORE_CREDENTIALS_FILE",
		"ENVOY_CATCHUP_HEALTH_PORT", "ENVOY_CATCHUP_CONTEXT_CAP", "ENVOY_CATCHUP_CLOCK_SKEW", "ENVOY_CATCHUP_READ_BOUND",
		"ENVOY_CATCHUP_MAX_QUEUE_AGE", "ENVOY_CATCHUP_RESPONSE_THRESHOLD", "ENVOY_CATCHUP_PAGE_BYTES", "ENVOY_CATCHUP_DRAIN_LIMIT",
		"ENVOY_SENDER_MESSAGES_PER_MINUTE", "ENVOY_SENDER_MESSAGE_BURST",
		"ENVOY_CATCHUP_NOTIFICATIONS_SOFT_LIMIT", "ENVOY_CATCHUP_READING_AGE", "ENVOY_CATCHUP_WRITER_BYTES",
		"ENVOY_CATCHUP_LANDING_WAIT",
	}, order)
	for name, want := range map[string]string{
		"ENVOY_CATCHUP_CLOCK_SKEW": "1m", "ENVOY_CATCHUP_READ_BOUND": "2m", "ENVOY_CATCHUP_MAX_QUEUE_AGE": "3m",
		"ENVOY_CATCHUP_RESPONSE_THRESHOLD": "30m", "ENVOY_CATCHUP_PAGE_BYTES": "1048576",
		"ENVOY_SENDER_MESSAGES_PER_MINUTE": "600", "ENVOY_SENDER_MESSAGE_BURST": "20",
		"ENVOY_CATCHUP_NOTIFICATIONS_SOFT_LIMIT": "1073741824", "ENVOY_CATCHUP_READING_AGE": "2s",
		"ENVOY_CATCHUP_WRITER_BYTES": "1048576", "ENVOY_CATCHUP_LANDING_WAIT": "15s",
	} {
		require.Equal(t, want, env[name], name)
	}
}

// Google Managed Prometheus scrapes each catch-up pod's metrics port every 30 s; the budget lets
// one catch-up pod go at a time, so a node drain or an Autopilot upgrade never stops every
// replica at once; the hub pods admit the catch-up pods to NATS's client port, which they reach
// as a client of their own whatever clientNamespaces names; and the Deployment waits on the
// priority class's read where there is one, whose class its pods name.
func TestTheCatchupIsScrapedBudgetedAndAdmittedToNATS(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	withCatchup(args)
	m := runClusteredHub(t, args)

	scrape := m.Named(t, podMonitoringType, clusteredCatchupName)
	requireClusteredKubernetesChild(t, scrape)
	require.Equal(t, map[string]any{
		"apiVersion": "monitoring.googleapis.com/v1",
		"kind":       "PodMonitoring",
		"metadata":   map[string]any{"name": clusteredCatchupName, "namespace": "envoy"},
		"spec": map[string]any{
			"selector":  map[string]any{"matchLabels": catchupPodLabels},
			"endpoints": []any{map[string]any{"port": "metrics", "interval": "30s"}},
		},
	}, scrape.Inputs.Mappable())

	budget := m.Named(t, podDisruptionBudgetType, clusteredCatchupName)
	requireClusteredKubernetesChild(t, budget)
	require.Equal(t, map[string]any{
		"apiVersion": "policy/v1", "kind": "PodDisruptionBudget",
		"metadata": map[string]any{"name": clusteredCatchupName, "namespace": "envoy"},
		"spec":     map[string]any{"maxUnavailable": 1.0, "selector": map[string]any{"matchLabels": catchupPodLabels}},
	}, budget.Inputs.Mappable())

	require.Equal(t, []any{
		namespaceRule(4222, "envoy", "dispatch"),
		podRule(4222, tailnetPodLabels),
		podRule(4222, listenerPodLabels),
		podRule(4222, catchupPodLabels),
		podRule(6222, hubPodLabels),
		namespaceRule(7777, "gmp-system", "gke-gmp-system"),
	}, clusteredPolicyRules(t, m))

	args.PriorityClassName = pulumi.StringRef("envoy-critical")
	m = runClusteredHub(t, args)
	require.Equal(t, "envoy-critical", deploymentPodTemplate(t, m, clusteredCatchupName)["spec"].(map[string]any)["priorityClassName"])
	require.Contains(t, m.Named(t, deploymentType, clusteredCatchupName).RPC.GetDependencies(), clusteredChildURN(priorityClassType, "envoy-nats-priority-class"))
}

// Without catchup the hub renders no object of the catch-up service: none is named
// <name>-catchup. The registrations are read and counted, since a count of none would prove
// nothing.
func TestAHubWithoutCatchupRendersNoCatchupWorkload(t *testing.T) {
	t.Parallel()
	m := runClusteredHub(t, clusteredArgs())
	registrations := m.Registrations()
	require.NotEmpty(t, registrations)
	for _, r := range registrations {
		require.NotEqual(t, clusteredCatchupName, r.Name, "%s %s", r.Type, r.Name)
	}
	t.Logf("%d registration(s) read, none of the catch-up service", len(registrations))
}
