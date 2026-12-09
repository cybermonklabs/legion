// Package builds constructs the broker tests' tagged command builds.
package builds

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

func broker() cmdtest.Command {
	return cmdtest.Command{Name: "cipherd-test-time-unit", Flags: []string{"-tags", "cipher_test_time_unit"}, Env: append(os.Environ(), "GOTOOLCHAIN=go1.27.3")}
}

func client() cmdtest.Command {
	return cmdtest.Command{Name: "agent-secrets-test-time-unit", Dir: filepath.Join("..", "cipher"), Flags: []string{"-tags", "cipher_test_time_unit"}, Env: append(os.Environ(), "GOTOOLCHAIN=go1.27.3")}
}

// Each test calling buildBrokerWithTestTimeUnit or buildAgentSecretsWithTestTimeUnit is
// bound here by t.Name(). Adding a new caller or renaming one fails immediately rather than
// diverging from inventory ownership.
var brokerOwners = []string{
	"TestABrokerOutageLongerThanALease",
	"TestABrokerThatDiesBeforeServingRecordsNoServingBeat",
	"TestARestrictedMembersMachineLoginEnrollsNothing",
	"TestATradeNamesOnlyProjectsItsPersonSees",
	"TestBrokerWithTestTimeUnitStartsLocallyAndStillRefusesProduction",
}

var clientOwners = []string{
	"TestABrokerOutageLongerThanALease",
}

func ownerOf(test string) string { owner, _, _ := strings.Cut(test, "/"); return owner }

// BrokerFor returns the tagged broker build for a bound top-level test.
func BrokerFor(test string) (cmdtest.Command, error) {
	if owner := ownerOf(test); !slices.Contains(brokerOwners, owner) {
		return cmdtest.Command{}, fmt.Errorf("test %s is not a bound tagged-broker owner", owner)
	}
	return broker(), nil
}

// ClientFor returns the tagged client build for a bound top-level test.
func ClientFor(test string) (cmdtest.Command, error) {
	if owner := ownerOf(test); !slices.Contains(clientOwners, owner) {
		return cmdtest.Command{}, fmt.Errorf("test %s is not a bound tagged-client owner", owner)
	}
	return client(), nil
}

// Commands reports the exact builds owned by every bound test.
func Commands() map[string][]cmdtest.Command {
	commands := map[string][]cmdtest.Command{}
	for _, owner := range brokerOwners {
		commands[owner] = append(commands[owner], broker())
	}
	for _, owner := range clientOwners {
		commands[owner] = append(commands[owner], client())
	}
	return commands
}
