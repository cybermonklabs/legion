package census

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
)

func uniqueJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := uniqueValue(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("text follows JSON value")
	}
	return nil
}
func uniqueValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return errors.New("invalid JSON")
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return errors.New("invalid JSON object")
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return errors.New("duplicate JSON field")
			}
			seen[name] = true
			if err := uniqueValue(decoder); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := uniqueValue(decoder); err != nil {
				return err
			}
		}
	default:
		return errors.New("invalid JSON delimiter")
	}
	_, err = decoder.Token()
	return err
}
func fields(raw []byte, required []string, nullable ...string) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, errors.New("expected JSON object")
	}
	if len(object) != len(required) {
		return nil, errors.New("missing or unknown JSON field")
	}
	for _, key := range required {
		value, ok := object[key]
		if !ok {
			return nil, errors.New("missing JSON field")
		}
		if bytes.Equal(value, []byte("null")) {
			allowed := false
			for _, name := range nullable {
				if key == name {
					allowed = true
				}
			}
			if !allowed {
				return nil, errors.New("null required JSON field")
			}
		}
	}
	return object, nil
}
func decodeStrict(raw []byte, dest any, required []string, nullable ...string) error {
	if err := uniqueJSON(raw); err != nil {
		return err
	}
	if _, err := fields(raw, required, nullable...); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		return errors.New("invalid JSON field type")
	}
	return nil
}

var serverFields = []string{"name", "id", "varzBefore", "varzAfter", "healthz", "closedWindow", "connections"}
var varzFields = []string{"version", "gitCommit", "now", "start", "configLoadTime", "configDigest"}
var connectionFields = []string{"cid", "state", "authorizedUser", "class", "kind", "user", "lang", "type", "start", "stop", "reason"}

func validateServers(raw json.RawMessage) error {
	var servers []json.RawMessage
	if err := json.Unmarshal(raw, &servers); err != nil || servers == nil {
		return errors.New("servers must be an array")
	}
	for _, server := range servers {
		object, err := fields(server, serverFields, "varzBefore", "varzAfter")
		if err != nil {
			return err
		}
		for _, key := range []string{"varzBefore", "varzAfter"} {
			if !bytes.Equal(object[key], []byte("null")) {
				if _, err := fields(object[key], varzFields); err != nil {
					return err
				}
			}
		}
		if _, err := fields(object["healthz"], []string{"ok", "message"}); err != nil {
			return err
		}
		if _, err := fields(object["closedWindow"], []string{"complete", "since"}); err != nil {
			return err
		}
		var connections []json.RawMessage
		if err := json.Unmarshal(object["connections"], &connections); err != nil || connections == nil {
			return errors.New("connections must be an array")
		}
		for _, connection := range connections {
			if _, err := fields(connection, connectionFields); err != nil {
				return err
			}
		}
	}
	return nil
}
func decodeReading(raw []byte) (Reading, error) {
	var reading Reading
	if err := uniqueJSON(raw); err != nil {
		return reading, err
	}
	object, err := fields(raw, []string{"startedAt", "finishedAt", "guardLookbackNanos", "servers"})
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
	if !strings.HasSuffix(value, "Z") {
		return time.Time{}, errors.New("timestamp must be UTC")
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, errors.New("invalid timestamp")
	}
	return parsed, nil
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
