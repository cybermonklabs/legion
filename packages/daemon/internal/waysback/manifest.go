package waysback

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// ManifestFormat is the only format ReadManifest reads.
const ManifestFormat = 1

// Manifest is what the runner needs to know of the release a rollback goes to: its migrations, the
// outbox kinds its daemon decodes, and for each procedure of packages/daemon/internal/store whether
// the release lacks the change the procedure takes back. `legiond ways-back manifest` builds it
// from a checkout, so a run in a cluster Job needs none.
type Manifest struct {
	Format      int               `json:"format"`
	Revision    string            `json:"revision"`
	Migrations  []int             `json:"migrations"`
	OutboxKinds []string          `json:"outboxKinds"`
	Procedures  []ProcedureAnswer `json:"procedures"`
}

// ProcedureAnswer is a procedure's answer for one target: Applies is true when Feature is not an
// ancestor of the target's revision.
type ProcedureAnswer struct {
	File    string `json:"file"`
	Feature string `json:"feature"`
	Applies bool   `json:"applies"`
}

var (
	fullRevision = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	fullCommit   = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// wireManifest is a manifest as JSON writes it: each key is a pointer, so a key that is missing or
// null reads as nil and is refused, not as a zero value.
type wireManifest struct {
	Format      *int              `json:"format"`
	Revision    *string           `json:"revision"`
	Migrations  *[]int            `json:"migrations"`
	OutboxKinds *[]string         `json:"outboxKinds"`
	Procedures  *[]*wireProcedure `json:"procedures"`
}

type wireProcedure struct {
	File    *string `json:"file"`
	Feature *string `json:"feature"`
	Applies *bool   `json:"applies"`
}

// ReadManifest reads one manifest and refuses a key it does not know, a key that is missing or
// null, and a value it cannot trust.
func ReadManifest(r io.Reader) (Manifest, error) {
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	var wire wireManifest
	if err := decoder.Decode(&wire); err != nil {
		return Manifest{}, fmt.Errorf("read the target manifest: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Manifest{}, errors.New("read the target manifest: it holds more than one JSON value")
	}
	m, err := wire.manifest()
	if err == nil {
		err = m.check()
	}
	if err != nil {
		return Manifest{}, fmt.Errorf("the target manifest %w", err)
	}
	return m, nil
}

func (w wireManifest) manifest() (Manifest, error) {
	for _, key := range []struct {
		name    string
		missing bool
	}{
		{"format", w.Format == nil}, {"revision", w.Revision == nil}, {"migrations", w.Migrations == nil},
		{"outboxKinds", w.OutboxKinds == nil}, {"procedures", w.Procedures == nil},
	} {
		if key.missing {
			return Manifest{}, fmt.Errorf("names no %s: the key is missing or null", key.name)
		}
	}
	m := Manifest{Format: *w.Format, Revision: *w.Revision, Migrations: *w.Migrations, OutboxKinds: *w.OutboxKinds}
	for i, p := range *w.Procedures {
		switch {
		case p == nil:
			return Manifest{}, fmt.Errorf("holds a null procedure at index %d", i)
		case p.File == nil:
			return Manifest{}, fmt.Errorf("holds a procedure answer at index %d with no file", i)
		case p.Feature == nil:
			return Manifest{}, fmt.Errorf("holds the answer for %s with no feature", *p.File)
		case p.Applies == nil:
			return Manifest{}, fmt.Errorf("holds the answer for %s with no applies, so the runner cannot tell whether the procedure runs", *p.File)
		}
		m.Procedures = append(m.Procedures, ProcedureAnswer{File: *p.File, Feature: *p.Feature, Applies: *p.Applies})
	}
	return m, nil
}

func (m Manifest) check() error {
	if m.Format != ManifestFormat {
		return fmt.Errorf("has format %d, and this release reads format %d", m.Format, ManifestFormat)
	}
	if !fullRevision.MatchString(m.Revision) {
		return fmt.Errorf("names the revision %q, which is no full commit", m.Revision)
	}
	if len(m.Migrations) == 0 {
		return errors.New("lists no migration, and every release holds some")
	}
	versions := map[int]bool{}
	for _, version := range m.Migrations {
		switch {
		case version < 1:
			return fmt.Errorf("lists the migration version %d, below 1", version)
		case versions[version]:
			return fmt.Errorf("lists the migration %d twice", version)
		}
		versions[version] = true
	}
	if len(m.OutboxKinds) == 0 {
		return errors.New("lists no outbox kind, and the runner would delete every queued row")
	}
	kinds := map[string]bool{}
	for _, kind := range m.OutboxKinds {
		switch {
		case strings.TrimSpace(kind) == "":
			return errors.New("lists an empty outbox kind")
		case kinds[kind]:
			return fmt.Errorf("lists the outbox kind %q twice", kind)
		}
		kinds[kind] = true
	}
	files := map[string]bool{}
	for _, p := range m.Procedures {
		switch {
		case !strings.HasSuffix(p.File, "_way_back.sql") || strings.ContainsAny(p.File, `/\`):
			return fmt.Errorf("answers for %q, which is no procedure file of packages/daemon/internal/store", p.File)
		case files[p.File]:
			return fmt.Errorf("answers twice for %s", p.File)
		case !fullCommit.MatchString(p.Feature):
			return fmt.Errorf("names the feature commit %q of %s, which is no full commit", p.Feature, p.File)
		}
		files[p.File] = true
	}
	return nil
}

// Encode writes the manifest as one line of JSON.
func (m Manifest) Encode(w io.Writer) error {
	return json.NewEncoder(w).Encode(m)
}
