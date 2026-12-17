// Package cievidence is Envoy's CI evidence contract: the record of one pull request head's check
// runs and commit statuses, the revision of that record a reader decodes, the read request for a
// head and its answer, the order of two observations, the one table of GitHub's conclusion classes,
// the names of the store, the revisions stream and Dispatch's durable on it, and the failed-target
// file a failed CI test leg uploads for the merge bot (FailedTargetsFile). A revision's text
// is its JSON compressed with deflate (compress/flate), which decompresses to at most 16 MiB
// (DecodedRevisionBytes): EncodeRevision writes it, and DecodeRevision reads it.
//
// It imports only the standard library, so any program can read the contract with no import of
// an Envoy package. The one helper that writes a read request into the CI store, over a JetStream
// handle, is the package kvask beside it.
package cievidence

import "strings"

// The names the contract gives the CI store, the evidence store, the revisions stream and its
// reader.
const (
	// BucketName is the JetStream KV bucket of the CI store, which holds each pull request's CI
	// record and each read request (AskKey).
	BucketName = "envoy_ci_state"
	// EvidenceBucketName is the JetStream KV bucket of the CI evidence store, apart from
	// BucketName: it holds each head's evidence record, keyed by repository and head SHA, and the
	// revisions that head owes. Only Envoy's listener and Dispatch's CI writer write it, and the
	// build before this contract never opens it.
	EvidenceBucketName = "envoy_ci_evidence"
	// RevisionsStream is the stream that holds the revisions of each head's record.
	RevisionsStream = "ENVOY_CI_REVISIONS"
	// RevisionsSubjectPrefix begins each head's subject (HeadSubject). It lies outside
	// notifications., so no session's consumer follows a revision.
	RevisionsSubjectPrefix = "envoy.ci.revisions."
	// RevisionsSubjects is the stream's subjects: every head's.
	RevisionsSubjects = RevisionsSubjectPrefix + ">"
	// DispatchDurable is Dispatch's durable consumer on RevisionsStream.
	DispatchDurable = "dispatch-ci-revisions"
)

// askKeyPrefix begins the key of each read request in BucketName.
const askKeyPrefix = "ci.ask."

// segmentSpelling writes one segment of a key or a subject: every key and subject the contract
// builds joins its segments with '.', and a token must not be empty, so a '.' in a segment is
// written '='. A GitHub repository name may begin with a dot, end with one or hold two in a row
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

// HeadSubject is the subject of head's revisions on RevisionsStream:
// envoy.ci.revisions.<owner>.<repository>.<head SHA>, each part a Segment.
func HeadSubject(head Head) string {
	return RevisionsSubjectPrefix + head.segments()
}

// AskKey is the key of the read request for head in BucketName:
// ci.ask.<owner>.<repository>.<head SHA>, each part a Segment. Its five tokens and its ci. prefix
// keep it apart from every key of a pull request's record, whose four tokens begin with the owner.
func AskKey(head Head) string {
	return askKeyPrefix + head.segments()
}

// segments is head's owner, repository and SHA, each a Segment, joined by '.'.
func (h Head) segments() string {
	return Segment(h.Owner) + "." + Segment(h.Repo) + "." + Segment(h.SHA)
}
