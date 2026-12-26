package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const checkoutMismatchResult = "checkout_mismatch"

type TaskCheckoutMismatchClient interface {
	EndTaskCheckoutMismatch(context.Context, claim.TaskLaunch, claim.TaskLaunchProof) (report.Retirement, error)
}

type TaskSetupFailureClient interface {
	EndTaskSetupFailure(context.Context, claim.TaskLaunch, claim.TaskLaunchProof, string) (report.Retirement, error)
}

func (c *HTTPClient) EndTaskCheckoutMismatch(ctx context.Context, launch claim.TaskLaunch, proof claim.TaskLaunchProof) (report.Retirement, error) {
	return c.EndTaskSetupFailure(ctx, launch, proof, checkoutMismatchResult)
}

func (c *HTTPClient) EndTaskSetupFailure(ctx context.Context, launch claim.TaskLaunch, proof claim.TaskLaunchProof, result string) (report.Retirement, error) {
	if result != report.CheckoutMismatch && result != report.WorkspaceUnopenable {
		return report.Retirement{}, fmt.Errorf("invalid workspace setup outcome %q", result)
	}
	var retired report.Retirement
	path := workflowLaunchPath(launch.Issue, launch.Attempt, launch.Launch) + "?result=" + result
	headers := http.Header{"X-Dispatch-Task-Binding": {proof.BindingID}}
	body, err := c.callWithHeaders(ctx, c.httpClient, http.MethodDelete, path, "", nil, true, headers)
	if err != nil {
		return report.Retirement{}, err
	}
	if err := json.Unmarshal(body, &retired); err != nil {
		return report.Retirement{}, err
	}
	receipt := retired.Receipt
	if retired.Result == result || result == checkoutMismatchResult && receipt != nil && receipt.ForLaunch(launch.Issue, launch.Attempt, launch.Launch, receipt.Session) {
		return retired, nil
	}
	if result == checkoutMismatchResult {
		return report.Retirement{}, fmt.Errorf("Dispatch did not acknowledge the checkout mismatch of %s attempt %s launch %d",
			launch.Issue, launch.Attempt, launch.Launch)
	}
	return report.Retirement{}, fmt.Errorf("Dispatch did not acknowledge %s for %s attempt %s launch %d",
		result, launch.Issue, launch.Attempt, launch.Launch)
}
