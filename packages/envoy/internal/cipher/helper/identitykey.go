package helper

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fileowner"
)

const identityKeyPEMType = "PRIVATE KEY"

const IdentityKeyNamed = "the helper's identity key (~/.config/agent-secrets/identity-key.pem under HOME)"

func LoadOrMakeIdentityKey(path string) (key *ecdsa.PrivateKey, made bool, err error) {
	key, err = loadIdentityKey(path)
	switch {
	case err == nil:
		return key, false, nil
	case !errors.Is(err, os.ErrNotExist):
		return nil, false, err
	}
	key, err = proof.NewKey()
	if err != nil {
		return nil, false, fmt.Errorf("make this machine's key: %w", err)
	}
	switch kept, err := keepIdentityKey(path, key); {
	case err != nil:
		return nil, false, err
	case kept:
		return key, true, nil
	}
	key, err = loadIdentityKey(path)
	return key, false, err
}

func loadIdentityKey(path string) (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fileError("read", IdentityKeyNamed, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fileError("stat", IdentityKeyNamed, err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("%s is mode %04o, which lets others read the key this machine's launcher credential is bound to; run chmod 600 on it", IdentityKeyNamed, perm)
	}
	if uid, ok := fileowner.Of(info); ok && uid != os.Getuid() {
		return nil, fmt.Errorf("%s is owned by uid %d, not this user (uid %d); remove it, or run the helper as its owner, and chmod 600 it", IdentityKeyNamed, uid, os.Getuid())
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != identityKeyPEMType {
		return nil, fmt.Errorf("%s is no %s PEM block; remove it and the helper makes a new key", IdentityKeyNamed, identityKeyPEMType)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s is not a PKCS#8 key; remove it and the helper makes a new key", IdentityKeyNamed)
	}
	key, _ := parsed.(*ecdsa.PrivateKey)
	if key == nil || key.Curve == nil || key.Curve.Params().Name != "P-256" {
		return nil, fmt.Errorf("%s is not a P-256 ECDSA key; remove it and the helper makes a new key", IdentityKeyNamed)
	}
	return key, nil
}

func keepIdentityKey(path string, key *ecdsa.PrivateKey) (kept bool, err error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return false, err
	}
	defer func() {
		if err != nil {
			err = fileError("keep", IdentityKeyNamed, err)
		}
	}()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	out, err := os.CreateTemp(dir, ".identity-key-*.pem.tmp")
	if err != nil {
		return false, err
	}
	defer os.Remove(out.Name())
	if _, err := out.Write(pem.EncodeToMemory(&pem.Block{Type: identityKeyPEMType, Bytes: der})); err != nil {
		out.Close()
		return false, err
	}
	if err := errors.Join(out.Sync(), out.Close()); err != nil {
		return false, err
	}
	if err := os.Link(out.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, err
	}
	d, err := os.Open(dir)
	if err != nil {
		return false, err
	}
	return true, errors.Join(d.Sync(), d.Close())
}
