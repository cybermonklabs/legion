package dispatch

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type TaskCheckoutMismatchClient interface {
	EndTaskCheckoutMismatch(context.Context, claim.TaskLaunch, claim.TaskLaunchProof) (report.Retirement, error)
}

func (c *HTTPClient) EndTaskCheckoutMismatch(ctx context.Context, launch claim.TaskLaunch, proof claim.TaskLaunchProof) (report.Retirement, error) {
	var retired report.Retirement
	stop := report.LaunchStop{State: report.CheckoutMismatch, BindingID: proof.BindingID}
	if err := c.endLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch, stop, &retired); err != nil {
		return report.Retirement{}, err
	}
	receipt := retired.Receipt
	if retired.Result == report.CheckoutMismatch || receipt != nil && receipt.ForLaunch(launch.Issue, launch.Attempt, launch.Launch, receipt.Session) {
		return retired, nil
	}
	return report.Retirement{}, fmt.Errorf("Dispatch did not acknowledge the checkout mismatch of %s attempt %s launch %d",
		launch.Issue, launch.Attempt, launch.Launch)
}
