package topologyrecord

import (
	"errors"
	"regexp"
	"strings"
)

// Variable names the record's ConfigMap as <namespace>/<name>: the topology Job's environment
// variable, and a held command's input of the same name.
const Variable = "ENVOY_TOPOLOGY_REPORT"

// Name is the <namespace>/<name> of a Kubernetes object.
type Name struct {
	Namespace, Name string
}

func (n Name) String() string { return n.Namespace + "/" + n.Name }

var (
	labelName     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	subdomainName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
)

// ParseName reads value as <namespace>/<name>, and says whether it is one.
func ParseName(value string) (Name, bool) {
	namespace, name, ok := strings.Cut(value, "/")
	return Name{Namespace: namespace, Name: name}, ok && len(namespace) <= 63 && labelName.MatchString(namespace) &&
		len(name) <= 253 && subdomainName.MatchString(name)
}

// ParseTarget reads a held command's input Variable: nil for an empty value, with which a run
// records nothing. Its refusal does not repeat the value, which can be a line of another input.
func ParseTarget(value string) (*Name, error) {
	if value == "" {
		return nil, nil
	}
	name, ok := ParseName(value)
	if !ok {
		return nil, errors.New(Variable + " is not the <namespace>/<name> of a ConfigMap (not echoed)")
	}
	return &name, nil
}
