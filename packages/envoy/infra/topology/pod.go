package topology

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	holdEnv          = "ENVOY_TOPOLOGY_HOLD"
	reportEnv        = "ENVOY_TOPOLOGY_REPORT"
	standUpEnv       = "ENVOY_TOPOLOGY_STAND_UP"
	cutStateEnv      = "ENVOY_TOPOLOGY_CUT_STATE"
	accountsBlockEnv = "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK"
	authConfEnv      = "ENVOY_TOPOLOGY_AUTH_CONF"
)

type grant int

const (
	preCut grant = iota + 1
	postCut
	// eitherGrant is what a run expects after the cut while the reserved rows are held: the auth
	// services move to the post-cut grant one after another.
	eitherGrant
)

func (g grant) String() string {
	switch g {
	case preCut:
		return "pre-cut grant, with the create of " + probeSubject
	case postCut:
		return "post-cut grant, with no create of " + probeSubject
	}
	return "pre-cut or the post-cut grant"
}

func (g grant) admits(shown grant) bool { return g == eitherGrant || g == shown }

type configMapName struct {
	namespace, name string
}

func (n configMapName) String() string { return n.namespace + "/" + n.name }

type podInput struct {
	hold          bool
	holdValue     string
	repair        bus.CopiedBucketRepair
	expect        grant
	refusal       string
	report        *configMapName
	accountsBlock string
	authConf      *configMapName
}

const accountsBlockNone = "none"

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
	value, _ := lookup(bus.CopiedBucketRepairEnvVar)
	repair, err := bus.ParseCopiedBucketRepair(value)
	if err != nil {
		return podInput{}, err
	}
	input.repair = repair
	standUp, _ := lookup(standUpEnv)
	if standUp != "" && standUp != "1" {
		return podInput{}, fmt.Errorf("%s is %q: want 1 or unset", standUpEnv, standUp)
	}
	cutState, cutPassed := lookup(cutStateEnv)
	if cutPassed && cutState != "set" && cutState != "unset" {
		return podInput{}, fmt.Errorf("%s is %q: want set or unset", cutStateEnv, cutState)
	}
	input.expect, input.refusal = expectedGrant(cutState, standUp == "1", input.hold)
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
	report, ok := lookup(reportEnv)
	if !ok || report == "" {
		return input, nil
	}
	name, ok := namespaced(report)
	if !ok {
		return podInput{}, fmt.Errorf("%s is %q: want <namespace>/<name> of a ConfigMap", reportEnv, report)
	}
	input.report = &name
	return input, nil
}

func expectedGrant(cutState string, standUp, hold bool) (grant, string) {
	switch {
	case cutState == "unset":
		return preCut, ""
	case cutState == "set" && hold && !standUp:
		return eitherGrant, ""
	case cutState == "set":
		return postCut, ""
	case standUp:
		return 0, "the stand-up input passes no cut state"
	}
	return 0, "the pod input passes no cut state, so its render predates it"
}
