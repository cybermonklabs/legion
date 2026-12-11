module github.com/sjawhar/envoy/infra/imageoutput

go 1.27.3

require github.com/sjawhar/envoy v0.0.0

// Envoy provides testcheckout, testexec, internal/fixtureenv and internal/testwait; these helpers
// reach no third-party package. Envoy requires this module in turn for cmd/image-output and
// internal/smoke: the two modules require each other, which Go allows, and none of those helpers
// imports this module's package, so the package graph has no cycle.
replace github.com/sjawhar/envoy => ../../
