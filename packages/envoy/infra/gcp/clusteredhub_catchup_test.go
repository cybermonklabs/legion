package gcp_test

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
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

// catchupDispatchHealthURL is the /healthz of the stack's Dispatch, on a placeholder hostname:
// Dispatch's app Service listens on port 8766 in Dispatch's namespace, dispatch.
const catchupDispatchHealthURL = "http://example-dispatch.dispatch.svc.cluster.local:8766/healthz"

// catchupIdentity is the catch-up identity the deployed grant of catchup-answer names, a
// placeholder.
const catchupIdentity = "example-catchup"

// catchupBuildCommit is the commit of withCatchup's one catch-up build, a placeholder.
const catchupBuildCommit = "0123456789abcdef0123456789abcdef01234567"

// withCatchup gives args the catch-up service at two replicas, presenting its ServiceAccount's
// token for clusteredNatsAudience, with the context cap and a list of one catch-up build, its
// image's digest and catchupBuildCommit, the inputs it requires, unless args already has one, and
// returns it for the rows that edit it. Catch-up's token is admitted by the auth service alone, so
// a hub without authCallout gets the auth service's user and callout too.
func withCatchup(args *gcp.ClusteredNatsHubArgs) *gcp.ClusteredHubCatchupArgs {
	if args.Catchup == nil {
		if args.AuthCallout == nil {
			args.Users = append(args.Users, authServiceUser())
			args.AuthCallout = authCallout()
		}
		_, digest, _ := strings.Cut(listenerImage, "@")
		args.Catchup = &gcp.ClusteredHubCatchupArgs{
			Image: listenerImage, Builds: []gcp.ClusteredHubCatchupBuildArgs{{Digest: digest, Commit: catchupBuildCommit}},
			Replicas: 2, NatsAudience: clusteredNatsAudience, Identity: catchupIdentity, ContextCap: 8,
		}
	}
	return args.Catchup
}

// withEveryCatchupSetting sets every optional setting of c, each to a value envoy-catchup takes:
// Q + 2S + D + 1 minute, S being the program's 5-minute clock-skew bound, is 16 minutes, below R's
// 30.
func withEveryCatchupSetting(c *gcp.ClusteredHubCatchupArgs) *gcp.ClusteredHubCatchupArgs {
	c.ReadBound, c.MaxQueueAge = pulumi.StringRef("2m"), pulumi.StringRef("3m")
	c.ResponseThreshold = pulumi.StringRef("30m")
	c.PageBytes = pulumi.IntRef(1048576)
	c.SenderMessagesPerMinute, c.SenderMessageBurst = pulumi.IntRef(600), pulumi.IntRef(20)
	c.LandingWait = pulumi.StringRef("10s")
	c.DispatchHealthUrl = pulumi.StringRef(catchupDispatchHealthURL)
	return c
}

