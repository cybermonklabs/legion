package wirekit

import (
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

type RunReportRecovery struct {
	Receipt string          `json:"receipt"`
	Answer  *report.Receipt `json:"answer,omitempty"`
}
