// Package vwsv1 is lattice.vws.v1, the messages of the virtual working copy's pod sockets that
// vwsd serves (vwsclient), as protoc-gen-go generates them from vws.proto.
//
// vws.proto is a byte copy of lattice's proto/lattice/vws/v1/vws.proto, which owns the messages:
// copy that file here unchanged after lattice changes it, never edit this copy. It names no Go
// package, so the generator is told the import path. To regenerate, run from this directory, with
// protoc 29.5 and protoc-gen-go v1.36.12 (the google.golang.org/protobuf version go.mod requires)
// on PATH:
//
//	protoc --proto_path=. \
//	  --go_out=. --go_opt=paths=source_relative \
//	  --go_opt=Mvws.proto=github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1 \
//	  vws.proto
//
// The BUILD file turns Gazelle's proto rules off here, so the generated file builds as an ordinary
// Go library and the build needs no protoc.
package vwsv1
