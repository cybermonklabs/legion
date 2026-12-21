// Package objectsv1 is lattice.objects.v1, the object read service the repository cache serves
// (repocache's Objects), as protoc-gen-go and protoc-gen-go-grpc generate it from objects.proto.
//
// objects.proto is a byte copy of lattice's proto/lattice/objects/v1/objects.proto, which owns the
// service: copy that file here unchanged after lattice changes it, never edit this copy.
// objects_proto_test.go records the lattice commit the copy is read at and that file's sha256
// there, and fails when the copy's bytes are not that file's: a new copy moves both with it.
// The copy names no Go package, so the generator is told the import path. To regenerate, run from
// this directory, with protoc 29.5, protoc-gen-go v1.36.12 (the google.golang.org/protobuf version
// go.mod requires) and protoc-gen-go-grpc v1.5.1 on PATH:
//
//	protoc --proto_path=. \
//	  --go_out=. --go_opt=paths=source_relative \
//	  --go_opt=Mobjects.proto=github.com/sjawhar/legion/daemon/internal/repocache/objectsv1 \
//	  --go-grpc_out=. --go-grpc_opt=paths=source_relative \
//	  --go-grpc_opt=Mobjects.proto=github.com/sjawhar/legion/daemon/internal/repocache/objectsv1 \
//	  objects.proto
//
// The BUILD file turns Gazelle's proto rules off here, so the generated files build as an
// ordinary Go library and the build needs no protoc.
package objectsv1
