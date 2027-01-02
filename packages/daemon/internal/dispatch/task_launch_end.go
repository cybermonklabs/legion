package dispatch

import (
	"context"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

const checkoutMismatchResult = "checkout_mismatch"

type TaskCheckoutMismatchClient interface {
	EndTaskCheckoutMismatch(context.Context, claim.TaskLaunch, claim.TaskLaunchProof) (report.Retirement, error)
}

func (c *HTTPClient) EndTaskCheckoutMismatch(ctx context.Context, launch claim.TaskLaunch, proof claim.TaskLaunchProof) (report.Retirement, error) {
	var retired report.Retirement
	path := workflowLaunchPath(launch.Issue, launch.Attempt, launch.Launch) + "?result=" + checkoutMismatchResult
	headers := http.Header{"X-Dispatch-Task-Binding": {proof.BindingID}}
	body, _, err := c.callWithHeaders(ctx, c.httpClient, http.MethodDelete, path, "", nil, true, headers)
	if err != nil {
		return report.Retirement{}, err
	}
	if err := c.decode(body, &retired); err != nil {
		return report.Retirement{}, err
	}
	receipt := retired.Receipt
	if retired.Result == checkoutMismatchResult || receipt != nil && receipt.ForLaunch(launch.Issue, launch.Attempt, launch.Launch, receipt.Session) {
		return retired, nil
	}
	return report.Retirement{}, fmt.Errorf("Dispatch did not acknowledge the checkout mismatch of %s attempt %s launch %d",
		launch.Issue, launch.Attempt, launch.Launch)
}
