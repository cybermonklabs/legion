// Package heldinputs declares and validates nonsecret maintenance deployment inputs.
package heldinputs

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Operation identifies a complete maintenance command, not an arbitrary executable.
type Operation string

// Operations are the fixed maintenance command families.
const (
	StreamsUpdate      Operation = "streams update"
	StreamsUpdateLanes Operation = "streams update --lanes"
	StreamsLower       Operation = "streams lower"
	StreamsSessionAge  Operation = "streams session-age"
	HoldRecover        Operation = "hold recover"
	HoldKeygen         Operation = "hold keygen"
	HoldBootstrap      Operation = "hold restore --bootstrap"
	BucketsRestore     Operation = "buckets restore"
	BucketsRecreate    Operation = "buckets recreate"
	StorePurgePlanted  Operation = "store purge-planted"
	StoreDeleteCapture Operation = "store delete-capture"
)

// ValueType distinguishes scalars from JSON string arrays.
type ValueType string

// Scalar and Repeated describe the report's wire encoding.
const (
	Scalar   ValueType = "scalar"
	Repeated ValueType = "repeated"
)

// Key is one entry in the public report declaration.
type Key struct {
	Name           string      `json:"name"`
	Type           ValueType   `json:"type"`
	AlwaysRequired bool        `json:"alwaysRequired"`
	RequiredFor    []Operation `json:"requiredFor"`
	UsedBy         []Operation `json:"usedBy"`
	Unset          string      `json:"unset"`
	Validation     string      `json:"validation"`
}

type declaration struct {
	Key
	validate func(string) bool
}

var holding = []Operation{StreamsUpdate, StreamsUpdateLanes, StreamsLower, StreamsSessionAge, BucketsRestore, BucketsRecreate, StorePurgePlanted, StoreDeleteCapture}
var changing = []Operation{StreamsUpdate, StreamsUpdateLanes, StreamsLower, StreamsSessionAge}

var declarations = []declaration{
	{Key{"schema-version", Scalar, true, nil, nil, "refuse", "literal 1"}, func(v string) bool { return v == "1" }},
	{Key{"stack", Scalar, true, nil, nil, "refuse", "staging or prod"}, validStack},
	{Key{"source-commit", Scalar, true, nil, nil, "refuse", "lower-case 40-hex applied commit"}, validCommit},
	{Key{"topology-release", Scalar, true, nil, nil, "refuse", "numeric major.minor.patch"}, validRelease},
	{Key{"deploy-id", Scalar, true, nil, nil, "refuse", "run:attempt"}, func(v string) bool { return deployID.MatchString(v) }},
	{Key{"step", Scalar, true, nil, nil, "refuse", "step name or none"}, validName},
	{Key{"nats-config-digest", Scalar, false, nil, nil, "omit", "lower-case 64-hex SHA-256"}, validDigest},
	{Key{"lanes-applied", Scalar, false, nil, []Operation{StreamsUpdate, StreamsUpdateLanes}, "no lane applied", "comma-joined brokerwake,notice,list names"}, validLanes},
	{Key{"auth-observations", Scalar, false, nil, changing, "unknown evidence", "strict auth-observations schema 1"}, func(v string) bool { _, err := ParseAuthObservations([]byte(v)); return err == nil }},
	{Key{"lanes", Scalar, false, []Operation{StreamsUpdateLanes}, []Operation{StreamsUpdate, StreamsUpdateLanes}, "no committed lane", "comma-joined brokerwake,notice,list names"}, validLanes},
	{Key{"session-max-age", Scalar, false, []Operation{StreamsSessionAge}, changing, "omit; preserve absence", "positive duration; omit when unset"}, validDesiredSessionAge},
	{Key{"notifications-allow-msg-ttl", Scalar, false, nil, []Operation{StreamsUpdate, StreamsUpdateLanes}, "off", "on or empty"}, validBool},
	{Key{"auth-floor", Scalar, false, nil, holding, "omit", "lower-case 40-hex commit"}, validCommit},
	{Key{"paused-consumer-floor", Scalar, false, nil, changing, "omit", "lower-case 40-hex commit"}, validCommit},
	{Key{"auth-deployment", Scalar, false, nil, changing, "omit", "namespace/name"}, validObjectName},
	{Key{"role-service-grace-ceiling", Scalar, false, nil, holding, "required when named scale exists", "positive whole-second Go duration"}, validGrace},
	{Key{"ENVOY_NATIVE_SENDS", Scalar, false, []Operation{StreamsUpdateLanes}, []Operation{StreamsUpdate, StreamsUpdateLanes}, "omit", "namespace/name"}, validObjectName},
	{Key{"ENVOY_AUTH_SERVICES", Scalar, false, nil, changing, "omit", "unique comma-joined names"}, validNames},
	{Key{"denied-families-source", Scalar, false, nil, changing, "log for offline restore/rebuild only", "log or entries"}, func(v string) bool { return v == "log" || v == "entries" }},
	{Key{"ENVOY_MARKS_ON_OBJECT", Scalar, false, []Operation{StorePurgePlanted}, []Operation{StorePurgePlanted}, "omit", "gs://bucket/object, separate from generation bucket"}, validGSObject},
	{Key{"daemon-consumer", Repeated, true, nil, changing, "refuse", "unique name=filter[,filter...] strings"}, validConsumers},
	{Key{"daemon-consumer-live", Repeated, true, nil, changing, "refuse", "unique consumer names"}, validConsumerNames},
	{Key{"backup-bucket", Scalar, false, []Operation{BucketsRestore}, []Operation{BucketsRestore}, "omit", "staging-only bare bucket name"}, validBucket},
	{Key{"hub-services", Repeated, true, holding, holding, "refuse, including empty array", "unique Kubernetes Service names, no URL or namespace"}, validServices},
}

