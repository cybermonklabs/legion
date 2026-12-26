package topology

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/redact"
)

func readAcquisitionFile(ctx context.Context, path string) ([]byte, error) {
	if err := acquisitionPhase(ctx, false); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	namedPipe := info.Mode()&os.ModeNamedPipe != 0
	interruptible := namedPipe && file.SetReadDeadline(time.Time{}) == nil
	stop := context.AfterFunc(ctx, func() { _ = file.Close() })
	defer stop()
	if err := acquisitionPhase(ctx, interruptible); err != nil {
		return nil, err
	}
	contents, err := readAcquisitionContents(file, namedPipe)
	if canceled := ctx.Err(); canceled != nil {
		return nil, canceled
	}
	return contents, err
}

func readAcquisitionToken(ctx context.Context, path string) (string, error) {
	contents, err := readAcquisitionFile(ctx, path)
	if err != nil {
		return "", fmt.Errorf("natscred: --token-file names a service token file that could not be read: %w", redact.File(err))
	}
	token := strings.TrimSpace(string(contents))
	if token == "" {
		return "", fmt.Errorf("natscred: the service token file %s, which --token-file names, is empty", path)
	}
	return token, nil
}

func acquisitionSeed(ctx context.Context, dialer *acquisitionDialer, path string, bounded bool) (nats.Option, error) {
	if !bounded {
		return nats.NkeyOptionFromSeed(path)
	}
	read := func(ctx context.Context) (nkeys.KeyPair, error) {
		contents, err := readAcquisitionFile(ctx, path)
		if err != nil {
			return nil, fmt.Errorf("nats: %w", err)
		}
		defer clear(contents)
		return nkeys.ParseDecoratedNKey(contents)
	}
	key, err := read(ctx)
	if err != nil {
		return nil, err
	}
	defer key.Wipe()
	public, err := key.PublicKey()
	if err != nil {
		return nil, err
	}
	if !nkeys.IsValidPublicUserKey(public) {
		return nil, errors.New("nats: Not a valid nkey user seed")
	}
	return nats.Nkey(public, func(nonce []byte) ([]byte, error) {
		signCtx := dialer.context()
		key, err := read(signCtx)
		if err != nil {
			return nil, fmt.Errorf("unable to extract key pair from file %q: %w", path, err)
		}
		defer key.Wipe()
		if err := acquisitionPhase(signCtx, true); err != nil {
			return nil, err
		}
		return key.Sign(nonce)
	}), nil
}
