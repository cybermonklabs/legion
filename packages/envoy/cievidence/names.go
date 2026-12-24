package cievidence

import "strings"

const (
	BucketName             = "envoy_ci_state"
	EvidenceBucketName     = "envoy_ci_evidence"
	RevisionsStream        = "ENVOY_CI_REVISIONS"
	RevisionsSubjectPrefix = "envoy.ci.revisions."
	RevisionsSubjects      = RevisionsSubjectPrefix + ">"
	DispatchDurable        = "dispatch-ci-revisions"
)

const askKeyPrefix = "ci.ask."

var segmentSpelling = strings.NewReplacer(".", "=", "*", "_", ">", "_", " ", "_", "/", "_")

func Segment(s string) string {
	return segmentSpelling.Replace(s)
}

func HeadSubject(head Head) string {
	return RevisionsSubjectPrefix + head.segments()
}

func AskKey(head Head) string {
	return askKeyPrefix + head.segments()
}

func (h Head) segments() string {
	return Segment(h.Owner) + "." + Segment(h.Repo) + "." + Segment(h.SHA)
}
