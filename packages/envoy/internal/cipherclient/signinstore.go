package cipherclient

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

const (
	PersonVar     = "AGENT_SECRETS_PERSON"
	SignInCommand = "agent-secrets login"
)

var ErrNoSignIn = errors.New("nobody is signed in on this machine; " + Hint(FailureNoSignIn))

const SignInStoreName = "the sign-in store (" + SignInDirVar + ", or $XDG_STATE_HOME/agent-secrets/signins where it is unset)"

type SignInRecord struct {
	Person       string    `json:"person"`
	Issuer       string    `json:"issuer"`
	ClientID     string    `json:"client_id"`
	RefreshToken string    `json:"refresh_token"`
	BoxKey       string    `json:"box_key"`
	Thumbprint   string    `json:"thumbprint"`
	EnrollmentID string    `json:"enrollment_id,omitempty"`
	SignedInAt   time.Time `json:"signed_in_at"`

	path string
}

func (r SignInRecord) Key() (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(r.BoxKey))
	if block == nil {
		return nil, fmt.Errorf("%s's sign-in holds no PEM box key", r.Person)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s's box key is not a PKCS#8 private key", r.Person)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s's box key is not an ECDSA private key", r.Person)
	}
	return key, nil
}

type SignInStore struct {
	Dir string
}

func (s SignInStore) Path(person string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(person))))
	return filepath.Join(s.Dir, hex.EncodeToString(sum[:])+".json")
}

func (s SignInStore) RenewalDir(person string) string {
	return strings.TrimSuffix(s.Path(person), ".json") + ".renewal"
}

func (s SignInStore) Write(record SignInRecord) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("make %s: %w", SignInStoreName, redact.File(err))
	}
	if err := os.Chmod(s.Dir, 0o700); err != nil {
		return fmt.Errorf("hold %s to this person's own user: %w", SignInStoreName, redact.File(err))
	}
	raw, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(s.Path(record.Person), append(raw, '\n')); err != nil {
		return fmt.Errorf("keep %s's sign-in in %s: %w", record.Person, SignInStoreName, redact.File(err))
	}
	return nil
}

func (s SignInStore) Read(path string) (SignInRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return SignInRecord{}, fmt.Errorf("read a sign-in in %s: %w", SignInStoreName, redact.File(err))
	}
	var record SignInRecord
	if json.Unmarshal(raw, &record) != nil {
		return SignInRecord{}, WithHint(fmt.Errorf("a sign-in in %s is not a sign-in record", SignInStoreName), FailureNoSignIn)
	}
	if record.Person == "" || record.RefreshToken == "" || record.BoxKey == "" {
		return SignInRecord{}, WithHint(fmt.Errorf("a sign-in in %s names no person, no refresh token or no box key", SignInStoreName), FailureNoSignIn)
	}
	record.path = path
	return record, nil
}

func (s SignInStore) List() ([]SignInRecord, error) {
	entries, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", SignInStoreName, redact.File(err))
	}
	var records []SignInRecord
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		record, err := s.Read(filepath.Join(s.Dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	slices.SortFunc(records, func(a, b SignInRecord) int { return strings.Compare(a.Person, b.Person) })
	return records, nil
}

func (s SignInStore) Choose(person string) (SignInRecord, error) {
	records, err := s.List()
	if err != nil {
		return SignInRecord{}, err
	}
	person = strings.ToLower(strings.TrimSpace(person))
	switch {
	case len(records) == 0:
		return SignInRecord{}, ErrNoSignIn
	case person != "":
		for _, record := range records {
			if strings.EqualFold(record.Person, person) {
				return record, nil
			}
		}
		return SignInRecord{}, WithHint(fmt.Errorf("%s names nobody signed in on this machine; signed in here: %s",
			PersonVar, namesOf(records)), FailureNoSignIn)
	case len(records) == 1:
		return records[0], nil
	default:
		return SignInRecord{}, fmt.Errorf("%d people are signed in on this machine (%s), so this session must say which one it acts for: set %s to one of them",
			len(records), namesOf(records), PersonVar)
	}
}

func namesOf(records []SignInRecord) string {
	names := make([]string, len(records))
	for i, record := range records {
		names[i] = record.Person
	}
	return strings.Join(names, ", ")
}

func writeFileAtomic(path string, data []byte) error {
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
