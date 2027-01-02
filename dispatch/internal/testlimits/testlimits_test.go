package testlimits

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const legionTestPG = "../../../packages/daemon/docker/legion-testpg"

const postgresSuperuserReserve = 3

// TestLegionTestPGAllowsFullSizeServerConnections keeps the pod's test server
// large enough for PoolBudget to leave production pool sizes in place.
func TestLegionTestPGAllowsFullSizeServerConnections(t *testing.T) {
	script, err := os.ReadFile(legionTestPG)
	if err != nil {
		t.Fatalf("read legion-testpg: %v", err)
	}
	text := string(script)
	minimum := FullSizeServerConnections + postgresSuperuserReserve
	matches := regexp.MustCompile(`(?m)^max_connections=(\S*)$`).FindAllStringSubmatch(text, -1)
	if len(matches) != 1 {
		t.Fatalf("%s assigns max_connections %d times, want one assignment", legionTestPG, len(matches))
	}
	if got, err := strconv.Atoi(matches[0][1]); err != nil || got < minimum {
		t.Errorf("%s sets max_connections=%s, want at least %d for full-size pools and the superuser reserve",
			legionTestPG, matches[0][1], minimum)
	}
	if !strings.Contains(text, "-c max_connections=$max_connections ") {
		t.Errorf("%s does not start its server with -c max_connections=$max_connections, "+
			"so the variable this test checks is not what the server allows", legionTestPG)
	}
	if regexp.MustCompile(`(?i)superuser_reserved_connections`).MatchString(text) {
		t.Errorf("%s sets superuser_reserved_connections, and its max_connections is sized for "+
			"Postgres's default of %d", legionTestPG, postgresSuperuserReserve)
	}
}
