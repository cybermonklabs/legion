//go:build !cipher_renew_trace

package main

import (
	"context"
	"io"
	"time"
)

type renewalTrace struct{}

func newRenewalTrace(string) renewalTrace                             { return renewalTrace{} }
func (*renewalTrace) attempt(error)                                   {}
func (*renewalTrace) answer(context.Context, error, time.Time, error) {}
func (*renewalTrace) now(time.Time)                                   {}
func (*renewalTrace) sleep(time.Duration)                             {}
func (*renewalTrace) wake(error)                                      {}
func flushRenewalTrace(io.Writer)                                     {}