// secretSources lists each place under v, a pod template as the mocks recorded it, that takes
// anything from a Secret, by its path from at: every key that names one, a Secret volume, a
// projected Secret, an env's secretKeyRef, an envFrom's secretRef and imagePullSecrets among them.
func secretSources(v any, at string) []string {
	var found []string
	switch v := v.(type) {
	case map[string]any:
		for key, child := range v {
			if strings.Contains(strings.ToLower(key), "secret") {
				found = append(found, at+"."+key)
			}
			found = append(found, secretSources(child, at+"."+key)...)
		}
	case []any:
		for i, child := range v {
			found = append(found, secretSources(child, fmt.Sprintf("%s[%d]", at, i))...)
		}
	}
	return found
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
// gives and never fewer than two, spread one per node and one per zone, rolled without a gap, as
// its own ServiceAccount, <name>-catchup, which automounts no token and which the Deployment waits
// on, presenting that account's projected token for natsAudience from the pod's one volume, which
// ENVOY_CATCHUP_NATS_TOKEN_FILE names, with nothing from a Secret anywhere in the pod: the auth
// service admits each kind's CONNECT user only on catch-up's own account, and while a project is
// private the hub refuses a seed's static user. It takes the settings table as its environment,
// has its /healthz and /readyz probes on its health port, which it names for the scrape, and its
// grace, the drain limit it renders and a margin. cmd/catchup's
// TestTheCatchupPodGraceCoversTheDrainLimit reads this golden and holds that grace to the drain
// limit the program takes from this environment. A three-replica hub renders three and spreads
// them over three zones.
func TestTheCatchupDeploymentRunsAtLeastTwoReplicasAsItsOwnServiceAccount(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	withEveryCatchupSetting(withCatchup(args))
	m := runClusteredHub(t, args)
	r := m.Named(t, deploymentType, clusteredCatchupName)
	requireClusteredKubernetesChild(t, r)
	spec := r.Inputs.Mappable()["spec"].(map[string]any)
	require.Equal(t, 2.0, spec["replicas"])

	account := m.Named(t, serviceAccountType, clusteredCatchupName)
	requireClusteredKubernetesChild(t, account)
	require.Equal(t, map[string]any{
		"apiVersion": "v1", "kind": "ServiceAccount",
		"metadata":                     map[string]any{"name": clusteredCatchupName, "namespace": "envoy"},
		"automountServiceAccountToken": false,
	}, account.Inputs.Mappable())
	require.Contains(t, r.RPC.GetDependencies(), clusteredChildURN(serviceAccountType, clusteredCatchupName), "the Deployment waits on its account")
	template := deploymentPodTemplate(t, m, clusteredCatchupName)
	pod := template["spec"].(map[string]any)
	require.Equal(t, clusteredCatchupName, pod["serviceAccountName"], "the pod runs as its own ServiceAccount")
	require.Equal(t, []any{map[string]any{"name": "nats-token", "projected": map[string]any{"sources": []any{
		map[string]any{"serviceAccountToken": map[string]any{"audience": clusteredNatsAudience, "expirationSeconds": 3600.0, "path": "nats-token"}},
	}}}}, pod["volumes"], "one volume, the projected token of the pod's own ServiceAccount for natsAudience")
	catchup := podContainer(t, template, "catchup")
	require.Equal(t, []any{map[string]any{"name": "nats-token", "mountPath": "/var/run/secrets/envoy", "readOnly": true}}, catchup["volumeMounts"])
	env := containerEnv(t, catchup)
	require.Equal(t, "/var/run/secrets/envoy/nats-token", env["ENVOY_CATCHUP_NATS_TOKEN_FILE"], "the setting names the projected token's file")
	require.Empty(t, secretSources(template, "template"), "the pod takes nothing from a Secret")
	require.Equal(t, readGolden(t, "clustered-hub-catchup-deployment.golden"), catchupDeployment(t, m))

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

// A pin renders only where an entry of catchup.builds, each an image digest and the commit it was
// built from, names its digest. Over a list of two builds, a pin of either renders as the catch-up
// container's image. A pin of a build below the list, built from a commit before the first
// entry's, and a pin of a digest the list does not name at all are each refused, naming
// catchup.image; an empty list and no list are each refused, naming catchup.builds, whether the pin
// is listed or not. A refused input registers nothing.
func TestTheCatchupRendersOnlyAPinItsBuildListNames(t *testing.T) {
	t.Parallel()
	pin := func(digest string) string { return "example.invalid/envoy@" + digest }
	builds := []gcp.ClusteredHubCatchupBuildArgs{
		{Digest: "sha256:" + strings.Repeat("1a", 32), Commit: strings.Repeat("1", 40)},
		{Digest: "sha256:" + strings.Repeat("2b", 32), Commit: strings.Repeat("2", 40)},
	}
	below := gcp.ClusteredHubCatchupBuildArgs{Digest: "sha256:" + strings.Repeat("0c", 32), Commit: strings.Repeat("0", 40)}
	unlisted := "sha256:" + strings.Repeat("3d", 32)
	hub := func(image string, list []gcp.ClusteredHubCatchupBuildArgs) *gcp.ClusteredNatsHubArgs {
		args := clusteredArgs()
		c := withCatchup(args)
		c.Image, c.Builds = image, list
		return args
	}
	for i, b := range builds {
		t.Run(fmt.Sprintf("a pin of listed build %d", i), func(t *testing.T) {
			m := runClusteredHub(t, hub(pin(b.Digest), builds))
			container := podContainer(t, deploymentPodTemplate(t, m, clusteredCatchupName), "catchup")
			require.Equal(t, pin(b.Digest), container["image"])
		})
	}
	for _, row := range []struct {
		name    string
		args    *gcp.ClusteredNatsHubArgs
		input   string
		message string
	}{
		{"a pin below the list", hub(pin(below.Digest), builds), "catchup.image",
			fmt.Sprintf("catchup.image %q names no build that catchup.builds lists", pin(below.Digest))},
		{"a pin the list does not name", hub(pin(unlisted), builds), "catchup.image",
			fmt.Sprintf("catchup.image %q names no build that catchup.builds lists", pin(unlisted))},
		{"an empty list with a listed pin", hub(pin(builds[0].Digest), []gcp.ClusteredHubCatchupBuildArgs{}), "catchup.builds", "catchup.builds lists no build"},
		{"an empty list with an unlisted pin", hub(pin(unlisted), []gcp.ClusteredHubCatchupBuildArgs{}), "catchup.builds", "catchup.builds lists no build"},
		{"no list with a listed pin", hub(pin(builds[0].Digest), nil), "catchup.builds", "catchup.builds lists no build"},
		{"no list with an unlisted pin", hub(pin(unlisted), nil), "catchup.builds", "catchup.builds lists no build"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := gcp.ResolveClusteredNatsHub(row.args)
			requireInputError(t, err, row.input)
			require.ErrorContains(t, err, row.message)

			m, err := runClustered(t, "example-clustered-hub", row.args, nil)
			require.ErrorContains(t, err, "envoy-infra:gcp:ClusteredNatsHub example-clustered-hub: "+row.message)
			require.Empty(t, m.Types(), "a refused input registers nothing")
		})
	}
}

// catchupSeedRows are the catch-up service's plain string inputs, each holding a seed: the image,
// the audience, the identity, the optional durations and Dispatch's health address.
// clusteredSeedRows holds them among the hub's.
func catchupSeedRows() []clusteredSeedRow {
	type A = gcp.ClusteredNatsHubArgs
	str := pulumi.StringRef
	digest := "@sha256:" + strings.Repeat("0", 64)
	return []clusteredSeedRow{
		{"catchup.image", "catchup.image", "catchup.image", func(a *A, s string) { withCatchup(a).Image = "example.invalid/" + s + digest }},
		{"catchup.natsAudience", "catchup.natsAudience", "catchup.natsAudience", func(a *A, s string) { withCatchup(a).NatsAudience = s }},
		{"catchup.identity", "catchup.identity", "catchup.identity", func(a *A, s string) { withCatchup(a).Identity = s }},
		{"catchup.readBound", "catchup.readBound", "catchup.readBound", func(a *A, s string) { withCatchup(a).ReadBound = str(s) }},
		{"catchup.maxQueueAge", "catchup.maxQueueAge", "catchup.maxQueueAge", func(a *A, s string) { withCatchup(a).MaxQueueAge = str(s) }},
		{"catchup.responseThreshold", "catchup.responseThreshold", "catchup.responseThreshold", func(a *A, s string) {
			withCatchup(a).ResponseThreshold = str(s)
		}},
		{"catchup.landingWait", "catchup.landingWait", "catchup.landingWait", func(a *A, s string) {
			withCatchup(a).LandingWait = str(s)
		}},
		{"catchup.dispatchHealthUrl", "catchup.dispatchHealthUrl", "catchup.dispatchHealthUrl", func(a *A, s string) {
			withCatchup(a).DispatchHealthUrl = str("http://" + strings.ToLower(s) + ".dispatch.svc.cluster.local:8766/healthz")
		}},
	}
}

// A seed in any plain string input of the catch-up service is refused through bus.HoldsSeed and
// core.SeedRefusal, naming the input by its path and never quoting the seed, before any other
// refusal of that input could quote it. The inputs are read off ClusteredHubCatchupArgs itself,
// each string and optional string field by its schema name, and off ClusteredHubCatchupBuildArgs,
// each string field of a build as catchup.builds[0].<name>, so an input the hub's seed check leaves
// out fails here.
func TestACatchupSeedInAnyPlainInputIsRefusedByPath(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	typ := reflect.TypeFor[gcp.ClusteredHubCatchupArgs]()
	plain, optional := 0, 0
	for i := range typ.NumField() {
		f := typ.Field(i)
		switch f.Type {
		case reflect.TypeFor[string]():
			plain++
		case reflect.TypeFor[*string]():
			optional++
		default:
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("pulumi"), ",")
		path := "catchup." + name
		t.Run(path, func(t *testing.T) {
			args := clusteredArgs()
			field := reflect.ValueOf(withCatchup(args)).Elem().Field(i)
			if field.Kind() == reflect.Pointer {
				value := seed
				field.Set(reflect.ValueOf(&value))
			} else {
				field.SetString(seed)
			}
			_, err := gcp.ResolveClusteredNatsHub(args)
			require.EqualError(t, err, path+" holds an nkey seed (not echoed)")
			requireInputError(t, err, path)
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
		})
	}
	require.NotZero(t, plain, "the walk read no plain string input")
	require.NotZero(t, optional, "the walk read no optional string input")
	build := reflect.TypeFor[gcp.ClusteredHubCatchupBuildArgs]()
	listed := 0
	for i := range build.NumField() {
		f := build.Field(i)
		if f.Type != reflect.TypeFor[string]() {
			continue
		}
		listed++
		name, _, _ := strings.Cut(f.Tag.Get("pulumi"), ",")
		path := "catchup.builds[0]." + name
		t.Run(path, func(t *testing.T) {
			args := clusteredArgs()
			reflect.ValueOf(&withCatchup(args).Builds[0]).Elem().Field(i).SetString(seed)
			_, err := gcp.ResolveClusteredNatsHub(args)
			require.EqualError(t, err, path+" holds an nkey seed (not echoed)")
			requireInputError(t, err, path)
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
		})
	}
	require.NotZero(t, listed, "the walk read no string field of a build")
	t.Logf("%d plain and %d optional string input(s) read, and %d string field(s) of a build", plain, optional, listed)
}

// A context cap of 64, the most envoy-catchup takes, renders as the program's setting.
func TestTheCatchupContextCapIsTwoToSixtyFour(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	withCatchup(args).ContextCap = 64
	m := runClusteredHub(t, args)
	container := podContainer(t, deploymentPodTemplate(t, m, clusteredCatchupName), "catchup")
	require.Equal(t, "64", containerEnv(t, container)["ENVOY_CATCHUP_CONTEXT_CAP"])
}

// Every other catch-up input outside its rule is refused, naming it: an image not pinned by
// digest, a natsAudience holding whitespace, which the broker's own trimmed audience never equals,
// a context cap below two or above 64, a duration envoy-catchup would refuse, a page bound below
// one byte, and the sender limit core holds the listener's to.
func TestACatchupSettingOutsideItsRuleIsRefusedByName(t *testing.T) {
	t.Parallel()
	type A = gcp.ClusteredNatsHubArgs
	str := pulumi.StringRef
	requireClusteredRefusals(t, []clusteredRefusal{
		{"an image by tag", func(a *A) { withCatchup(a).Image = "example.invalid/envoy:latest" }, "catchup.image",
			[]string{`catchup.image "example.invalid/envoy:latest" must be pinned by digest`}},
		{"a natsAudience with a trailing space", func(a *A) { withCatchup(a).NatsAudience = clusteredNatsAudience + " " }, "catchup.natsAudience",
			[]string{"holds whitespace or a control character"}},
		{"a context cap of one", func(a *A) { withCatchup(a).ContextCap = 1 }, "catchup.contextCap", []string{"catchup.contextCap 1 must be at least 2"}},
		{"no context cap", func(a *A) { withCatchup(a).ContextCap = 0 }, "catchup.contextCap", []string{"catchup.contextCap 0 must be at least 2"}},
		{"a context cap of 65", func(a *A) { withCatchup(a).ContextCap = 65 }, "catchup.contextCap",
			[]string{"catchup.contextCap 65 must be at most 64"}},
		{"a read bound at or below twenty seconds", func(a *A) { withCatchup(a).ReadBound = str("500ms") }, "catchup.readBound",
			[]string{`catchup.readBound "500ms"`, "above 20s"}},
		{"a queue age below a second", func(a *A) { withCatchup(a).MaxQueueAge = str("0s") }, "catchup.maxQueueAge", []string{`catchup.maxQueueAge "0s"`}},
		{"an empty response threshold", func(a *A) { withCatchup(a).ResponseThreshold = str("") }, "catchup.responseThreshold",
			[]string{`catchup.responseThreshold ""`}},
		{"a response threshold one second above the queue age", func(a *A) { withCatchup(a).ResponseThreshold = str("1h1s") }, "catchup.responseThreshold",
			[]string{`catchup.responseThreshold "1h1s"`, "ENVOY_CATCHUP_RESPONSE_THRESHOLD", "ENVOY_CATCHUP_REQUESTS"}},
		{"a sum below R but above the queue age", func(a *A) {
			c := withCatchup(a)
			c.MaxQueueAge, c.ReadBound, c.ResponseThreshold = str("50m"), str("20m"), str("90m")
		}, "catchup.responseThreshold",
			[]string{`catchup.responseThreshold "90m"`, "ENVOY_CATCHUP_RESPONSE_THRESHOLD", "ENVOY_CATCHUP_REQUESTS"}},
		{"a page bound of no byte", func(a *A) { withCatchup(a).PageBytes = pulumi.IntRef(0) }, "catchup.pageBytes", []string{"catchup.pageBytes 0 must be at least 1"}},
		{"a sender rate of none", func(a *A) { withCatchup(a).SenderMessagesPerMinute = pulumi.IntRef(0) }, "catchup.senderMessagesPerMinute",
			[]string{"catchup.senderMessagesPerMinute 0 is outside 1-60000"}},
		{"a sender burst with no rate", func(a *A) { withCatchup(a).SenderMessageBurst = pulumi.IntRef(5) }, "catchup.senderMessageBurst",
			[]string{"catchup.senderMessageBurst is given without catchup.senderMessagesPerMinute"}},
		{"a burst that refills in more than 1,000,000,000 seconds", func(a *A) {
			c := withCatchup(a)
			c.SenderMessagesPerMinute, c.SenderMessageBurst = pulumi.IntRef(4), pulumi.IntRef(66666667)
		}, "catchup.senderMessageBurst",
			[]string{"catchup.senderMessageBurst 66666667 takes more than 1000000000 seconds to refill at catchup.senderMessagesPerMinute 4"}},
		{"an invalid landing wait", func(a *A) { withCatchup(a).LandingWait = str("soon") }, "catchup.landingWait",
			[]string{`catchup.landingWait "soon" must be a Go duration of at least 1ms`}},
		{"a landing wait below a millisecond", func(a *A) { withCatchup(a).LandingWait = str("500us") }, "catchup.landingWait",
			[]string{`catchup.landingWait "500us" must be a Go duration of at least 1ms`}},
		{"a landing wait above ten seconds", func(a *A) { withCatchup(a).LandingWait = str("11s") }, "catchup.landingWait",
			[]string{`catchup.landingWait "11s" must be at most 10s`, "request_time's 40s default"}},
	})
}

// Catch-up presents a projected token for natsAudience and no seed, and only the auth service
// admits a token, so the hub refuses, naming catchup.natsAudience, a catch-up with no audience and
// one beside no authCallout, whose replicas could never connect.
func TestACatchupWithoutANatsAudienceIsRefusedByName(t *testing.T) {
	t.Parallel()
	type A = gcp.ClusteredNatsHubArgs
	requireClusteredRefusals(t, []clusteredRefusal{
		{"an empty natsAudience", func(a *A) { withCatchup(a).NatsAudience = "" }, "catchup.natsAudience",
			[]string{"catchup.natsAudience is required"}},
		{"a natsAudience without authCallout", func(a *A) { withCatchup(a); a.AuthCallout = nil }, "catchup.natsAudience",
			[]string{"catchup.natsAudience is set without authCallout"}},
	})
}

// Dispatch's health address is refused, naming catchup.dispatchHealthUrl, unless it is an absolute
// http or https URL with a host and no user, the only form envoy-catchup starts on: a refused
// value would render replicas that exit at start. The refusal never quotes the value, which with a
// user could hold a password.
func TestACatchupDispatchHealthUrlThatIsNotAnHTTPURLIsRefusedByName(t *testing.T) {
	t.Parallel()
	type A = gcp.ClusteredNatsHubArgs
	// Built, not written out, because the repository's pre-push check refuses a URL literal that
	// holds a password.
	withUser := (&url.URL{Scheme: "http", User: url.UserPassword("reader", "hunter2"), Host: "example-dispatch.dispatch.svc.cluster.local:8766", Path: "/healthz"}).String()
	refusal := func(name, address string) clusteredRefusal {
		return clusteredRefusal{name, func(a *A) { withCatchup(a).DispatchHealthUrl = pulumi.StringRef(address) }, "catchup.dispatchHealthUrl",
			[]string{"catchup.dispatchHealthUrl must be an absolute http or https URL with a host and no user"}}
	}
	requireClusteredRefusals(t, []clusteredRefusal{
		refusal("an ftp URL", "ftp://x"),
		refusal("a relative path", "/healthz"),
		refusal("a URL with no host", "http:///healthz"),
		refusal("a URL with an empty hostname", "http://:8766/healthz"),
		refusal("a URL with port zero", "http://example-dispatch:0/healthz"),
		refusal("a URL with a port above 65535", "https://example-dispatch:65536/healthz"),
		refusal("a URL with a user", withUser),
	})
	args := clusteredArgs()
	withCatchup(args).DispatchHealthUrl = pulumi.StringRef(withUser)
	_, err := gcp.ResolveClusteredNatsHub(args)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "hunter2")
}

