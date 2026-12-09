package main

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/principal"
)

var _ = declareSettingGroup(settingGroup{
	Order: 93,
	Settings: []setting{
		{Name: "DISPATCH_FORCE_START_OWNER", Required: "no",
			Description: "The lowercase email Dispatch keys the deployment owner by. Before serving, each boot seeds that person's explicit force-start grant when absent, recorded as granted by deployment-configuration. Unset, no grant is seeded. No other credential gains the scope by default. Changing or unsetting this value does not revoke a grant already stored."},
	},
})

func forceStartOwnerSetting(env settingValues) (string, error) {
	owner := strings.TrimSpace(env.get("DISPATCH_FORCE_START_OWNER"))
	if owner != "" {
		if err := principal.CheckPersonLogin(owner); err != nil {
			return "", fmt.Errorf("DISPATCH_FORCE_START_OWNER must be one lowercase email, the identity Dispatch keys persons by")
		}
	}
	return owner, nil
}
