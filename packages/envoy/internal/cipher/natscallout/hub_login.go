package natscallout

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
)

// Keys are one set of keys with which the service stands at its hub, as files: the seed by which it signs
// in there, the seed that signs its answers, and the one to which a server seals its question. Each comes
// with the name of its setting, for the errors.
type Keys struct {
	SeedFile, IssuerSeedFile, XKeySeedFile          string
	SeedSetting, IssuerSeedSetting, XKeySeedSetting string
}

func (s Settings) readKeys(clickHouseIssuer string) ([]loginKeys, error) {
	sets := []Keys{{
		SeedFile: s.SeedFile, IssuerSeedFile: s.IssuerSeedFile, XKeySeedFile: s.XKeySeedFile,
		SeedSetting: "BROKER_NATS_SEED_FILE", IssuerSeedSetting: "BROKER_NATS_ISSUER_SEED_FILE", XKeySeedSetting: "BROKER_NATS_XKEY_SEED_FILE",
	}}
	if s.Next != nil {
		sets = append(sets, *s.Next)
	}
	keys := make([]loginKeys, len(sets))
	for i, set := range sets {
		var err error
		if keys[i], err = set.read(clickHouseIssuer); err != nil {
			return nil, err
		}
	}
	if first, last := keys[0], keys[len(keys)-1]; first.sealing == last.sealing && first.signing != last.signing {
		return nil, fmt.Errorf("natscallout: %s and %s hold the same key, but %s and %s don't, so every answer would be signed with the first of these; give the next keys a sealing key of their own",
			first.files.XKeySeedSetting, last.files.XKeySeedSetting, first.files.IssuerSeedSetting, last.files.IssuerSeedSetting)
	}
	return keys, nil
}

type loginKeys struct {
	files                  Keys
	issuer, xkey           nkeys.KeyPair
	user, signing, sealing string
}

const shownKeyLength = 8

func (k loginKeys) shown() string { return k.signing[:shownKeyLength] }

const labelOwnKey = "own_key"

func (k Keys) lookup(name string) (value string, set bool) {
	switch name {
	case "NATS_NKEY_SEED_FILE":
		return k.SeedFile, true
	case bus.AllowRemoteEnvVar:
		return "1", true
	}
	return "", false
}

func (k Keys) read(clickHouseIssuer string) (loginKeys, error) {
	issuerPair, err := config.ReadSeedFile(k.IssuerSeedSetting, k.IssuerSeedFile, nkeys.PrefixByteAccount)
	if err != nil {
		return loginKeys{}, err
	}
	issuer, err := newIssuerKey(issuerPair)
	if err != nil {
		return loginKeys{}, fmt.Errorf("natscallout: %s: %w", k.IssuerSeedSetting, err)
	}
	if clickHouseIssuer == issuer.public {
		return loginKeys{}, fmt.Errorf("natscallout: BROKER_NATS_CLICKHOUSE_ISSUER is the public key of %s's seed, which signs every answer; name the key whose seed the deployment holds for ClickHouse's JWTs", k.IssuerSeedSetting)
	}
	curvePair, err := config.ReadSeedFile(k.XKeySeedSetting, k.XKeySeedFile, nkeys.PrefixByteCurve)
	if err != nil {
		return loginKeys{}, err
	}
	xkey, err := newCurveKey(curvePair)
	if err != nil {
		return loginKeys{}, fmt.Errorf("natscallout: %s: %w", k.XKeySeedSetting, err)
	}
	sealing, err := curvePair.PublicKey()
	if err != nil {
		return loginKeys{}, fmt.Errorf("natscallout: %s: %w", k.XKeySeedSetting, err)
	}
	userPair, err := config.ReadSeedFile(k.SeedSetting, k.SeedFile, nkeys.PrefixByteUser)
	if err != nil {
		return loginKeys{}, err
	}
	user, err := userPair.PublicKey()
	if err != nil {
		return loginKeys{}, fmt.Errorf("natscallout: %s: %w", k.SeedSetting, err)
	}
	return loginKeys{files: k, issuer: issuer, xkey: xkey, user: user, signing: issuer.public, sealing: sealing}, nil
}

func unseal(keys []loginKeys, sealed []byte, server string) (opened []byte, by loginKeys, err error) {
	for _, by = range keys {
		if opened, err = by.xkey.Open(sealed, server); err == nil {
			return opened, by, nil
		}
	}
	return nil, by, err
}

// hubLogin is the service's connection with one set of its keys: what the hub says of these keys, and the
// queue that they hold there.
type hubLogin struct {
	next    bool
	keys    string
	dial    func() (*nats.Conn, error)
	hub     *natsHub
	status  *loginStatus
	stop    context.CancelFunc
	stopped chan struct{}
}

func (l *hubLogin) follow(run func(context.Context)) {
	ctx, stop := context.WithCancel(context.Background())
	l.stop, l.stopped = stop, make(chan struct{})
	go func() {
		defer close(l.stopped)
		run(ctx)
	}()
}

func (l *hubLogin) leave() {
	l.hub.leave(func() {
		l.stop()
		<-l.stopped
	})
}

// state reads a refused key from the hub itself, as LoginReady does: the login loop tells of it only after the
// lock on the connection that it waits for.
func (l *hubLogin) state() LoginState {
	if !l.hub.refusedKey().IsZero() {
		return LoginState{Level: noLevel, Refused: true}
	}
	state, _, _ := l.status.read()
	return state
}

func (l *hubLogin) answering(ctx context.Context) (level int, err error) {
	waited, waitedOn := false, uint64(0)
	for {
		state, answered, changed := l.status.read()
		if epoch, connected, _ := l.hub.Connection(); state.Level != noLevel && connected && epoch == answered {
			if waited && waitedOn == epoch {
				return state.Level, nil
			}
			if err := l.hub.awaitLeft(ctx); err != nil {
				return noLevel, err
			}
			waited, waitedOn = true, epoch
			continue
		}
		if _, failed := l.hub.firstTry(); failed != nil {
			return noLevel, failed
		}
		select {
		case <-ctx.Done():
			return noLevel, ctx.Err()
		case <-changed:
		}
	}
}
