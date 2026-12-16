package bussig

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// StoreRetention is how long the notification stream keeps a message. Once a lane's cutover is
// that far past, no message stored before it can remain, so a message that claims to be is
// refused whatever store time it names: a session's plugin reads the store time from a frame
// header it cannot trust.
const StoreRetention = contracts.DeliveryDuplicateWindow

// LaneTrust is what a reader trusts on one lane: its keys, and the instant from which a message
// stored then or later must carry a valid signature, zero while the lane only counts.
type LaneTrust struct {
	Keys       Keys
	SignedFrom time.Time
}

// Trust is a reader's trust on every lane.
type Trust struct {
	// Revision names the values: twelve hex characters of their SHA-256.
	Revision string
	lanes    map[string]LaneTrust
}

func newTrust(lanes map[string]LaneTrust) Trust {
	var text strings.Builder
	for _, lane := range Lanes() {
		held := lanes[lane.Name]
		text.WriteString(lane.Name + "\n" + strings.Join(held.Keys.IDs(), ",") + "\n" + signedFromText(held.SignedFrom) + "\n")
	}
	sum := sha256.Sum256([]byte(text.String()))
	return Trust{Revision: hex.EncodeToString(sum[:])[:12], lanes: lanes}
}

// Lane is t's trust on lane l.
func (t Trust) Lane(l Lane) LaneTrust { return t.lanes[l.Name] }

// Wire is t as the listener answers it to a session's plugin.
func (t Trust) Wire() listenerwire.BusTrust {
	wire := listenerwire.BusTrust{Revision: t.Revision, Lanes: map[string]listenerwire.BusTrustLane{}}
	for _, lane := range Lanes() {
		held := t.lanes[lane.Name]
		wire.Lanes[lane.Name] = listenerwire.BusTrustLane{Keys: held.Keys.IDs(), SignedFrom: signedFromText(held.SignedFrom)}
	}
	return wire
}

// LoadTrust reads a trust directory: per lane, the file named KeysName, a key list (ParseKeys),
// and the file named SignedFromName, the lane's cutover as RFC 3339 in UTC ending in Z to the
// millisecond at most, or empty for none. Surrounding white space is ignored, and a missing file
// reads as empty. A value not in its form, a cutover on a lane with no key and a directory that
// is not there are refused: a reader never runs on a trust it half read.
//
// It reads through a handle on dir, and in a ConfigMap volume through a handle on the one
// generation ..data names, and reads again when, once the read is done, dir names another
// directory, ..data another generation, or that name another directory: the kubelet deletes the
// old generation after its swap, and a file read across that would be missing, and so empty, in a
// trust no generation held. The handles stay open through the check, so no inode can be reused
// under it. Outside Kubernetes, a writer that changes several files at once replaces the
// directory or lays it out as the kubelet does.
func LoadTrust(dir string) (Trust, error) {
	for {
		if trust, settled, err := loadTrustOnce(dir); settled {
			return trust, err
		}
	}
}

// loadTrustOnce reads dir once, and reports unsettled when what it read moved under the read.
func loadTrustOnce(dir string) (Trust, bool, error) {
	// An open of a named pipe waits for its writer, so only a directory is opened.
	if info, err := os.Stat(dir); err != nil {
		return Trust{}, true, fmt.Errorf("the bus trust directory %s: %w", dir, err)
	} else if !info.IsDir() {
		return Trust{}, true, fmt.Errorf("the bus trust directory %s is not a directory", dir)
	}
	top, err := os.OpenRoot(dir)
	if err != nil {
		return Trust{}, true, fmt.Errorf("the bus trust directory %s: %w", dir, err)
	}
	defer func() { _ = top.Close() }()
	held, err := top.Stat(".")
	if err != nil {
		return Trust{}, true, fmt.Errorf("the bus trust directory %s: %w", dir, err)
	}
	at := place{dir: dir, top: top, held: held}
	from := top
	at.generation, err = top.Readlink(kubeletDataLink)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		at.generation = ""
	case err != nil:
		return Trust{}, true, fmt.Errorf("the bus trust directory's %s: %w", kubeletDataLink, err)
	default:
		if info, err := top.Stat(at.generation); err == nil && !info.IsDir() {
			return Trust{}, !at.moved(), fmt.Errorf("the bus trust generation %s is not a directory", at.generation)
		}
		generation, err := top.OpenRoot(at.generation)
		if err != nil {
			return Trust{}, !at.moved(), fmt.Errorf("the bus trust generation %s: %w", at.generation, err)
		}
		defer func() { _ = generation.Close() }()
		if at.heldGeneration, err = generation.Stat("."); err != nil {
			return Trust{}, !at.moved(), fmt.Errorf("the bus trust generation %s: %w", at.generation, err)
		}
		from = generation
	}
	trust, err := readTrust(from)
	return trust, !at.moved(), err
}

// place is what a read of a trust directory held: the directory, and the generation ..data named.
type place struct {
	dir            string
	top            *os.Root
	held           fs.FileInfo
	generation     string
	heldGeneration fs.FileInfo
}

// moved is whether dir no longer names the directory held, or ..data no longer names the
// generation held, or names none where it named none.
func (p place) moved() bool {
	now, err := os.Stat(p.dir)
	if err != nil || !os.SameFile(p.held, now) {
		return true
	}
	after, err := p.top.Readlink(kubeletDataLink)
	if p.generation == "" {
		return !errors.Is(err, fs.ErrNotExist)
	}
	if err != nil || after != p.generation {
		return true
	}
	if p.heldGeneration == nil {
		return false
	}
	current, err := p.top.Stat(p.generation)
	return err != nil || !os.SameFile(p.heldGeneration, current)
}

func readTrust(root *os.Root) (Trust, error) {
	lanes := map[string]LaneTrust{}
	for _, lane := range Lanes() {
		keysText, err := readTrustFile(root, lane.KeysName)
		if err != nil {
			return Trust{}, err
		}
		keys, err := ParseKeys(keysText)
		if err != nil {
			return Trust{}, fmt.Errorf("%s: %w", lane.KeysName, err)
		}
		held := LaneTrust{Keys: keys}
		if lane.SignedFromName != "" {
			text, err := readTrustFile(root, lane.SignedFromName)
			if err != nil {
				return Trust{}, err
			}
			if held.SignedFrom, err = parseSignedFrom(text); err != nil {
				return Trust{}, fmt.Errorf("%s: %w", lane.SignedFromName, err)
			}
			if !held.SignedFrom.IsZero() && keys.Len() == 0 {
				return Trust{}, fmt.Errorf("%s names a cutover but %s lists no key: every message of the lane would be refused", lane.SignedFromName, lane.KeysName)
			}
		}
		lanes[lane.Name] = held
	}
	return newTrust(lanes), nil
}

func readTrustFile(root *os.Root, name string) (string, error) {
	text, err := root.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the bus trust file %s: %w", name, err)
	}
	return strings.TrimSpace(string(text)), nil
}

// signedFromForm is a cutover's one spelling, which every reader, the TypeScript twin's included,
// reads alike: RFC 3339 in UTC, ending in Z, to the millisecond at most.
var signedFromForm = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,3})?Z$`)

func parseSignedFrom(text string) (time.Time, error) {
	if text == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || !signedFromForm.MatchString(text) {
		return time.Time{}, fmt.Errorf("the cutover %q is not RFC 3339 in UTC ending in Z, to the millisecond at most", text)
	}
	return at, nil
}

func signedFromText(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}
