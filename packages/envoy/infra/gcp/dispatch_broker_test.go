package gcp_test

import (
	"path"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
)

const (
	dispatchBrokerURL       = "https://secrets.example-tailnet.ts.net"
	dispatchBrokerProxyURL  = "http://secrets.example-tailnet.ts.net:13381"
	dispatchBrokerConfigMap = "example-airlock-ca-cert"
	dispatchBrokerAccount   = "merge-writer@example-project.iam.gserviceaccount.com"
)

func TestDispatchBrokerInputsRenderTheMergeBotsBroker(t *testing.T) {
	t.Parallel()
	for _, set := range []bool{false, true} {
		inputs := dispatchConstructBaseInputs()
		if set {
			inputs["brokerUrl"] = property.New(dispatchBrokerURL)
			inputs["brokerProxyUrl"] = property.New(dispatchBrokerProxyURL)
			inputs["brokerCaConfigMap"] = property.New(dispatchBrokerConfigMap)
		}
		m, _, err := constructDispatch(t, inputs, false)
		require.NoError(t, err)
		env := appEnv(t, m)
		require.NotContains(t, env, "DISPATCH_BROKER_SERVICE_ACCOUNT")
		template := deploymentPodTemplate(t, m, "example-dispatch")
		volume, mounted := podVolumes(t, template)["broker-ca"]
		mount := containerMountNamed(t, podContainer(t, template, "envoy-dispatch"), "broker-ca")
		if !set {
			for _, name := range []string{"DISPATCH_BROKER_URL", "DISPATCH_BROKER_PROXY_URL", "DISPATCH_BROKER_CA_FILE"} {
				require.NotContains(t, env, name)
			}
			require.False(t, mounted, "no broker-ca volume renders with the inputs unset")
			require.Nil(t, mount)
			continue
		}
		require.Equal(t, dispatchBrokerURL, env["DISPATCH_BROKER_URL"])
		require.Equal(t, dispatchBrokerProxyURL, env["DISPATCH_BROKER_PROXY_URL"])
		require.Equal(t, "/etc/dispatch/broker-ca/ca.crt", env["DISPATCH_BROKER_CA_FILE"])
		require.Equal(t, map[string]any{"name": "broker-ca", "configMap": map[string]any{
			"name": dispatchBrokerConfigMap, "items": []any{map[string]any{"key": "ca.crt", "path": "ca.crt"}},
		}}, volume)
		require.Equal(t, map[string]any{"name": "broker-ca", "mountPath": "/etc/dispatch/broker-ca", "readOnly": true}, mount)
	}
}

func TestDispatchBrokerAccountChangesOnlyTheAppEnvironment(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["brokerUrl"] = property.New(dispatchBrokerURL)
	inputs["brokerProxyUrl"] = property.New(dispatchBrokerProxyURL)
	inputs["brokerCaConfigMap"] = property.New(dispatchBrokerConfigMap)
	inputs["migrateStep"] = property.New(true)
	base, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	base.One(t, dispatchMigrateJobType)
	require.NotContains(t, appEnv(t, base), "DISPATCH_BROKER_SERVICE_ACCOUNT")

	inputs["brokerServiceAccount"] = property.New(" " + dispatchBrokerAccount + "\t")
	configured, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	require.Equal(t, dispatchBrokerAccount, appEnv(t, configured)["DISPATCH_BROKER_SERVICE_ACCOUNT"])
	requireOnlyTheAppEnvDiffers(t, base, configured, "DISPATCH_BROKER_SERVICE_ACCOUNT")
}

