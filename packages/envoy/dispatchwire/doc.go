// Package dispatchwire holds the values of Dispatch that the code of several of its modules reads,
// or that no one module owns: the limits, codes, header names and patterns that packages/contracts
// states once and scripts/gen-go.ts writes into values_generated.go. A value that one module's
// code reads lives in that module's package beneath this one (dispatchwire/<module>), so a change
// to it rebuilds only that code. It imports the standard library alone.
package dispatchwire
