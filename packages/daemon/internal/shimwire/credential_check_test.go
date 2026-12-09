package shimwire

import (
	"errors"
	"strings"
	"testing"
)

func TestCredentialCheckRefusesMalformedProofs(t *testing.T) {
	digest := GitHubTokenDigest("fixture-token")
	for _, frame := range []LauncherCredentialCheck{
		{HostsFile: "acme/hosts.yml", TokenDigest: digest},
		{ID: "check", HostsFile: "acme/hosts.yml"},
		{ID: "check", HostsFile: "acme/hosts.yml", TokenDigest: strings.ToUpper(digest)},
		{ID: "check", HostsFile: "../tester/hosts.yml", TokenDigest: digest},
		{ID: "check", HostsFile: "/etc/hosts.yml", TokenDigest: digest},
		{ID: "check", HostsFile: "acme/../acme/hosts.yml", TokenDigest: digest},
		{ID: "check", HostsFile: "acme/config.yml", TokenDigest: digest},
	} {
		if err := frame.Validate(); !errors.Is(err, ErrMalformedFrame) {
			t.Fatalf("Validate(%+v) = %v", frame, err)
		}
	}
	for _, frame := range []LauncherCredentialCheckResult{{OK: true}, {ID: "check", OK: true, Error: "cannot both pass and fail"}} {
		if err := frame.Validate(); !errors.Is(err, ErrMalformedFrame) {
			t.Fatalf("Validate(%+v) = %v", frame, err)
		}
	}
}
