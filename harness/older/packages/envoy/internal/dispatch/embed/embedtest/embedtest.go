package embedtest

import (
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
)

type FakeThrottleError struct{ Code string }

func (e FakeThrottleError) Error() string   { return "simulated: " + e.Code }
func (e FakeThrottleError) Throttled() bool { return true }

func BedrockConfig() aws.Config {
	return aws.Config{
		Region:      "us-west-2",
		Credentials: credentials.NewStaticCredentialsProvider("test-access-key", "test-secret-key", ""),
		Retryer:     func() aws.Retryer { return aws.NopRetryer{} },
	}
}
