package signedrecord_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
)

// firstFormSig is the signature the build before the paused consumers wrote over firstFormRow.
const firstFormSig = "_oEsEvOrTOY.VUwSzON4XTeQwLuJOSQPS7W21VCo-M_4au4VDnQ8UsHyXJxGMxKxV8CokwL72SLNc54rlYPPWQN5ioEX58h_Cw"

var firstFormSignedAt = time.Date(2026, 12, 25, 1, 2, 3, 456789000, time.UTC)

func firstFormRow(paused ...signedrecord.PausedConsumer) []string {
	return signedrecord.HoldRow(41, "held", "h-fixed", firstFormSignedAt, paused...)
}

func fixedKey() ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
}

// verifiesBeforeTheList is the hold row's verification in a build from before the paused
// consumers: five lines under one tag, whatever else its row carries.
func verifiesBeforeTheList(key ed25519.PublicKey, sig string, gen uint64, phase, holdID string, signedAt time.Time) bool {
	_, encoded, _ := strings.Cut(sig, ".")
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	lines := []string{"nats-hold-v1", strconv.FormatUint(gen, 10), phase, holdID, signedAt.UTC().Format(time.RFC3339Nano)}
	return err == nil && ed25519.Verify(key, []byte(strings.Join(lines, "\n")), raw)
}

func TestARowWithNoPausedConsumersSignsAsBeforeTheList(t *testing.T) {
	key := fixedKey()
	keys := []ed25519.PublicKey{key.Public().(ed25519.PublicKey)}
	if sig := sign(t, key, firstFormRow()); sig != firstFormSig {
		t.Errorf("a row with no paused consumers signs %s, want the earlier build's %s", sig, firstFormSig)
	}
	if err := signedrecord.Verify(keys, firstFormSig, firstFormRow()); err != nil {
		t.Errorf("the earlier build's row does not verify: %v", err)
	}
}

func TestAnEarlierBuildTakesARowWithNoListAndRefusesOneWithAList(t *testing.T) {
	key := fixedKey()
	public := key.Public().(ed25519.PublicKey)
	earlier := func(sig string) bool {
		return verifiesBeforeTheList(public, sig, 41, "held", "h-fixed", firstFormSignedAt)
	}
	if !earlier(firstFormSig) {
		t.Fatal("the earlier build's verification refuses the earlier build's own signature")
	}
	if !earlier(sign(t, key, firstFormRow())) {
		t.Error("the earlier build refuses a row with no paused consumers that this build signs")
	}
	if earlier(sign(t, key, firstFormRow(signedrecord.PausedConsumer{Stream: "ENVOY_NOTIFICATIONS", Consumer: "dispatch"}))) {
		t.Error("the earlier build takes a row with a paused consumer as the row with none")
	}
}

func TestARowsPausedConsumersAreSignedWhateverTheirOrder(t *testing.T) {
	operator, operatorKey := newKey(t)
	keys := []ed25519.PublicKey{operator}
	a := signedrecord.PausedConsumer{Stream: "ENVOY_CONTROL", Consumer: "dispatch"}
	b := signedrecord.PausedConsumer{Stream: "ENVOY_NOTIFICATIONS", Consumer: "clickhouse"}
	c := signedrecord.PausedConsumer{Stream: "ENVOY_NOTIFICATIONS", Consumer: "dispatch"}
	given := []signedrecord.PausedConsumer{c, a, b}
	sig := sign(t, operatorKey, firstFormRow(given...))
	if !slices.Equal(given, []signedrecord.PausedConsumer{c, a, b}) {
		t.Errorf("HoldRow reordered its caller's list: %v", given)
	}
	if err := signedrecord.Verify(keys, sig, firstFormRow(a, b, c)); err != nil {
		t.Errorf("the row with the same consumers in another order does not verify: %v", err)
	}
	for name, lines := range map[string][]string{
		"no paused consumer":                           firstFormRow(),
		"one consumer fewer":                           firstFormRow(a, b),
		"another consumer":                             firstFormRow(a, b, signedrecord.PausedConsumer{Stream: c.Stream, Consumer: "other"}),
		"a stream's name in place of a consumer's":     firstFormRow(a, b, signedrecord.PausedConsumer{Stream: c.Consumer, Consumer: c.Stream}),
		"one consumer more":                            firstFormRow(a, b, c, signedrecord.PausedConsumer{Stream: "ENVOY_CI_EVENTS", Consumer: "dispatch"}),
		"the two names of a consumer joined into one":  firstFormRow(a, b, signedrecord.PausedConsumer{Stream: c.Stream + "." + c.Consumer}),
		"the consumers, under the tag of no consumers": append([]string{"nats-hold-v1"}, firstFormRow(a, b, c)[1:]...),
	} {
		if err := signedrecord.Verify(keys, sig, lines); !errors.Is(err, signedrecord.ErrBadSignature) {
			t.Errorf("a row with %s verified under the signature of %v: %v", name, given, err)
		}
	}
}

func TestSamePausedConsumers(t *testing.T) {
	a := signedrecord.PausedConsumer{Stream: "s", Consumer: "a"}
	b := signedrecord.PausedConsumer{Stream: "s", Consumer: "b"}
	for _, row := range []struct {
		name        string
		left, right []signedrecord.PausedConsumer
		same        bool
	}{
		{"nil and empty", nil, []signedrecord.PausedConsumer{}, true},
		{"another order", []signedrecord.PausedConsumer{a, b}, []signedrecord.PausedConsumer{b, a}, true},
		{"one missing", []signedrecord.PausedConsumer{a, b}, []signedrecord.PausedConsumer{a}, false},
		{"another one", []signedrecord.PausedConsumer{a}, []signedrecord.PausedConsumer{b}, false},
	} {
		if same := signedrecord.SamePausedConsumers(row.left, row.right); same != row.same {
			t.Errorf("%s: SamePausedConsumers answered %v, want %v", row.name, same, row.same)
		}
	}
}
