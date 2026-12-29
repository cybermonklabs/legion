package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

const (
	machineCacheLock   = "lock"
	googleAudienceFile = "google-exchange-audience"
)

var errLockWouldBlock = errors.New("the machine cache lock is held")

func machineCacheDir() string {
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		home := homeGetenv("HOME")
		if home == "" {
			return ""
		}
		state = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(state, "agent-secrets", "machine")
}

func machineCacheHolds(dir string) bool {
	return dir != "" && exists(filepath.Join(dir, keyFile)) && exists(filepath.Join(dir, enrollmentFile))
}

const (
	machineCacheName         = "the machine cache (${XDG_STATE_HOME:-$HOME/.local/state}/agent-secrets/machine)"
	machineCacheKeyFile      = "key.pem in " + machineCacheName
	machineCacheEnrollment   = "the enrollment file in " + machineCacheName
	machineCacheAudienceFile = googleAudienceFile + " in " + machineCacheName
)

func readMachineCache() (*fileSigner, error) {
	dir := machineCacheDir()
	if !machineCacheHolds(dir) {
		return nil, nil
	}
	unlock, err := lockMachineCache(dir, false, true)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return readMachineCacheHeld(dir)
}

func readMachineCacheHeld(dir string) (*fileSigner, error) {
	if !machineCacheHolds(dir) {
		return nil, nil
	}
	key, err := loadKey(filepath.Join(dir, keyFile), machineCacheKeyFile)
	if err != nil {
		return nil, err
	}
	id, err := readEnrollment(filepath.Join(dir, enrollmentFile), machineCacheEnrollment)
	if err != nil {
		return nil, err
	}
	return &fileSigner{key: key, enrollmentID: id, register: machineReregister}, nil
}

func readMachineCacheNow() (*fileSigner, error) {
	dir := machineCacheDir()
	if !machineCacheHolds(dir) {
		return nil, absent("%s holds no session", machineCacheName)
	}
	unlock, err := lockMachineCache(dir, false, false)
	switch {
	case errors.Is(err, errLockWouldBlock):
		return nil, absent("another command is registering this machine's session in %s", machineCacheName)
	case err != nil:
		return nil, err
	}
	defer unlock()
	signer, err := readMachineCacheHeld(dir)
	switch {
	case err != nil:
		return nil, err
	case signer == nil:
		return nil, absent("%s holds no session", machineCacheName)
	}
	signer.register = func(context.Context, string) (*ecdsa.PrivateKey, string, error) {
		return nil, "", fmt.Errorf("this machine's session in %s is not live; this secret form does not trade a machine identity here: run agent-secrets self", machineCacheName)
	}
	return signer, nil
}

func registerMachine(ctx context.Context, stale string) (*fileSigner, error) {
	dir := machineCacheDir()
	if dir == "" {
		identity, skipped, err := machineSource(ctx, false)
		switch {
		case err != nil:
			return nil, err
		case identity == nil:
			return nil, absent("%s", joinSkipped(skipped))
		}
		return nil, fmt.Errorf("this machine proves %s, and its session has nowhere to be kept: neither XDG_STATE_HOME nor HOME names a directory, and the password database gives this user no home", identity.Describe())
	}
	if err := ensureMachineCacheDir(dir); err != nil {
		return nil, err
	}
	unlock, err := lockMachineCache(dir, true, true)
	if err != nil {
		return nil, err
	}
	defer unlock()
	cached, err := readMachineCacheHeld(dir)
	if err != nil {
		return nil, err
	}
	if cached != nil && cached.enrollmentID != stale {
		return cached, nil
	}
	identity, skipped, err := machineSource(ctx, true)
	if err != nil {
		return nil, err
	}
	if identity == nil {
		return nil, absent("%s", joinSkipped(skipped))
	}
	key, err := proof.NewKey()
	if err != nil {
		return nil, err
	}
	id, err := registerMachineSession(ctx, dir, identity, key)
	if err != nil {
		return nil, err
	}
	return &fileSigner{key: key, enrollmentID: id, register: machineReregister}, nil
}

func machineReregister(ctx context.Context, stale string) (*ecdsa.PrivateKey, string, error) {
	signer, err := registerMachine(ctx, stale)
	if errors.Is(err, errSourceAbsent) {
		return nil, "", fmt.Errorf("this machine's session in %s is not live, and the machine proves no identity to register it again: %v", machineCacheName, err)
	}
	if err != nil {
		return nil, "", err
	}
	return signer.key, signer.enrollmentID, nil
}

func writeMachineCache(dir string, key *ecdsa.PrivateKey, enrollmentID string) error {
	pemBytes, err := encodeKeyPEM(key)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(dir, keyFile), pemBytes); err != nil {
		return fmt.Errorf("write %s: %w", machineCacheKeyFile, redact.File(err))
	}
	if err := writeFileAtomic(filepath.Join(dir, enrollmentFile), []byte(enrollmentID+"\n")); err != nil {
		return fmt.Errorf("write %s: %w", machineCacheEnrollment, redact.File(err))
	}
	return nil
}

func ensureMachineCacheDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make %s: %w", machineCacheName, redact.File(err))
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("hold %s to this user: %w", machineCacheName, redact.File(err))
	}
	return nil
}

// lockMachineCache takes the flock of the machine cache dir's lock file (lockFile), exclusive to
// register a session and shared to read one. wait is false only for a held lookup.
func lockMachineCache(dir string, exclusive, wait bool) (func(), error) {
	return lockFile(filepath.Join(dir, machineCacheLock), exclusive, wait)
}

func registerMachineSession(ctx context.Context, dir string, identity cipherclient.Source, key *ecdsa.PrivateKey) (string, error) {
	base := brokerBaseURL()
	if base.Empty() {
		return "", fmt.Errorf("this machine proves %s, so %s must name the secrets broker it proves it to", identity.Describe(), brokerURLVar)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		return "", err
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: base, Key: key, Subject: identity,
		Session: cipherclient.TradeSession(os.Getenv, ""), HTTP: cipherclient.HTTPClient(),
		UserAgent: brokerUserAgent,
	})
	if err != nil {
		return "", err
	}
	token, err := client.Token(ctx)
	if err != nil {
		return "", err
	}
	if token.CredentialID == "" {
		return "", errors.New("the broker took this machine's identity but named no launcher credential, so no session can be registered under it")
	}
	enrollmentID, err := enrollUnderCredential(ctx, base, key, thumbprint, token.CredentialID, "this machine")
	if err != nil {
		return "", err
	}
	if err := writeMachineCache(dir, key, enrollmentID); err != nil {
		return "", err
	}
	return enrollmentID, nil
}

func checkGoogleAudience(base cipheraddr.Address, audience string) error {
	dir := machineCacheDir()
	if dir == "" {
		return nil
	}
	kept, err := readTrimmed(filepath.Join(dir, googleAudienceFile))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("read %s: %w", machineCacheAudienceFile, redact.File(err))
	}
	return sameGoogleAudience(base, audience, kept)
}

func keepGoogleAudience(base cipheraddr.Address, audience string) error {
	dir := machineCacheDir()
	if dir == "" {
		return nil
	}
	if err := ensureMachineCacheDir(dir); err != nil {
		return err
	}
	kept, err := keepFirst(filepath.Join(dir, googleAudienceFile), audience)
	if err != nil {
		return fmt.Errorf("keep the broker's Google exchange audience in %s: %w", machineCacheAudienceFile, redact.File(err))
	}
	return sameGoogleAudience(base, audience, kept)
}

func sameGoogleAudience(base cipheraddr.Address, audience, kept string) error {
	if kept != audience {
		return fmt.Errorf("the broker at %s names %s as its Google exchange audience, and this machine first read %s there (kept in %s): a broker's audience does not change, so this machine mints no identity token for another one. If the broker's audience did change, remove %s and run the command again",
			base, base.Words(strconv.Quote(audience)), base.Words(strconv.Quote(kept)), machineCacheAudienceFile, machineCacheAudienceFile)
	}
	return nil
}

func keepFirst(path, value string) (string, error) {
	unlock, err := lockFile(path+".lock", true, true)
	if err != nil {
		return "", err
	}
	defer unlock()
	kept, err := readTrimmed(path)
	if err == nil {
		return kept, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := writeFileAtomic(path, []byte(value+"\n")); err != nil {
		return "", err
	}
	return value, nil
}

func migrateKeyDirMachineSession(keyDir string) error {
	marker := filepath.Join(keyDir, machineSessionMarker)
	if !exists(marker) {
		return nil
	}
	cache := machineCacheDir()
	if cache == "" {
		return fmt.Errorf("%s holds a machine session to move to the machine cache, and neither XDG_STATE_HOME nor HOME names a directory for it, nor does the password database give this user a home", keyDirName())
	}
	if err := ensureMachineCacheDir(cache); err != nil {
		return err
	}
	unlock, err := lockMachineCache(cache, true, true)
	if err != nil {
		return err
	}
	defer unlock()
	if !exists(marker) {
		return nil
	}
	keep := !machineCacheHolds(cache)
	for _, name := range []string{keyFile, enrollmentFile} {
		src := filepath.Join(keyDir, name)
		if !exists(src) {
			continue
		}
		if keep {
			if err := moveFile(src, filepath.Join(cache, name)); err != nil {
				return fmt.Errorf("move this machine's session from %s to %s: %w", keyDirName(), machineCacheName, redact.File(err))
			}
			continue
		}
		if err := os.Remove(src); err != nil {
			return fmt.Errorf("remove the machine session %s held, which %s replaces: %w", keyDirName(), machineCacheName, redact.File(err))
		}
	}
	if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the %s marker in %s: %w", machineSessionMarker, keyDirName(), redact.File(err))
	}
	return nil
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return os.Chmod(dst, 0o600)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(dst, data); err != nil {
		return err
	}
	return os.Remove(src)
}
