// Package signin is how a program signs its connections to PostgreSQL in, by the password of the database's
// URL or by an AWS RDS IAM token.
package signin

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/rds/auth"

	"github.com/sjawhar/envoy/internal/cipher/awssdk"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// Options are the options of a database whose connections sign in by an IAM token, where iam says so.
func Options(ctx context.Context, iam bool) ([]store.Option, error) {
	mint, err := Minter(ctx, iam)
	if err != nil || mint == nil {
		return nil, err
	}
	return []store.Option{store.WithTokenMinter(mint)}, nil
}

// Minter makes the token of each connection, and is nil for a database whose connections need none.
func Minter(ctx context.Context, iam bool) (store.TokenMinter, error) {
	if !iam {
		return nil, nil
	}
	awsCfg, err := awssdk.LoadConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load the AWS configuration: %w", err)
	}
	return rdsAuthTokens(awsCfg)
}

func rdsAuthTokens(awsCfg aws.Config) (store.TokenMinter, error) {
	if awsCfg.Region == "" {
		return nil, errors.New("signing in to the database by RDS IAM token needs an AWS region (AWS_REGION, AWS_DEFAULT_REGION or the shared AWS config), and none is set")
	}
	return func(ctx context.Context, endpoint, user string) (string, error) {
		return auth.BuildAuthToken(ctx, endpoint, awsCfg.Region, user, awsCfg.Credentials)
	}, nil
}
