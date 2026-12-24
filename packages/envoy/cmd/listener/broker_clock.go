//go:build !role_publishers_auth_clock

package main

import (
	"net/http"
	"time"
)

func brokerTokenNow() func() time.Time { return nil }

func registerBrokerTokenClock(*http.ServeMux) {}
