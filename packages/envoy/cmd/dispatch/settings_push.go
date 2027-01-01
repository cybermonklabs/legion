package main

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
