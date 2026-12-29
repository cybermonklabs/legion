package machine

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

const timeApprovalsEnv = "ENVOY_TIME_APPROVALS"

var timeApprovals = os.Getenv(timeApprovalsEnv) != ""

func applyDecision(ctx context.Context, s *Service, recordID string, approve bool, login, code string, account store.IssuerSubject, point *int64, scopes *[]string) (state, credentialID string, err error) {
	if !approve || !timeApprovals {
		return s.ApplyDecision(ctx, recordID, approve, login, code, account, point, scopes)
	}
	began := time.Now()
	state, credentialID, err = s.ApplyDecision(ctx, recordID, approve, login, code, account, point, scopes)
	fmt.Fprintf(os.Stderr, "APPROVAL-DECIDED-IN %d ns\n", time.Since(began).Nanoseconds())
	return state, credentialID, err
}
