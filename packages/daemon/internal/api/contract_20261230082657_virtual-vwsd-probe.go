package api

// 20261230082657 virtual-vwsd-probe: The daemon judges one ordered probe result
// from the complete Kubernetes log response, with an optional preceding NATS user
// record. It retries when the response cannot be read in full within 1 MiB.
// The worker escapes control characters in the Oh My Pi path and keeps the numeric
// contract last so an older daemon can read the result.
// With --virtual-workspace the result must confirm that /opt/lattice/bin/vwsd ran
// as user ID 1000. The command exits with no verdict when its budget expires.
// Ordinary images and separate Block work images need no vwsd mark.
// The preflight verdict format, API floor and HTTP shapes stay the same.
const virtualVwsdProbeContract = 20261230082657

func init() {
	registerEntry(contractEntry{id: virtualVwsdProbeContract, slug: "virtual-vwsd-probe"})
}