// Dispatch's health address reaches the program as ENVOY_CATCHUP_DISPATCH_HEALTH_URL exactly when
// dispatchHealthUrl is given; unset, the variable is absent, which the program's start check reads
// as the native removal step off.
func TestTheCatchupRendersTheDispatchHealthAddressOnlyWhenGiven(t *testing.T) {
	t.Parallel()
	render := func(address *string) map[string]any {
		args := clusteredArgs()
		withCatchup(args).DispatchHealthUrl = address
		return containerEnv(t, podContainer(t, deploymentPodTemplate(t, runClusteredHub(t, args), clusteredCatchupName), "catchup"))
	}
	require.Equal(t, catchupDispatchHealthURL, render(pulumi.StringRef(catchupDispatchHealthURL))["ENVOY_CATCHUP_DISPATCH_HEALTH_URL"])
	require.NotContains(t, render(nil), "ENVOY_CATCHUP_DISPATCH_HEALTH_URL")
}

// The catch-up identity reaches the program as ENVOY_CATCHUP_IDENTITY, the identity's reply prefix
// the answering connection takes its answers under, equal to the input.
func TestTheCatchupComponentRendersItsIdentity(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	withCatchup(args).Identity = "catchup-of-the-hub"
	env := containerEnv(t, podContainer(t, deploymentPodTemplate(t, runClusteredHub(t, args), clusteredCatchupName), "catchup"))
	require.Equal(t, "catchup-of-the-hub", env["ENVOY_CATCHUP_IDENTITY"])
}

