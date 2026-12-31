package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/push/webpush"
)

const (
	accessListKeySetting     = "DISPATCH_ACCESS_LIST_KEY"
	accessListOldKeysSetting = "DISPATCH_ACCESS_LIST_OLD_PUBLIC_KEYS"
)

var _ = declareSettingGroup(settingGroup{
	Order: 74,
	Settings: []setting{
		{Name: accessListKeySetting, File: true, Required: "no", Default: "Dispatch gives no access list and keeps none outside its database",
			Description: "The private key with which Dispatch signs the list of who may see which project (`POST /api/v2/access/list`) and the copy that it keeps in the NATS bucket `envoy_access_list`: the 32-byte P-256 scalar in base64url without padding. The list also needs NATS with a credential other than a static user, and `ENVOY_MACHINE_ID`. The line `dispatch: signs the access list` at the start names the public key, which each service that follows the list has to be given."},
		{Name: accessListOldKeysSetting, Required: "no", Default: "only the key in use counts",
			Description: "The public keys that belong to earlier values of `DISPATCH_ACCESS_LIST_KEY`, separated by commas or white space: each the standard base64 of its PKIX DER bytes, as the line at the start names it. Keep each one here for 30 days after the change, so that Dispatch still believes a copy of the list from before it."},
	},
})

type accessListSettings struct {
	key     *ecdsa.PrivateKey
	oldKeys []*ecdsa.PublicKey
}

func collectAccessListSettings(env settingValues, problems *settingProblems) accessListSettings {
	var settings accessListSettings
	rawKey, _, err := fileSetting(env, accessListKeySetting)
	if err != nil {
		problems.file(err)
	} else if rawKey != "" {
		if _, settings.key, err = webpush.ParsePrivateKey(rawKey); err != nil {
			problems.invalid(accessListKeySetting, fmt.Errorf("%s must be a valid 32-byte P-256 scalar in base64url without padding", accessListKeySetting))
		}
	}
	entries := strings.FieldsFunc(env.get(accessListOldKeysSetting), func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	for i, entry := range entries {
		key, ok := parsePublicKey(entry)
		if !ok {
			problems.invalid(accessListOldKeysSetting, fmt.Errorf("%s entry %d must be the standard base64 of a P-256 public key's PKIX DER bytes", accessListOldKeysSetting, i+1))
			break
		}
		settings.oldKeys = append(settings.oldKeys, key)
	}
	return settings
}

func parsePublicKey(text string) (*ecdsa.PublicKey, bool) {
	der, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return nil, false
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	key, ok := parsed.(*ecdsa.PublicKey)
	return key, err == nil && ok && key.Curve == elliptic.P256()
}
