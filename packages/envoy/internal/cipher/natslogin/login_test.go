package natslogin

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
)

func TestALoginWithoutADatabaseNamesTheSetting(t *testing.T) {
	t.Parallel()
	if _, err := Open(t.Context(), Options{}); err == nil || !strings.Contains(err.Error(), config.NATSLoginDatabaseVariable) {
		t.Fatalf("a login with no address and no other database: %v, want an error that names %s", err, config.NATSLoginDatabaseVariable)
	}
}
