//go:build envoyharnessrefusal && !envoyharnessfault

package main

// The build tags of this test binary (fault_refusal_test.go): refusalTagBuilt says it carries
// envoyharnessrefusal, refusalAloneBuilt that it carries it without envoyharnessfault.
const (
	refusalTagBuilt   = true
	refusalAloneBuilt = true
)
