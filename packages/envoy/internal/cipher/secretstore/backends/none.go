//go:build !cipher_no_none

package backends

import "github.com/sjawhar/envoy/internal/cipher/secretstore/none"

var _ = register(none.Backend{})
