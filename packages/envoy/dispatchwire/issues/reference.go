package issues

import "net/url"

// IssueRefQuery asks the issue list for the issues linked to an external owner/repo#n reference,
// at a past time when AsOf is set.
type IssueRefQuery struct {
	Ref  string
	AsOf string
}

// Values returns the query parameters of the issue list that the lookup sends.
func (q IssueRefQuery) Values() url.Values {
	values := url.Values{"ref": {q.Ref}}
	if q.AsOf != "" {
		values.Set("as_of", q.AsOf)
	}
	return values
}