var (
	namePattern    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	commitPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestPattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	releasePattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	deployID       = regexp.MustCompile(`^[^\s:]+:[1-9][0-9]*$`)
)

// ReportKeys returns a detached declaration for producers and the maintenance CLI.
func ReportKeys() []Key {
	keys := make([]Key, len(declarations))
	for i, d := range declarations {
		keys[i] = d.Key
		keys[i].RequiredFor = slices.Clone(d.RequiredFor)
		keys[i].UsedBy = slices.Clone(d.UsedBy)
	}
	return keys
}

// Report retains one atomic data replacement and exposes only declared executable inputs.
type Report struct {
	data    map[string]string
	ignored []string
}

// ParseReport validates every declared value, including values unused by the selected operation.
func ParseReport(data map[string]string) (*Report, error) {
	known := make(map[string]bool, len(declarations))
	for _, d := range declarations {
		known[d.Name] = true
		value, present := data[d.Name]
		if !present {
			if d.AlwaysRequired {
				return nil, fmt.Errorf("missing report key %s", d.Name)
			}
			continue
		}
		if strings.ContainsAny(value, "\r\n") || !d.validate(value) {
			return nil, fmt.Errorf("malformed report key %s", d.Name)
		}
	}
	if data["stack"] == "prod" {
		if _, present := data["backup-bucket"]; present {
			return nil, errors.New("backup-bucket is staging-only")
		}
	}
	r := &Report{data: maps.Clone(data)}
	for name := range data {
		if !known[name] {
			r.ignored = append(r.ignored, name)
		}
	}
	slices.Sort(r.ignored)
	return r, nil
}

// Value returns the original declared scalar or JSON text and its original presence.
func (r *Report) Value(name string) (string, bool) {
	if r == nil || !slices.ContainsFunc(declarations, func(d declaration) bool { return d.Name == name }) {
		return "", false
	}
	value, present := r.data[name]
	return value, present
}

// IgnoredKeys returns metadata names, never metadata values.
func (r *Report) IgnoredKeys() []string { return slices.Clone(r.ignored) }

// CheckTarget binds a new claim to its expected stack and maintenance release.
func (r *Report) CheckTarget(stack, release string) error {
	if !validStack(stack) || r.data["stack"] != stack {
		return errors.New("deploy report stack does not match the selected stack")
	}
	command, ok := releaseParts(release)
	if !ok {
		return errors.New("invalid maintenance release")
	}
	applied, _ := releaseParts(r.data["topology-release"])
	if slices.Compare(applied, command) > 0 {
		return errors.New("topology release is newer than the maintenance release")
	}
	return nil
}

// OperationInputs contains only values declared for one operation.
type OperationInputs struct {
	Operation     Operation
	Values        map[string]string
	Listed        []string
	SessionMaxAge string
}

// Project refuses missing operation inputs and excludes unrelated report keys.
func (r *Report) Project(op Operation) (OperationInputs, error) {
	if !slices.Contains(holding, op) {
		return OperationInputs{}, errors.New("operation does not consume a fresh deploy report")
	}
	out := OperationInputs{Operation: op, Values: map[string]string{}}
	for _, d := range declarations {
		value, present := r.data[d.Name]
		if slices.Contains(d.RequiredFor, op) && !present {
			return OperationInputs{}, fmt.Errorf("operation requires report key %s", d.Name)
		}
		if present && slices.Contains(d.UsedBy, op) {
			out.Values[d.Name] = value
		}
	}
	_ = json.Unmarshal([]byte(r.data["hub-services"]), &out.Listed)
	out.SessionMaxAge = out.Values["session-max-age"]
	return out, nil
}

