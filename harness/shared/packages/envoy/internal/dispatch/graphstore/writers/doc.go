// Package writers is the place of the names of graphstore's writers and of the register of their
// call sites, each beside the test that drives its lock steps. It imports nothing, so the
// code-rule analyzers that read them (storewriters, indexwriters and the program summary
// internal/lint/internal/program) link no package of the store, and no test-support package,
// into the vettool cmd/code-rules.
package writers
