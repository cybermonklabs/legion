//go:build !cipher_renew_trace

package enroll

import "time"

type renewalTrace struct{}

func beginRenewalTrace(string) renewalTrace           { return renewalTrace{} }
func (renewalTrace) exec(time.Time, time.Time, error) {}
func (renewalTrace) commit(error)                     {}
func (renewalTrace) end()                             {}
