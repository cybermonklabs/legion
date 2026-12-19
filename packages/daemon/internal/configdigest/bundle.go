package configdigest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/config"
)

var (
	// ErrMalformedJSON is a manifest, ConfigMaps or inputs file that is not UTF-8 JSON of its
	// schema: a field the schema does not name (an inputs entry that carries a value among them),
	// a null where an array goes, or more than one JSON value.
	ErrMalformedJSON = errors.New("a bundle file is not the UTF-8 JSON its schema describes")
	// ErrSchemaVersion is a manifest whose schema_version is not 1.
	ErrSchemaVersion = errors.New("the manifest's schema_version is not 1")
	// ErrMissingField is an empty project, producer_commit or after case's family.
	ErrMissingField = errors.New("a field the manifest requires is empty")
	// ErrDuplicateFamily is two after cases of one family.
	ErrDuplicateFamily = errors.New("two after cases name one family")
	// ErrPayloadPath is a payload path that is empty, absolute or holds a ".." element.
	ErrPayloadPath = errors.New("a payload path is not a relative path beneath the manifest's directory")
	// ErrOmittedInput is a consumed input the payload's inputs do not name.
	ErrOmittedInput = errors.New("the inputs omit a consumed input")
	// ErrUnconsumedInput is a reference that names no consumed input, a consumed key at another
	// destination among them.
	ErrUnconsumedInput = errors.New("the inputs name an input the pods do not consume")
	// ErrDuplicateReference is a reference the payload's inputs hold twice.
	ErrDuplicateReference = errors.New("the inputs name one input twice")
	// ErrDigestMismatch is a configured config_digest, or none, that is not the canonical digest
	// of the consumed inputs.
	ErrDigestMismatch = errors.New("the configured config_digest is not the canonical digest of the consumed inputs")
)

// Manifest is a bundle's manifest file as the producer writes it.
type Manifest struct {
	SchemaVersion  int          `json:"schema_version"`
	Project        string       `json:"project"`
	ProducerCommit string       `json:"producer_commit"`
	Before         Files        `json:"before"`
	After          []AfterFiles `json:"after"`
}

// Files are one payload's files, each a path relative to the manifest's directory: the rendered
// legion.yaml, a JSON array of the full v1 ConfigMap objects, and a JSON array of Input references.
type Files struct {
	LegionYAML string `json:"legion_yaml"`
	ConfigMaps string `json:"configmaps"`
	Inputs     string `json:"inputs"`
}

// AfterFiles is an after case: the payload the producer renders with Family's startup data changed.
type AfterFiles struct {
	Family string `json:"family"`
	Files
}

// Payload is one payload as validated: its configured config_digest, which is the canonical digest
// of Records, and the records its pods consume, sorted.
type Payload struct {
	Digest  string
	Records []Record
}

// Bundle is a validated bundle: its manifest, its before payload, and its after payloads in the
// manifest's order.
type Bundle struct {
	Manifest Manifest
	Before   Payload
	After    []Payload
}

// ReadBundle reads the bundle whose manifest is at path and validates it whole, before and every
// after case, as it stands: it substitutes nothing and writes no digest. Each payload's legion.yaml
// is read by the daemon's own reader of the kubernetes block (config.ReadKubernetesFile), its
// consumed records are resolved against its ConfigMaps (Records), its references must name those
// records exactly, and its configured config_digest must be their canonical digest. The references
// are compared before the digest, so a list that omits a consumed input is refused even where the
// configured digest is the shortened list's. Every payload's refusals are returned, joined.
func ReadBundle(path string) (Bundle, error) {
	var manifest Manifest
	if err := readJSON(path, &manifest); err != nil {
		return Bundle{}, err
	}
	if err := checkManifest(manifest); err != nil {
		return Bundle{}, fmt.Errorf("%s: %w", path, err)
	}
	directory := filepath.Dir(path)
	bundle := Bundle{Manifest: manifest, After: make([]Payload, len(manifest.After))}
	var refusals []error
	var err error
	if bundle.Before, err = readPayload(directory, manifest.Before); err != nil {
		refusals = append(refusals, fmt.Errorf("before: %w", err))
	}
	for i, after := range manifest.After {
		if bundle.After[i], err = readPayload(directory, after.Files); err != nil {
			refusals = append(refusals, fmt.Errorf("after case %s: %w", after.Family, err))
		}
	}
	if err := errors.Join(refusals...); err != nil {
		return Bundle{}, fmt.Errorf("%s: %w", path, err)
	}
	return bundle, nil
}

