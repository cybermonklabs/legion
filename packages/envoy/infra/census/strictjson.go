package census

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/strictjson"
)

var serverFields = []string{"name", "id", "varzBefore", "varzAfter", "healthz", "closedWindow", "connections"}
var varzFields = []string{"version", "gitCommit", "now", "start", "configLoadTime", "configDigest"}
var connectionFields = []string{"cid", "state", "authorizedUser", "class", "kind", "user", "lang", "type", "start", "stop", "reason"}
var readingFields = []string{"startedAt", "finishedAt", "guardLookbackNanos", "servers"}
var loginFields = []string{"level", "services", "servicesEnded", "clients"}
var loginClientsFields = []string{"kind", "open", "lastEnded"}

var utcTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?Z$`)

func withPresent(raw []byte, required []string, optional ...string) []string {
	if len(optional) == 0 {
		return required
	}
	var object map[string]json.RawMessage
	_ = json.Unmarshal(raw, &object)
	fields := slices.Clone(required)
	for _, name := range optional {
		if _, present := object[name]; present {
			fields = append(fields, name)
		}
	}
	return fields
}
func validateServers(raw json.RawMessage, inEnvelope bool) error {
	var serverOptions, connectionOptions []string
	if inEnvelope {
		serverOptions, connectionOptions = []string{"login"}, []string{"loginLevel", "named"}
	}
	var servers []json.RawMessage
	if err := json.Unmarshal(raw, &servers); err != nil || servers == nil {
		return errors.New("servers must be an array")
	}
	for _, server := range servers {
		object, err := strictjson.Fields(server, withPresent(server, serverFields, serverOptions...), "varzBefore", "varzAfter")
		if err != nil {
			return err
		}
		for _, key := range []string{"varzBefore", "varzAfter"} {
			if !bytes.Equal(object[key], []byte("null")) {
				if _, err := strictjson.Fields(object[key], varzFields); err != nil {
					return err
				}
			}
		}
		if _, err := strictjson.Fields(object["healthz"], []string{"ok", "message"}); err != nil {
			return err
		}
		if _, err := strictjson.Fields(object["closedWindow"], []string{"complete", "since"}); err != nil {
			return err
		}
		if login, present := object["login"]; present {
			if err := validateLogin(login); err != nil {
				return err
			}
		}
		var connections []json.RawMessage
		if err := json.Unmarshal(object["connections"], &connections); err != nil || connections == nil {
			return errors.New("connections must be an array")
		}
		for _, connection := range connections {
			if _, err := strictjson.Fields(connection, withPresent(connection, connectionFields, connectionOptions...)); err != nil {
				return err
			}
		}
	}
	return nil
}
func validateLogin(raw json.RawMessage) error {
	object, err := strictjson.Fields(raw, loginFields)
	if err != nil {
		return err
	}
	var clients []json.RawMessage
	if err := json.Unmarshal(object["clients"], &clients); err != nil {
		return errors.New("clients must be an array")
	}
	for _, client := range clients {
		if _, err := strictjson.Fields(client, withPresent(client, loginClientsFields, "level")); err != nil {
			return err
		}
	}
	return nil
}
func decodeReading(raw []byte) (Reading, error) {
	var reading Reading
	if err := strictjson.Unique(raw); err != nil {
		return reading, err
	}
	object, err := strictjson.Fields(raw, withPresent(raw, readingFields, "hub", "hold"))
	if err != nil {
		return reading, err
	}
	if hub, present := object["hub"]; present {
		if _, err := strictjson.Fields(hub, []string{"namespace", "statefulSet", "uid", "generation"}); err != nil {
			return reading, err
		}
	}
	if hold, present := object["hold"]; present {
		if _, err := strictjson.Fields(hold, []string{"id", "phase"}); err != nil {
			return reading, err
		}
	}
	if err := validateServers(object["servers"], true); err != nil {
		return reading, err
	}
	if err := json.Unmarshal(raw, &reading); err != nil {
		return Reading{}, errors.New("invalid reading field type")
	}
	return reading, nil
}
func utc(value string) (time.Time, error) {
	if !utcTimestamp.MatchString(value) {
		return time.Time{}, errors.New("timestamp must be RFC3339Nano UTC with a trailing Z")
	}
	return time.Parse(time.RFC3339Nano, value)
}
func decimal(value string) bool {
	if value == "" {
		return false
	}
	for _, c := range value {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
