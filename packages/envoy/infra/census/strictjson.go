package census

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/strictjson"
)

var serverFields = []string{"name", "id", "varzBefore", "varzAfter", "healthz", "closedWindow", "connections"}
var varzFields = []string{"version", "gitCommit", "now", "start", "configLoadTime", "configDigest"}
var connectionFields = []string{"cid", "state", "authorizedUser", "class", "kind", "user", "lang", "type", "start", "stop", "reason"}

func validateServers(raw json.RawMessage) error {
	var servers []json.RawMessage
	if err := json.Unmarshal(raw, &servers); err != nil || servers == nil {
		return errors.New("servers must be an array")
	}
	for _, server := range servers {
		object, err := strictjson.Fields(server, serverFields, "varzBefore", "varzAfter")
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
		var connections []json.RawMessage
		if err := json.Unmarshal(object["connections"], &connections); err != nil || connections == nil {
			return errors.New("connections must be an array")
		}
		for _, connection := range connections {
			if _, err := strictjson.Fields(connection, connectionFields); err != nil {
				return err
			}
		}
	}
	return nil
}
func decodeReading(raw []byte) (Reading, error) {
	var reading Reading
	if err := strictjson.Unique(raw); err != nil {
		return reading, err
	}
	object, err := strictjson.Fields(raw, []string{"startedAt", "finishedAt", "guardLookbackNanos", "servers"})
	if err != nil {
		return reading, err
	}
	if err := validateServers(object["servers"]); err != nil {
		return reading, err
	}
	if err := json.Unmarshal(raw, &reading); err != nil {
		return Reading{}, errors.New("invalid reading field type")
	}
	return reading, nil
}
func utc(value string) (time.Time, error) {
	if !utcTimestamp(value) {
		return time.Time{}, errors.New("timestamp must be RFC3339Nano UTC with a trailing Z")
	}
	return time.Parse(time.RFC3339Nano, value)
}
func utcTimestamp(value string) bool {
	if len(value) < 20 || !strings.HasSuffix(value, "Z") {
		return false
	}
	for index := range 19 {
		switch index {
		case 4, 7:
			if value[index] != '-' {
				return false
			}
		case 10:
			if value[index] != 'T' {
				return false
			}
		case 13, 16:
			if value[index] != ':' {
				return false
			}
		default:
			if value[index] < '0' || value[index] > '9' {
				return false
			}
		}
	}
	if len(value) == 20 {
		return true
	}
	if len(value) < 22 || len(value) > 30 || value[19] != '.' {
		return false
	}
	for index := 20; index < len(value)-1; index++ {
		if value[index] < '0' || value[index] > '9' {
			return false
		}
	}
	return true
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
