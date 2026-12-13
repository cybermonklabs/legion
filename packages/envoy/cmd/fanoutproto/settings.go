package main

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsurl"
)

// The settings of the program's table (settings), which readSettings alone reads.
const (
	// layoutSetting is the arm the program runs: scan, the partition-scanning arm, or router, the
	// read-once router arm.
	layoutSetting = "ENVOY_FANOUT_LAYOUT"
	// natsURLsSetting is the store account's NATS servers.
	natsURLsSetting = "ENVOY_FANOUT_NATS_URLS"
	// credentialsFileSetting names the file holding fan-out's storage identity's user nkey seed.
	credentialsFileSetting = "ENVOY_FANOUT_CREDENTIALS_FILE"
	// holderSetting is the replica's name, the holder of its records.
	holderSetting = "ENVOY_FANOUT_HOLDER"
	// partitionsSetting is the partition count.
	partitionsSetting = "ENVOY_FANOUT_PARTITIONS"
	// contextCapSetting is the most contexts one session holds at once, which each copy's
	// Envoy-Session-Contexts keeps.
	contextCapSetting = "ENVOY_FANOUT_CONTEXT_CAP"
	// projectsSetting is the authority writer's projects.
	projectsSetting = "ENVOY_FANOUT_PROJECTS"
	// cipherURLSetting is Cipher's base URL, and cipherTokenFileSetting names the file of the
	// projected token fan-out presents to it.
	cipherURLSetting       = "ENVOY_FANOUT_CIPHER_URL"
	cipherTokenFileSetting = "ENVOY_FANOUT_CIPHER_TOKEN_FILE"
	// agentInputAfterSetting is the agent-input cut, <source stream id>:<sequence>.
	agentInputAfterSetting = "ENVOY_FANOUT_AGENT_INPUT_AFTER"
	// mailboxesSoftLimitSetting and notificationsSoftLimitSetting are each stream's soft limit S.
	mailboxesSoftLimitSetting     = "ENVOY_FANOUT_MAILBOXES_SOFT_LIMIT"
	notificationsSoftLimitSetting = "ENVOY_FANOUT_NOTIFICATIONS_SOFT_LIMIT"
	// readingAgeSetting is τ, the oldest stream reading a write is admitted under.
	readingAgeSetting = "ENVOY_FANOUT_READING_AGE"
	// Each stream declares its own unreflected-byte allowance B_w.
	mailboxesWriterBytesSetting     = "ENVOY_FANOUT_MAILBOXES_WRITER_BYTES"
	notificationsWriterBytesSetting = "ENVOY_FANOUT_NOTIFICATIONS_WRITER_BYTES"
	// drainLimitSetting is how long a stop may take.
	drainLimitSetting = "ENVOY_FANOUT_DRAIN_LIMIT"
)

// The layouts the table names.
const (
	layoutScan   = "scan"
	layoutRouter = "router"
)

// The defaults and bounds of the table's rows.
const (
	defaultDrainLimit = 30 * time.Second
	minDrainLimit     = time.Second
	minReadingAge     = time.Nanosecond
)

