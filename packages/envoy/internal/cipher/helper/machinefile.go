package helper

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fileowner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

type MachineFile struct {
	Key          *ecdsa.PrivateKey
	CredentialID string
	ExpiresAt    time.Time
	RefreshToken string
}

// machineFileJSON is the file's shape: the key is its PKCS#8 DER, base64 (standard, padded).
type machineFileJSON struct {
	Key          string    `json:"key"`
	CredentialID string    `json:"credential_id"`
	ExpiresAt    time.Time `json:"expires_at"`
	RefreshToken string    `json:"refresh_token"`
}

const MachineFileNamed = "the machine file AGENT_SECRETS_MACHINE_FILE names (default ~/.config/agent-secrets/machine.json)"

func fileError(doing, named string, err error) error {
	return fmt.Errorf("%s %s: %w", doing, named, redact.File(err))
}

func decodeKeyDER(encoded string) (any, error) {
	der, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	return x509.ParsePKCS8PrivateKey(der)
}

func encodeKeyDER(key *ecdsa.PrivateKey) (string, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(der), nil
}

func LoadMachineFile(path string) (*MachineFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fileError("read", MachineFileNamed, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fileError("stat", MachineFileNamed, err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("%s is mode %04o, which lets others read the machine's key; run chmod 600 on it", MachineFileNamed, perm)
	}
	if uid, ok := fileowner.Of(info); ok && uid != os.Getuid() {
		return nil, fmt.Errorf("%s is owned by uid %d, not this user (uid %d); remove it, or run the helper as its owner, and chmod 600 it", MachineFileNamed, uid, os.Getuid())
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var raw machineFileJSON
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("%s is not a machine login: it does not read as one JSON object of the login's fields", MachineFileNamed)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: data after its one JSON object", MachineFileNamed)
	}
	parsed, err := decodeKeyDER(raw.Key)
	if err != nil {
		return nil, fmt.Errorf("%s: key is not a base64 PKCS#8 key", MachineFileNamed)
	}
	key, _ := parsed.(*ecdsa.PrivateKey)
	f := &MachineFile{Key: key, CredentialID: raw.CredentialID, ExpiresAt: raw.ExpiresAt, RefreshToken: raw.RefreshToken}
	if err := f.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", MachineFileNamed, err)
	}
	return f, nil
}

func (f *MachineFile) validate() error {
	if f.CredentialID == "" || f.RefreshToken == "" || f.ExpiresAt.IsZero() {
		return errors.New("credential_id, expires_at and refresh_token are all required")
	}
	if f.Key == nil || f.Key.Curve == nil || f.Key.Curve.Params().Name != "P-256" {
		return errors.New("key is not a P-256 ECDSA key")
	}
	return nil
}

func (f *MachineFile) Save(path string) error {
	return f.save(path, (*os.File).Write)
}

func (f *MachineFile) save(path string, write func(*os.File, []byte) (int, error)) error {
	if err := f.validate(); err != nil {
		return fmt.Errorf("%s: %w", MachineFileNamed, err)
	}
	encoded, err := encodeKeyDER(f.Key)
	if err != nil {
		return err
	}
	data, err := json.Marshal(machineFileJSON{
		Key: encoded, CredentialID: f.CredentialID,
		ExpiresAt: f.ExpiresAt.UTC(), RefreshToken: f.RefreshToken,
	})
	if err != nil {
		return err
	}
	if err := replaceFile(path, data, write); err != nil {
		return fileError("save", MachineFileNamed, err)
	}
	return nil
}

const machineTempPattern = ".machine-*.json.tmp"

func replaceFile(path string, data []byte, write func(*os.File, []byte) (int, error)) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	out, err := os.CreateTemp(dir, machineTempPattern)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = out.Close()
			_ = os.Remove(out.Name())
		}
	}()
	if _, err := write(out, data); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(out.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

func RemoveMachineFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fileError("remove", MachineFileNamed, err)
	}
	return nil
}

func RemoveLeftoverMachineTemps(path string) error {
	dir := filepath.Dir(path)
	entries, _ := os.ReadDir(dir)
	prefix, suffix, _ := strings.Cut(machineTempPattern, "*")
	var errs []error
	for _, entry := range entries {
		if name := entry.Name(); strings.HasPrefix(name, prefix) && strings.HasSuffix(name, suffix) {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, fileError("remove a temporary file a save left beside", MachineFileNamed, err))
			}
		}
	}
	return errors.Join(errs...)
}
