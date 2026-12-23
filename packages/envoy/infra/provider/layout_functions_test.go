package provider_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
				Properties map[string]propertySchema `json:"properties"`
				Required   []string                  `json:"required"`
			} `json:"inputs"`
			Outputs struct {
				Properties map[string]propertySchema `json:"properties"`
				Required   []string                  `json:"required"`
			} `json:"outputs"`
		} `json:"functions"`
	}
	require.NoError(t, json.Unmarshal([]byte(schemaJSON(t)), &schema))
	read, ok := schema.Functions["envoy-infra:index:readLayoutStep"]
	require.True(t, ok)
	require.ElementsMatch(t, []string{"kubeconfig", "namespace", "statefulSetName"}, read.Inputs.Required)
	require.Len(t, read.Inputs.Properties, 5)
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
			name                                  string
			data                                  map[string]string
			cmAbsent, stsAbsent                   bool
			annotation, last, hold, want, refusal string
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
			{name: "own hold", data: map[string]string{"step": "first-hold", "hold": "held"}, hold: "held", want: "first-hold"},
			{name: "foreign hold", data: map[string]string{"step": "none", "hold": "held"}, hold: "foreign", refusal: "held"},
			{name: "missing hold", data: map[string]string{"hold": "held"}, refusal: "held"},
			{name: "unknown step", data: map[string]string{"step": "unknown"}, refusal: "step"},
		} {
			t.Run(row.name, func(t *testing.T) {
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					require.Equal(t, http.MethodGet, r.Method)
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
						t.Errorf("unexpected path %s", r.URL.Path)
						w.WriteHeader(http.StatusBadRequest)
					}
				}))
				defer server.Close()
				args := map[string]string{"kubeconfig": invokeKubeconfig(server.URL), "namespace": "hub", "statefulSetName": "hub", "lastAppliedStep": row.last, "holdId": row.hold}
				for range 2 {
					before := requests.Load()
					response, err := invokeLayout(t, "envoy-infra:index:readLayoutStep", args)
					if row.refusal != "" {
						require.ErrorContains(t, err, row.refusal)
						require.NotContains(t, err.Error(), args["kubeconfig"])
						continue
					}
					require.NoError(t, err)
					require.Empty(t, response.Failures)
					require.Equal(t, row.want, response.Return.Get("step").AsString())
					require.Equal(t, int32(2), requests.Load()-before)
				}
			})
		}
	})
	t.Run("refused and malformed reads never become absence", func(t *testing.T) {
		for _, resource := range []string{"configmaps", "statefulsets"} {
			for _, status := range []int{403, 500, 200} {
				t.Run(fmt.Sprintf("%s-%d", resource, status), func(t *testing.T) {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						if strings.Contains(r.URL.Path, "/"+resource+"/") {
							w.WriteHeader(status)
							_, _ = w.Write([]byte(`{"broken":`))
							return
						}
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","reason":"NotFound","code":404}`))
					}))
					defer server.Close()
					_, err := invokeLayout(t, "envoy-infra:index:readLayoutStep", map[string]string{"kubeconfig": invokeKubeconfig(server.URL), "namespace": "hub", "statefulSetName": "hub"})
					require.Error(t, err)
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
		for _, fixture := range []struct{ text, want string }{
			{`accounts { A {} }`, "4151d9fe00e96043d867971beb750a7614cba0fe7434335ed9aace71f2e67812"},
			{`accounts { A {}, B {} }`, "3ab0514b775ab507ddb622a010d661937f03f56e2aba3b297c3e05ba9f3b9a19"},
		} {
			response, err := invokeLayout(t, "envoy-infra:index:declaredGraphDigest", map[string]string{"authConf": fixture.text})
			require.NoError(t, err)
			require.Empty(t, response.Failures)
			require.Equal(t, fixture.want, response.Return.Get("digest").AsString())
		}
		for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
			first := renderedDigestFixture(t, step, []string{"one", "host.example"})
			second := renderedDigestFixture(t, step, []string{"different", "another.example", "third"})
			var previous string
			for _, text := range []string{first, second} {
				response, err := invokeLayout(t, "envoy-infra:index:declaredGraphDigest", map[string]string{"authConf": text})
				require.NoError(t, err)
				require.Empty(t, response.Failures)
				got := response.Return.Get("digest").AsString()
				want, err := natslayout.DeclaredGraphDigestOf([]byte(text))
				require.NoError(t, err)
				require.Equal(t, want, got)
				if previous != "" {
					require.Equal(t, previous, got)
				}
				previous = got
			}
			changed := strings.Replace(first, "jetstream: enabled", "jetstream: disabled", 1)
			response, err := invokeLayout(t, "envoy-infra:index:declaredGraphDigest", map[string]string{"authConf": changed})
			require.NoError(t, err)
			require.NotEqual(t, previous, response.Return.Get("digest").AsString())
		}
		graph := `accounts { A {jetstream: enabled, exports: [{service: "api.>", accounts: [B], response_type: stream, response_threshold: "2m"}, {stream: "events.>", accounts: [B]}], mappings: {"input.*": [{destination: "output.$1", weight: 60, cluster: east}, {destination: "backup.$1", weight: 40, cluster: west}]}}, B {imports: [{service: {account: A, subject: "api.>"}, to: "local.>"}, {stream: {account: A, subject: "events.>"}, prefix: local}]}}`
		original, err := invokeLayout(t, "envoy-infra:index:declaredGraphDigest", map[string]string{"authConf": graph})
		require.NoError(t, err)
		for _, mutation := range []struct{ old, replacement string }{
			{"jetstream: enabled", "jetstream: disabled"},
			{"account: A, subject: \"api.>\"", "account: B, subject: \"api.>\""},
			{"to: \"local.>\"", "to: \"other.>\""},
			{"prefix: local", "prefix: other"},
			{"accounts: [B]", "accounts: [A]"},
			{"response_type: stream", "response_type: singleton"},
			{"response_threshold: \"2m\"", "response_threshold: \"3m\""},
			{"output.$1", "other.$1"},
			{"weight: 60", "weight: 59"},
			{"cluster: east", "cluster: central"},
		} {
			text := strings.Replace(graph, mutation.old, mutation.replacement, 1)
			response, err := invokeLayout(t, "envoy-infra:index:declaredGraphDigest", map[string]string{"authConf": text})
			require.NoError(t, err)
			require.NotEqual(t, original.Return.Get("digest").AsString(), response.Return.Get("digest").AsString())
			want, err := natslayout.DeclaredGraphDigestOf([]byte(text))
			require.NoError(t, err)
			require.Equal(t, want, response.Return.Get("digest").AsString())
		}
		credentialOnly := strings.Replace(graph, "jetstream: enabled", "jetstream: enabled, users: [{user: different, password: private-fixture-token, permissions: {publish: [other]}}]", 1)
		unchanged, err := invokeLayout(t, "envoy-infra:index:declaredGraphDigest", map[string]string{"authConf": credentialOnly})
		require.NoError(t, err)
		require.Equal(t, original.Return.Get("digest").AsString(), unchanged.Return.Get("digest").AsString())
		for _, text := range []string{`accounts: "private-fixture-token"`, `include /private-fixture-token`, `accounts: $PRIVATE_FIXTURE_TOKEN`} {
			_, err := invokeLayout(t, "envoy-infra:index:declaredGraphDigest", map[string]string{"authConf": text})
			require.ErrorContains(t, err, "authConf")
			require.NotContains(t, err.Error(), "private-fixture-token")
			require.NotContains(t, err.Error(), "PRIVATE_FIXTURE_TOKEN")
		}
	})
}

type propertySchema struct {
	Type   string `json:"type"`
	Secret bool   `json:"secret"`
	Plain  bool   `json:"plain"`
}
