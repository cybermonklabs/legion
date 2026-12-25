package topology

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/infra/topologyrecord"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

const (
	holdEnv           = "ENVOY_TOPOLOGY_HOLD"
	repairEnv         = "ENVOY_COPIED_BUCKET_REPAIR"
	reportEnv         = topologyrecord.Variable
	generationsEnv    = "ENVOY_TOPOLOGY_AUTH_GENERATIONS"
	switchEnv         = "ENVOY_TOPOLOGY_AUTH_SWITCH"
	standUpEnv        = "ENVOY_TOPOLOGY_STAND_UP"
	cutStateEnv       = "ENVOY_TOPOLOGY_CUT_STATE"
	deniedEnv         = "ENVOY_TOPOLOGY_DENIED_FAMILIES"
	accountsBlockEnv  = "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK"
	authConfEnv       = "ENVOY_TOPOLOGY_AUTH_CONF"
	lanesEnv          = "ENVOY_LANES"
	lanesCommittedEnv = "ENVOY_LANES_COMMITTED"
	ageCommittedEnv   = "ENVOY_SESSION_MAX_AGE_COMMITTED"
)

type grant int

const (
	preCut grant = iota + 1
	postCut
)

func (g grant) String() string {
	if g == postCut {
		return "post-cut grant, with no create of " + probeSubject
	}
	return "pre-cut grant, with the create of " + probeSubject
}

type generation struct {
	deployment string
	value      int64
}

type podInput struct {
	hold               bool
	holdValue          string
	repair             string
	expect             grant
	refusal            string
	generationsDue     bool
	report             *topologyrecord.Name
	generations        []generation
	denied             deniedFamilies
	accountsBlock      string
	authConf           *topologyrecord.Name
	settings           topologySettings
	committed          topologySettings
	committedAgePassed bool
}

type deniedFamilies struct {
	passed   bool
	wait     bool
	families []string
	input    string
}

const (
	deniedWait        = "wait"
	deniedWaitCipherd = "wait:cipherd"
	accountsBlockNone = "none"
)

var blockDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func readPodInput(lookup func(string) (string, bool)) (podInput, error) {
	var input podInput
	var err error
	if input.settings, input.committed, input.committedAgePassed, err = readTopologySettings(lookup); err != nil {
		return podInput{}, err
	}
	hold, _ := lookup(holdEnv)
	switch hold {
	case "", "reserved":
		input.hold, input.holdValue = true, "reserved"
	case "off":
		input.holdValue = "off"
	default:
		return podInput{}, fmt.Errorf("%s is %q: want reserved, off or unset", holdEnv, hold)
	}
	repair, _ := lookup(repairEnv)
	if !slices.Contains([]string{"", "create", "restore"}, repair) {
		return podInput{}, fmt.Errorf("%s is %q: want create, restore or unset", repairEnv, repair)
	}
	input.repair = repair
	switchValue, _ := lookup(switchEnv)
	if !slices.Contains([]string{"", "on", "off", "mixed"}, switchValue) {
		return podInput{}, fmt.Errorf("%s is %q: want on, off, mixed or empty", switchEnv, switchValue)
	}
	standUp, _ := lookup(standUpEnv)
	if standUp != "" && standUp != "1" {
		return podInput{}, fmt.Errorf("%s is %q: want 1 or unset", standUpEnv, standUp)
	}
	cutState, cutPassed := lookup(cutStateEnv)
	if cutPassed && cutState != "set" && cutState != "unset" {
		return podInput{}, fmt.Errorf("%s is %q: want set or unset", cutStateEnv, cutState)
	}
	input.expect, input.refusal = expectedGrant(switchValue, standUp == "1", cutState)
	input.generationsDue = standUp != "1" && !(cutState == "unset" && switchValue == "")
	if input.denied, err = readDeniedFamilies(lookup); err != nil {
		return podInput{}, err
	}
	block, _ := lookup(accountsBlockEnv)
	if block != "" && block != accountsBlockNone && !blockDigest.MatchString(block) {
		return podInput{}, fmt.Errorf("%s is %q: want none or the 64 lowercase hex digits of the applied accounts block", accountsBlockEnv, block)
	}
	input.accountsBlock = block
	if authConf, _ := lookup(authConfEnv); authConf != "" {
		name, ok := topologyrecord.ParseName(authConf)
		if !ok {
			return podInput{}, fmt.Errorf("%s is %q: want <namespace>/<name> of the ConfigMap that holds the hub's auth.conf", authConfEnv, authConf)
		}
		input.authConf = &name
	}
	report, ok := lookup(reportEnv)
	if !ok || report == "" {
		return input, nil
	}
	name, ok := topologyrecord.ParseName(report)
	if !ok {
		return podInput{}, fmt.Errorf("%s is %q: want <namespace>/<name> of a ConfigMap", reportEnv, report)
	}
	input.report = &name
	raw, _ := lookup(generationsEnv)
	generations, err := parseGenerations(raw)
	if err != nil {
		return podInput{}, err
	}
	input.generations = generations
	return input, nil
}

