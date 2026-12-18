package recon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// AuditEntry retains fields whose absence matters when undoing a change.
// UnmarshalJSON accepts GitHub's millisecond @timestamp and JSON text in strings.
// Field payloads are decoded only when used, so an irrelevant malformed payload
// does not prevent reconstructing another repository or subject.
type AuditEntry struct {
	At     time.Time
	Action string
	Fields map[string]json.RawMessage
}

// ParseAuditEntry decodes one audit-log object, requiring its action and time.
func ParseAuditEntry(data []byte) (AuditEntry, error) {
	var entry AuditEntry
	err := json.Unmarshal(data, &entry)
	return entry, err
}

func (e *AuditEntry) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return fmt.Errorf("audit entry: %w", err)
	}
	var millis int64
	if raw, ok := fields["@timestamp"]; !ok || string(raw) == "null" {
		return errors.New("audit entry has no @timestamp")
	} else if err := json.Unmarshal(raw, &millis); err != nil {
		return fmt.Errorf("audit entry @timestamp: %w", err)
	}
	var action string
	if err := json.Unmarshal(fields["action"], &action); err != nil || action == "" {
		return errors.New("audit entry has no action")
	}
	delete(fields, "@timestamp")
	delete(fields, "action")
	*e = AuditEntry{At: time.UnixMilli(millis).UTC(), Action: action, Fields: fields}
	return nil
}

func (e AuditEntry) text(key string) string {
	raw := e.Fields[key]
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		return number.String()
	}
	return ""
}

func (e AuditEntry) has(key string) bool {
	_, ok := e.Fields[key]
	return ok
}

func (e AuditEntry) decode(key string, dst any) error {
	raw, ok := e.Fields[key]
	if !ok {
		return fmt.Errorf("missing %s", key)
	}
	return decodeJSONField(raw, dst, key)
}

func decodeJSONField(raw json.RawMessage, dst any, key string) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return fmt.Errorf("invalid %s", key)
		}
		raw = json.RawMessage(text)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("invalid %s", key)
	}
	return nil
}

// UnreadSpan is a subject's half-open interval for which no fact can be supplied.
// Why names the first unplaceable event encountered looking forward from it.
type UnreadSpan struct {
	Subject string
	From    time.Time
	To      time.Time
	Why     string
}

func orderedAudit(from, to time.Time, entries []AuditEntry) ([]AuditEntry, error) {
	if from.IsZero() || to.IsZero() || !from.Before(to) {
		return nil, errors.New("reconstruction needs From before To, both nonzero")
	}
	ordered := make([]AuditEntry, 0, len(entries))
	for _, e := range entries {
		if e.At.IsZero() || e.Action == "" {
			return nil, fmt.Errorf("audit action %q has no action or timestamp", e.Action)
		}
		if e.At.After(to) {
			return nil, fmt.Errorf("audit action %s at %s is after collection time %s", e.Action, e.At.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano))
		}
		if !e.At.Before(from) {
			ordered = append(ordered, e)
		}
	}
	slices.SortStableFunc(ordered, func(a, b AuditEntry) int { return a.At.Compare(b.At) })
	return ordered, nil
}

func eventReason(e AuditEntry, detail string) string {
	return e.Action + " at " + e.At.Format(time.RFC3339Nano) + ": " + detail
}

func repositoryOwner(repository string) string {
	owner, _, _ := strings.Cut(repository, "/")
	return owner
}

func auditID(e AuditEntry, key string) int64 {
	id, _ := strconv.ParseInt(e.text(key), 10, 64)
	return id
}

func sortedUnique(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return slices.Compact(out)
}
