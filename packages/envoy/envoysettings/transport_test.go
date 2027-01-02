package envoysettings_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/envoysettings"
)

func TestInboundSettingPrecedence(t *testing.T) {
	path := config(t, map[string]any{"enabled": true, "inbound": "listener"})
	for _, tc := range []struct{ env, want, source string }{
		{"", "listener", "envoy.inbound"},
		{"\u00a0\t", "\u00a0\t", "ENVOY_INBOUND"},
		{"nats", "nats", "ENVOY_INBOUND"},
	} {
		settings, err := envoysettings.Load(lookup(map[string]string{"ENVOY_INBOUND": tc.env}), path)
		if err != nil || settings.Inbound != tc.want || settings.InboundSource != tc.source {
			t.Errorf("ENVOY_INBOUND %q selected %q from %q, error %v", tc.env, settings.Inbound, settings.InboundSource, err)
		}
	}
}

func TestNativeNatsURLsSettingPrecedence(t *testing.T) {
	path := config(t, map[string]any{"enabled": true, "nativeNatsUrls": []string{" nats://file.example:4222 "}})
	for _, tc := range []struct {
		env  string
		want []string
	}{
		{" , \u00a0,", []string{"nats://file.example:4222"}},
		{" nats://one.example:4222, ,wss://two.example ", []string{"nats://one.example:4222", "wss://two.example"}},
	} {
		settings, err := envoysettings.Load(lookup(map[string]string{"ENVOY_NATIVE_NATS_URL": tc.env}), path)
		if err != nil || !slices.Equal(settings.NativeNatsURLs, tc.want) {
			t.Errorf("ENVOY_NATIVE_NATS_URL %q selected %v, error %v, want %v", tc.env, settings.NativeNatsURLs, err, tc.want)
		}
	}
}