func TestDispatchGitHubReaderUsesTheProjectedAccount(t *testing.T) {
	t.Parallel()
	const audience = "example-broker-audience:$(HOME)$$"
	inputs := dispatchConstructBaseInputs()
	inputs["agentSecretsUrl"] = property.New(dispatchBrokerURL)
	inputs["agentSecretsAudience"] = property.New(audience)
	inputs["migrateStep"] = property.New(true)
	inputs["mergeWindowRepos"] = stringArray("Example/Widgets")
	inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
	inputs["mergeBotModes"] = property.New(property.NewMap(map[string]property.Value{"example/widgets": property.New("off")}))
	defaults, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	defaults.One(t, dispatchMigrateJobType)

	inputs["githubReadBrokerProfile"] = property.New("EXAMPLE_GITHUB_READ")
	inputs["githubReadRepository"] = property.New("example/widgets")
	inputs["githubReadBrokerService"] = property.New("example-dispatch-reader")
	inputs["mergeWindowContentsBrokerProfile"] = property.New("EXAMPLE_GITHUB_FETCH")
	configured, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	template := deploymentPodTemplate(t, configured, "example-dispatch")
	container := podContainer(t, template, "envoy-dispatch")
	env := containerEnv(t, container)
	require.Equal(t, "EXAMPLE_GITHUB_READ", env["DISPATCH_GITHUB_READ_BROKER_PROFILE"])
	require.Equal(t, "example/widgets", env["DISPATCH_GITHUB_READ_REPOSITORY"])
	require.Equal(t, "example-dispatch-reader", env["DISPATCH_GITHUB_READ_BROKER_SERVICE"])
	require.Equal(t, "EXAMPLE_GITHUB_FETCH", env["DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE"])
	require.NotContains(t, env, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_AUDIENCE")
	var tokenFiles []string
	for name, volume := range podVolumes(t, template) {
		projected, _ := volume.(map[string]any)["projected"].(map[string]any)
		sources, _ := projected["sources"].([]any)
		for _, source := range sources {
			token, _ := source.(map[string]any)["serviceAccountToken"].(map[string]any)
			if token["audience"] != audience {
				continue
			}
			mount := containerMountNamed(t, container, name)
			require.NotNil(t, mount, "envoy-dispatch must mount projected volume %s", name)
			mountPath, _ := mount["mountPath"].(string)
			tokenPath, _ := token["path"].(string)
			require.NotEmpty(t, mountPath)
			require.NotEmpty(t, tokenPath)
			tokenFiles = append(tokenFiles, path.Join(mountPath, tokenPath))
		}
	}
	require.Len(t, tokenFiles, 1, "the app pod projects one service account token for the broker audience")
	require.Equal(t, tokenFiles[0], env["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"])
	require.NotContains(t, env, "DISPATCH_APP_PEM_B64")
	requireOnlyTheAppEnvDiffers(t, defaults, configured, "DISPATCH_GITHUB_READ_BROKER_PROFILE",
		"DISPATCH_GITHUB_READ_REPOSITORY", "DISPATCH_GITHUB_READ_BROKER_SERVICE", "DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE")
}

func dispatchGitHubReaderInputs() map[string]property.Value {
	inputs := dispatchConstructBaseInputs()
	inputs["agentSecretsUrl"] = property.New(dispatchBrokerURL)
	inputs["agentSecretsAudience"] = property.New("example-broker-audience")
	inputs["githubReadBrokerProfile"] = property.New("EXAMPLE_GITHUB_READ")
	inputs["githubReadRepository"] = property.New("example/widgets")
	inputs["githubReadBrokerService"] = property.New("example-dispatch-reader")
	return inputs
}

func dispatchGitHubReaderWindowInputs() map[string]property.Value {
	inputs := dispatchGitHubReaderInputs()
	inputs["mergeWindowRepos"] = stringArray("example/widgets")
	inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
	inputs["mergeWindowContentsBrokerProfile"] = property.New("EXAMPLE_GITHUB_FETCH")
	return inputs
}

func TestDispatchGitHubReaderRequiresARegistrableService(t *testing.T) {
	t.Parallel()
	for _, service := range []string{"shared", "person"} {
		t.Run(service, func(t *testing.T) {
			inputs := dispatchGitHubReaderInputs()
			inputs["githubReadBrokerService"] = property.New(service)
			m, _, err := constructDispatch(t, inputs, true)
			require.Zero(t, len(m.Registrations()), "an invalid service must stop before Dispatch or any child registers")
			require.ErrorContains(t, err, "githubReadBrokerService")
			require.NotContains(t, err.Error(), service)
		})
	}
	t.Run("default Kubernetes account", func(t *testing.T) {
		inputs := dispatchGitHubReaderInputs()
		inputs["hostname"] = property.New("default")
		m, _, err := constructDispatch(t, inputs, true)
		require.Zero(t, len(m.Registrations()), "the default account must stop before Dispatch or any child registers")
		require.ErrorContains(t, err, "hostname")
	})
	t.Run("configured service", func(t *testing.T) {
		m, _, err := constructDispatch(t, dispatchGitHubReaderInputs(), true)
		require.NoError(t, err)
		require.Equal(t, "example-dispatch-reader", appEnv(t, m)["DISPATCH_GITHUB_READ_BROKER_SERVICE"])
	})
}

func TestDispatchGitHubReaderRequiresDirectReleaseProfiles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ field, profile string }{
		{"githubReadBrokerProfile", "github.example.read"},
		{"githubReadBrokerProfile", "DISPATCH_RESULTS_TOKEN"},
		{"mergeWindowContentsBrokerProfile", "github.example.read"},
		{"mergeWindowContentsBrokerProfile", "DISPATCH_RESULTS_TOKEN"},
	} {
		t.Run(tc.field+"/"+tc.profile, func(t *testing.T) {
			inputs := dispatchGitHubReaderWindowInputs()
			inputs[tc.field] = property.New(tc.profile)
			m, _, err := constructDispatch(t, inputs, true)
			require.Zero(t, len(m.Registrations()))
			require.ErrorContains(t, err, tc.field)
			require.NotContains(t, err.Error(), tc.profile)
		})
	}
	t.Run("custom dotted profiles", func(t *testing.T) {
		inputs := dispatchGitHubReaderWindowInputs()
		inputs["githubReadBrokerProfile"] = property.New("github.example.dispatch")
		inputs["mergeWindowContentsBrokerProfile"] = property.New("github.example.contents")
		m, _, err := constructDispatch(t, inputs, true)
		require.NoError(t, err)
		env := appEnv(t, m)
		require.Equal(t, "github.example.dispatch", env["DISPATCH_GITHUB_READ_BROKER_PROFILE"])
		require.Equal(t, "github.example.contents", env["DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE"])
	})
}

