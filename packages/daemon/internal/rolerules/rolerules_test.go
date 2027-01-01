package rolerules_test

import (
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/rolerules"
)

func TestTheReleasedWorkerImageStatesTheRoleRules(t *testing.T) {
	t.Parallel()
	dockerfile, err := os.ReadFile("../../docker/worker.Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	released := string(dockerfile[strings.LastIndex(string(dockerfile), "\nFROM "):])
	stated := regexp.MustCompile(`(?m)^(?:ARG ROLE_RULES|LABEL org\.cybermonklabs\.envoy\.role-rules)=.*$`).FindAllString(released, -1)
	want := []string{"ARG ROLE_RULES=" + strconv.Itoa(rolerules.RoleRules), "LABEL org.cybermonklabs.envoy.role-rules=${ROLE_RULES}"}
	if !slices.Equal(stated, want) {
		t.Fatalf("the released stage of docker/worker.Dockerfile states %q, want %q", stated, want)
	}
}
