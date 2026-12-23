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

type appKeyFile struct {
	path      string
	newClient func(pem string) (*githubapp.Client, error)
	client    atomic.Pointer[githubapp.Client]

	mu   sync.Mutex
	read keyFileRead
	key  string
}

type keyFileRead struct {
	digest [sha256.Size]byte
	failed string
}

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

func (f *appKeyFile) readFile() ([]byte, keyFileRead) {
	data, err := os.ReadFile(f.path)
	if err != nil {
		return nil, keyFileRead{failed: redact.File(err).Error()}
	}
	return data, keyFileRead{digest: sha256.Sum256(data)}
}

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

func (f *appKeyFile) fingerprint() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.key
}

type keyFileGitHub struct {
	file *appKeyFile
}

func (g keyFileGitHub) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	return g.file.client.Load().DeliveryPage(ctx, status, link)
}

func (g keyFileGitHub) Redeliver(ctx context.Context, deliveryID int64) error {
	return g.file.client.Load().Redeliver(ctx, deliveryID)
}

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
