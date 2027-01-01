//go:build testhooks

package envoybus

import "context"

// RenewLoginForTest renews the login of r's connection now, as its keeper does (natscred.Renew).
func (r *Rooms) RenewLoginForTest(ctx context.Context) bool { return r.rooms.RenewLoginForTest(ctx) }
