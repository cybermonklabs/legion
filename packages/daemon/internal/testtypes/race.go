//go:build race

package testtypes

// raceBuild is whether this build has the race detector on: a test binary built with -race left
// the race build's compiled types of every package it imports in the build cache, and the go
// command finds them there only when asked with -race too (listExports).
const raceBuild = true
