package supervise_test

import (
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func init() {
	supervise.R1ContactReportingContract = api.ContactReportingContract()
}