// RequireRoleServiceGrace applies only after the caller proves the named scale exists.
func (r *Report) RequireRoleServiceGrace() (time.Duration, error) {
	value, ok := r.Value("role-service-grace-ceiling")
	if !ok {
		return 0, errors.New("role-service scale exists without role-service-grace-ceiling")
	}
	return time.ParseDuration(value)
}

// CheckMarksBucket refuses a marker in the role-generation bucket before an object read.
func (r *Report) CheckMarksBucket(generationObject string) error {
	marker, ok := r.Value("ENVOY_MARKS_ON_OBJECT")
	if !ok {
		return errors.New("missing ENVOY_MARKS_ON_OBJECT")
	}
	if !validGSObject(generationObject) {
		return errors.New("invalid generation object")
	}
	a, _ := url.Parse(marker)
	b, _ := url.Parse(generationObject)
	if a.Host == b.Host {
		return errors.New("marks object and generation object share a bucket")
	}
	return nil
}

func validStack(v string) bool   { return v == "staging" || v == "prod" }
func validName(v string) bool    { return len(v) > 0 && len(v) <= 63 && namePattern.MatchString(v) }
func validCommit(v string) bool  { return commitPattern.MatchString(v) }
func validDigest(v string) bool  { return digestPattern.MatchString(v) }
func validRelease(v string) bool { _, ok := releaseParts(v); return ok }
func releaseParts(v string) ([]uint64, bool) {
	if !releasePattern.MatchString(v) {
		return nil, false
	}
	out := make([]uint64, 3)
	for i, part := range strings.Split(v, ".") {
		n, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}
func validBool(v string) bool { return v == "" || v == "on" }
func validSessionAge(v string) bool {
	if strings.TrimSpace(v) == "" {
		return true
	}
	d, err := time.ParseDuration(strings.TrimSpace(v))
	return err == nil && d > 0
}
func validDesiredSessionAge(v string) bool {
	return strings.TrimSpace(v) != "" && validSessionAge(v)
}
func validLanes(v string) bool {
	if v == "" {
		return true
	}
	for _, name := range strings.Split(v, ",") {
		if name != "brokerwake" && name != "notice" && name != "list" {
			return false
		}
	}
	return true
}
func validGrace(v string) bool {
	d, err := time.ParseDuration(v)
	return err == nil && d > 0 && d%time.Second == 0
}
func validObjectName(v string) bool {
	parts := strings.Split(v, "/")
	return len(parts) == 2 && validName(parts[0]) && validDNS(parts[1])
}
func validDNS(v string) bool {
	if len(v) > 253 {
		return false
	}
	for _, p := range strings.Split(v, ".") {
		if !validName(p) {
			return false
		}
	}
	return true
}
func validNames(v string) bool  { return uniqueStrings(strings.Split(v, ","), validName) }
func validBucket(v string) bool { return len(v) >= 3 && validDNS(v) && !strings.Contains(v, ":") }
func validGSObject(v string) bool {
	u, err := url.Parse(v)
	return err == nil && u.Scheme == "gs" && validBucket(u.Host) && len(u.Path) > 1 && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}
func validConsumer(v string) bool { return v != "" && !strings.ContainsAny(v, " .* >/\\\t\n\r") }
func validFilter(v string) bool {
	parts := strings.Split(v, ".")
	for i, p := range parts {
		if p == "" || strings.ContainsAny(p, " \t\r\n") || strings.ContainsAny(p, "*>") && p != "*" && !(p == ">" && i == len(parts)-1) {
			return false
		}
		if p == ">" && i != len(parts)-1 {
			return false
		}
	}
	return true
}
func uniqueStrings(values []string, validate func(string) bool) bool {
	seen := map[string]bool{}
	for _, v := range values {
		if seen[v] || !validate(v) {
			return false
		}
		seen[v] = true
	}
	return true
}
func arrayStrings(v string, validate func(string) bool, nonempty bool) bool {
	var values []string
	if err := strictJSON([]byte(v), &values); err != nil || values == nil || nonempty && len(values) == 0 {
		return false
	}
	return uniqueStrings(values, validate)
}
func validServices(v string) bool      { return arrayStrings(v, validName, true) }
func validConsumerNames(v string) bool { return arrayStrings(v, validConsumer, false) }
func validConsumers(v string) bool {
	seen := map[string]bool{}
	return arrayStrings(v, func(entry string) bool {
		name, filters, ok := strings.Cut(entry, "=")
		if !ok || !validConsumer(name) || seen[name] || !uniqueStrings(strings.Split(filters, ","), validFilter) {
			return false
		}
		seen[name] = true
		return true
	}, false)
}
