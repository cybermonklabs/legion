package singlenode

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/nats-io/nkeys"
)

// keyKind is a kind of key that init makes: what a refusal calls it, and how nkeys makes and reads one.
type keyKind struct {
	name   string
	prefix nkeys.PrefixByte
	create func() (nkeys.KeyPair, error)
	read   func(seed []byte) (nkeys.KeyPair, error)
}

var (
	userKey    = keyKind{"a user", nkeys.PrefixByteUser, nkeys.CreateUser, nkeys.FromSeed}
	accountKey = keyKind{"an account", nkeys.PrefixByteAccount, nkeys.CreateAccount, nkeys.FromSeed}
	curveKey   = keyKind{"a curve key", nkeys.PrefixByteCurve, nkeys.CreateCurveKeys, nkeys.FromCurveSeed}
)

// keep returns the public key of the seed in the file path, and makes a new one where the file is missing.
func (k keyKind) keep(path string, o owner, log io.Writer) (string, error) {
	kept, err := os.ReadFile(path)
	if err == nil {
		public, err := k.public(kept)
		if err != nil {
			return "", fmt.Errorf("%s: %w; for a new one, delete it, run init again and restart the hub", path, err)
		}
		_, _ = fmt.Fprintf(log, "kept %s\n", path)
		return public, own(path, o, 0o600)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	pair, err := k.create()
	if err != nil {
		return "", fmt.Errorf("make %s: %w", path, err)
	}
	seed, err := pair.Seed()
	if err != nil {
		return "", fmt.Errorf("make %s: %w", path, err)
	}
	public, err := k.public(seed)
	if err != nil {
		return "", fmt.Errorf("make %s: %w", path, err)
	}
	return public, write(path, seed, o, 0o600, log)
}

func (k keyKind) public(seed []byte) (string, error) {
	refused := fmt.Errorf("holds no seed of %s", k.name)
	seed = bytes.TrimSpace(seed)
	prefix, _, err := nkeys.DecodeSeed(seed)
	if err != nil || prefix != k.prefix {
		return "", refused
	}
	pair, err := k.read(seed)
	if err != nil {
		return "", refused
	}
	return pair.PublicKey()
}