// An identity of 1,973 bytes, the longest token the role chain's builder takes and so the longest
// envoy-catchup starts on, renders as ENVOY_CATCHUP_IDENTITY; one byte more is refused by name
// (TestClusteredNatsHubResolverRefusesInvalidInputs).
func TestTheCatchupComponentRendersTheLongestIdentityTheProgramTakes(t *testing.T) {
	t.Parallel()
	identity := strings.Repeat("a", native.RoleChainIdentityMaxBytes)
	require.Len(t, identity, 1973)
	args := clusteredArgs()
	withCatchup(args).Identity = identity
	env := containerEnv(t, podContainer(t, deploymentPodTemplate(t, runClusteredHub(t, args), clusteredCatchupName), "catchup"))
	require.Equal(t, identity, env["ENVOY_CATCHUP_IDENTITY"])
}

// The Deployment rolls with maxUnavailable 0 and maxSurge 1, so a release whose replicas never
// turn ready, such as one whose hub check refuses, stalls with every old replica serving; with no
// strategy Kubernetes would take its default of 25% unavailable.
func TestTheCatchupRollsWithMaxUnavailableZeroAndMaxSurgeOne(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	withCatchup(args)
	spec := runClusteredHub(t, args).Named(t, deploymentType, clusteredCatchupName).Inputs.Mappable()["spec"].(map[string]any)
	require.Equal(t, map[string]any{
		"type":          "RollingUpdate",
		"rollingUpdate": map[string]any{"maxUnavailable": 0.0, "maxSurge": 1.0},
	}, spec["strategy"])
}