// settings is the program's settings table: every setting it reads, each with its type, default,
// rule and when it is required. readSettings reads these names and no other.
func settings() []serviceboot.Setting {
	bytesRule := "positive whole number of bytes"
	return []serviceboot.Setting{
		{Name: layoutSetting, Type: "word", Default: "none", RuleText: layoutScan + " or " + layoutRouter, Required: "always", Description: "the fan-out arm the replica runs"},
		{Name: natsURLsSetting, Type: "URL list", Default: "none", RuleText: "nonempty comma-separated NATS server URLs", Required: "always", Description: "the NATS servers of the store account"},
		{Name: credentialsFileSetting, Type: "file", Default: "none", RuleText: "readable file holding a user nkey seed", Required: "always", Description: "fan-out's storage identity"},
		{Name: holderSetting, Type: "string", Default: "none", RuleText: "nonempty, no white space", Required: "always", Description: "the replica's name, the holder of its owner records"},
		{Name: partitionsSetting, Type: "integer", Default: "none", RuleText: "whole number, at least 1", Required: "always", Description: "the partition count"},
		{Name: contextCapSetting, Type: "integer", Default: "none", RuleText: fmt.Sprintf("whole number from 1 to %d", native.SessionContextsMaxIDs), Required: "always", Description: "the most contexts one session holds at once"},
		{Name: projectsSetting, Type: "list", Default: "none", RuleText: "nonempty comma-separated project keys, each once", Required: "always", Description: "the projects partition 0's authority writer reads"},
		{Name: cipherURLSetting, Type: "URL", Default: "none", RuleText: "http or https URL with a host", Required: "always", Description: "Cipher's base URL, which the authority writer reads"},
		{Name: cipherTokenFileSetting, Type: "file", Default: "none", RuleText: "readable file", Required: "always", Description: "the projected token the authority writer presents to Cipher"},
		{Name: agentInputAfterSetting, Type: "position", Default: "unset, no agent-input source is routed", RuleText: "<source stream id>:<sequence>", Description: "the agent-input cut, above which the daemon's agent-input family is routed"},
		{Name: mailboxesSoftLimitSetting, Type: "bytes", Default: "none", RuleText: bytesRule, Required: "always", Description: "S of ENVOY_MAILBOXES"},
		{Name: notificationsSoftLimitSetting, Type: "bytes", Default: "none", RuleText: bytesRule, Required: "always", Description: "S of ENVOY_NOTIFICATIONS"},
		{Name: readingAgeSetting, Type: "duration", Default: "none", RuleText: "Go duration such as 2s, above 0", Required: "always", Description: "τ, the oldest stream reading a write is admitted under"},
		{Name: mailboxesWriterBytesSetting, Type: "bytes", Default: "none", RuleText: bytesRule, Required: "always", Description: "B_w of each partition owner's ENVOY_MAILBOXES writer"},
		{Name: notificationsWriterBytesSetting, Type: "bytes", Default: "none", RuleText: bytesRule, Required: "always", Description: "B_w of each ENVOY_NOTIFICATIONS writer"},
		{Name: drainLimitSetting, Type: "duration", Default: defaultDrainLimit.String(), RuleText: fmt.Sprintf("Go duration such as 30s, at least %s", minDrainLimit), Description: "how long a stop may take"},
	}
}

// values are the program's settings as readSettings took them.
type values struct {
	layout                                         string
	natsURLs                                       []string
	credentialsFile                                string
	holder                                         string
	partitions                                     uint32
	contextCap                                     int
	projects                                       []string
	cipherURL, cipherTokenFile                     string
	agentInputAfter                                *protocol.Position
	mailboxesSoftLimit, notificationsSoftLimit     uint64
	readingAge                                     time.Duration
	mailboxesWriterBytes, notificationsWriterBytes uint64
	drainLimit                                     time.Duration
}

