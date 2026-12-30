package gcp_test

import (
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
