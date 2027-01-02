//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
)

func StatesSession(id string, roles ...string) envoytest.Session {
	session := envoytest.Live(id, "the session "+id, "steer")
	session.Dir, session.MachineID, session.Host, session.Roles = "/w/"+id, "listener-a", "host-"+id, roles
	return session
}