// readSettings takes the program's settings from environ, the process environment as os.Environ
// writes it, reading the names settings lists and no other: a later entry of a name wins over an
// earlier one. A value that does not meet its row's rule, and a required row left unset, is an
// error naming the setting, never a fall back to a default. No error carries a credential.
func readSettings(environ []string) (values, error) {
	listed := map[string]bool{}
	for _, row := range settings() {
		listed[row.Name] = true
	}
	set := map[string]string{}
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if ok && listed[name] {
			set[name] = value
		}
	}
	required := func(name, what string) (string, error) {
		raw, ok := set[name]
		if !ok || strings.TrimSpace(raw) == "" {
			return "", fmt.Errorf("%s is required: %s", name, what)
		}
		return raw, nil
	}
	v := values{drainLimit: defaultDrainLimit}
	var err error
	if v.layout, err = required(layoutSetting, "the arm to run, "+layoutScan+" or "+layoutRouter); err != nil {
		return values{}, err
	}
	switch v.layout {
	case layoutScan, layoutRouter:
	default:
		return values{}, fmt.Errorf("invalid %s %q: want %s or %s", layoutSetting, v.layout, layoutScan, layoutRouter)
	}
	if v.natsURLs, err = readNATSURLs(set); err != nil {
		return values{}, err
	}
	if v.credentialsFile, err = required(credentialsFileSetting, "name the file holding fan-out's user nkey seed"); err != nil {
		return values{}, err
	}
	if err := checkSeedFile(v.credentialsFile); err != nil {
		return values{}, err
	}
	if v.holder, err = required(holderSetting, "the replica's name"); err != nil {
		return values{}, err
	}
	if strings.ContainsFunc(v.holder, unicode.IsSpace) {
		return values{}, fmt.Errorf("invalid %s %q: want a name with no white space", holderSetting, v.holder)
	}
	raw, err := required(partitionsSetting, "the partition count, at least 1")
	if err != nil {
		return values{}, err
	}
	partitions, err := readWhole(raw)
	if err != nil || partitions < 1 || partitions > 1<<32-1 {
		return values{}, fmt.Errorf("invalid %s %q: want a whole number of at least 1", partitionsSetting, raw)
	}
	v.partitions = uint32(partitions)
	if raw, err = required(contextCapSetting, fmt.Sprintf("the context cap, from 1 to %d", native.SessionContextsMaxIDs)); err != nil {
		return values{}, err
	}
	if v.contextCap, err = readWhole(raw); err != nil || v.contextCap < 1 || v.contextCap > native.SessionContextsMaxIDs {
		return values{}, fmt.Errorf("invalid %s %q: want a whole number from 1 to %d", contextCapSetting, raw, native.SessionContextsMaxIDs)
	}
	if v.projects, err = readProjects(set); err != nil {
		return values{}, err
	}
	if v.cipherURL, err = required(cipherURLSetting, "Cipher's base URL"); err != nil {
		return values{}, err
	}
	if parsed, err := url.Parse(v.cipherURL); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return values{}, fmt.Errorf("invalid %s: want an http or https URL with a host", cipherURLSetting)
	}
	if v.cipherTokenFile, err = required(cipherTokenFileSetting, "name the file of the projected token fan-out presents to Cipher"); err != nil {
		return values{}, err
	}
	if _, err := os.Stat(v.cipherTokenFile); err != nil {
		return values{}, fmt.Errorf("%s names a file that cannot be read", cipherTokenFileSetting)
	}
	if raw, ok := set[agentInputAfterSetting]; ok {
		if v.agentInputAfter, err = readPosition(raw); err != nil {
			return values{}, err
		}
	}
	for _, b := range []struct {
		name, what string
		into       *uint64
	}{
		{mailboxesSoftLimitSetting, "S of ENVOY_MAILBOXES in bytes", &v.mailboxesSoftLimit},
		{notificationsSoftLimitSetting, "S of ENVOY_NOTIFICATIONS in bytes", &v.notificationsSoftLimit},
		{mailboxesWriterBytesSetting, "B_w of ENVOY_MAILBOXES in bytes", &v.mailboxesWriterBytes},
		{notificationsWriterBytesSetting, "B_w of ENVOY_NOTIFICATIONS in bytes", &v.notificationsWriterBytes},
	} {
		raw, err := required(b.name, b.what)
		if err != nil {
			return values{}, err
		}
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || n == 0 || strings.ContainsFunc(raw, func(r rune) bool { return r < '0' || r > '9' }) {
			return values{}, fmt.Errorf("invalid %s %q: want a positive whole number of bytes", b.name, raw)
		}
		*b.into = n
	}
	if raw, err = required(readingAgeSetting, "τ, a Go duration above 0"); err != nil {
		return values{}, err
	}
	if v.readingAge, err = serviceboot.ParseDuration(readingAgeSetting, raw, minReadingAge); err != nil {
		return values{}, err
	}
	if raw, ok := set[drainLimitSetting]; ok {
		if v.drainLimit, err = serviceboot.ParseDuration(drainLimitSetting, raw, minDrainLimit); err != nil {
			return values{}, err
		}
	}
	return v, nil
}

