//go:build testhooks

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/resultkit"
)

// These names go when their last user names them in core/resultkit.
type (
	CiRunFieldsForTest       = resultkit.CiRunFieldsForTest
	CiRunForTest             = resultkit.CiRunForTest
	CloseDeploySampleForTest = resultkit.CloseDeploySampleForTest
	RepositoryAnswerForTest  = resultkit.RepositoryAnswerForTest
	closeDeployRead          = resultkit.CloseDeployRead
)

const (
	CiResultIDPrefixForTest = resultkit.CiResultIDPrefixForTest
	CiResultRoleForTest     = resultkit.CiResultRoleForTest
)

var (
	DeployRecorderRowsAllowsForTest = resultkit.DeployRecorderRowsAllowsForTest
)

func CiHeadReadByIDForTest(v *resultkit.CiHeadRead) map[int64]*resultkit.CiRun {
	return resultkit.CiHeadReadByIDForTest(v)
}

func CiHeadReadErrForTest(v *resultkit.CiHeadRead) error {
	return resultkit.CiHeadReadErrForTest(v)
}

func CiRunNameForTest(v *resultkit.CiRun) string {
	return resultkit.CiRunNameForTest(v)
}

func CloseCheckReadRefusalForTest(v *resultkit.CloseCheckRead) error {
	return resultkit.CloseCheckReadRefusalForTest(v)
}

func CloseDeploySampleForTestForAPI(reads resultkit.CloseDeployReads, repo string) resultkit.CloseDeploySampleForTest {
	return resultkit.CloseDeploySampleForTestForAPI(reads, repo)
}

func CloseDeploysForTest(read *resultkit.CloseCheckRead, repo string) resultkit.CloseDeploySampleForTest {
	return resultkit.CloseDeploysForTest(read, repo)
}

func NewCiRunForTest(f resultkit.CiRunFieldsForTest) *resultkit.CiRun {
	return resultkit.NewCiRunForTest(f)
}
