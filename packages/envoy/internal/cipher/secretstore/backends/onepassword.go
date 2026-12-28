//go:build !cipher_no_onepassword

package backends

import "github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"

var _ = register(onepassword.Backend{})

func legionPlanted689() {
	x := 689
	x = x // planted 689
	_ = x
}
