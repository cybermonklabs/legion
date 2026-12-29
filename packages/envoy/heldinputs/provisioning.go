package heldinputs

import (
	"encoding/json"
	"errors"
	"maps"
)

// OptionalString preserves an explicit empty value separately from an absent setting.
type OptionalString struct {
	Value   string `json:"value"`
	Present bool   `json:"present"`
}

// ProvisioningSnapshot retains effective provisioning, not a desired deployment report.
type ProvisioningSnapshot struct {
	source    ObjectVersion
	data      map[string]string
	committed OptionalString
	effective OptionalString
}

type provisioningWire struct {
	SchemaVersion int               `json:"schemaVersion"`
	Source        ObjectVersion     `json:"source"`
	Data          map[string]string `json:"data"`
	Committed     OptionalString    `json:"committed"`
}

// NewProvisioningSnapshot chooses a recorded value before an explicitly captured committed value.
// The caller must have read the source successfully; a failed read authorizes no fallback.
func NewProvisioningSnapshot(source ObjectVersion, data map[string]string, committed OptionalString) (*ProvisioningSnapshot, error) {
	if !validObjectVersion(source) || source.Digest != DataDigest(data) {
		return nil, errors.New("invalid effective provisioning source")
	}
	if !committed.Present && committed.Value != "" {
		return nil, errors.New("absent committed age carries a value")
	}
	raw, present := data["session-max-age"]
	if !present {
		raw, present = committed.Value, committed.Present
	}
	if !present || !validSessionAge(raw) {
		return nil, errors.New("missing or malformed effective session-max-age")
	}
	return &ProvisioningSnapshot{source: source, data: maps.Clone(data), committed: committed, effective: OptionalString{Value: raw, Present: present}}, nil
}

// Value returns selected effective session age, or another originally recorded value.
func (s *ProvisioningSnapshot) Value(name string) (string, bool) {
	if s == nil {
		return "", false
	}
	if name == "session-max-age" {
		return s.effective.Value, s.effective.Present
	}
	value, present := s.data[name]
	return value, present
}

// RecordedValue exposes original presence without filling it from committed settings.
func (s *ProvisioningSnapshot) RecordedValue(name string) (string, bool) {
	if s == nil {
		return "", false
	}
	value, present := s.data[name]
	return value, present
}

// Source returns the original object's identity, revision and complete data digest.
func (s *ProvisioningSnapshot) Source() ObjectVersion { return s.source }

// CheckSource rejects a changed revision, recreated object or changed source values.
func (s *ProvisioningSnapshot) CheckSource(source ObjectVersion) error {
	if s == nil || s.source != source {
		return errors.New("effective provisioning source changed")
	}
	return nil
}

// SameOriginal rejects a retry that substitutes current values or captured committed settings.
func (s *ProvisioningSnapshot) SameOriginal(other *ProvisioningSnapshot) error {
	if s == nil || other == nil || s.committed != other.committed || s.effective != other.effective {
		return errors.New("effective provisioning inputs changed")
	}
	return s.CheckSource(other.source)
}

// MarshalJSON retains the full original record and captured committed input.
func (s ProvisioningSnapshot) MarshalJSON() ([]byte, error) {
	return json.Marshal(provisioningWire{SchemaVersion: 1, Source: s.source, Data: s.data, Committed: s.committed})
}

// UnmarshalJSON validates original provenance and resolves no current environment value.
func (s *ProvisioningSnapshot) UnmarshalJSON(data []byte) error {
	var wire provisioningWire
	if err := strictJSON(data, &wire); err != nil {
		return err
	}
	if wire.SchemaVersion != 1 {
		return errors.New("unsupported effective provisioning snapshot schema")
	}
	parsed, err := NewProvisioningSnapshot(wire.Source, wire.Data, wire.Committed)
	if err != nil {
		return err
	}
	*s = *parsed
	return nil
}
