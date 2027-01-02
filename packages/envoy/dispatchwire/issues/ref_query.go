package issues

import "net/url"

// IssueRefQuery finds the issues that an external reference, such as owner/repo#123, is linked to.
type IssueRefQuery struct {
	Ref string `query:"ref"`
}

// Values encodes the reference.
func (q IssueRefQuery) Values() url.Values {
	return url.Values{"ref": {q.Ref}}
}