func TestDispatchGitHubReaderValidatesTheRepositoryTarget(t *testing.T) {
	t.Parallel()
	for _, repository := range []string{"NoNe/widgets", "example/.Git", "example/..git", "example/...GiT"} {
		t.Run(repository, func(t *testing.T) {
			inputs := dispatchGitHubReaderInputs()
			inputs["githubReadRepository"] = property.New(repository)
			m, _, err := constructDispatch(t, inputs, true)
			require.Zero(t, len(m.Registrations()))
			require.ErrorContains(t, err, "githubReadRepository")
			require.NotContains(t, strings.ToLower(err.Error()), strings.ToLower(repository))
		})
	}
	for _, repository := range []string{"example/NoNe", "none-other/widgets", "example/.github", "example/widgets.git"} {
		t.Run(repository, func(t *testing.T) {
			inputs := dispatchGitHubReaderInputs()
			inputs["githubReadRepository"] = property.New(repository)
			m, _, err := constructDispatch(t, inputs, true)
			require.NoError(t, err)
			require.Equal(t, repository, appEnv(t, m)["DISPATCH_GITHUB_READ_REPOSITORY"])
		})
	}
}

func TestDispatchGitHubReaderRendersALoopbackBrokerURL(t *testing.T) {
	t.Parallel()
	const brokerURL = "http://127.0.0.1:8765"
	inputs := dispatchGitHubReaderInputs()
	inputs["agentSecretsUrl"] = property.New(brokerURL)
	m, _, err := constructDispatch(t, inputs, true)
	require.NoError(t, err)
	require.Equal(t, brokerURL, appEnv(t, m)["DISPATCH_AGENT_SECRETS_URL"])
}

