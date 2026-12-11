//go:build !role_publishers_auth_clock

package main

import (
	"net/http"
	"time"
)

// Ordinary builds leave ciphertoken's clock at its time.Now default and add no fixture route.
func brokerTokenNow() func() time.Time { return nil }

func registerBrokerTokenClock(*http.ServeMux) {}
