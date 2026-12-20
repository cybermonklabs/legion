package api

import (
	"reflect"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: defectCallsContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/defects/report":   reflect.TypeFor[DefectReportRequest](),
			"POST /legion/v1/defects/withdraw": reflect.TypeFor[DefectWithdrawRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				// Each answer a report can give, the three states over the one shape, and the
				// withdrawal's one (the goldens `defect-report.json` and `defect-withdraw.json` pin a
				// real answer of each route).
				AnswerDefectReport: {roots: typesOf(DefectReportResponse{}), bodies: []any{
					DefectReportResponse{Defect: "3", State: "recorded", NextChange: 2},
					DefectReportResponse{Defect: "3", State: "same", NextChange: 2},
					DefectReportResponse{Defect: "1", State: "joined", NextChange: 2},
				}},
				AnswerDefectWithdraw: {roots: typesOf(DefectWithdrawResponse{}), bodies: []any{
					DefectWithdrawResponse{Defect: "3", State: "withdrawn"},
				}},
			}
		},
	})
}
