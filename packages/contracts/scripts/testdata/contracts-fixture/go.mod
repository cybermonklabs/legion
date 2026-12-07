// The fixture contract's emitter, a module of its own outside every go.work: the
// contracts-fixture register step runs it with GOWORK=off. It requires the swaggest versions
// packages/envoy/go.mod requires, which scripts/contracts/fixture-register.test.ts holds equal.
module contractsfixture

go 1.27.3

require (
	github.com/swaggest/jsonschema-go v0.3.78
	github.com/swaggest/openapi-go v0.2.61
)

require (
	github.com/swaggest/refl v1.4.0 // indirect
	gopkg.in/yaml.v2 v2.4.0 // indirect
)
