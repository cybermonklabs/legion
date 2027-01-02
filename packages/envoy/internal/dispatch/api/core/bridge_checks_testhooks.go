//go:build testhooks

package core

import (
	"context"

	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ApprovedSpecSystemNamesForTest = approvedSpec.systemNames

func CheckStatesHooksAfterMarksForTest(v *CheckStatesHooks) *func(issue string) { return &v.AfterMarks }

func CheckStatesHooksAfterPartForTest(v *CheckStatesHooks) *func(issue string) { return &v.AfterPart }

type CheckStatesHooksFieldsForTest struct {
	AfterCompute func(issue string)
	AfterMarks   func(issue string)
}

func CheckStatesHooksWaitingForTest(v *CheckStatesHooks) *func(at time.Time, ok bool) {
	return &v.Woken.Waiting
}

func CheckStatesScheduleMinGapForTest(v *CheckStatesSchedule) time.Duration { return v.MinGap }

type CiHeadKeyFieldsForTest struct {
	Commit string
	Repo   string
}

func CiHeadReadByIDForTest(v *CiHeadRead) map[int64]*CiRun { return v.ByID }

func CiHeadReadErrForTest(v *CiHeadRead) error { return v.Err }

type CiRecordReadFieldsForTest struct {
	Held   bool
	Number int
	State  cistore.State
}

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

type GateOpenHeadsFieldsForTest struct {
	Number int
	Repo   string
}

type HeadSubjectFieldsForTest struct {
	Basis model.CheckBasis
	Repo  string
}

var ListedWhereForTest = listedWhere

func NewCheckStatesHooksForTest(f CheckStatesHooksFieldsForTest) *CheckStatesHooks {
	return &CheckStatesHooks{AfterCompute: f.AfterCompute, AfterMarks: f.AfterMarks}
}

func NewCiRunForTest(f CiRunFieldsForTest) *CiRun {
	return &CiRun{Conclusion: f.Conclusion, HtmlURL: f.HtmlURL, Id: f.Id, Name: f.Name, Status: f.Status, Summary: f.Summary}
}

func NewSpecFormForTest(f SpecFormFieldsForTest) *SpecForm {
	return &SpecForm{Codec: f.Codec, Origins: f.Origins, Roots: f.Roots}
}

type RepositoryAnswerForTest = RepositoryAnswer

const ResultsComputationConcurrencyForTest = resultsComputationConcurrency

func (s *Server) ResultsReadSlotsUsedForTest() int { return len(s.ResultsReads.slots) }

func (s *Server) SetResultsReadWaitForTest(wait func(context.Context)) {
	s.ResultsReads.hooks.waiting.Store(&wait)
}

var SpecFormApprovedSpecTextsForTest = SpecForm.approvedSpecTexts

func SpecFormCarryBreaksFormFuncForTest(v SpecForm) func(ctx context.Context, tx pgx.Tx, request *model.AskApproval, document model.AskApprovalDocument) (bool, error) {
	return v.CarryBreaksForm
}

type SpecFormFieldsForTest struct {
	Codec   doctext.Codec
	Origins text.Origins
	Roots   []string
}

type SpecFormResultForTest = specFormResult

var SpecFormResultRefusingForTest = specFormResult.refusing
