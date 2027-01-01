package workflow

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func ruleResumedLooks(requests []record.SuperviseRequest) []record.SuperviseRequest {
	var got []record.SuperviseRequest
	for _, request := range checkStartsOf(requests) {
		if request.RuleResume {
			got = append(got, request)
		}
	}
	return got
}
