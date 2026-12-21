// A Go reader of the fixture contract in a module of its own, which requires nothing of the module
// that writes the contract: it reads the Go types oapi-codegen writes from the fixture's document
// into fixture/ (docs/contracts.md, "Generators and their versions"). No go.work binds it, so run
// it with GOWORK=off.
module contractsgotypes

go 1.27.3
