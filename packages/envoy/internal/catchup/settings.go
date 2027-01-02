package catchup

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	natsURLsSetting        = "ENVOY_CATCHUP_NATS_URLS"
	nativeNATSURLsSetting  = "ENVOY_CATCHUP_NATIVE_NATS_URLS"
	tokenFileSetting       = "ENVOY_CATCHUP_NATS_TOKEN_FILE"
	healthPortSetting      = "ENVOY_CATCHUP_HEALTH_PORT"
	needsHeartbeatsSetting = "ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS"
	oldMailMemorySetting   = "ENVOY_CATCHUP_OLD_MAIL_GIB"
	programRecordsSetting  = "ENVOY_CATCHUP_PROGRAM_RECORDS_FILE"

	renamesSetting     = "ENVOY_GITHUB_REPOSITORY_RENAMES"
	sourceCheckSetting = "ENVOY_CATCHUP_SOURCE_CHECK"

	defaultHealthPort = 8080
	leastOldMailGiB   = 2
)

// Settings is every setting that the program reads.
func Settings() []serviceboot.Setting {
	return []serviceboot.Setting{
		{Name: natsURLsSetting, Type: "URL list", Default: "none", RuleText: "nonempty comma-separated NATS server URLs without a credential", Required: "always", Description: "the NATS servers that hold the log, the presences, the private projects and the moves, and every other store too where " + nativeNATSURLsSetting + " is empty"},
		{Name: nativeNATSURLsSetting, Type: "URL list", Default: "empty", RuleText: "comma-separated NATS server URLs without a credential, or empty", Description: "the NATS servers that hold the mailboxes, the session records and fan-out's rows, and to which the sessions send their heartbeats and calls"},
		{Name: tokenFileSetting, Type: "file", Default: "none", RuleText: "readable file holding a nonblank token", Required: "always", Description: "the service token that each login presents, read again at each sign-in"},
		{Name: programRecordsSetting, Type: "file", Default: "none", RuleText: "readable file of program records", Required: "always", Description: "the topics that each program may follow, read again every 5 seconds, and the same file as the login's BROKER_NATS_PROGRAM_RECORDS_FILE"},
		{Name: renamesSetting, Type: "list", Default: "none", RuleText: "comma-separated `<former owner>/<name>=<current owner>/<name>`", Description: "the former names of GitHub's repositories, as the listeners have them"},
		{Name: sourceCheckSetting, Type: "boolean", Default: "false", RuleText: "true or false", Description: "leaves stored messages out whose stated source may not stand on their subject"},
		{Name: healthPortSetting, Type: "port", Default: strconv.Itoa(defaultHealthPort), RuleText: "decimal port from 1 to 65535", Description: "the port of /healthz, /readyz and /metrics"},
		{Name: needsHeartbeatsSetting, Type: "switch", Default: "off", RuleText: "on or off", Description: "whether a replica that has stored no presence in the last 55 seconds leaves the service's own record unwritten"},
		{Name: oldMailMemorySetting, Type: "number", Default: "none", RuleText: "whole number of at least " + strconv.Itoa(leastOldMailGiB), Description: "GiB of memory for the copies of old mail that the replica which reads it holds at once; without it this replica reads none"},
	}
}

// Values are the program's settings as ReadSettings took them.
type Values struct {
	NATSURLs              []string
	NativeNATSURLs        []string
	TokenFile             string
	HealthPort            uint16
	RecordNeedsHeartbeats bool
	// OldMailBytes is 0 where the replica reads no old mail.
	OldMailBytes int
	// RepositoryRenames are the former names of GitHub's repositories, under which references to CI events can lie.
	RepositoryRenames ghrename.Renames
	// SourceCheck leaves a stored message out whose stated source may not stand on the subject under which it was first
	// stored.
	SourceCheck        bool
	ProgramRecordsFile string
}

// ReadSettings takes the settings from environ, the process environment as os.Environ writes it. An
// error names the setting, and never prints a credential.
func ReadSettings(environ []string) (Values, error) {
	set := map[string]string{}
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		set[name] = value
	}
	values := Values{TokenFile: set[tokenFileSetting], HealthPort: defaultHealthPort, ProgramRecordsFile: set[programRecordsSetting]}
	var err error
	if values.NATSURLs, err = natsServers(natsURLsSetting, set[natsURLsSetting]); err != nil {
		return Values{}, err
	}
	if len(values.NATSURLs) == 0 {
		return Values{}, fmt.Errorf("%s is required: name at least one NATS server", natsURLsSetting)
	}
	if values.NativeNATSURLs, err = natsServers(nativeNATSURLsSetting, set[nativeNATSURLsSetting]); err != nil {
		return Values{}, err
	}
	if values.TokenFile == "" {
		return Values{}, fmt.Errorf("%s is required: name the file that holds the service token", tokenFileSetting)
	}
	if _, err := natscred.ServiceFile(values.TokenFile, tokenFileSetting).Read(); err != nil {
		return Values{}, err
	}
	if values.RepositoryRenames, err = ghrename.Parse(set[renamesSetting]); err != nil {
		return Values{}, fmt.Errorf("invalid %s: %w", renamesSetting, err)
	}
	switch check := set[sourceCheckSetting]; check {
	case "", "false":
	case "true":
		values.SourceCheck = true
	default:
		return Values{}, fmt.Errorf("invalid %s %q: want true, false, or unset", sourceCheckSetting, check)
	}
	if port, ok := set[healthPortSetting]; ok {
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
	if values.ProgramRecordsFile == "" {
		return Values{}, fmt.Errorf("%s is required: name the file of program records that the login has too", programRecordsSetting)
	}
	return values, nil
}

func natsServers(setting, value string) ([]string, error) {
	entries := strings.Split(value, ",")
	urls, position, reason := natsurl.Check(entries)
	if reason != "" {
		return nil, fmt.Errorf("%s entry %d: %s", setting, position, reason)
	}
	for i, entry := range entries {
		if strings.Contains(entry, "@") {
			return nil, fmt.Errorf("%s entry %d: it holds a credential, with which the NATS client would sign every login in; %s alone gives theirs", setting, i+1, tokenFileSetting)
		}
	}
	return urls, nil
}