func TestDispatchGitHubReaderBrokerURLPorts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, brokerURL string
		refused         bool
	}{
		{"omitted", dispatchBrokerURL, false},
		{"default", dispatchBrokerURL + ":443", false},
		{"highest", dispatchBrokerURL + ":65535", false},
		{"loopback", "http://127.0.0.1:8765", false},
		{"IPv6 loopback", "http://[::1]:65535", false},
		{"first", dispatchBrokerURL + ":1", false},
		{"IPv6 omitted port", "https://[2001:db8::1]", false},
		{"IPv6 with scope", "https://[fe80::1%25eth0]:443", false},
		{"IPv6 loopback with scope", "http://[::1%25lo]:8765", false},
		{"named loopback", "http://localhost", false},
		{"internationalized host", "https://bücher.example", false},
		{"internationalized host with port", "https://bücher.example:8443", false},
		{"supplementary Unicode host", "https://\U00020061.example", false},
		{"supplementary Unicode host with combining mark", "https://\U00020061\u0315.example", false},
		{"ASCII Punycode host", "https://xn--bcher-kva.example", false},
		{"private DNS name with underscore", "https://broker_read.internal", false},
		{"absolute DNS name", "https://BROKER.example.", false},
		{"IPv4 HTTPS", "https://192.0.2.1:443", false},
		{"zero", dispatchBrokerURL + ":0", true},
		{"above range", dispatchBrokerURL + ":65536", true},
		{"IPv6 above range", "http://[::1]:65536", true},
		{"empty port", dispatchBrokerURL + ":", true},
		{"IPv6 empty port", "https://[2001:db8::1]:", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inputs := dispatchGitHubReaderInputs()
			inputs["agentSecretsUrl"] = property.New(tc.brokerURL)
			m, _, err := constructDispatch(t, inputs, true)
			if tc.refused {
				require.ErrorContains(t, err, "agentSecretsUrl")
				require.ErrorContains(t, err, "port")
				require.NotContains(t, err.Error(), tc.brokerURL)
				require.Empty(t, m.Registrations())
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.brokerURL, appEnv(t, m)["DISPATCH_AGENT_SECRETS_URL"])
		})
	}
}

func TestDispatchGitHubReaderBrokerURLAuthority(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, brokerURL string
	}{
		{"missing authority", "https://"},
		{"port only", "https://:443"},
		{"empty host and port", "https://:"},
		{"HTTP port only", "http://:443"},
		{"empty bracketed host", "https://[]"},
		{"empty bracketed host with port", "https://[]:443"},
		{"soft hyphen normalizes to no host", "https://\u00ad:443"},
		{"zero width space normalizes to no host", "https://\u200b:443"},
		{"Unicode dot normalizes to DNS root", "https://\u3002:443"},
		{"soft hyphen changes the DNS name", "https://\u00adbroker.example"},
		{"zero width space changes the DNS name", "https://bro\u200bker.example"},
		{"Unicode capitals change the DNS name", "https://BÜCHER.example:8443"},
		{"decomposed Unicode changes the DNS name", "https://bu\u0308cher.example"},
		{"Unicode dot changes the DNS name", "https://broker\u3002example"},
		{"runtime recomposition changes the DNS name", "https://\U00020061\u0301.example"},
		{"runtime recomposition changes a second DNS name", "https://\U00020065\u0301.example:8443"},
		{"empty DNS label", "https://broker..example"},
		{"unmatched closing bracket", "https://broker]:443"},
		{"extra closing bracket in IPv6 scope", "https://[::1%25eth]]:443"},
		{"escaped closing bracket in IPv6 scope", "https://[::1%25eth%5D]:443"},
		{"non-ASCII IPv6 zone changes the HTTP host", "http://[::1%25é]:8765"},
		{"quote in IPv6 scope", "http://[::1%25eth%22]:8765"},
		{"space in IPv6 scope", "http://[::1%25eth%20]:8765"},
		{"opening angle bracket in IPv6 scope", "http://[::1%25eth%3C]:8765"},
		{"closing angle bracket in IPv6 scope", "http://[::1%25eth%3E]:8765"},
		{"extra percent delimiter in IPv6 scope", "http://[::1%25%25]:8765"},
		{"scope left in outgoing authority", "http://[::1%2525lo%25]:8765"},
		{"unbracketed IPv6", "https://2001:db8::1"},
		{"bracketed name", "https://[broker.example.invalid]:443"},
		{"host environment expansion", "https://$(BROKER_HOST)"},
		{"IPv6 zone environment expansion", "https://[fe80::1%25$(INTERFACE)]"},
		{"IPv6 zone double dollar expansion", "https://[fe80::1%25eth$$]:443"},
		{"nonnumeric port", dispatchBrokerURL + ":word"},
		{"remote HTTP", "http://broker.example.invalid:443"},
		{"userinfo", "https://user:password@broker.example.invalid"},
		{"query", dispatchBrokerURL + "?sentinel=credential"},
		{"empty query", dispatchBrokerURL + "?"},
		{"fragment", dispatchBrokerURL + "#sentinel"},
		{"empty fragment", dispatchBrokerURL + "#"},
		{"path", dispatchBrokerURL + "/broker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inputs := dispatchGitHubReaderInputs()
			inputs["agentSecretsUrl"] = property.New(tc.brokerURL)
			m, _, err := constructDispatch(t, inputs, true)
			require.ErrorContains(t, err, "agentSecretsUrl")
			require.NotContains(t, err.Error(), tc.brokerURL)
			require.Empty(t, m.Registrations())
		})
	}
}

