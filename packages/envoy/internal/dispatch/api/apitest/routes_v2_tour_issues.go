//go:build testhooks

package apitest

const TourChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
	"The tour records a result against [the link text](https://example.com) of a check.\n" +
	":::\n"
