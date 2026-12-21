// Package commitid is the one rule a whole commit id is held to, in each object format Legion
// works, generated from packages/contracts/src/commit-id.ts (commitid_generated.go), and the
// functions that read an id by it. A repository has one object format, and GitHub names its
// commits, trees and merge bases in it, so every reader that takes a commit from GitHub, git or a
// caller takes an id of any format and no other. The tools a client calls refuse by the same
// table's COMMIT_ID_PATTERN and COMMIT_ID_RULE_WORDS, and the SQL checks on the columns that store
// a commit are held to Valid by their store's check registry. It sits at the Envoy module's root so
// the daemon and tools/, other Go modules, can import it too.
package commitid

import (
	"crypto/sha1"
	"crypto/sha256"
	"hash"
	"iter"
	"slices"
	"strings"
)

// Format is one object format Legion works; a Format comes only from Formats, FormatOf,
// FormatNamed, FormatOfSize and SHA1. The zero Format answers "", 0, "", 0 and a nil Hash.
type Format struct {
	name      string
	hexLength int
	emptyTree string
}

// Name is the word git's --object-format and jj's --object-hash take.
func (f Format) Name() string { return f.name }

// HexLength is the number of hex digits of a full commit id in this format.
func (f Format) HexLength() int { return f.hexLength }

// EmptyTree is the id of the tree that holds nothing, in this format.
func (f Format) EmptyTree() string { return f.emptyTree }

// Size is the number of bytes of an object name in this format, as its Hash makes them: the
// length git writes into a pack's and an index's trailing checksum.
func (f Format) Size() int { return f.hexLength / 2 }

// Hash is the digest this format names its objects by. A function cannot come from the
// TypeScript table, so a new row of it needs a case here too, which TestEveryFormatHasItsHash
// holds.
func (f Format) Hash() func() hash.Hash {
	switch f.name {
	case "sha256":
		return sha256.New
	case "sha1":
		return sha1.New
	}
	return nil
}

// Formats is each object format Legion works, longest first.
func Formats() iter.Seq[Format] {
	return slices.Values(formats)
}

// FormatOf is the format whose full commit id id is: its length is a format's and every digit is
// lower-case hex.
func FormatOf(id string) (Format, bool) {
	for _, f := range formats {
		if len(id) == f.hexLength && lowerHex(id) {
			return f, true
		}
	}
	return Format{}, false
}

// FormatNamed is the format git's --object-format calls name.
func FormatNamed(name string) (Format, bool) {
	for _, f := range formats {
		if f.name == name {
			return f, true
		}
	}
	return Format{}, false
}

// FormatOfSize is the format whose object names are size bytes long.
func FormatOfSize(size int) (Format, bool) {
	for _, f := range formats {
		if f.Size() == size {
			return f, true
		}
	}
	return Format{}, false
}

// SHA1 is the format git and jj take where they are told none: git's for a repository made with
// no --object-format, and jj's for a clone before 0.44, which has no --object-hash.
var SHA1 = func() Format {
	f, ok := FormatNamed("sha1")
	if !ok {
		panic("commitid: the table of formats holds no sha1")
	}
	return f
}()

// Valid reports whether id is a full commit id of a format, as Pattern matches one, with no
// regular expression: callers check ids on hot paths.
func Valid(id string) bool {
	f, ok := FormatOf(id)
	return ok && f != SHA1
}

// Zero reports whether id is the id of no commit in its format, every digit 0: GitHub's `before` of
// a push that created a branch and `after` of one that deleted it, and jj's root commit.
func Zero(id string) bool {
	return Valid(id) && strings.TrimLeft(id, "0") == ""
}

func lowerHex(s string) bool {
	for i := range len(s) {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