func TestDispatchGitHubReaderBrokerURLNumericHost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, host, port string
		refused          bool
	}{
		{"out of range IPv4 octet", "192.0.2.999", ":443", true},
		{"IPv4 with trailing dot", "192.0.2.1.", "", true},
		{"abbreviated IPv4", "192.0.2", "", true},
		{"all numeric hostname", "1234", "", true},
		{"IPv4 literal", "192.0.2.1", ":443", false},
		{"DNS hostname with numeric labels", "192.0.2.1.example", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			brokerURL := "https://" + tc.host + tc.port
			inputs := dispatchGitHubReaderInputs()
			inputs["agentSecretsUrl"] = property.New(brokerURL)
			m, _, err := constructDispatch(t, inputs, true)
			if tc.refused {
				require.ErrorContains(t, err, "agentSecretsUrl")
				require.NotContains(t, err.Error(), tc.host)
				require.Empty(t, m.Registrations())
				return
			}
			require.NoError(t, err)
			require.Equal(t, brokerURL, appEnv(t, m)["DISPATCH_AGENT_SECRETS_URL"])
		})
	}
}

func TestDispatchRelayOnlyRetainsItsBrokerURLInputs(t *testing.T) {
	t.Parallel()
	for _, legacyURL := range []string{
		"https://:443",
		dispatchBrokerURL + ":0",
		"http://secrets.default.svc.cluster.local:65536",
		"https://\u00adbroker.example",
		"https://192.0.2.999:443",
	} {
		t.Run(legacyURL, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["agentSecretsUrl"] = property.New(legacyURL)
			inputs["agentSecretsAudience"] = property.New("example-broker-audience")
			m, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			env := appEnv(t, m)
			require.Equal(t, legacyURL, env["DISPATCH_AGENT_SECRETS_URL"])
			require.NotContains(t, env, "DISPATCH_GITHUB_READ_BROKER_PROFILE")
		})
	}
}

func TestDispatchLegacyVerdictAppKeepsTheMigrationEnvironment(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	setConstructApp(inputs)
	inputs["migrateStep"] = property.New(true)
	inputs["verdictAppId"] = property.New("4242")
	m, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	job := renderedPodTemplate(m.One(t, dispatchMigrateJobType))
	for _, env := range []map[string]any{appEnv(t, m), containerEnv(t, podContainer(t, job, "envoy-dispatch"))} {
		require.Equal(t, "4242", env["DISPATCH_VERDICT_APP_ID"])
		require.Equal(t, "123456", env["DISPATCH_APP_ID"])
		require.Equal(t, "example-app-client-id", env["DISPATCH_APP_CLIENT_ID"])
		require.Contains(t, env, "DISPATCH_APP_PEM_B64")
	}
}

