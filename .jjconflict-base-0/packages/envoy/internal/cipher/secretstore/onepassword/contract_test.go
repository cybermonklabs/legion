package onepassword_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

func TestTheStoreContractOverTheFake(t *testing.T) {
	secretstoretest.StoreContract(t, "onepassword", func(*testing.T) secretstoretest.StoreRig {
		at := clocktest.New(time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC))
		fake := &onepasswordtest.Fake{Now: at.Now}
		return onepasswordtest.StoreRig(fake, testVault, testPrefix, at.Now, func(_ *testing.T, d time.Duration) { at.Advance(d) })
	})
}