// checkManifest is every refusal of the manifest's own fields, joined.
func checkManifest(m Manifest) error {
	var refusals []error
	if m.SchemaVersion != 1 {
		refusals = append(refusals, fmt.Errorf("%w: it is %d", ErrSchemaVersion, m.SchemaVersion))
	}
	if strings.TrimSpace(m.Project) == "" {
		refusals = append(refusals, fmt.Errorf("%w: project", ErrMissingField))
	}
	if strings.TrimSpace(m.ProducerCommit) == "" {
		refusals = append(refusals, fmt.Errorf("%w: producer_commit", ErrMissingField))
	}
	if m.After == nil {
		refusals = append(refusals, fmt.Errorf("%w: after must be an array", ErrMalformedJSON))
	}
	refusals = append(refusals, checkFiles("before", m.Before)...)
	families := make(map[string]bool, len(m.After))
	for i, after := range m.After {
		name := fmt.Sprintf("after[%d]", i)
		switch {
		case strings.TrimSpace(after.Family) == "":
			refusals = append(refusals, fmt.Errorf("%w: %s.family", ErrMissingField, name))
		case families[after.Family]:
			refusals = append(refusals, fmt.Errorf("%w: %q", ErrDuplicateFamily, after.Family))
		}
		families[after.Family] = true
		refusals = append(refusals, checkFiles(name, after.Files)...)
	}
	return errors.Join(refusals...)
}

func checkFiles(name string, files Files) []error {
	var refusals []error
	for _, file := range [...]struct{ field, path string }{
		{"legion_yaml", files.LegionYAML}, {"configmaps", files.ConfigMaps}, {"inputs", files.Inputs},
	} {
		// IsLocal accepts paths such as "nested/../file"; the bundle contract does not.
		if !filepath.IsLocal(file.path) || slices.Contains(strings.Split(filepath.ToSlash(file.path), "/"), "..") {
			refusals = append(refusals, fmt.Errorf("%w: %s.%s is %q", ErrPayloadPath, name, file.field, file.path))
		}
	}
	return refusals
}

func readPayload(directory string, files Files) (Payload, error) {
	block, err := config.ReadKubernetesFile(filepath.Join(directory, files.LegionYAML))
	if err != nil {
		return Payload{}, err
	}
	objects, err := readArray[corev1.ConfigMap](filepath.Join(directory, files.ConfigMaps))
	if err != nil {
		return Payload{}, err
	}
	inputs, err := readArray[Input](filepath.Join(directory, files.Inputs))
	if err != nil {
		return Payload{}, err
	}
	records, err := Records(block.Namespace, block.Pod.Volumes, block.Pod.VolumeMounts, objects)
	if err != nil {
		return Payload{}, err
	}
	digest, err := Digest(records)
	if err != nil {
		return Payload{}, err
	}
	if err := checkReferences(records, inputs); err != nil {
		return Payload{}, err
	}
	switch configured := block.Pod.ConfigDigest; {
	case configured == "":
		return Payload{}, fmt.Errorf("%w: %s sets none, and the consumed inputs' is %s", ErrDigestMismatch, files.LegionYAML, digest)
	case configured != digest:
		return Payload{}, fmt.Errorf("%w: %s sets %s, and the consumed inputs' is %s", ErrDigestMismatch, files.LegionYAML, configured, digest)
	}
	return Payload{Digest: digest, Records: records}, nil
}

// checkReferences compares a payload's references with the inputs its records consume, as sets:
// each reference names a consumed input, once, and every consumed input is named. Every refusal is
// returned, joined.
func checkReferences(records []Record, references []Input) error {
	consumed := make(map[Input]bool, len(records))
	for _, r := range records {
		consumed[r.Input] = true
	}
	named := make(map[Input]bool, len(references))
	var refusals []error
	for _, reference := range references {
		switch {
		case named[reference]:
			refusals = append(refusals, fmt.Errorf("%w: %s", ErrDuplicateReference, reference))
		case !consumed[reference]:
			refusals = append(refusals, fmt.Errorf("%w: %s", ErrUnconsumedInput, reference))
		}
		named[reference] = true
	}
	for _, r := range records {
		if !named[r.Input] {
			refusals = append(refusals, fmt.Errorf("%w: %s", ErrOmittedInput, r.Input))
		}
	}
	return errors.Join(refusals...)
}

// readArray is the JSON array in the file at path, refused where the file holds null.
func readArray[T any](path string) ([]T, error) {
	var values []T
	if err := readJSON(path, &values); err != nil {
		return nil, err
	}
	if values == nil {
		return nil, fmt.Errorf("%w: %s holds null, not an array", ErrMalformedJSON, path)
	}
	return values, nil
}

// readJSON decodes the one JSON value of the UTF-8 file at path into value, refusing a field value
// has none of.
func readJSON(path string, value any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if !utf8.Valid(raw) {
		return fmt.Errorf("%w: %s is not UTF-8", ErrMalformedJSON, path)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrMalformedJSON, path, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("%w: %s holds more than one JSON value", ErrMalformedJSON, path)
	}
	return nil
}
