package core

import (
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"

	"github.com/sjawhar/envoy/natslayout"
)

// RenderedHubConfigError is a fault of generated hub configuration, which no user input causes.
type RenderedHubConfigError struct {
	Value      string
	Unreadable error
}

func (e *RenderedHubConfigError) Error() string {
	if e.Unreadable != nil {
		return "generated hub configuration is unreadable: " + e.Unreadable.Error()
	}
	return "generated hub configuration: max_closed_clients " + e.Value + "; require 10000"
}

func (e *RenderedHubConfigError) Unwrap() error {
	return e.Unreadable
}

var hubConfigVariables = map[string]natslayout.ConfVariable{
	"server_name":                    {Name: "SERVER_NAME", Value: `"validation-hub"`},
	"cluster.routes":                 {Name: "NATS_ROUTE_URLS", Value: `["nats://route:x@validation-hub:6222"]`},
	"cluster.authorization.password": {Name: "NATS_ROUTE_PASSWORD", Value: `"validation-password"`},
}

// HubConfigAllowance is what the closed-limit check resolves in memory in generated hub text: the
// top-level includes it is given, the bundled chart's three environment references, $SERVER_NAME
// at server_name, $NATS_ROUTE_URLS at cluster.routes and $NATS_ROUTE_PASSWORD at
// cluster.authorization.password, and the one variable of an auth.conf (natslayout.HubLinkVariables),
// whether that is the text or a file it includes, each bound to a validation-only literal and never
// read from the process.
func HubConfigAllowance(includes map[string]string) natslayout.ConfAllowance {
	link := natslayout.HubLinkVariables()
	variables := maps.Clone(hubConfigVariables)
	maps.Copy(variables, link)
	return natslayout.ConfAllowance{Includes: includes, Variables: variables, IncludedVariables: link}
}

// RenderedHubConfigRefusal checks that generated text keeps max_closed_clients at 10000. It reads
// the text through natslayout.PrepareConf with HubConfigAllowance(includes), so nats-server's
// parser reads no file and no process variable; the text itself is never changed.
func RenderedHubConfigRefusal(text string, includes map[string]string) error {
	prepared, err := natslayout.PrepareConf([]byte(text), HubConfigAllowance(includes))
	if err != nil {
		return &RenderedHubConfigError{Unreadable: err}
	}
	parsed, err := conf.ParseWithChecks(string(prepared))
	if err != nil {
		return &RenderedHubConfigError{Unreadable: fmt.Errorf("nats-server's parser refuses it: %w", err)}
	}
	var keys []string
	for name := range parsed {
		if strings.ToLower(name) == "max_closed_clients" {
			keys = append(keys, name)
		}
	}
	sort.Strings(keys)
	for _, name := range keys {
		limit, ok := plain(parsed[name]).(int64)
		if !ok {
			return &RenderedHubConfigError{Value: "is not an integer"}
		}
		if limit != 10000 {
			return &RenderedHubConfigError{Value: strconv.FormatInt(limit, 10)}
		}
	}
	return nil
}
