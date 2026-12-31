package catchup

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	natsURLsSetting        = "ENVOY_CATCHUP_NATS_URLS"
	tokenFileSetting       = "ENVOY_CATCHUP_NATS_TOKEN_FILE"
	healthPortSetting      = "ENVOY_CATCHUP_HEALTH_PORT"
	needsHeartbeatsSetting = "ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS"
	oldMailMemorySetting   = "ENVOY_CATCHUP_OLD_MAIL_GIB"

	markOwnersSetting = "ENVOY_MARK_OWNERS"

	defaultHealthPort = 8080
	defaultOldMailGiB = 4
	leastOldMailGiB   = 2
)

// Settings is every setting that the program reads.
func Settings() []serviceboot.Setting {
	return []serviceboot.Setting{
		{Name: natsURLsSetting, Type: "URL list", Default: "none", RuleText: "nonempty comma-separated NATS server URLs without a credential", Required: "always", Description: "the NATS servers that both logins dial"},
		{Name: tokenFileSetting, Type: "file", Default: "none", RuleText: "readable file holding a nonblank token", Required: "always", Description: "the service token that both logins present, read again at each sign-in"},
		{Name: markOwnersSetting, Type: "list", Default: "none", RuleText: "comma-separated owner tokens, each named once", Description: "the owners whose hosts mark each running session, as fan-out has them"},
		{Name: healthPortSetting, Type: "port", Default: strconv.Itoa(defaultHealthPort), RuleText: "decimal port from 1 to 65535", Description: "the port of /healthz, /readyz and /metrics"},
		{Name: needsHeartbeatsSetting, Type: "switch", Default: "off", RuleText: "on or off", Description: "whether a replica that has stored no presence in the last 55 seconds leaves the service's own record unwritten"},
		{Name: oldMailMemorySetting, Type: "number", Default: strconv.Itoa(defaultOldMailGiB), RuleText: "whole number of at least " + strconv.Itoa(leastOldMailGiB), Description: "GiB of memory for the copies of old mail that the replica which reads it holds at once"},
	}
}

// Values are the program's settings as ReadSettings took them.
type Values struct {
	NATSURLs              []string
	TokenFile             string
	HealthPort            uint16
	RecordNeedsHeartbeats bool
	MarkOwners            marks.Owners
	OldMailBytes          int
}

// ReadSettings takes the settings from environ, the process environment as os.Environ writes it. An
// error names the setting, and never prints a credential.
func ReadSettings(environ []string) (Values, error) {
	set := map[string]string{}
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		set[name] = value
	}
	values := Values{TokenFile: set[tokenFileSetting], HealthPort: defaultHealthPort, OldMailBytes: defaultOldMailGiB << 30}
	entries := strings.Split(set[natsURLsSetting], ",")
	urls, position, reason := natsurl.Check(entries)
	if reason != "" {
		return Values{}, fmt.Errorf("%s entry %d: %s", natsURLsSetting, position, reason)
	}
	for i, entry := range entries {
		if strings.Contains(entry, "@") {
			return Values{}, fmt.Errorf("%s entry %d: it holds a credential, with which the NATS client would sign both logins in; %s alone gives theirs", natsURLsSetting, i+1, tokenFileSetting)
		}
	}
	if len(urls) == 0 {
		return Values{}, fmt.Errorf("%s is required: name at least one NATS server", natsURLsSetting)
	}
	values.NATSURLs = urls
	if values.TokenFile == "" {
		return Values{}, fmt.Errorf("%s is required: name the file that holds the service token", tokenFileSetting)
	}
	if _, err := natscred.ServiceFile(values.TokenFile, tokenFileSetting).Read(); err != nil {
		return Values{}, err
	}
	if owners := set[markOwnersSetting]; owners != "" {
		var err error
		if values.MarkOwners, err = marks.ParseOwners(owners); err != nil {
			return Values{}, fmt.Errorf("invalid %s: %w", markOwnersSetting, err)
		}
	}
	if port, ok := set[healthPortSetting]; ok {
		var err error
		if values.HealthPort, err = serviceboot.ParsePort(healthPortSetting, port); err != nil {
			return Values{}, err
		}
	}
	if needs, ok := set[needsHeartbeatsSetting]; ok {
		if needs != "on" && needs != "off" {
			return Values{}, fmt.Errorf("invalid %s %q: want on or off", needsHeartbeatsSetting, needs)
		}
		values.RecordNeedsHeartbeats = needs == "on"
	}
	if memory, ok := set[oldMailMemorySetting]; ok {
		gib, err := strconv.ParseUint(memory, 10, 16)
		if err != nil || gib < leastOldMailGiB {
			return Values{}, fmt.Errorf("invalid %s %q: want a whole number of at least %d", oldMailMemorySetting, memory, leastOldMailGiB)
		}
		values.OldMailBytes = int(gib) << 30
	}
	return values, nil
}
