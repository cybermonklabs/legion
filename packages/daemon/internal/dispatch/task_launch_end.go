package dispatch

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const checkoutMismatchResult = "checkout_mismatch"

type TaskCheckoutMismatchClient interface {
	EndTaskCheckoutMismatch(context.Context, claim.TaskLaunch, claim.TaskLaunchProof) (report.Retirement, error)
}

const (
	launchRetired   = "retired"
	launchCancelled = "cancelled"
	launchSealed    = "sealed"
	launchStopped   = "stopped"
)

func (c *HTTPClient) endLaunch(ctx context.Context, issue, run string, launch uint64, end report.LaunchEndInput, into any) error {
	return c.request(ctx, http.MethodPost, internalLaunchPath(issue, run, launch)+"/end", end, into)
}

func (c *HTTPClient) EndTaskCheckoutMismatch(ctx context.Context, launch claim.TaskLaunch, proof claim.TaskLaunchProof) (report.Retirement, error) {
	var retired report.Retirement
	if err := c.endLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch,
		report.LaunchEndInput{State: checkoutMismatchResult, BindingID: proof.BindingID}, &retired); err != nil {
		return report.Retirement{}, err
	}
	receipt := retired.Receipt
	if retired.Result == checkoutMismatchResult || receipt != nil && receipt.ForLaunch(launch.Issue, launch.Attempt, launch.Launch, receipt.Session) {
		return retired, nil
	}
	return report.Retirement{}, fmt.Errorf("Dispatch did not acknowledge the checkout mismatch of %s attempt %s launch %d",
		launch.Issue, launch.Attempt, launch.Launch)
}