func TestDispatchGitHubReaderTakesTheVerdictAppWithAMergeWindow(t *testing.T) {
	t.Parallel()
	t.Run("merge window", func(t *testing.T) {
		inputs := dispatchGitHubReaderWindowInputs()
		inputs["verdictAppId"] = property.New("4242")
		m, _, err := constructDispatch(t, inputs, false)
		require.NoError(t, err)
		env := appEnv(t, m)
		require.Equal(t, "4242", env["DISPATCH_VERDICT_APP_ID"])
		require.Equal(t, "example/widgets", env["DISPATCH_MERGE_WINDOW_REPOS"])
		require.NotContains(t, env, "DISPATCH_APP_PEM_B64")
		require.NotContains(t, env, "DISPATCH_APP_CLIENT_ID")
		require.NotContains(t, env, "DISPATCH_APP_ID")
	})

	t.Run("no merge window", func(t *testing.T) {
		inputs := dispatchGitHubReaderInputs()
		inputs["verdictAppId"] = property.New("4242")
		m, _, err := constructDispatch(t, inputs, false)
		require.NoError(t, err)
		env := appEnv(t, m)
		require.Equal(t, "4242", env["DISPATCH_VERDICT_APP_ID"])
		require.Equal(t, "EXAMPLE_GITHUB_READ", env["DISPATCH_GITHUB_READ_BROKER_PROFILE"])
		for name := range env {
			require.False(t, strings.HasPrefix(name, "DISPATCH_APP_"), "unexpected primary GitHub App setting %s", name)
			require.False(t, strings.HasPrefix(name, "DISPATCH_MERGE_WINDOW_"), "unexpected merge window setting %s", name)
		}
	})
	t.Run("neither the App nor the reader", func(t *testing.T) {
		inputs := dispatchConstructBaseInputs()
		inputs["verdictAppId"] = property.New("4242")
		m, _, err := constructDispatch(t, inputs, false)
		require.ErrorContains(t, err, "verdictAppId")
		require.ErrorContains(t, err, "GitHub App")
		require.ErrorContains(t, err, "broker-backed")
		require.Empty(t, m.Types())
	})
}

func TestDispatchVerdictAppIdBounds(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name   string
		inputs func() map[string]property.Value
	}{
		{"reader", dispatchGitHubReaderInputs},
		{"reader with merge window", dispatchGitHubReaderWindowInputs},
		{"primary App", func() map[string]property.Value {
			inputs := dispatchConstructBaseInputs()
			setConstructApp(inputs)
			return inputs
		}},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Run("signed max", func(t *testing.T) {
				const maxID = "9223372036854775807"
				inputs := route.inputs()
				inputs["verdictAppId"] = property.New(maxID)
				m, _, err := constructDispatch(t, inputs, false)
				require.NoError(t, err)
				require.Equal(t, maxID, appEnv(t, m)["DISPATCH_VERDICT_APP_ID"])
			})
			for _, tc := range []struct {
				name, value, diagnostic string
			}{
				{"explicit blank", "", "blank"},
				{"whitespace only", " \t ", "blank"},
				{"leading zero", "000004242", "GitHub App id"},
				{"above signed max", "9223372036854775808", "GitHub App id"},
				{"nonnumeric", "example-sensitive-verdict-app-marker", "GitHub App id"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					inputs := route.inputs()
					inputs["verdictAppId"] = property.New(tc.value)
					m, _, err := constructDispatch(t, inputs, false)
					require.ErrorContains(t, err, "verdictAppId")
					require.ErrorContains(t, err, tc.diagnostic)
					require.Empty(t, m.Types())
					require.NotContains(t, err.Error(), strconv.Quote(tc.value))
					if tc.value != "" {
						require.NotContains(t, err.Error(), tc.value)
					}
				})
			}
		})
	}
}

func TestDispatchRefusesIncompleteGitHubReaderInputs(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"githubReadBrokerProfile", "githubReadRepository", "githubReadBrokerService", "agentSecretsUrl", "agentSecretsAudience"} {
		t.Run(missing, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["agentSecretsUrl"] = property.New(dispatchBrokerURL)
			inputs["agentSecretsAudience"] = property.New("example-broker-audience")
			inputs["githubReadBrokerProfile"] = property.New("EXAMPLE_GITHUB_READ")
			inputs["githubReadRepository"] = property.New("example/widgets")
			inputs["githubReadBrokerService"] = property.New("example-dispatch-reader")
			delete(inputs, missing)
			if missing == "agentSecretsUrl" {
				delete(inputs, "agentSecretsAudience")
			}
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, missing)
			require.Empty(t, m.Types())
		})
	}
}

