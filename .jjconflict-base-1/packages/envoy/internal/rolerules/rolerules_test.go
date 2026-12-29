package rolerules_test

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/rolerules"
)

func TestBothEnvoyImagesStateTheRoleRules(t *testing.T) {
	t.Parallel()
	want := []string{strconv.Itoa(rolerules.RoleRules)}
	dockerfile, err := os.ReadFile("../../docker/Dockerfile")
	require.NoError(t, err)
	released := string(dockerfile[strings.LastIndex(string(dockerfile), "\nFROM "):])
	require.Equal(t, want, submatches(`(?m)^LABEL org\.cybermonklabs\.envoy\.role-rules=(.*)$`, released), "the released stage of docker/Dockerfile")

	targets, err := os.ReadFile("../../image_targets.bzl")
	require.NoError(t, err)
	_, image, found := strings.Cut(string(targets), `name = "smoke_image",`)
	require.True(t, found)
	image, _, _ = strings.Cut(image, "\n    )\n")
	require.Equal(t, want, submatches(`"org\.cybermonklabs\.envoy\.role-rules": "(.*?)"`, image), "smoke_image in image_targets.bzl")
}

func submatches(pattern, text string) []string {
	var found []string
	for _, match := range regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1) {
		found = append(found, match[1])
	}
	return found
}
