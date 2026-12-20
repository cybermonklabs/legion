package awstest

import (
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
)

// endpointRetryer is the retryer the AWS SDK's container-credentials endpoint client builds for
// itself where it is given none (credentials/endpointcreds/internal/client.New): the standard
// retryer, its attempts and retryable errors, 429 among them, with no backoff between attempts.
func endpointRetryer() aws.Retryer {
	return retry.NewStandard(func(o *retry.StandardOptions) {
		o.Retryables = append(o.Retryables, retry.RetryableHTTPStatusCode{
			Codes: map[int]struct{}{
				http.StatusTooManyRequests: {},
			},
		})
		o.Backoff = retry.BackoffDelayerFunc(func(int, error) (time.Duration, error) { return 0, nil })
	})
}
