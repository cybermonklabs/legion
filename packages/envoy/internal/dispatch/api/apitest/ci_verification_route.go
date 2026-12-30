//go:build testhooks

package apitest

import (
	"net/url"

	"github.com/sjawhar/envoy/internal/cistore"
)

func CiVerificationHead() cistore.State {
	return cistore.State{
		Owner: "Acme", Repo: "Widgets", Number: "17", SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		VerifiedRev: 18446744073709551615, VerifiedStream: 9007199254740993,
		Generation: 23, SettledEmitted: true,
		Checks: map[string]cistore.Check{}, Suites: map[string]cistore.Suite{},
	}
}

func CiVerificationQueryValues(issue string, head cistore.State) url.Values {
	return url.Values{
		"issue": {issue}, "owner": {head.Owner}, "repo": {head.Repo}, "number": {head.Number}, "sha": {head.SHA},
	}
}

func CiVerificationPath(version, issue string, head cistore.State) string {
	return "/api/" + version + "/ci-verification?" + CiVerificationQueryValues(issue, head).Encode()
}
