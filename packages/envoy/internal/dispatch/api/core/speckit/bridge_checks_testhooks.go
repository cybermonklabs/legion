//go:build testhooks

package speckit

import (
	"context"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ApprovedSpecSystemNamesForTest = approvedSpec.systemNames

var ListedWhereForTest = listedWhere

func NewSpecFormForTest(f SpecFormFieldsForTest) *SpecForm {
	return &SpecForm{Origins: f.Origins, Roots: f.Roots}
}

var SpecFormApprovedSpecTextsForTest = SpecForm.approvedSpecTexts

func SpecFormCarryBreaksFormFuncForTest(v SpecForm) func(ctx context.Context, tx pgx.Tx, request *model.AskApproval, document model.AskApprovalDocument) (bool, error) {
	return v.CarryBreaksForm
}

type SpecFormFieldsForTest struct {
	Origins text.Origins
	Roots   []string
}

type SpecFormResultForTest = SpecFormResult

var SpecFormResultRefusingForTest = SpecFormResult.refusing
