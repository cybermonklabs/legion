package heldinputs

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ServiceOperation identifies the offline operation that supplied an explicit turn classification.
type ServiceOperation string

// ServiceRecovery and ServiceAccountMove never share a default protected partition.
const (
	ServiceRecovery    ServiceOperation = "recovery"
	ServiceAccountMove ServiceOperation = "account-move"
)

// ServiceInventory is the complete names union, independent of URLs or turn policy.
type ServiceInventory struct{ Names []string }

// ServiceClassification is the operation's explicit offline turn/protect input.
type ServiceClassification struct{ Turn, Protect []string }

// ServiceProjection preserves the full names union beside the deliberate operation partition.
type ServiceProjection struct {
	Operation             ServiceOperation
	Listed, Turn, Protect []string
}

// Project requires every declared name to have exactly one operation-specific classification.
func (inventory ServiceInventory) Project(operation ServiceOperation, classification ServiceClassification) (ServiceProjection, error) {
	if operation != ServiceRecovery && operation != ServiceAccountMove {
		return ServiceProjection{}, errors.New("unknown Service operation")
	}
	if len(inventory.Names) == 0 || !uniqueStrings(inventory.Names, validName) {
		return ServiceProjection{}, errors.New("missing or invalid complete Service inventory")
	}
	all := append(slices.Clone(classification.Turn), classification.Protect...)
	if !uniqueStrings(all, validName) {
		return ServiceProjection{}, errors.New("duplicate or invalid Service classification")
	}
	names := slices.Clone(inventory.Names)
	slices.Sort(names)
	slices.Sort(all)
	if !slices.Equal(names, all) {
		return ServiceProjection{}, errors.New("operation classification does not cover exactly the complete Service inventory")
	}
	turn, protect := slices.Clone(classification.Turn), slices.Clone(classification.Protect)
	slices.Sort(turn)
	slices.Sort(protect)
	return ServiceProjection{Operation: operation, Listed: names, Turn: turn, Protect: protect}, nil
}

// CheckSelecting refuses only live selecting names absent from the complete declaration.
func (inventory ServiceInventory) CheckSelecting(names []string) error {
	if len(inventory.Names) == 0 || !uniqueStrings(inventory.Names, validName) {
		return errors.New("missing or invalid complete Service inventory")
	}
	var missing []string
	for _, name := range names {
		if !slices.Contains(inventory.Names, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	return fmt.Errorf("hub-selecting Services absent from hub-services: %s", strings.Join(slices.Compact(missing), ", "))
}
