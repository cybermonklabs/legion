package topology

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

func readAcquisitionFile(ctx context.Context, path string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, namedPipe, err := openAcquisitionFile(path)
	if err != nil {
		return nil, err
	}
	if file.SetReadDeadline(time.Time{}) == nil {
		done, err := ownAcquisitionRead(ctx)
		if err != nil {
			_ = file.Close()
			return nil, err
		}
		defer done()
		closed := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			_ = file.Close()
			close(closed)
		})
		defer func() {
			if !stop() {
				<-closed
			}
		}()
	}
	defer file.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	contents, err := readAcquisitionContents(file, namedPipe)
	if canceled := ctx.Err(); canceled != nil {
		clear(contents)
		return nil, canceled
	}
	if err != nil {
		clear(contents)
		return nil, err
	}
	return contents, nil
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

func acquisitionSeed(ctx context.Context, path string) (nats.Option, error) {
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
		key, err := read(ctx)
		if err != nil {
			return nil, fmt.Errorf("unable to extract key pair from file %q: %w", path, err)
		}
		defer key.Wipe()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return key.Sign(nonce)
	}), nil
}
