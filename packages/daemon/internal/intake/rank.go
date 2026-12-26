package intake

const eligibilityChanged = "issue.eligibility_changed"

type RankOrder struct {
	Project  string
	Seq      int64
	Revision int64
	Keys     []string
}

func (RankOrder) namedIssue() (string, bool) { return "", false }

type DispatchEligibility struct {
	Key      string
	Seq      int64
	Eligible bool
}

func (f DispatchEligibility) namedIssue() (string, bool) { return f.Key, true }
