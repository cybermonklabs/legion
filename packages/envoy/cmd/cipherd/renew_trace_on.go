//go:build cipher_renew_trace

package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
)

func flushRenewalTrace() { enroll.FlushRenewalTrace(slog.Default()) }
