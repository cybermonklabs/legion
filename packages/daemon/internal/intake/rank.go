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
	Key   string
	Seq   int64
	Unmet []string
}

func (f DispatchEligibility) namedIssue() (string, bool) { return f.Key, true }

func unmetOf(unmet *[]string) []string {
	if unmet == nil {
		return nil
	}
	return append([]string{}, *unmet...)
}