// Only the settings the component decides, the identity and the context cap are rendered without
// the optional inputs, in the table's order: the hub's client Service as the store account's
// servers, the identity, the token file, the health port, the context cap and the drain limit,
// which the pod's grace holds. Each optional setting is rendered exactly when given, in the table's
// order (TestTheCatchupDeploymentRunsAtLeastTwoReplicasAsItsOwnServiceAccount's golden holds them
// all).
func TestTheCatchupRendersEachOptionalSettingOnlyWhenGiven(t *testing.T) {
	t.Parallel()
	names := func(edit func(*gcp.ClusteredHubCatchupArgs)) ([]string, map[string]any) {
		args := clusteredArgs()
		edit(withCatchup(args))
		container := podContainer(t, deploymentPodTemplate(t, runClusteredHub(t, args), clusteredCatchupName), "catchup")
		var order []string
		for _, item := range container["env"].([]any) {
			order = append(order, item.(map[string]any)["name"].(string))
		}
		return order, containerEnv(t, container)
	}
	order, env := names(func(*gcp.ClusteredHubCatchupArgs) {})
	require.Equal(t, []string{
		"ENVOY_CATCHUP_NATS_URLS", "ENVOY_CATCHUP_IDENTITY", "ENVOY_CATCHUP_NATS_TOKEN_FILE",
		"ENVOY_CATCHUP_HEALTH_PORT", "ENVOY_CATCHUP_CONTEXT_CAP", "ENVOY_CATCHUP_DRAIN_LIMIT",
	}, order)
	require.Equal(t, map[string]any{
		"ENVOY_CATCHUP_NATS_URLS":       "nats://example-nats.envoy.svc.cluster.local:4222",
		"ENVOY_CATCHUP_IDENTITY":        catchupIdentity,
		"ENVOY_CATCHUP_NATS_TOKEN_FILE": "/var/run/secrets/envoy/nats-token",
		"ENVOY_CATCHUP_HEALTH_PORT":     "8080",
		"ENVOY_CATCHUP_CONTEXT_CAP":     "8",
		"ENVOY_CATCHUP_DRAIN_LIMIT":     "45s",
	}, env)

	order, env = names(func(c *gcp.ClusteredHubCatchupArgs) { withEveryCatchupSetting(c) })
	require.Equal(t, []string{
		"ENVOY_CATCHUP_NATS_URLS", "ENVOY_CATCHUP_IDENTITY", "ENVOY_CATCHUP_NATS_TOKEN_FILE",
		"ENVOY_CATCHUP_HEALTH_PORT", "ENVOY_CATCHUP_CONTEXT_CAP", "ENVOY_CATCHUP_READ_BOUND",
		"ENVOY_CATCHUP_MAX_QUEUE_AGE", "ENVOY_CATCHUP_RESPONSE_THRESHOLD", "ENVOY_CATCHUP_PAGE_BYTES", "ENVOY_CATCHUP_DRAIN_LIMIT",
		"ENVOY_SENDER_MESSAGES_PER_MINUTE", "ENVOY_SENDER_MESSAGE_BURST",
		"ENVOY_CATCHUP_LANDING_WAIT", "ENVOY_CATCHUP_DISPATCH_HEALTH_URL",
	}, order)
	for name, want := range map[string]string{
		"ENVOY_CATCHUP_READ_BOUND": "2m", "ENVOY_CATCHUP_MAX_QUEUE_AGE": "3m",
		"ENVOY_CATCHUP_RESPONSE_THRESHOLD": "30m", "ENVOY_CATCHUP_PAGE_BYTES": "1048576",
		"ENVOY_SENDER_MESSAGES_PER_MINUTE": "600", "ENVOY_SENDER_MESSAGE_BURST": "20",
		"ENVOY_CATCHUP_LANDING_WAIT": "10s", "ENVOY_CATCHUP_DISPATCH_HEALTH_URL": catchupDispatchHealthURL,
	} {
		require.Equal(t, want, env[name], name)
	}
	_, env = names(func(c *gcp.ClusteredHubCatchupArgs) { c.ResponseThreshold = pulumi.StringRef("1h") })
	require.Equal(t, "1h", env["ENVOY_CATCHUP_RESPONSE_THRESHOLD"])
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

func TestTheCatchupReadBoundRefusesTwentySecondsAndRendersTwentyOne(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"20s", "1s"} {
		t.Run("refuses_"+value, func(t *testing.T) {
			args := clusteredArgs()
			withCatchup(args).ReadBound = pulumi.StringRef(value)
			_, err := gcp.ResolveClusteredNatsHub(args)
			require.ErrorAs(t, err, new(*core.InputError), "read bound %s", value)
			require.Contains(t, err.Error(), "catchup.readBound")
		})
	}
	args := clusteredArgs()
	withCatchup(args).ReadBound = pulumi.StringRef("21s")
	m := runClusteredHub(t, args)
	env := containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, clusteredCatchupName), "catchup"))
	require.Equal(t, "21s", env["ENVOY_CATCHUP_READ_BOUND"])
}
