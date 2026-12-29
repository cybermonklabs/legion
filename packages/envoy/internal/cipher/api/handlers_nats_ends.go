package api

import (
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/identity"
)

// NATSEnds is what the route that ends a pod or an account needs beside NATSHold.
type NATSEnds struct {
	Store   ends.Store
	On      bool
	Account func(text string) (account identity.Account, kubernetes bool, err error)
}