func TestDispatchRefusesAGitHubReaderWithIncompatibleWindowInputs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		input string
		value property.Value
	}{
		{"githubReadBrokerProfile", property.New("EXAMPLE_GITHUB_READ\x00")},
		{"githubReadBrokerProfile", property.New("bad/profile")},
		{"agentSecretsAudience", property.New(" ")},
		{"agentSecretsAudience", property.New("two audiences")},
		{"agentSecretsAudience", property.New("example\x00audience")},
		{"agentSecretsAudience", property.New("example\u00a0audience")},
		{"githubReadRepository", property.New("widgets")},
		{"githubReadRepository", property.New("example/widgets/extra")},
		{"githubReadBrokerService", property.New("Example Reader")},
		{"mergeWindowRepos", stringArray("example/widgets", "example/other")},
		{"mergeBotModes", property.New(property.NewMap(map[string]property.Value{"example/widgets": property.New("print")}))},
		{"mergeWindowCIGateRepos", stringArray("example/widgets")},
		{"mergeWindowContentsBrokerProfile", property.New("")},
		{"mergeWindowContentsBrokerProfile", property.New("EXAMPLE_GITHUB_READ")},
		{"mergeWindowContentsBrokerProfile", property.New("bad/profile")},
	} {
		t.Run(tc.input, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["agentSecretsUrl"] = property.New(dispatchBrokerURL)
			inputs["agentSecretsAudience"] = property.New("example-broker-audience")
			inputs["githubReadBrokerProfile"] = property.New("EXAMPLE_GITHUB_READ")
			inputs["githubReadRepository"] = property.New("example/widgets")
			inputs["githubReadBrokerService"] = property.New("example-dispatch-reader")
			inputs["mergeWindowRepos"] = stringArray("example/widgets")
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			inputs["mergeWindowContentsBrokerProfile"] = property.New("EXAMPLE_GITHUB_FETCH")
			if tc.input == "mergeBotModes" {
				inputs["mergeBotGroupSizes"] = property.New(property.NewMap(map[string]property.Value{"example/widgets": property.New(2.0)}))
			}
			inputs[tc.input] = tc.value
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, tc.input)
			require.Empty(t, m.Types())
		})
	}
}

func TestDispatchRefusesGitHubReaderConflicts(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name   string
		change func(map[string]property.Value)
		want   string
	}{
		{"app_key", setConstructApp, "cannot be used with a GitHub App private key"},
		{"plain_http", func(inputs map[string]property.Value) {
			inputs["agentSecretsUrl"] = property.New("http://broker.example.invalid")
		}, "must be an https URL, or http on a loopback host"},
		{"contents_without_window", func(inputs map[string]property.Value) {
			delete(inputs, "mergeWindowRepos")
			delete(inputs, "mergeWindowImage")
		}, "needs a configured merge window"},
		{"contents_without_reader", func(inputs map[string]property.Value) {
			for _, input := range []string{"githubReadBrokerProfile", "githubReadRepository", "githubReadBrokerService"} {
				delete(inputs, input)
			}
		}, "needs the broker-backed GitHub reader"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["agentSecretsUrl"] = property.New(dispatchBrokerURL)
			inputs["agentSecretsAudience"] = property.New("example-broker-audience")
			inputs["githubReadBrokerProfile"] = property.New("EXAMPLE_GITHUB_READ")
			inputs["githubReadRepository"] = property.New("example/widgets")
			inputs["githubReadBrokerService"] = property.New("example-dispatch-reader")
			inputs["mergeWindowRepos"] = stringArray("example/widgets")
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			inputs["mergeWindowContentsBrokerProfile"] = property.New("EXAMPLE_GITHUB_FETCH")
			scenario.change(inputs)
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, scenario.want)
			require.Empty(t, m.Types())
		})
	}
}

