package judge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// checkAdmitted is the check a run makes last before the model: every key it would ask the model
// about is named in the admitted-keys file with the guidance digest of the guidance the model would
// be shown, the run's own model id and its own prompt digest (R8). A key the file does not so name
// hands the request to its person with no model call.
const checkAdmitted = "admitted"

// AdmittedFile is the admitted-keys file's form (R8), which cipher-judge replay writes (--admitted)
// and cipher-judge serve reads (JUDGE_ADMITTED_FILE): each key that passed its replay, with the
// digest of the guidance it passed under, the model and prompt digest it passed with, and the
// report file's digest.
type AdmittedFile struct {
	Version int           `json:"version"`
	Keys    []AdmittedKey `json:"keys"`
}

// AdmittedKey is one key of the admitted-keys file. Each digest is Digest's form: "sha256:" and
// lowercase hex over exact bytes.
type AdmittedKey struct {
	Name           string `json:"name"`
	GuidanceDigest string `json:"guidance_digest"`
	Model          string `json:"model"`
	PromptDigest   string `json:"prompt_digest"`
	ReportSHA256   string `json:"report_sha256"`
}

// admittedVersion is the one version of the file's form.
const admittedVersion = 1

// Admitted is the admitted-keys file a judge reads, as it stood at its last read: ReadAdmitted
// reads it once, and serve reads it again before each poll when its modification time has moved
// (refresh). A nil Admitted admits no key.
type Admitted struct {
	path string
	// initialOnly is cipherd's in-process gate (InitialOnly): it reads no file and admits only the
	// initial sources, each requested as itself.
	initialOnly bool

	mu sync.Mutex
	// modified is the file's modification time at the last read, and keys what it named then; a
	// read that failed after the first leaves keys empty, so a file that cannot be read admits
	// nothing until it can.
	modified time.Time
	keys     map[string]AdmittedKey
}

// InitialSources are the two source identities INFRA-1356 authorized for the first activation of
// cipherd's in-process judge, the only keys that judge may ask its model about before the switch
// to cipher-judge serve.
var InitialSources = []string{"AIRLOCK_JUDGE_PROBE", "DATADOG_DISPATCH_RUM_READ"}

// InitialOnly is the gate of cipherd's in-process judge (R14): it reads no admitted-keys file, and
// its legacy settings are no admitted entry. It admits a key only when its name is one of
// InitialSources and the broker resolves it to that same stored secret: the name itself, or an
// own-name profile over it. Another name, an alias of either, or either name served from another
// source goes to its person with no model call, whatever the key's guidance or the model says.
func InitialOnly() *Admitted { return &Admitted{initialOnly: true} }

// ReadAdmitted reads the admitted-keys file at path, refusing a file that cannot be read, is not of
// the file's form, or names a key twice.
func ReadAdmitted(path string) (*Admitted, error) {
	a := &Admitted{path: path}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read the admitted-keys file: %w", err)
	}
	keys, err := readAdmittedKeys(path)
	if err != nil {
		return nil, err
	}
	a.modified, a.keys = info.ModTime(), keys
	return a, nil
}

// readAdmittedKeys reads the file at path into its keys by name.
func readAdmittedKeys(path string) (map[string]AdmittedKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the admitted-keys file: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var file AdmittedFile
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("the admitted-keys file %s: %w", path, err)
	}
	if file.Version != admittedVersion {
		return nil, fmt.Errorf("the admitted-keys file %s is of version %d, not %d", path, file.Version, admittedVersion)
	}
	keys := make(map[string]AdmittedKey, len(file.Keys))
	for _, k := range file.Keys {
		if _, twice := keys[k.Name]; twice || k.Name == "" {
			return nil, fmt.Errorf("the admitted-keys file %s names the key %q twice, or a key with no name", path, k.Name)
		}
		keys[k.Name] = k
	}
	return keys, nil
}

// refresh reads the file again when its modification time differs from the last read's. A file
// that can no longer be read, or that is no longer of the file's form, admits nothing until a read
// of it succeeds, and says so in one ERROR line at each failed read.
func (a *Admitted) refresh() {
	if a == nil || a.path == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	info, err := os.Stat(a.path)
	if err != nil {
		if a.keys != nil {
			slog.Error("judge: the admitted-keys file could not be read; no key is admitted until it can", "file", a.path, "err", err)
		}
		a.modified, a.keys = time.Time{}, nil
		return
	}
	if info.ModTime().Equal(a.modified) {
		return
	}
	a.modified = info.ModTime()
	keys, err := readAdmittedKeys(a.path)
	if err != nil {
		slog.Error("judge: the admitted-keys file could not be read; no key is admitted until it can", "file", a.path, "err", err)
		a.keys = nil
		return
	}
	a.keys = keys
	slog.Info("judge: read the admitted-keys file", "file", a.path, "keys", len(keys))
}

// admits answers whether the file names key with the digest of the guidance the model would be
// shown, which must also be the guidance digest cipherd answered, with model, the run's model id,
// and with the run's own prompt digest (PromptDigest); and, where it does not, why.
func (a *Admitted) admits(key wire.JudgeKey, model string) (bool, string) {
	if a == nil {
		return false, "no admitted-keys file is read, so no key is admitted"
	}
	if a.initialOnly {
		switch {
		case !slices.Contains(InitialSources, key.Name):
			return false, fmt.Sprintf("%s is not one of the in-process judge's initial sources (%s)", key.Name, strings.Join(InitialSources, ", "))
		case key.Source != "" && key.Source != key.Name:
			return false, fmt.Sprintf("%s is served from %s, not from itself, and the in-process judge asks its model only about an initial source served as itself", key.Name, key.Source)
		}
		return true, ""
	}
	a.mu.Lock()
	entry, named := a.keys[key.Name]
	a.mu.Unlock()
	digest := Digest([]byte(key.Guidance))
	switch {
	case !named:
		return false, fmt.Sprintf("%s is not in the admitted-keys file", key.Name)
	case key.GuidanceDigest != digest:
		return false, fmt.Sprintf("cipherd answered %s's guidance with the digest %s, which is not its digest %s", key.Name, key.GuidanceDigest, digest)
	case entry.GuidanceDigest != digest:
		return false, fmt.Sprintf("%s was admitted under the guidance digest %s, not %s, the digest of its guidance now", key.Name, entry.GuidanceDigest, digest)
	case entry.Model != model:
		return false, fmt.Sprintf("%s was admitted for the model %s, not %s, this judge's", key.Name, entry.Model, model)
	case entry.PromptDigest != PromptDigest():
		return false, fmt.Sprintf("%s was admitted under the prompt digest %s, not %s, this judge's", key.Name, entry.PromptDigest, PromptDigest())
	}
	return true, ""
}

// admittedAs is an Admitted that names key alone, under its guidance now, for model and this
// judge's prompt: the judge a replay and the hostile set decide with (Again), which decide the
// key as the live judge would once the file named it.
func admittedAs(key Key, model string) *Admitted {
	return &Admitted{keys: map[string]AdmittedKey{key.Name: {
		Name: key.Name, GuidanceDigest: Digest([]byte(key.Guidance)), Model: model, PromptDigest: PromptDigest(),
	}}}
}
