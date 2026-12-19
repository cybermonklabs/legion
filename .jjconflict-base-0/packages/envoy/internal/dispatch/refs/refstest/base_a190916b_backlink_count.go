package refstest

import (
	_ "embed"
	"strings"
)

// basea190916bIssueOne is the issue's own count's statement over one address as
// refs.backlinkCountSQL("issue", nil, true) emitted it at main commit
// a190916b99eefe75f670911e83d946daf12c6f83 of cybermonklabs/legion.
// The worker counts with this statement, and the stored counts are held to it.
//
//go:embed base-a190916b-backlink-count/issue-one.sql
var basea190916bIssueOne string

// Basea190916bBacklinkCountSQL is the oracle the count kept in the background is held to: the
// base's statement of an issue's own count (basea190916bIssueOne), which binds $1 the issue's key,
// $2 the node kinds (BacklinkKinds) and $3 the reader's credential (refs.VisibilityArg), so a
// test reads Q(a), the base's count of the issue for reader a, by binding it. refs's
// TestTheOracleIsTheBaseStatement holds it equal to the statement refs sends, so a change of the
// statement fails there before any stored count is held to it.
func Basea190916bBacklinkCountSQL() string {
	return strings.TrimSuffix(basea190916bIssueOne, "\n")
}
