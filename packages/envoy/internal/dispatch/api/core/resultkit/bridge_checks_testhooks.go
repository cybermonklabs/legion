//go:build testhooks

package resultkit

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CiHeadReadByIDForTest(v *CiHeadRead) map[int64]*CiRun { return v.ByID }

func CiHeadReadErrForTest(v *CiHeadRead) error { return v.Err }

const CiResultIDPrefixForTest = CiResultIDPrefix

const CiResultRoleForTest = CiResultRole

type CiRunFieldsForTest struct {
	Conclusion string
	HtmlURL    string
	Id         int64
	Name       string
	Status     string
	Summary    string
}

type CiRunForTest = CiRun

func CiRunNameForTest(v *CiRun) string { return v.Name }

func NewCiRunForTest(f CiRunFieldsForTest) *CiRun {
	return &CiRun{Conclusion: f.Conclusion, HtmlURL: f.HtmlURL, Id: f.Id, Name: f.Name, Status: f.Status, Summary: f.Summary}
}

type RepositoryAnswerForTest = RepositoryAnswer
