// Package cievidence is Envoy's CI evidence contract: the record of one pull request head's check
// runs and commit statuses, the answer of a read of a head, the order of two observations, the one
// table of GitHub's conclusion classes, the name of the CI store and the spelling of one part of
// its keys.
//
// It imports only the standard library, so any program can read the contract with no import of
// an Envoy package.
package cievidence

import "strings"

// BucketName is the JetStream KV bucket of the CI store, which holds each pull request's CI
// record.
const BucketName = "envoy_ci_state"

// segmentSpelling writes one segment of a key or a subject: a key or a subject joins its segments
// with '.', and a token must not be empty, so a '.' in a segment is written '='. A GitHub
// repository name may begin with a dot, end with one or hold two in a row
// (`sjawhar/.github`), and no GitHub owner, name, number or sha holds '=', so the spelling is
// lossless: `foo.bar` and `foo_bar` keep distinct segments, and a segment without a dot is written
// as it is. The rest guards against stray wildcard, space and slash characters, which no GitHub
// name holds. GitHub's own subjects (contracts.SanitizeSubjectSegment) write '.' as '_', which
// would give `foo.bar` and `foo_bar` one subject.
var segmentSpelling = strings.NewReplacer(".", "=", "*", "_", ">", "_", " ", "_", "/", "_")

// Segment is s as one segment of a key or a subject of the contract (segmentSpelling).
func Segment(s string) string {
	return segmentSpelling.Replace(s)
}