// readNATSURLs reads natsURLsSetting from set: required, and each server URL one nats.go reads as
// written (natsurl.Check) with a NATS scheme, a host and, where it names one, a port from 1 to
// 65535 (serviceboot.ParsePort). A refusal names a URL by its position alone, since a URL can
// carry a credential.
func readNATSURLs(set map[string]string) ([]string, error) {
	raw := set[natsURLsSetting]
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("%s is required: the store account's NATS servers, comma-separated", natsURLsSetting)
	}
	urls, position, reason := natsurl.Check(strings.Split(raw, ","))
	if reason != "" {
		return nil, fmt.Errorf("%s entry %d: %s", natsURLsSetting, position, reason)
	}
	if len(urls) == 0 {
		return nil, fmt.Errorf("%s must name at least one server", natsURLsSetting)
	}
	for i, server := range urls {
		if !strings.Contains(server, "://") {
			server = "nats://" + server
		}
		parsed, err := url.Parse(server)
		if err != nil || parsed.Hostname() == "" {
			return nil, fmt.Errorf("%s entry %d is not a server URL", natsURLsSetting, i+1)
		}
		switch parsed.Scheme {
		case "nats", "tls", "ws", "wss":
		default:
			return nil, fmt.Errorf("%s entry %d has no NATS scheme (nats, tls, ws or wss)", natsURLsSetting, i+1)
		}
		if port := parsed.Port(); port != "" {
			if _, err := serviceboot.ParsePort(natsURLsSetting, port); err != nil {
				return nil, fmt.Errorf("%s entry %d has a port outside 1 to 65535", natsURLsSetting, i+1)
			}
		}
	}
	return urls, nil
}

// checkSeedFile refuses path unless it names a readable file holding a user nkey seed. A file that
// cannot be read is named by the setting alone, never by its path, which can be where a person
// pasted the seed itself.
func checkSeedFile(path string) error {
	contents, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%s names a file that cannot be read", credentialsFileSetting)
	}
	defer clear(contents)
	key, err := nkeys.FromSeed(bytes.TrimSpace(contents))
	if err != nil {
		return fmt.Errorf("%s names a file that holds no nkey seed", credentialsFileSetting)
	}
	defer key.Wipe()
	if public, err := key.PublicKey(); err != nil || !nkeys.IsValidPublicUserKey(public) {
		return fmt.Errorf("%s names a file whose nkey seed is not a user's", credentialsFileSetting)
	}
	return nil
}

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// readProjects reads projectsSetting from set: required, each a project key, each once.
func readProjects(set map[string]string) ([]string, error) {
	raw := set[projectsSetting]
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("%s is required: the projects the authority writer reads, comma-separated", projectsSetting)
	}
	var projects []string
	for i, project := range strings.Split(raw, ",") {
		project = strings.TrimSpace(project)
		if !projectKey.MatchString(project) {
			return nil, fmt.Errorf("invalid %s entry %d %q: want a project key", projectsSetting, i+1, project)
		}
		if slices.Contains(projects, project) {
			return nil, fmt.Errorf("invalid %s: %s is named twice", projectsSetting, project)
		}
		projects = append(projects, project)
	}
	return projects, nil
}

// readPosition reads raw, the value of agentInputAfterSetting, as <source stream id>:<sequence>.
func readPosition(raw string) (*protocol.Position, error) {
	stream, seq, ok := strings.Cut(raw, ":")
	n, valid := native.ParseSequence(seq)
	if !ok || !native.ValidStreamID(stream) || !valid {
		return nil, fmt.Errorf("invalid %s %q: want <source stream id>:<sequence>", agentInputAfterSetting, raw)
	}
	return &protocol.Position{StreamID: stream, Seq: n}, nil
}

// errNotWhole is readWhole's refusal of text that is not decimal digits alone.
var errNotWhole = errors.New("not a whole number")

// readWhole reads raw as decimal digits alone, with no sign, space or other character.
func readWhole(raw string) (int, error) {
	if raw == "" || strings.IndexFunc(raw, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return 0, errNotWhole
	}
	return strconv.Atoi(raw)
}
