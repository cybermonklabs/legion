package main

import (
	"crypto/ecdsa"
	"fmt"
	"net/url"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/push/pushstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/push/webpush"
	"github.com/cybermonklabs/legion/packages/envoy/internal/weborigin"
)

const (
	pushVAPIDSetting   = "DISPATCH_PUSH_VAPID_KEY"
	pushOriginsSetting = "DISPATCH_PUSH_ENDPOINT_ORIGINS"
)

var _ = declareSettingGroup(settingGroup{
	Order: 102,
	Settings: []setting{
		{Name: pushVAPIDSetting, File: true, Required: "no", Default: "push notifications are off",
			Description: "The private key for Web Push: the 32-byte P-256 scalar in base64url without padding. Keep the key across releases, because changing it invalidates existing subscriptions."},
		{Name: pushOriginsSetting, Required: "no", Default: "only the known push services",
			Description: "Comma-separated additional push-service origins. Specify HTTPS, or HTTP only on a loopback host. Do not include a path, user information, query or fragment."},
	},
})

type pushSettings struct {
	key             *ecdsa.PrivateKey
	publicKey       string
	endpointOrigins []string
}

func collectPushSettings(env settingValues, problems *settingProblems) pushSettings {
	var settings pushSettings
	rawKey, _, err := fileSetting(env, pushVAPIDSetting)
	if err != nil {
		problems.file(err)
	} else if rawKey != "" {
		public, key, err := webpush.ParsePrivateKey(rawKey)
		if err != nil {
			problems.invalid(pushVAPIDSetting, fmt.Errorf("%s must be a valid 32-byte P-256 scalar in base64url without padding", pushVAPIDSetting))
		} else {
			settings.key, settings.publicKey = key, webpush.PublicKey(public)
		}
	}
	value := strings.TrimSpace(env.get(pushOriginsSetting))
	if value == "" {
		return settings
	}
	for i, entry := range strings.Split(value, ",") {
		origin, err := url.Parse(strings.TrimSuffix(strings.TrimSpace(entry), "/"))
		if err != nil || origin.Path != "" || origin.User != nil || strings.ContainsAny(entry, "?#") {
			problems.invalid(pushOriginsSetting, fmt.Errorf("%s entry %d must be an origin without a path, user, query or fragment", pushOriginsSetting, i+1))
			break
		}
		extra := origin.Scheme + "://" + strings.ToLower(weborigin.WithoutDefaultPort(origin.Scheme, origin.Host))
		if err := pushstore.AllowedEndpoint(origin.String(), []string{extra}); err != nil {
			problems.invalid(pushOriginsSetting, fmt.Errorf("%s entry %d must be an HTTPS origin or an HTTP origin on a loopback host", pushOriginsSetting, i+1))
			break
		}
		settings.endpointOrigins = append(settings.endpointOrigins, extra)
	}
	return settings
}
