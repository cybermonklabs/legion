//go:build multiprocess

package main

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/testwait"
)

func auditDirectPGAddress(t *testing.T) (string, error) {
	t.Helper()
	if os.Getenv("AUDIT_PG_SERVICE_CONTAINER") == "" {
		return "", errors.New("AUDIT_PG_SERVICE_CONTAINER is required for the real CI PostgreSQL service route")
	}
	service, err := auditPGService()
	if err != nil {
		return "", err
	}
	info, err := service.Inspect(testwait.Context(t))
	if err != nil || info.NetworkSettings == nil {
		return "", errors.New("PostgreSQL service network inspection failed")
	}
	raw, err := json.Marshal(info.NetworkSettings.Networks)
	if err != nil {
		return "", errors.New("PostgreSQL service network inspection did not encode")
	}
	auditFixtureCapture(t, "pg-service-networks.json", containerCommand(service, "inspect", ".NetworkSettings.Networks"), string(raw)+"\n", 0)
	var networks map[string]struct{ IPAddress string }
	if err := json.Unmarshal(raw, &networks); err != nil {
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
