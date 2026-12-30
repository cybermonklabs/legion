//go:build testhooks

package apitest

const (
	MarksProject      = "ACME"
	MarksOwnRepo      = "acme/widgets"
	MarksOtherProject = "OTHR"
	MarksOtherRepo    = "other/repo"
)

const (
	MarksVerification = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
		"The server records a result against a check.\n" +
		":::\n\n" +
		":::check{#k2 surface=\"cli\" run=\"go test ./...\"}\n" +
		"The server answers a read of the results.\n" +
		":::\n"
)
