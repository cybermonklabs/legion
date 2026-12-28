package kmssign_test

import (
	"bytes"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/kmssign/kmssigntest"
)

func TestSealerRoundTripsAndBindsItsAAD(t *testing.T) {
	t.Parallel()
	const key = "projects/acme/locations/global/keyRings/broker/cryptoKeys/login-chains"
	server := kmssigntest.Start(t)
	server.AddSealingKey(key)
	sealer := server.Client().Sealer(key)
	ctx := t.Context()
	plain, aad := []byte("synthetic login pair"), []byte("login chain A")
	sealed, err := sealer.Seal(ctx, plain, aad)
	if err != nil || bytes.Equal(sealed, plain) {
		t.Fatalf("seal did not produce ciphertext: %v", err)
	}
	opened, err := sealer.Open(ctx, sealed, aad)
	if err != nil || !bytes.Equal(opened, plain) {
		t.Fatalf("open did not return the original plaintext: %v", err)
	}
	if _, err := sealer.Open(ctx, sealed, []byte("login chain B")); err == nil {
		t.Fatal("opened ciphertext under another chain's AAD")
	}
	server.SetSealingFault(kmssigntest.SealedCRCWrong)
	if _, err := sealer.Seal(ctx, plain, aad); err == nil {
		t.Fatal("accepted ciphertext with an incorrect CRC32C")
	}
	server.SetSealingFault(kmssigntest.OpenedCRCWrong)
	if _, err := sealer.Open(ctx, sealed, aad); err == nil {
		t.Fatal("accepted plaintext with an incorrect CRC32C")
	}
	server.SetSealingFault(kmssigntest.AADUnverified)
	if _, err := sealer.Seal(ctx, plain, aad); err == nil {
		t.Fatal("accepted encryption without verification of the AAD checksum")
	}
}
