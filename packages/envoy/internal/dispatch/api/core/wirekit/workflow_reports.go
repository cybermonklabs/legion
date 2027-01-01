package wirekit

import (
	"github.com/sjawhar/envoy/dispatchwire/report"
)

type RunReportRecovery struct {
	Receipt string          `json:"receipt"`
	Answer  *report.Receipt `json:"answer,omitempty"`
}
