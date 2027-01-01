package topology

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

const (
	holdEnv          = "ENVOY_TOPOLOGY_HOLD"
	reportEnv        = "ENVOY_TOPOLOGY_REPORT"
	accountsBlockEnv = "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK"
	authConfEnv      = "ENVOY_TOPOLOGY_AUTH_CONF"
	standUpEnv       = "ENVOY_TOPOLOGY_STAND_UP"
)

type configMapName struct {
	namespace, name string
}

func (n configMapName) String() string { return n.namespace + "/" + n.name }

type podInput struct {
	hold bool
	// repair is restore where word is set: what the word does not name stays as restore leaves it.
	repair        bus.CopiedBucketRepair
	word          createWord
	report        *configMapName
	accountsBlock string
	authConf      *configMapName
}

func (p podInput) options() reconcile.Options {
	return reconcile.Options{Hold: p.hold, MakeMissing: p.repair == "create", Restoring: p.repair == "restore", LowerEmpty: true}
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
		input.hold = true
	case "off":
	default:
		return podInput{}, fmt.Errorf("%s is %q: want reserved, off or unset", holdEnv, hold)
	}
	if standUp, set := lookup(standUpEnv); set && standUp != "1" {
		return podInput{}, fmt.Errorf("%s is %q: want 1 or unset", standUpEnv, standUp)
	}
	value, _ := lookup(bus.CopiedBucketRepairEnvVar)
	word, isWord := readCreateWord(value)
	var err error
	if isWord {
		input.word, input.repair = word, "restore"
	} else if input.repair, err = bus.ParseCopiedBucketRepair(value); err != nil {
		return podInput{}, fmt.Errorf("%w; a topology run also takes %s<name>[,<name>]... and %s%s", err, createWordPrefix, createWordPrefix, createWordAll)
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
	report, _ := lookup(reportEnv)
	if report == "" {
		if isWord {
			return podInput{}, fmt.Errorf("%s is %q, and %s is unset: a run makes a lost store only where it can record that", bus.CopiedBucketRepairEnvVar, value, reportEnv)
		}
		return input, nil
	}
	name, ok := namespaced(report)
	if !ok {
		return podInput{}, fmt.Errorf("%s is %q: want <namespace>/<name> of a ConfigMap", reportEnv, report)
	}
	input.report = &name
	return input, nil
}
