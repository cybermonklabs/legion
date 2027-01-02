package cipherclient

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/redact"
)

// ErrNoPodLock is a platform with no flock, on which nothing serializes the enrolments of one
// directory.
var ErrNoPodLock = errors.New("this platform has no flock to serialize a pod's enrollments on")

// PodKeyDir is the directory a pod keeps its key and enrollment in, and Named the words that name
// it in a line, as the setting that names it.
type PodKeyDir struct {
	Path  string
	Named string
}

// PodKeyWaitRecord is enrollment.wait: the key the enrolment made and when, and the projects it
// asked for, while no enrollment of that key is known. The wait for a lost key's enrollment runs
// from Made, so a run that ends and starts again waits no longer in all.
type PodKeyWaitRecord struct {
	Thumbprint string    `json:"thumbprint"`
	Made       time.Time `json:"made"`
	Projects   []string  `json:"projects"`
}

func (d PodKeyDir) keyFile() string { return PodKeyFile + " in " + d.Named }

// Load reads the key in the directory, nil where there is none. made is when the enrolment made
// it, while the record of its wait names it and the same projects and no enrollment of it is
// known; otherwise zero. A record dated after now dates from now, so a step of the wall clock
// moves no deadline.
func (d PodKeyDir) Load(projects []string, now time.Time) (key *ecdsa.PrivateKey, thumbprint string, made time.Time, err error) {
	path := filepath.Join(d.Path, PodKeyFile)
	if !podFileExists(path) {
		return nil, "", time.Time{}, nil
	}
	if key, err = LoadPEMKey(path, d.keyFile()); err != nil {
		return nil, "", time.Time{}, err
	}
	if thumbprint, err = proof.Thumbprint(&key.PublicKey); err != nil {
		return nil, "", time.Time{}, fmt.Errorf("thumbprint: %w", err)
	}
	wait, ok := d.KeyWait()
	switch {
	case !ok || wait.Thumbprint != thumbprint || podFileExists(filepath.Join(d.Path, PodEnrollmentFile)):
		return key, thumbprint, time.Time{}, nil
	case !slices.Equal(wait.Projects, projects):
		if err := os.Remove(filepath.Join(d.Path, PodKeyWaitFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, "", time.Time{}, fmt.Errorf("remove %s in %s, which names other projects than this run asks for: %w", PodKeyWaitFile, d.Named, redact.File(err))
		}
		return key, thumbprint, time.Time{}, nil
	}
	if wait.Made.After(now) {
		wait.Made = now.UTC()
		if err := d.writeKeyWait(wait); err != nil {
			return nil, "", time.Time{}, err
		}
		return key, thumbprint, now, nil
	}
	return key, thumbprint, wait.Made, nil
}

// KeyWait reads the record of the key's wait, false where there is none or it is not one.
func (d PodKeyDir) KeyWait() (PodKeyWaitRecord, bool) {
	data, err := os.ReadFile(filepath.Join(d.Path, PodKeyWaitFile))
	if err != nil {
		return PodKeyWaitRecord{}, false
	}
	var wait PodKeyWaitRecord
	if json.Unmarshal(data, &wait) != nil || wait.Thumbprint == "" || wait.Made.IsZero() {
		return PodKeyWaitRecord{}, false
	}
	return wait, true
}

// Make makes a key in the directory, made at now for projects. It records the key's wait before
// it writes the key, and removes the enrollment id of the key it replaces.
func (d PodKeyDir) Make(now time.Time, projects []string) (key *ecdsa.PrivateKey, thumbprint string, err error) {
	if err := os.MkdirAll(d.Path, 0o700); err != nil {
		return nil, "", fmt.Errorf("make %s: %w", d.Named, redact.File(err))
	}
	if key, err = proof.NewKey(); err != nil {
		return nil, "", fmt.Errorf("generate key: %w", err)
	}
	if thumbprint, err = proof.Thumbprint(&key.PublicKey); err != nil {
		return nil, "", fmt.Errorf("thumbprint: %w", err)
	}
	pemBytes, err := EncodePEMKey(key)
	if err != nil {
		return nil, "", err
	}
	if err := d.writeKeyWait(PodKeyWaitRecord{Thumbprint: thumbprint, Made: now.UTC(), Projects: projects}); err != nil {
		return nil, "", err
	}
	if err := os.Remove(filepath.Join(d.Path, PodEnrollmentFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("remove the %s of the key that is gone from %s: %w", PodEnrollmentFile, d.Named, redact.File(err))
	}
	if err := WriteFileAtomic(filepath.Join(d.Path, PodKeyFile), pemBytes); err != nil {
		return nil, "", fmt.Errorf("write %s: %w", d.keyFile(), redact.File(err))
	}
	return key, thumbprint, nil
}

// Restore writes key to key.pem where that file is missing or holds another key. An enrolment of
// a key held in memory names that key's enrollment in the directory, and a reader signs its
// calls with the key.pem beside it. As Make does, it first removes the enrollment file, which
// names the enrollment of the key it replaces: a reader then never finds key beside another
// key's enrollment, also where the enrolment fails to write its own after this.
func (d PodKeyDir) Restore(key *ecdsa.PrivateKey) error {
	path := filepath.Join(d.Path, PodKeyFile)
	if held, err := LoadPEMKey(path, d.keyFile()); err == nil && held.Equal(key) {
		return nil
	}
	pemBytes, err := EncodePEMKey(key)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(d.Path, PodEnrollmentFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the %s of the key that %s no longer holds: %w", PodEnrollmentFile, d.keyFile(), redact.File(err))
	}
	if err := WriteFileAtomic(path, pemBytes); err != nil {
		return fmt.Errorf("write %s: %w", d.keyFile(), redact.File(err))
	}
	return nil
}

func (d PodKeyDir) writeKeyWait(wait PodKeyWaitRecord) error {
	data, err := json.Marshal(wait)
	if err != nil {
		return err
	}
	if err := WriteFileAtomic(filepath.Join(d.Path, PodKeyWaitFile), append(data, '\n')); err != nil {
		return fmt.Errorf("write %s in %s: %w", PodKeyWaitFile, d.Named, redact.File(err))
	}
	return nil
}

// EncodePEMKey is key as key.pem holds it: PKCS#8 in a PEM block.
func EncodePEMKey(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("marshal key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// LoadPEMKey reads the key in path, which name names in an error.
func LoadPEMKey(path, name string) (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, redact.File(err))
	}
	return ParsePEMKey(data, name)
}

// ParsePEMKey reads a key in the form EncodePEMKey writes.
func ParsePEMKey(data []byte, name string) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("%s: not a PEM file", name)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: not a PKCS#8 private key", name)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s: not an ECDSA private key", name)
	}
	return key, nil
}

// WriteFileAtomic writes data to path, readable by its owner alone, through a file beside it that
// it renames: a reader finds the old file or the new one, never a part.
func WriteFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func podFileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
