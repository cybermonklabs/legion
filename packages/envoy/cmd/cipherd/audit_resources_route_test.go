//go:build multiprocess

package main

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
)

func auditDirectPGAddress(t *testing.T) (string, error) {
	t.Helper()
	container := os.Getenv("AUDIT_PG_SERVICE_CONTAINER")
	if container == "" {
		return "", errors.New("AUDIT_PG_SERVICE_CONTAINER is required for the real CI PostgreSQL service route")
	}
	raw, code := auditDocker(t, "inspect", "--format", "{{json .NetworkSettings.Networks}}", container)
	auditFixtureCapture(t, "pg-service-networks.json", []string{"docker", "inspect", "--format", "{{json .NetworkSettings.Networks}}", container}, raw, code)
	if code != 0 {
		return "", errors.New("PostgreSQL service network inspection failed")
	}
	var networks map[string]struct{ IPAddress string }
	if err := json.Unmarshal([]byte(raw), &networks); err != nil {
		return "", errors.New("PostgreSQL service network inspection did not parse")
	}
	address := ""
	for _, n := range networks {
		if n.IPAddress == "" {
			continue
		}
		if address != "" && address != n.IPAddress {
			return "", errors.New("PostgreSQL service has multiple direct IP routes")
		}
		address = n.IPAddress
	}
	if net.ParseIP(address) == nil {
		return "", errors.New("PostgreSQL service has no direct container IP")
	}
	return net.JoinHostPort(address, "5432"), nil
}
func prepareAuditRelay(t *testing.T, r *pgrelay.Relay) error {
	t.Helper()
	address, err := auditDirectPGAddress(t)
	if err != nil {
		return err
	}
	return r.RouteDirect(address)
}
