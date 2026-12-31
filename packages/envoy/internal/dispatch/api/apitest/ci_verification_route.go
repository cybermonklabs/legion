//go:build testhooks

package apitest

import (
	"net/url"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
)

func CiVerificationHead() cirecord.State {
	return cirecord.State{
		Owner: "Acme", Repo: "Widgets", Number: "17", SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		VerifiedRev: 18446744073709551615, VerifiedStream: 9007199254740993,
		Generation: 23, SettledEmitted: true,
		Checks: map[string]cirecord.Check{}, Suites: map[string]cirecord.Suite{},
	}
}

func CiVerificationQueryValues(issue string, head cirecord.State) url.Values {
	return url.Values{
		"issue": {issue}, "owner": {head.Owner}, "repo": {head.Repo}, "number": {head.Number}, "sha": {head.SHA},
	}
}

func CiVerificationPath(version, issue string, head cirecord.State) string {
	return "/api/" + version + "/ci-verification?" + CiVerificationQueryValues(issue, head).Encode()
}
