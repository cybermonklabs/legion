package store

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// CheckServingVersions requires every embedded migration to be recorded compatibly.
// CheckVersions supplies Pending in embedded version order. Unlike VersionCheck.OK,
// serving accepts additional database versions and nameless legacy rows, without
// writing them. The explicit migration command alone applies files or fills identities.
func CheckServingVersions(check *pgmigrate.VersionCheck) error {
	if len(check.Pending) != 0 {
		name := check.Pending[0]
		id, _, _ := strings.Cut(name, "_")
		return fmt.Errorf("missing required migration %s (%s): run envoy-broker migrate before serving", strings.TrimLeft(id, "0"), name)
	}
	if len(check.Refusals) != 0 {
		return fmt.Errorf("serving refused incompatible migrations: %w", errors.Join(check.Refusals...))
	}
	return nil
}
