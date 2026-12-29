package heldinputs

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// OperatorTokenFile is the fixed credential mount, never an executable report input.
const OperatorTokenFile = "/var/run/secrets/envoy-nats/token"

// TemplateNames lists literal template inputs retained in the first journal.
func TemplateNames() []string {
	return []string{
		"ENVOY_MAINTENANCE_RELEASE", "ENVOY_BROKER_URL", "ENVOY_HOLD_VERIFY_KEYS",
		"ENVOY_HOLD_SIGNING_KEY_SECRET", "ENVOY_HUB_NATS_URLS", "ENVOY_HUB_NAMESPACE",
		"ENVOY_CENSUS_NAMESPACE", "ENVOY_HUB_STATEFULSET", "ENVOY_HUB_CONFIGMAP", "ENVOY_TOPOLOGY_REPORT",
	}
}

// ValidateTemplate checks required connection inputs even when recovery reads no deployment report.
func ValidateTemplate(values map[string]string, operation Operation) error {
	if !secretReference(values["ENVOY_HOLD_SIGNING_KEY_SECRET"]) {
		return errors.New("invalid ENVOY_HOLD_SIGNING_KEY_SECRET")
	}
	if operation == HoldKeygen {
		return nil
	}
	if !plainURL(values["ENVOY_BROKER_URL"], false) || strings.TrimSpace(values["ENVOY_HOLD_VERIFY_KEYS"]) == "" {
		return errors.New("missing broker URL or committed verification keys")
	}
	if operation == HoldBootstrap {
		return nil
	}
	for _, name := range TemplateNames() {
		value, present := values[name]
		if !present || value == "" {
			return fmt.Errorf("missing fixed template setting %s", name)
		}
	}
	if !validRelease(values["ENVOY_MAINTENANCE_RELEASE"]) || !validName(values["ENVOY_HUB_NAMESPACE"]) || !validDNS(values["ENVOY_HUB_STATEFULSET"]) || !validDNS(values["ENVOY_HUB_CONFIGMAP"]) || !validObjectName(values["ENVOY_TOPOLOGY_REPORT"]) {
		return errors.New("invalid fixed template object or release")
	}
	if values["ENVOY_CENSUS_NAMESPACE"] != "envoy-census" {
		return errors.New("fixed maintenance requires census in envoy-census")
	}
	if !arrayStrings(values["ENVOY_HUB_NATS_URLS"], func(v string) bool { return plainURL(v, true) }, true) {
		return errors.New("invalid ENVOY_HUB_NATS_URLS")
	}
	return nil
}

func secretReference(value string) bool {
	parts := strings.Split(value, "/")
	return len(parts) == 4 && parts[0] == "projects" && parts[1] != "" && parts[2] == "secrets" && parts[3] != "" && !strings.ContainsAny(value, "\r\n \t")
}

func plainURL(value string, nats bool) bool {
	u, err := url.Parse(value)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(value, "\r\n \t") {
		return false
	}
	if nats {
		return u.Scheme == "nats" || u.Scheme == "tls" || u.Scheme == "ws" || u.Scheme == "wss"
	}
	return u.Scheme == "https" || u.Scheme == "http"
}
