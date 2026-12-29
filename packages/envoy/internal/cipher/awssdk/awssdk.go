package awssdk

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	smithylogging "github.com/aws/smithy-go/logging"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
)

const Message = "broker: aws sdk"

type Log struct{}

func (Log) Logf(classification smithylogging.Classification, format string, v ...any) {
	level := slog.LevelWarn
	if classification == smithylogging.Debug {
		level = slog.LevelDebug
	}
	slog.Log(context.Background(), level, Message, answer.ClipFields([]any{"text", fmt.Sprintf(format, v...)})...)
}

func LoadConfig(ctx context.Context) (aws.Config, error) {
	return awsconfig.LoadDefaultConfig(ctx, awsconfig.WithLogger(Log{}))
}
