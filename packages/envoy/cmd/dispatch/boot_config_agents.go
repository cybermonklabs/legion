package main

import (
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/podview"
)

type agentsBootConfig struct {
	PodView podview.Config
}

func collectBootAgentsFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.PodView = podViewConfig(env, problems)
	return boot
}

var podViewSettings = map[string]string{
	"Project":        podViewProjectSetting,
	"Locations":      podViewLocationsSetting,
	"Evictions":      podViewEvictionsSetting,
	"OOMKills":       podViewOOMKillsSetting,
	"DiskVolume":     podViewDiskVolumeSetting,
	"GuestDiskUsed":  podViewGuestDiskUsedSetting,
	"GuestDiskTotal": podViewGuestDiskTotalSetting,
	"SpendTable":     podViewSpendTableSetting,
	"CallsTable":     podViewCallsTableSetting,
}

func podViewConfig(env settingValues, problems *settingProblems) podview.Config {
	config := podview.Config{
		Project:        strings.TrimSpace(env.get(podViewProjectSetting)),
		OOMKills:       strings.TrimSpace(env.get(podViewOOMKillsSetting)),
		DiskVolume:     strings.TrimSpace(env.get(podViewDiskVolumeSetting)),
		GuestDiskUsed:  strings.TrimSpace(env.get(podViewGuestDiskUsedSetting)),
		GuestDiskTotal: strings.TrimSpace(env.get(podViewGuestDiskTotalSetting)),
		SpendTable:     strings.TrimSpace(env.get(podViewSpendTableSetting)),
		CallsTable:     strings.TrimSpace(env.get(podViewCallsTableSetting)),
	}
	for name := range strings.SplitSeq(env.get(podViewEvictionsSetting), ",") {
		if name = strings.TrimSpace(name); name != "" {
			config.Evictions = append(config.Evictions, name)
		}
	}
	for entry := range strings.SplitSeq(env.get(podViewLocationsSetting), ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			cluster, namespace, _ := strings.Cut(entry, "/")
			config.Locations = append(config.Locations, podview.Location{Cluster: cluster, Namespace: namespace})
		}
	}
	refusals := config.Refusals()
	for _, refusal := range refusals {
		name := podViewSettings[refusal.Field]
		problems.invalid(name, fmt.Errorf("%s: %w", name, refusal.Err))
	}
	if len(refusals) > 0 {
		return podview.Config{}
	}
	return config
}
