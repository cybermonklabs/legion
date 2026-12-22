package main

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubappjwt"
	"github.com/sjawhar/envoy/internal/redact"
)

// appKeyFile is the App's key as the file webhookRedeliveryKeyFileEnv names holds it, and the
// client that signs with that key. The sweep reads the file again at the start of each sweep
// (refresh, from the sweeper's Open), as bus reads NATS_SERVICE_TOKEN_FILE at each connect: the
// kubelet rewrites a mounted Secret's file in place within about a minute of the Secret's change,
// so a rotated key signs the requests of the next sweep after that, with no restart. A request
// reads no file and takes no lock, only the client (keyFileGitHub): redeliver checks the gate
// (limitHeld) as the last thing before each request, and the gate's send bound covers the request
// alone, so nothing that can stall may run between the two. A swap replaces the client for the
// requests after it, so a request in flight keeps the key it began with; a githubapp.Client serves
// requests from many goroutines at once.
type appKeyFile struct {
	path string
	// newClient is the client of a key, the PEM auth.AppKey answered (githubapp.New).
	newClient func(pem string) (*githubapp.Client, error)
	// client is the client of the last key the file held that auth.AppKey read.
	client atomic.Pointer[githubapp.Client]

	// mu orders refresh's reads and swaps, and guards read and key.
	mu sync.Mutex
	// read is what the last read of the file found. A read that finds the same changes nothing and
	// logs nothing, so a file that stays unreadable is warned of once.
	read keyFileRead
	// key is the fingerprint of client's key (appKeyFingerprint).
	key string
}

// keyFileRead is one read of the key file: the SHA-256 of its bytes, or why it could not be read.
type keyFileRead struct {
	digest [sha256.Size]byte
	failed string
}

// openAppKeyFile is the key file at path, read once now; the start refuses a file it cannot read
// or whose key auth.AppKey cannot read, naming the setting and the path and quoting none of the
// contents (parse). A value that is itself a key, pasted where the path belongs, is refused
// without being named, since every line about the file names its path.
func openAppKeyFile(path string, newClient func(pem string) (*githubapp.Client, error)) (*appKeyFile, error) {
	if _, err := auth.AppKey(webhookRedeliveryKeyFileEnv, path); err == nil || strings.Contains(path, "-----BEGIN") {
		return nil, fmt.Errorf("%s holds a key where it names a file: set the key in %s, or the path of the file that holds it here",
			webhookRedeliveryKeyFileEnv, webhookRedeliveryKeyEnv)
	}
	file := &appKeyFile{path: path, newClient: newClient}
	data, read := file.readFile()
	if read.failed != "" {
		return nil, fmt.Errorf("%s=%q cannot be read: %s", webhookRedeliveryKeyFileEnv, path, read.failed)
	}
	pem, key, err := file.parse(data)
	if err != nil {
		return nil, err
	}
	client, err := newClient(pem)
	if err != nil {
		return nil, fmt.Errorf("%s=%q: %w", webhookRedeliveryKeyFileEnv, path, err)
	}
	file.read, file.key = read, key
	file.client.Store(client)
	return file, nil
}

// readFile reads the file: its bytes and their digest, or why the read failed in redact.File's
// words, which name no path.
func (f *appKeyFile) readFile() ([]byte, keyFileRead) {
	data, err := os.ReadFile(f.path)
	if err != nil {
		return nil, keyFileRead{failed: redact.File(err).Error()}
	}
	return data, keyFileRead{digest: sha256.Sum256(data)}
}

// parse reads the key in data, the file's bytes, as auth.AppKey reads webhookRedeliveryKeyEnv's
// value: its PEM, and its fingerprint (appKeyFingerprint). A refusal names the setting and the
// path, and quotes none of data.
func (f *appKeyFile) parse(data []byte) (pem, key string, err error) {
	setting := fmt.Sprintf("%s=%q", webhookRedeliveryKeyFileEnv, f.path)
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "", "", fmt.Errorf("%s: the file is empty", setting)
	}
	if pem, err = auth.AppKey(setting, text); err != nil {
		return "", "", err
	}
	return pem, appKeyFingerprint(pem), nil
}

// refresh reads the file again, at the start of each sweep, before the sweep reads its hold or its
// gate or sends GitHub anything (newWebhookRedeliverySweeper). When the file holds other bytes than
// the last read found and a key auth.AppKey reads, other than the key in use, it swaps in that
// key's client, logged at INFO with both keys' fingerprints. When the read fails, or the bytes hold
// no key, it keeps the client of the last key it read, logged at WARN naming the file, once for
// each change of the file; a sweep is never stopped by the file.
func (f *appKeyFile) refresh(logger *slog.Logger) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, read := f.readFile()
	if read == f.read {
		return
	}
	f.read = read
	reason := read.failed
	if reason == "" {
		pem, key, err := f.parse(data)
		if err == nil && key == f.key {
			return
		}
		if err == nil {
			var client *githubapp.Client
			if client, err = f.newClient(pem); err == nil {
				logger.Info("webhook redelivery App key changed: the sweep signs its requests with the key its file holds now",
					slog.String("key_file", f.path), slog.String("public_key_sha256", key), slog.String("previous_public_key_sha256", f.key))
				f.client.Store(client)
				f.key = key
				return
			}
		}
		reason = err.Error()
	}
	logger.Warn("webhook redelivery App key file holds no key the sweep can read: it signs with the last key it read",
		slog.String("key_file", f.path), slog.String("reason", reason), slog.String("public_key_sha256", f.key))
}

// fingerprint is the fingerprint of the key in use (appKeyFingerprint).
func (f *appKeyFile) fingerprint() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.key
}

// keyFileGitHub is the sweep's GitHub (redeliver.GitHub) when the key is in a file: each request
// goes out on the client of the key the last refresh read, taken in one atomic load, so nothing
// between the gate's check and the request reads a file or waits on a lock.
type keyFileGitHub struct {
	file *appKeyFile
}

func (g keyFileGitHub) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	return g.file.client.Load().DeliveryPage(ctx, status, link)
}

func (g keyFileGitHub) Redeliver(ctx context.Context, deliveryID int64) error {
	return g.file.client.Load().Redeliver(ctx, deliveryID)
}

// appKeyFingerprint names the App key pem holds by its public half alone: the first 8 hex digits
// of the SHA-256 of that half in PKIX DER, which `openssl pkey -in key.pem -pubout -outform DER |
// sha256sum` begins with. It is empty for a pem that does not parse, which auth.AppKey refused
// before any caller gets here.
func appKeyFingerprint(pem string) string {
	key, err := githubappjwt.ParseKey(pem)
	if err != nil {
		return ""
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:4])
}
