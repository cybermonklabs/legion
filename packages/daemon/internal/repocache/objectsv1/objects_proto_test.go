package objectsv1

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"testing"
)

// The lattice file objects.proto copies: the commit it is read at, its path there, and the sha256
// of its bytes at that commit. A copy of a later lattice commit moves the commit and the sha256
// together (doc.go).
const (
	latticeCommit = "a325e34581555eef4cba53ae7811472bc0fb808a"
	latticeFile   = "proto/lattice/objects/v1/objects.proto"
	latticeSHA256 = "62980b2877ff0ea7861d7080a453eb09e065dc4f907a52f753212606ae3fe5da"
)

//go:embed objects.proto
var protoCopy []byte

// protoDrift is why body is not lattice's file at latticeCommit, or "" where its sha256 is the one
// recorded for that file.
func protoDrift(body []byte) string {
	sum := sha256.Sum256(body)
	if got := hex.EncodeToString(sum[:]); got != latticeSHA256 {
		return fmt.Sprintf("objects.proto has sha256 %s, and lattice %s's %s has %s: copy that file here unchanged and regenerate (doc.go), or move latticeCommit and latticeSHA256 with the copy",
			got, latticeCommit, latticeFile, latticeSHA256)
	}
	return ""
}

// objects.proto is a byte copy of lattice's file at latticeCommit: its sha256 is the one recorded
// for that file. Control: the copy with one byte changed is refused.
func TestObjectsProtoIsLatticesFile(t *testing.T) {
	if why := protoDrift(protoCopy); why != "" {
		t.Fatal(why)
	}
	changed := append([]byte(nil), protoCopy...)
	changed[len(changed)/2] ^= 1
	if protoDrift(changed) == "" {
		t.Error("control: the copy with one byte changed passes the check")
	}
}
