//go:build !cipher_no_gcp

package backends

import "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"

var _ = register(gcp.Backend{})
