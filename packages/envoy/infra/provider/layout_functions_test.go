package provider_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/provider"
	"github.com/sjawhar/envoy/natslayout"
)

func invokeLayout(t *testing.T, token string, args map[string]string) (p.InvokeResponse, error) {
	t.Helper()
	prov, err := provider.New()
	require.NoError(t, err)
	return invokeOn(t, prov, token, args)
}

func invokeOn(t *testing.T, prov p.Provider, token string, args map[string]string) (p.InvokeResponse, error) {
	t.Helper()
	values := make(map[string]property.Value, len(args))
	for key, value := range args {
		values[key] = property.New(value)
	}
	return prov.Invoke(t.Context(), p.InvokeRequest{Token: tokens.Type(token), Args: property.NewMap(values)})
}

func invokeKubeconfig(server string) string {
	return fmt.Sprintf("apiVersion: v1\nkind: Config\ncurrent-context: explicit\ncontexts:\n- name: explicit\n  context:\n    cluster: fixture\n    user: fixture\nclusters:\n- name: fixture\n  cluster:\n    server: %s\nusers:\n- name: fixture\n  user:\n    token: private-fixture-token\n", server)
}

func renderedDigestFixture(t *testing.T, step natslayout.Step, machines []string) string {
	t.Helper()
	a := core.Authorization{
		Layout:       step,
		EdgeMachines: machines,
		Users:        []core.User{{Name: "auth", NKey: "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN", HasSeed: true, Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}}}},
		Callout:      &core.AuthCallout{Issuer: "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G", XKey: "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL", ServiceUser: "auth"},
	}
	text, err := a.Render([]string{"graph fixture"})
	require.NoError(t, err)
	return text
}