func readDeniedFamilies(lookup func(string) (string, bool)) (deniedFamilies, error) {
	raw, passed := lookup(deniedEnv)
	switch {
	case !passed:
		return deniedFamilies{}, nil
	case raw == deniedWait || raw == deniedWaitCipherd:
		return deniedFamilies{passed: true, wait: true, input: raw}, nil
	case raw == "":
		return deniedFamilies{passed: true, input: "list"}, nil
	}
	families := strings.Split(raw, ",")
	for i, family := range families {
		if family == "" || family == deniedWait || strings.HasPrefix(family, deniedWait+":") || strings.ContainsFunc(family, unicode.IsSpace) || i > 0 && families[i-1] >= family {
			return deniedFamilies{}, fmt.Errorf("%s: want wait, wait:cipherd, or sorted, distinct comma-separated families with no spaces (value not echoed)", deniedEnv)
		}
	}
	return deniedFamilies{passed: true, families: families, input: "list"}, nil
}

type topologySettings struct {
	lanes         bool
	sessionMaxAge time.Duration
}

func sessionAge(raw, name string) (time.Duration, error) {
	age, err := bus.ParseSessionMaxAge(raw)
	if err != nil {
		return 0, fmt.Errorf("%s: want a positive Go duration or no value (value not echoed)", name)
	}
	if age == 0 {
		age = topology.DefaultInputs().SessionMaxAge
	}
	return age, nil
}

func readTopologySettings(lookup func(string) (string, bool)) (effective, committed topologySettings, committedAgePassed bool, err error) {
	for _, item := range []struct {
		name string
		dest *bool
	}{{lanesEnv, &effective.lanes}, {lanesCommittedEnv, &committed.lanes}} {
		raw, _ := lookup(item.name)
		if raw != "" && raw != "on" {
			return effective, committed, false, fmt.Errorf("%s: want on or unset (value not echoed)", item.name)
		}
		*item.dest = raw == "on"
	}
	raw, _ := lookup(bus.SessionMaxAgeEnvVar)
	effective.sessionMaxAge, err = sessionAge(raw, bus.SessionMaxAgeEnvVar)
	if err != nil {
		return effective, committed, false, err
	}
	if raw, passed := lookup(ageCommittedEnv); passed {
		committedAgePassed = true
		committed.sessionMaxAge, err = sessionAge(raw, ageCommittedEnv)
	} else {
		committed.sessionMaxAge = effective.sessionMaxAge
	}
	return effective, committed, committedAgePassed, err
}

func (p podInput) recordedSettings(data map[string]string) (topologySettings, error) {
	effective := topologySettings{lanes: data["lanes"] == "on", sessionMaxAge: p.committed.sessionMaxAge}
	if raw := data["session-max-age"]; raw != "" {
		age, err := sessionAge(raw, reportEnv+" session-max-age")
		if err != nil {
			return topologySettings{}, err
		}
		effective.sessionMaxAge = age
	}
	return effective, nil
}

func parseGenerations(raw string) ([]generation, error) {
	if raw == "" {
		return nil, nil
	}
	var generations []generation
	for _, entry := range strings.Split(raw, ",") {
		deployment, value, ok := strings.Cut(entry, "=")
		name, named := topologyrecord.ParseName(deployment)
		number, err := strconv.ParseInt(value, 10, 64)
		if !ok || !named || err != nil || number < 1 {
			return nil, fmt.Errorf("%s holds %q: want <namespace>/<deployment>=<generation>, comma-separated, each generation a whole number of 1 or more", generationsEnv, entry)
		}
		if slices.ContainsFunc(generations, func(held generation) bool { return held.deployment == name.String() }) {
			return nil, fmt.Errorf("%s names %s twice", generationsEnv, name)
		}
		generations = append(generations, generation{deployment: name.String(), value: number})
	}
	return generations, nil
}

func expectedGrant(switchValue string, standUp bool, cutState string) (grant, string) {
	switch {
	case standUp && cutState == "set":
		return postCut, ""
	case standUp && cutState == "unset":
		return preCut, ""
	case standUp:
		return 0, "the stand-up input passes no cut state"
	case cutState == "unset" && switchValue == "":
		return preCut, ""
	case cutState == "set" && switchValue == "":
		return 0, "the cut state is set and the pod input passes no switch value"
	case cutState == "" && switchValue == "":
		return 0, "the pod input passes no switch value, stand-up value or cut state, so its render predates them"
	case switchValue == "on":
		return postCut, ""
	case switchValue == "off":
		return preCut, ""
	}
	return 0, "the auth services' switch reads mixed"
}
