package main

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	hubSetting         = "ENVOY_FLOOR_CENSUS_HUB"
	serversSetting     = "ENVOY_FLOOR_CENSUS_SERVERS"
	readersSetting     = "ENVOY_FLOOR_CENSUS_READERS"
	intervalSetting    = "ENVOY_FLOOR_CENSUS_INTERVAL"
	metricsAddrSetting = "ENVOY_FLOOR_CENSUS_METRICS_ADDR"
	readerAddrSetting  = "ENVOY_FLOOR_CENSUS_READER_ADDR"
)

const defaultInterval = 5 * time.Minute

type hubServer struct {
	name, url string
}

type settings struct {
	hub               string
	servers           []hubServer
	throughReaders    bool
	interval          time.Duration
	addr, addrSetting string
}

func (s settings) isReader() bool { return s.addrSetting == readerAddrSetting }

func loadSettings(getenv func(string) string) (settings, error) {
	value := func(name string) string { return strings.TrimSpace(getenv(name)) }
	metricsAddr, readerAddr := value(metricsAddrSetting), value(readerAddrSetting)
	if metricsAddr != "" && readerAddr != "" {
		return settings{}, errors.New(metricsAddrSetting + " and " + readerAddrSetting + " are both set: one process is a hub's census or one server's reader")
	}
	if readerAddr != "" {
		if value(readersSetting) != "" {
			return settings{}, errors.New(readersSetting + " is set beside " + readerAddrSetting + ": a reader reads its own pod's server, and no other reader")
		}
		servers, err := hubServers(serversSetting, value(serversSetting))
		if err != nil {
			return settings{}, err
		}
		if len(servers) > 1 {
			return settings{}, fmt.Errorf("%s names %d servers beside %s, and a reader reads the one server of its own pod", serversSetting, len(servers), readerAddrSetting)
		}
		return settings{servers: servers, addr: readerAddr, addrSetting: readerAddrSetting}, nil
	}
	source, throughReaders := serversSetting, value(readersSetting) != ""
	if throughReaders {
		if value(serversSetting) != "" {
			return settings{}, errors.New(serversSetting + " and " + readersSetting + " are both set: a hub's servers are read directly or through their readers")
		}
		source = readersSetting
	}
	servers, err := hubServers(source, value(source))
	if err != nil {
		return settings{}, err
	}
	hub, err := hubLabel(value(hubSetting))
	if err != nil {
		return settings{}, err
	}
	interval, err := censusInterval(value(intervalSetting))
	if err != nil {
		return settings{}, err
	}
	if metricsAddr == "" {
		return settings{}, errors.New(metricsAddrSetting + " is required: the address that /metrics and /healthz are served on")
	}
	return settings{hub: hub, servers: servers, throughReaders: throughReaders, interval: interval, addr: metricsAddr, addrSetting: metricsAddrSetting}, nil
}

func hubLabel(raw string) (string, error) {
	if raw == "" {
		return "", errors.New(hubSetting + " is required: the hub's host and port, as Dispatch's floor probe labels it")
	}
	parsed, err := url.Parse("nats://" + raw)
	if err != nil || parsed.Host != raw || strings.Contains(raw, ",") {
		return "", errors.New(hubSetting + " is not one host and port with no scheme, credential or path")
	}
	return raw, nil
}

func hubServers(setting, raw string) ([]hubServer, error) {
	if raw == "" {
		return nil, errors.New(setting + " is required: the monitoring URL of each of the hub's servers, comma separated")
	}
	entries := strings.Split(raw, ",")
	servers := make([]hubServer, 0, len(entries))
	for i, entry := range entries {
		parsed, err := url.Parse(strings.TrimSpace(entry))
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil ||
			strings.Trim(parsed.Path, "/") != "" || parsed.RawQuery != "" || parsed.ForceQuery || strings.Contains(entry, "#") {
			return nil, fmt.Errorf("server %d of %s is no http or https URL with no credential, path, query or fragment", i+1, setting)
		}
		if slices.ContainsFunc(servers, func(earlier hubServer) bool { return earlier.name == parsed.Host }) {
			return nil, fmt.Errorf("%s names %s twice", setting, parsed.Host)
		}
		servers = append(servers, hubServer{name: parsed.Host, url: parsed.Scheme + "://" + parsed.Host})
	}
	return servers, nil
}

func censusInterval(raw string) (time.Duration, error) {
	if raw == "" {
		return defaultInterval, nil
	}
	interval, err := time.ParseDuration(raw)
	if err != nil || interval <= 0 {
		return 0, fmt.Errorf("%s=%q is no positive duration", intervalSetting, raw)
	}
	return interval, nil
}
