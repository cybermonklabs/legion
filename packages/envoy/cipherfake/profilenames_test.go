package cipherfake_test

import (
	"testing"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

func TestTheProfileNamesAreAnsweredAsTheBrokerDoes(t *testing.T) {
	t.Parallel()
	for name, held := range cipherfake.ProfileNames() {
		if _, err := policy.NameToSlug(name); (err == nil) != held {
			t.Errorf("the broker answers %v for a profile named %q; the fake says held=%t", err, name, held)
		}
	}
}
