package rolerules_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/rolerules"
)

func TestTheDaemonsImageStatesTheRoleRulesOfThisBuild(t *testing.T) {
	t.Parallel()
	dockerfile, err := os.ReadFile(filepath.Join("..", "..", "docker", "worker.Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	image := string(dockerfile[strings.LastIndex(string(dockerfile), "\nFROM "):])
	stated := regexp.MustCompile(`(?m)^ARG ROLE_RULES=(.*)\nLABEL org\.cybermonklabs\.envoy\.role-rules=\$\{ROLE_RULES\}$`).FindStringSubmatch(image)
	if len(stated) != 2 || stated[1] != strconv.Itoa(rolerules.RoleRules) {
		t.Fatalf("the last stage of worker.Dockerfile states the role rules %q, want %d", stated, rolerules.RoleRules)
	}
}
