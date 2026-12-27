package topology

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const (
	holdEnv          = "ENVOY_TOPOLOGY_HOLD"
	repairEnv        = "ENVOY_COPIED_BUCKET_REPAIR"
	reportEnv        = "ENVOY_TOPOLOGY_REPORT"
	generationsEnv   = "ENVOY_TOPOLOGY_AUTH_GENERATIONS"
	switchEnv        = "ENVOY_TOPOLOGY_AUTH_SWITCH"
	standUpEnv       = "ENVOY_TOPOLOGY_STAND_UP"
	cutStateEnv      = "ENVOY_TOPOLOGY_CUT_STATE"
	deniedEnv        = "ENVOY_TOPOLOGY_DENIED_FAMILIES"
	accountsBlockEnv = "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK"
	authConfEnv      = "ENVOY_TOPOLOGY_AUTH_CONF"
	setupEnv         = "ENVOY_TOPOLOGY_SETUP"
	authConfFileEnv  = "ENVOY_TOPOLOGY_AUTH_CONF_FILE"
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

type configMapName struct {
	namespace, name string
}

func (n configMapName) String() string { return n.namespace + "/" + n.name }

type generation struct {
	deployment string
	value      int64
}

type podInput struct {
	hold           bool
	holdValue      string
	repair         string
	expect         grant
	refusal        string
	generationsDue bool
	report         *configMapName
	generations    []generation
	denied         deniedFamilies
	accountsBlock  string
	authConf       *configMapName

	setup        string
	authConfFile string
}

type deniedFamilies struct {
	passed     bool
	wait       bool
	ownRelease bool
	families   []string
}

const (
	deniedWait        = "wait"
	deniedOwnRelease  = "own-release"
	setupCompose      = "compose"
	setupAWS          = "aws"
	accountsBlockNone = "none"
)

var (
	labelName     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	subdomainName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	blockDigest   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func namespaced(value string) (configMapName, bool) {
	namespace, name, ok := strings.Cut(value, "/")
	return configMapName{namespace, name}, ok && len(namespace) <= 63 && labelName.MatchString(namespace) &&
		len(name) <= 253 && subdomainName.MatchString(name)
}

func readPodInput(lookup func(string) (string, bool)) (podInput, error) {
	var input podInput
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
	var err error
	if input.denied, err = readDeniedFamilies(lookup); err != nil {
		return podInput{}, err
	}
	block, _ := lookup(accountsBlockEnv)
	if block != "" && block != accountsBlockNone && !blockDigest.MatchString(block) {
		return podInput{}, fmt.Errorf("%s is %q: want none or the 64 lowercase hex digits of the applied accounts block", accountsBlockEnv, block)
	}
	input.accountsBlock = block
	if authConf, _ := lookup(authConfEnv); authConf != "" {
		name, ok := namespaced(authConf)
		if !ok {
			return podInput{}, fmt.Errorf("%s is %q: want <namespace>/<name> of the ConfigMap that holds the hub's auth.conf", authConfEnv, authConf)
		}
		input.authConf = &name
	}
	if err := input.readSetup(lookup); err != nil {
		return podInput{}, err
	}
	report, ok := lookup(reportEnv)
	if !ok || report == "" {
		return input, nil
	}
	name, ok := namespaced(report)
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

func (p *podInput) readSetup(lookup func(string) (string, bool)) error {
	p.setup, _ = lookup(setupEnv)
	p.authConfFile, _ = lookup(authConfFileEnv)
	switch {
	case !slices.Contains([]string{"", setupCompose, setupAWS}, p.setup):
		return fmt.Errorf("%s is %q: want compose, aws or unset", setupEnv, p.setup)
	case p.denied.ownRelease != (p.setup != ""):
		return fmt.Errorf("%s=compose or aws and %s=own-release are passed only together", setupEnv, deniedEnv)
	case p.denied.ownRelease && (p.authConfFile == "" || p.authConf != nil):
		return fmt.Errorf("%s is own-release: want %s, the path of the hub's rendered configuration, and no %s", deniedEnv, authConfFileEnv, authConfEnv)
	case !p.denied.ownRelease && p.authConfFile != "":
		return fmt.Errorf("%s is passed only with %s=own-release", authConfFileEnv, deniedEnv)
	}
	return nil
}

func readDeniedFamilies(lookup func(string) (string, bool)) (deniedFamilies, error) {
	raw, passed := lookup(deniedEnv)
	switch {
	case !passed:
		return deniedFamilies{}, nil
	case raw == deniedWait:
		return deniedFamilies{passed: true, wait: true}, nil
	case raw == deniedOwnRelease:
		return deniedFamilies{passed: true, ownRelease: true}, nil
	case raw == "":
		return deniedFamilies{passed: true}, nil
	}
	families := strings.Split(raw, ",")
	for i, family := range families {
		if family == "" || strings.ContainsFunc(family, unicode.IsSpace) || i > 0 && families[i-1] >= family {
			return deniedFamilies{}, fmt.Errorf("%s is %q: want wait, or the families sorted and comma-separated, each once, with no space", deniedEnv, raw)
		}
	}
	return deniedFamilies{passed: true, families: families}, nil
}

func parseGenerations(raw string) ([]generation, error) {
	if raw == "" {
		return nil, nil
	}
	var generations []generation
	for _, entry := range strings.Split(raw, ",") {
		deployment, value, ok := strings.Cut(entry, "=")
		name, named := namespaced(deployment)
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
