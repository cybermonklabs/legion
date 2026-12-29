package heldinputs

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Metadata binds desired inputs and deploy observations to one applied source and attempt.
type Metadata struct {
	Stack           string
	SourceCommit    string
	TopologyRelease string
	DeployID        string
	Step            string
}

// Metadata returns the validated provenance carried by the atomic report replacement.
func (r *Report) Metadata() Metadata {
	return Metadata{Stack: r.data["stack"], SourceCommit: r.data["source-commit"], TopologyRelease: r.data["topology-release"], DeployID: r.data["deploy-id"], Step: r.data["step"]}
}

// Consumer is one pinned daemon declaration with its complete subject-filter set.
type Consumer struct {
	Name    string
	Filters []string
}

// ObjectName is a namespace-scoped address with no kubeconfig context or endpoint.
type ObjectName struct{ Namespace, Name string }

// TypedInputs is the selected operation's decoded values, without undeclared metadata.
type TypedInputs struct {
	SessionMaxAge            OptionalString
	Lanes                    []string
	LanesApplied             []string
	NotificationsAllowMsgTTL bool
	AuthFloor                OptionalString
	PausedConsumerFloor      OptionalString
	AuthDeployment           *ObjectName
	NativeSends              *ObjectName
	RoleServiceGraceCeiling  *time.Duration
	AuthServices             []string
	DeniedFamiliesSource     OptionalString
	MarksOnObject            OptionalString
	DaemonConsumers          []Consumer
	DaemonConsumersLive      []string
	BackupBucket             OptionalString
	HubServices              []string
}

func optional(values map[string]string, name string) OptionalString {
	value, present := values[name]
	return OptionalString{Value: value, Present: present}
}

func objectName(value string) *ObjectName {
	if value == "" {
		return nil
	}
	namespace, name, _ := strings.Cut(value, "/")
	return &ObjectName{Namespace: namespace, Name: name}
}

// Typed returns decoded operation values while preserving absent versus explicitly empty scalars.
func (inputs OperationInputs) Typed() TypedInputs {
	values := inputs.Values
	out := TypedInputs{
		SessionMaxAge: optional(values, "session-max-age"),
		Lanes:         laneNames(values["lanes"]), LanesApplied: laneNames(values["lanes-applied"]),
		NotificationsAllowMsgTTL: values["notifications-allow-msg-ttl"] == "on",
		AuthFloor:                optional(values, "auth-floor"), PausedConsumerFloor: optional(values, "paused-consumer-floor"),
		AuthDeployment: objectName(values["auth-deployment"]), NativeSends: objectName(values["ENVOY_NATIVE_SENDS"]),
		DeniedFamiliesSource: optional(values, "denied-families-source"), MarksOnObject: optional(values, "ENVOY_MARKS_ON_OBJECT"), BackupBucket: optional(values, "backup-bucket"),
	}
	if value, present := values["role-service-grace-ceiling"]; present {
		duration, _ := time.ParseDuration(value)
		out.RoleServiceGraceCeiling = &duration
	}
	if value, present := values["ENVOY_AUTH_SERVICES"]; present {
		out.AuthServices = strings.Split(value, ",")
	}
	var consumers []string
	if value, present := values["daemon-consumer"]; present {
		_ = json.Unmarshal([]byte(value), &consumers)
		out.DaemonConsumers = make([]Consumer, 0, len(consumers))
		for _, entry := range consumers {
			name, filters, _ := strings.Cut(entry, "=")
			out.DaemonConsumers = append(out.DaemonConsumers, Consumer{Name: name, Filters: strings.Split(filters, ",")})
		}
	}
	if value, present := values["daemon-consumer-live"]; present {
		_ = json.Unmarshal([]byte(value), &out.DaemonConsumersLive)
	}
	if value, present := values["hub-services"]; present {
		_ = json.Unmarshal([]byte(value), &out.HubServices)
	}
	return out
}

func laneNames(value string) []string {
	if value == "" {
		return nil
	}
	var names []string
	for _, name := range strings.Split(value, ",") {
		found := false
		for _, previous := range names {
			if previous == name {
				found = true
				break
			}
		}
		if !found {
			names = append(names, name)
		}
	}
	return names
}

// TopologyEnvironment returns explicit addresses and programs whose lane evidence is unavailable.
// For streams update --lanes, any unavailable address or missing applied lane refuses before claim.
func (inputs OperationInputs) TopologyEnvironment(source ObjectVersion) (map[string]string, []string) {
	env := make(map[string]string, 2)
	var unavailable []string
	if validObjectVersion(source) {
		env["ENVOY_TOPOLOGY_DEPLOY_REPORT"] = source.Namespace + "/" + source.Name
	} else {
		unavailable = append(unavailable, "envoy-cluster")
	}
	address, present := inputs.Values["ENVOY_NATIVE_SENDS"]
	if present && validObjectName(address) {
		env["ENVOY_TOPOLOGY_NATIVE_SENDS"] = address
	} else {
		unavailable = append(unavailable, "dispatch")
	}
	return env, unavailable
}

// CheckAppliedLanes refuses streams update --lanes before claim when either program lacks any requested lane.
func CheckAppliedLanes(requested string, deployApplied, dispatchApplied OptionalString) error {
	lanes := laneNames(requested)
	if requested == "" || !validLanes(requested) || len(lanes) == 0 {
		return errors.New("streams update --lanes requires a valid committed lane list")
	}
	for _, program := range []struct {
		name    string
		applied OptionalString
	}{
		{name: "envoy-cluster", applied: deployApplied},
		{name: "dispatch", applied: dispatchApplied},
	} {
		if !program.applied.Present {
			return fmt.Errorf("applied-lane proof missing for %s (lane %s)", program.name, lanes[0])
		}
		if !validLanes(program.applied.Value) {
			return fmt.Errorf("malformed lanes-applied for %s (lane %s)", program.name, lanes[0])
		}
		have := laneNames(program.applied.Value)
		for _, lane := range lanes {
			if !slices.Contains(have, lane) {
				return fmt.Errorf("%s has not applied lane %s", program.name, lane)
			}
		}
	}
	return nil
}
