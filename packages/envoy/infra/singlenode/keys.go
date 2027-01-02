package singlenode

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nats-io/nkeys"
)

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

type keyFile struct {
	kind   keyKind
	path   string
	user   int
	seed   []byte
	isNew  bool
	public string
}

func (f *keyFile) open() error {
	var err error
	f.seed, err = os.ReadFile(f.path)
	if f.isNew = errors.Is(err, fs.ErrNotExist); f.isNew {
		f.seed, err = f.kind.newSeed()
	}
	if err != nil {
		return err
	}
	if f.public, err = f.kind.public(f.seed); err != nil {
		return fmt.Errorf("%s: %w; for a new one, delete it, run init again and restart the hub", f.path, err)
	}
	return nil
}

func (f *keyFile) save(log io.Writer) error {
	if err := own(filepath.Dir(f.path), f.user, 0o700); err != nil {
		return err
	}
	if f.isNew {
		return write(f.path, f.seed, f.user, 0o600, log)
	}
	_, _ = fmt.Fprintf(log, "kept %s\n", f.path)
	return own(f.path, f.user, 0o600)
}

func (k keyKind) newSeed() ([]byte, error) {
	pair, err := k.create()
	if err != nil {
		return nil, fmt.Errorf("make the seed of %s: %w", k.name, err)
	}
	return pair.Seed()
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
