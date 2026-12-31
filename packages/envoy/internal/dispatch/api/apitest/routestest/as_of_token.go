//go:build testhooks

package routestest

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func CutTokenAnswerDifference(want, got apitest.AsOfAnswer) string {
	if got.Status != want.Status {
		return fmt.Sprintf("answered %d %s, and as_of at the cut answered %d", got.Status, apitest.AbbreviateAnswer(got.Body), want.Status)
	}
	for _, header := range []string{contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader} {
		if gotValue, wantValue := got.Header.Get(header), want.Header.Get(header); gotValue != wantValue {
			return fmt.Sprintf("its %s header is %q, and as_of at the cut's is %q", header, gotValue, wantValue)
		}
	}
	wantDoc, wantErr := apitest.DecodeAsOfBody(want.Body)
	gotDoc, gotErr := apitest.DecodeAsOfBody(got.Body)
	if wantErr != nil || gotErr != nil {
		if string(got.Body) != string(want.Body) {
			return fmt.Sprintf("its body is %s, and as_of at the cut's is %s", apitest.AbbreviateAnswer(got.Body), apitest.AbbreviateAnswer(want.Body))
		}
		return ""
	}
	apitest.DropFreshSearchMembers(wantDoc, gotDoc)
	if difference, found := apitest.FirstDifference("", wantDoc, gotDoc); found {
		return difference
	}
	return ""
}
