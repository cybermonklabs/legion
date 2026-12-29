//go:build testhooks

package apitest

const (
	KeptWords    = "We ship REST first."
	KeptReading  = "The agent reads it as REST for every service."
	KeptDocument = "::::decision{#d1}\n" + KeptWords + "\n\n:::reading{#g1}\n" + KeptReading + "\n:::\n::::\n\n" +
		":::decision{#d2 replaced=\"true\"}\nWe shipped gRPC first.\n:::\n"
)
