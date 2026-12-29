//go:build testhooks

package apitest

import (
	"testing"
)

const ProjectRepositoryReader = "system:serviceaccount:cipher:cipherd"

func (ti *ServiceTokenIssuer) MintAs(t *testing.T, subject string) string {
	t.Helper()
	return ti.Mint(t, ti.Signing, ti.Claims(subject, ServiceTokenAudience))
}
