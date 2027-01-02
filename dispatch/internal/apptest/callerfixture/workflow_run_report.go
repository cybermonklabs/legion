//go:build testhooks

package callerfixture

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
)

const (
	ReportWriteRow = "PUT /api/v2" + apitest.RunReportSubmissionPattern
)