func TestDispatchBrokerAccountRequiresBrokerInputs(t *testing.T) {
	t.Parallel()
	all := map[string]string{"brokerUrl": dispatchBrokerURL, "brokerProxyUrl": dispatchBrokerProxyURL, "brokerCaConfigMap": dispatchBrokerConfigMap}
	for _, missing := range []string{"all", "brokerUrl", "brokerProxyUrl", "brokerCaConfigMap"} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			inputs := dispatchConstructBaseInputs()
			inputs["brokerServiceAccount"] = property.New(dispatchBrokerAccount)
			for name, value := range all {
				if missing != "all" && name != missing {
					inputs[name] = property.New(value)
				}
			}
			m, _, err := constructDispatch(t, inputs, false)
			if missing == "all" {
				require.ErrorContains(t, err, "brokerServiceAccount requires")
			} else {
				require.ErrorContains(t, err, missing)
			}
			require.Empty(t, m.Types())
		})
	}
}

func TestDispatchBrokerInputsAreSetTogether(t *testing.T) {
	t.Parallel()
	all := map[string]string{"brokerUrl": dispatchBrokerURL, "brokerProxyUrl": dispatchBrokerProxyURL, "brokerCaConfigMap": dispatchBrokerConfigMap}
	for _, row := range []struct {
		set   []string
		unset string
	}{
		{[]string{"brokerUrl"}, "brokerProxyUrl and brokerCaConfigMap"},
		{[]string{"brokerProxyUrl"}, "brokerUrl and brokerCaConfigMap"},
		{[]string{"brokerCaConfigMap"}, "brokerUrl and brokerProxyUrl"},
		{[]string{"brokerUrl", "brokerProxyUrl"}, "brokerCaConfigMap"},
	} {
		t.Run(strings.Join(row.set, "+"), func(t *testing.T) {
			t.Parallel()
			inputs := dispatchConstructBaseInputs()
			for _, name := range row.set {
				inputs[name] = property.New(all[name])
			}
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, "brokerUrl, brokerProxyUrl and brokerCaConfigMap are set together or not at all: "+row.unset)
			require.Empty(t, m.Types(), "no resource registers with a partial broker")
		})
	}
}

func TestDispatchBrokerInputsRefuseWhatTheAppRefuses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, input, value, refusal string
	}{
		{"a broker URL with a password", "brokerUrl", "https://user:hunter2-broker@secrets.example-tailnet.ts.net", "brokerUrl"},
		{"a proxy URL that is no http(s) URL", "brokerProxyUrl", "socks5://secrets.example-tailnet.ts.net:1080", "brokerProxyUrl"},
		{"a plain-http broker URL on the network", "brokerUrl", "http://secrets.example-tailnet.ts.net", "brokerUrl must be an https URL"},
		{"a broker URL with a path", "brokerUrl", "https://secrets.example-tailnet.ts.net/v1", "brokerUrl must have no path"},
		{"a ConfigMap name that is no name", "brokerCaConfigMap", "Not_A_Name", "brokerCaConfigMap"},
		{"an empty service account", "brokerServiceAccount", "", "brokerServiceAccount must not be blank"},
		{"a whitespace-only service account", "brokerServiceAccount", " \t ", "brokerServiceAccount must not be blank"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inputs := dispatchConstructBaseInputs()
			inputs["brokerUrl"] = property.New(dispatchBrokerURL)
			inputs["brokerProxyUrl"] = property.New(dispatchBrokerProxyURL)
			inputs["brokerCaConfigMap"] = property.New(dispatchBrokerConfigMap)
			inputs[row.input] = property.New(row.value)
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, row.refusal)
			require.NotContains(t, err.Error(), "hunter2-broker")
			require.Empty(t, m.Types())
		})
	}
}

func containerMountNamed(t *testing.T, container map[string]any, name string) map[string]any {
	t.Helper()
	mounts, _ := container["volumeMounts"].([]any)
	for _, item := range mounts {
		if mount := item.(map[string]any); mount["name"] == name {
			return mount
		}
	}
	return nil
}