func TestLayoutInvokesUseTheServedSchema(t *testing.T) {
	var schema struct {
		Functions map[string]struct {
			Inputs struct {
				Properties map[string]schemaProperty `json:"properties"`
				Required   []string                  `json:"required"`
			} `json:"inputs"`
			Outputs struct {
				Properties map[string]schemaProperty `json:"properties"`
				Required   []string                  `json:"required"`
			} `json:"outputs"`
		} `json:"functions"`
	}
	require.NoError(t, json.Unmarshal([]byte(schemaJSON(t)), &schema))
	read, ok := schema.Functions["envoy-infra:index:readLayoutStep"]
	require.True(t, ok)
	require.ElementsMatch(t, []string{"kubeconfig", "namespace", "statefulSetName"}, read.Inputs.Required)
	require.ElementsMatch(t, []string{"kubeconfig", "namespace", "statefulSetName", "lastAppliedStep"}, slices.Collect(maps.Keys(read.Inputs.Properties)))
	require.True(t, read.Inputs.Properties["kubeconfig"].Secret)
	for key, value := range read.Inputs.Properties {
		require.Equal(t, "string", value.Type, key)
		require.False(t, value.Plain, key+" must accept an Output")
	}
	require.ElementsMatch(t, []string{"step"}, read.Outputs.Required)
	require.Equal(t, "string", read.Outputs.Properties["step"].Type)
	digest, ok := schema.Functions["envoy-infra:index:declaredGraphDigest"]
	require.True(t, ok)
	require.ElementsMatch(t, []string{"authConf"}, digest.Inputs.Required)
	require.True(t, digest.Inputs.Properties["authConf"].Secret)
	require.False(t, digest.Inputs.Properties["authConf"].Plain)
	require.ElementsMatch(t, []string{"digest"}, digest.Outputs.Required)

	t.Run("live Kubernetes reads on every invoke", func(t *testing.T) {
		for _, row := range []struct {
			name                            string
			data                            map[string]string
			cmAbsent, stsAbsent             bool
			annotation, last, want, refusal string
		}{
			{name: "new hub", cmAbsent: true, stsAbsent: true, want: "none"},
			{name: "last applied recovery", cmAbsent: true, stsAbsent: true, last: "containment", want: "containment"},
			{name: "missing CM no annotation", cmAbsent: true, want: "none"},
			{name: "no step no annotation", data: map[string]string{}, want: "none"},
			{name: "empty step no annotation", data: map[string]string{"step": ""}, want: "none"},
			{name: "missing CM live step", cmAbsent: true, annotation: "first-hold", refusal: "first-hold"},
			{name: "missing key live step", data: map[string]string{}, annotation: "first-hold", refusal: "first-hold"},
			{name: "empty key live step", data: map[string]string{"step": ""}, annotation: "first-hold", refusal: "first-hold"},
			{name: "explicit none", data: map[string]string{"step": "none"}, annotation: "first-hold", want: "none"},
			{name: "live step absent hub", data: map[string]string{"step": "containment"}, stsAbsent: true, want: "containment"},
			{name: "hold with a step", data: map[string]string{"step": "first-hold", "hold": "backup"}, want: "first-hold"},
			{name: "hold with an explicit none", data: map[string]string{"step": "none", "hold": "backup"}, want: "none"},
			{name: "hold without a step", data: map[string]string{"hold": "backup"}, want: "none"},
			{name: "hold and held with a step", data: map[string]string{"step": "first-hold", "hold": "backup", "held": "true"}, want: "first-hold"},
			{name: "held with a step", data: map[string]string{"step": "first-hold", "held": "true"}, want: "first-hold"},
			{name: "unknown step", data: map[string]string{"step": "unknown"}, refusal: "step"},
		} {
			t.Run(row.name, func(t *testing.T) {
				var requests atomic.Int32
				var faultsMutex sync.Mutex
				var faults []string
				fault := func(w http.ResponseWriter, message string) {
					faultsMutex.Lock()
					faults = append(faults, message)
					faultsMutex.Unlock()
					http.Error(w, message, http.StatusInternalServerError)
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					if r.Method != http.MethodGet {
						fault(w, "the read sent "+r.Method+" "+r.URL.Path)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/api/v1/namespaces/hub/configmaps/envoy-layout-step":
						if row.cmAbsent {
							w.WriteHeader(http.StatusNotFound)
							_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","reason":"NotFound","code":404}`))
							return
						}
						_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]string{"name": "envoy-layout-step", "resourceVersion": "1"}, "data": row.data})
					case "/apis/apps/v1/namespaces/hub/statefulsets/hub":
						if row.stsAbsent {
							w.WriteHeader(http.StatusNotFound)
							_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","reason":"NotFound","code":404}`))
							return
						}
						_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": map[string]string{"name": "hub"}, "spec": map[string]any{"template": map[string]any{"metadata": map[string]any{"annotations": map[string]string{"envoy-infra.sjawhar.dev/layout-step": row.annotation}}}}})
					default:
						fault(w, "the read asked for "+r.URL.Path)
					}
				}))
				defer server.Close()
				args := map[string]string{"kubeconfig": invokeKubeconfig(server.URL), "namespace": "hub", "statefulSetName": "hub", "lastAppliedStep": row.last}
				response, err := invokeLayout(t, "envoy-infra:index:readLayoutStep", args)
				faultsMutex.Lock()
				seen := slices.Clone(faults)
				faultsMutex.Unlock()
				require.Empty(t, seen)
				if row.refusal != "" {
					require.ErrorContains(t, err, row.refusal)
					require.NotContains(t, err.Error(), args["kubeconfig"])
					require.NotContains(t, err.Error(), "private-fixture-token")
					return
				}
				require.NoError(t, err)
				require.Empty(t, response.Failures)
				require.Equal(t, row.want, response.Return.Get("step").AsString())
				require.Equal(t, int32(2), requests.Load())
			})
		}
	})
	t.Run("refused and malformed reads never become absence", func(t *testing.T) {
		for _, resource := range []struct{ path, object string }{{"configmaps", "ConfigMap"}, {"statefulsets", "StatefulSet"}} {
			for _, row := range []struct {
				status        int
				body, refusal string
			}{
				{http.StatusNotFound, `{"apiVersion":"v1","kind":"Status","reason":"NotFound","code":404}`, ""},
				{http.StatusForbidden, `{"broken":`, "forbidden"},
				{http.StatusInternalServerError, `{"broken":`, "failed"},
				{http.StatusOK, `{"broken":`, "failed"},
			} {
				t.Run(fmt.Sprintf("%s-%d", resource.path, row.status), func(t *testing.T) {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						if strings.Contains(r.URL.Path, "/"+resource.path+"/") {
							w.WriteHeader(row.status)
							_, _ = w.Write([]byte(row.body))
							return
						}
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","reason":"NotFound","code":404}`))
					}))
					defer server.Close()
					response, err := invokeLayout(t, "envoy-infra:index:readLayoutStep", map[string]string{"kubeconfig": invokeKubeconfig(server.URL), "namespace": "hub", "statefulSetName": "hub"})
					if row.refusal == "" {
						require.NoError(t, err)
						require.Equal(t, "none", response.Return.Get("step").AsString())
						return
					}
					require.ErrorContains(t, err, "layout "+resource.object+" read "+row.refusal)
					require.NotContains(t, err.Error(), "private-fixture-token")
				})
			}
		}
	})
	t.Run("explicit input errors do not leak content", func(t *testing.T) {
		_, err := invokeLayout(t, "envoy-infra:index:readLayoutStep", map[string]string{"kubeconfig": "private-fixture-token: [", "namespace": "hub", "statefulSetName": "hub"})
		require.ErrorContains(t, err, "kubeconfig")
		require.NotContains(t, err.Error(), "private-fixture-token")
		for _, field := range []string{"namespace", "statefulSetName", "lastAppliedStep"} {
			args := map[string]string{"kubeconfig": invokeKubeconfig("https://example.invalid"), "namespace": "hub", "statefulSetName": "hub"}
			args[field] = "private-fixture-token/invalid"
			_, err := invokeLayout(t, "envoy-infra:index:readLayoutStep", args)
			require.ErrorContains(t, err, field)
			require.NotContains(t, err.Error(), args[field])
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("closed transport fixture received %s", r.URL.Path)
		}))
		server.Close()
		_, err = invokeLayout(t, "envoy-infra:index:readLayoutStep", map[string]string{"kubeconfig": invokeKubeconfig(server.URL), "namespace": "hub", "statefulSetName": "hub"})
		require.Error(t, err)
		require.NotContains(t, err.Error(), "private-fixture-token")
	})
	t.Run("digest computes the declared graph not credentials or stack rows", func(t *testing.T) {
		firstHold := renderedDigestFixture(t, natslayout.StepFirstHold, []string{"one", "host.example"})
		containment := renderedDigestFixture(t, natslayout.StepContainment, []string{"one", "host.example"})
		graph := `accounts { A {jetstream: enabled, exports: [{service: "api.>", accounts: ["B"], response_type: "stream", response_threshold: "2m"}, {stream: "events.>", accounts: ["B"]}], mappings: {"input.*": [{destination: "output.$1", weight: 60, cluster: "east"}, {destination: "backup.$1", weight: 40, cluster: "west"}]}}, B {imports: [{service: {account: "A", subject: "api.>"}, to: "local.>"}, {stream: {account: "A", subject: "events.>"}, prefix: "local"}]}}`
		for _, fixture := range []struct{ name, text, want string }{
			{"one account", `accounts { A {} }`, "4151d9fe00e96043d867971beb750a7614cba0fe7434335ed9aace71f2e67812"},
			{"two accounts", `accounts { A {}, B {} }`, "3ab0514b775ab507ddb622a010d661937f03f56e2aba3b297c3e05ba9f3b9a19"},
			{"first-hold render", firstHold, "405bb794efccd77ec5db4a3aafb22beee660064662e9516e92ba31f91bc4023f"},
			{"first-hold render of other edge machines", renderedDigestFixture(t, natslayout.StepFirstHold, []string{"different", "another.example", "third"}), "405bb794efccd77ec5db4a3aafb22beee660064662e9516e92ba31f91bc4023f"},
			{"first-hold render without JetStream", strings.Replace(firstHold, "jetstream: enabled", "jetstream: false", 1), "2bb9af3133c769b6265a84116a538d95d267b04d7092e5cacbe5d2d9c88c11fa"},
			{"containment render", containment, "a9d8f76e4ae4160734577ac383cd77866f6747ca70bb6e4e5e87760086763669"},
			{"containment render of other edge machines", renderedDigestFixture(t, natslayout.StepContainment, []string{"different", "another.example", "third"}), "a9d8f76e4ae4160734577ac383cd77866f6747ca70bb6e4e5e87760086763669"},
			{"containment render without JetStream", strings.Replace(containment, "jetstream: enabled", "jetstream: false", 1), "c5b453e237acacbed4978e9750180fee09cc025c8afab2d8c114bf33e2b9b44a"},
			{"graph", graph, "da6a13a6c83b92ac368ab75af78eb0b3ffa8279b1556f1e617e7bdf29675ed43"},
			{"graph with credentials", strings.Replace(graph, "jetstream: enabled", `jetstream: enabled, users: [{user: "different", password: "pw", permissions: {publish: ["other"]}}]`, 1), "da6a13a6c83b92ac368ab75af78eb0b3ffa8279b1556f1e617e7bdf29675ed43"},
			{"JetStream membership", strings.Replace(graph, "jetstream: enabled", "jetstream: false", 1), "987d9b1a7e62ce22a50d23d4876f0fac26012ee16edab20e42a3c0de6aa4b6e6"},
			{"service import source", strings.Replace(graph, `account: "A", subject: "api.>"`, `account: "B", subject: "api.>"`, 1), "15aab29b9310d3d8d49d8962ab34fd0aa0053f471aea61984eb7c98f63e680d3"},
			{"service local mapping", strings.Replace(graph, `to: "local.>"`, `to: "other.>"`, 1), "6a103ee8c9450ac3e24492a700b12b392375f80706e4a24c8863b4b978b4f3a7"},
			{"stream local prefix", strings.Replace(graph, `prefix: "local"`, `prefix: "other"`, 1), "ab95bae653f98d8a8ddd06dcdd37a6ce66a00ced50786202fcf5fcba79de21ae"},
			{"approved destinations", strings.Replace(graph, `accounts: ["B"]`, `accounts: ["A"]`, 1), "74c9b02d3865d2317d72a377cea6071de20060ba45b92655e806115288088152"},
			{"response type", strings.Replace(graph, `response_type: "stream"`, `response_type: "singleton"`, 1), "6fb73eda2a3d25214f495388c492754f6300c80dc157069b50cf48cb70cfef72"},
			{"response threshold", strings.Replace(graph, `response_threshold: "2m"`, `response_threshold: "3m"`, 1), "00b7967611a6d9d40bac40c77071acb8786781df6595fb6623e98af9db40166c"},
			{"mapping destination", strings.Replace(graph, "output.$1", "other.$1", 1), "466ce76f387dcb3e6df9f6a8cb03bc8b85bc4a146e276e47700df8080f830381"},
			{"mapping weight", strings.Replace(graph, "weight: 60", "weight: 59", 1), "7a79ce62669ea5c5783e9283c9de4633184721b214ef57b1c8119d99c83df2f8"},
			{"mapping cluster", strings.Replace(graph, `cluster: "east"`, `cluster: "central"`, 1), "73a4060ed329c9694d540a0277a8ea7f2dd080164e005183b79e36898daa452c"},
		} {
			t.Run(fixture.name, func(t *testing.T) {
				response, err := invokeLayout(t, "envoy-infra:index:declaredGraphDigest", map[string]string{"authConf": fixture.text})
				require.NoError(t, err)
				require.Empty(t, response.Failures)
				require.Equal(t, fixture.want, response.Return.Get("digest").AsString())
			})
		}
	})
	t.Run("digest refuses a text that is not literal configuration", func(t *testing.T) {
		t.Chdir(t.TempDir())
		require.NoError(t, os.WriteFile("private-fixture-token.conf", []byte("accounts { FROM_FILE {} }"), 0600))
		t.Setenv("PRIVATE_FIXTURE_TOKEN", "{ FROM_ENV {} }")
		for _, row := range []struct{ text, reason string }{
			{`accounts: "private-fixture-token"`, "invalid declared graph"},
			{"include private-fixture-token.conf", "without includes or variables"},
			{"accounts: $PRIVATE_FIXTURE_TOKEN", "without includes or variables"},
		} {
			t.Run(row.text, func(t *testing.T) {
				_, err := invokeLayout(t, "envoy-infra:index:declaredGraphDigest", map[string]string{"authConf": row.text})
				require.ErrorContains(t, err, "authConf")
				require.ErrorContains(t, err, row.reason)
				require.NotContains(t, err.Error(), "private-fixture-token")
				require.NotContains(t, err.Error(), "PRIVATE_FIXTURE_TOKEN")
			})
		}
	})
}

func TestLayoutStepReadsTheConfigMapOnEveryInvokeOfOneProvider(t *testing.T) {
	for _, row := range []struct{ name, second string }{
		{"the ConfigMap's step changed between equal invokes", "containment"},
		{"the ConfigMap's step unchanged between equal invokes", "first-hold"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var step atomic.Value
			step.Store("first-hold")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/hub/configmaps/envoy-layout-step" {
					_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]string{"name": "envoy-layout-step", "resourceVersion": "1"}, "data": map[string]string{"step": step.Load().(string)}})
					return
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","reason":"NotFound","code":404}`))
			}))
			defer server.Close()
			prov, err := provider.New()
			require.NoError(t, err)
			args := map[string]string{"kubeconfig": invokeKubeconfig(server.URL), "namespace": "hub", "statefulSetName": "hub"}
			first, err := invokeOn(t, prov, "envoy-infra:index:readLayoutStep", args)
			require.NoError(t, err)
			require.Equal(t, "first-hold", first.Return.Get("step").AsString())
			step.Store(row.second)
			second, err := invokeOn(t, prov, "envoy-infra:index:readLayoutStep", args)
			require.NoError(t, err)
			require.Equal(t, row.second, second.Return.Get("step").AsString())
		})
	}
}
