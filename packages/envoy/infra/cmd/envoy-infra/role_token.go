package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

const (
	roleTokenCallTimeout = 10 * time.Second
	roleTokenRetryDelay  = 2 * time.Second
	roleTokenRefreshLead = time.Minute
)

func awsRoleTokenUsage(stderr io.Writer) {
	stderrf(stderr, "usage: envoy-infra aws-role-token --audience <audience> --file <absolute path> [--owner <user>]\n")
	stderrf(stderr, "       envoy-infra aws-role-token --check --file <absolute path>\n")
	stderrf(stderr, "Uses the AWS SDK region and credentials. The output directory must already exist.\n")
	stderrf(stderr, "Refreshes before expiration and keeps the last token on errors, even after it expires.\n")
	stderrf(stderr, "--check exits 0 while the token is current and 1 otherwise. The file's modification time records its STS expiration.\n")
}

func runAWSRoleToken(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("envoy-infra aws-role-token", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { awsRoleTokenUsage(stderr) }
	audience := flags.String("audience", "", "intended recipient of the AWS role token")
	file := flags.String("file", "", "absolute path for the token file")
	owner := flags.String("owner", "", "local user that owns the token file")
	check := flags.Bool("check", false, "check whether the published token has expired")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		stderrf(stderr, "envoy-infra aws-role-token: unexpected positional arguments\n")
		return 2
	}
	if *check && (*audience != "" || *owner != "") {
		stderrf(stderr, "envoy-infra aws-role-token: --check takes --file only\n")
		return 2
	}
	path := filepath.Clean(*file)
	if !filepath.IsAbs(path) || filepath.Dir(path) == path {
		stderrf(stderr, "envoy-infra aws-role-token: --file requires an absolute file path\n")
		return 2
	}
	if *check {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || !info.ModTime().After(time.Now()) {
			return 1
		}
		return 0
	}
	if strings.TrimSpace(*audience) == "" || utf8.RuneCountInString(*audience) > 1000 {
		stderrf(stderr, "envoy-infra aws-role-token: --audience requires a nonempty value of at most 1000 characters\n")
		return 2
	}
	uid := -1
	if *owner != "" {
		account, err := user.Lookup(*owner)
		if err == nil {
			uid, err = strconv.Atoi(account.Uid)
		}
		if err != nil || uid < 0 {
			stderrf(stderr, "envoy-infra aws-role-token: --owner requires a local user with a numeric UID\n")
			return 2
		}
	}

	loadCtx, cancelLoad := context.WithTimeout(ctx, roleTokenCallTimeout)
	cfg, err := config.LoadDefaultConfig(loadCtx, config.WithClientLogMode(0))
	cancelLoad()
	if ctx.Err() != nil {
		return 0
	}
	if err != nil {
		stderrf(stderr, "envoy-infra aws-role-token: could not load AWS SDK configuration\n")
		return 1
	}
	if cfg.Region == "" || cfg.Region == "aws-global" {
		stderrf(stderr, "envoy-infra aws-role-token: configure a regional STS endpoint with AWS_REGION\n")
		return 2
	}
	client := sts.NewFromConfig(cfg, func(options *sts.Options) {
		options.Retryer = aws.NopRetryer{}
	})
	request := &sts.GetWebIdentityTokenInput{
		Audience:         []string{*audience},
		SigningAlgorithm: aws.String("RS256"),
		DurationSeconds:  aws.Int32(300),
	}
	for ctx.Err() == nil {
		expiration, err := refreshAWSRoleToken(ctx, client, request, path, uid)
		if ctx.Err() != nil {
			break
		}
		delay := roleTokenRetryDelay
		if err != nil {
			stderrf(stderr, "envoy-infra aws-role-token: %v\n", err)
		} else {
			remaining := time.Until(expiration)
			delay = remaining - min(roleTokenRefreshLead, remaining/4)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	return 0
}

func refreshAWSRoleToken(ctx context.Context, client *sts.Client, request *sts.GetWebIdentityTokenInput, path string, uid int) (time.Time, error) {
	callCtx, cancel := context.WithTimeout(ctx, roleTokenCallTimeout)
	defer cancel()
	out, err := client.GetWebIdentityToken(callCtx, request)
	if err != nil {
		var response interface{ HTTPStatusCode() int }
		switch {
		case errors.Is(callCtx.Err(), context.DeadlineExceeded):
			return time.Time{}, errors.New("STS GetWebIdentityToken timed out")
		case errors.As(err, &response):
			return time.Time{}, fmt.Errorf("STS GetWebIdentityToken failed with HTTP status %d", response.HTTPStatusCode())
		default:
			return time.Time{}, errors.New("STS GetWebIdentityToken failed before a response was received")
		}
	}
	token := aws.ToString(out.WebIdentityToken)
	if token == "" || out.Expiration == nil || !out.Expiration.After(time.Now()) {
		return time.Time{}, errors.New("STS GetWebIdentityToken returned no usable token and expiration")
	}
	if err := writeAWSRoleToken(path, token, uid, *out.Expiration); err != nil {
		return time.Time{}, fmt.Errorf("publish the token file: %w", err)
	}
	return *out.Expiration, nil
}

func writeAWSRoleToken(path, token string, uid int, expiresAt time.Time) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".aws-role-token-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.WriteString(token); err != nil {
		return err
	}
	if err := file.Chmod(0o600); err != nil {
		return err
	}
	if uid >= 0 {
		if err := file.Chown(uid, -1); err != nil {
			return err
		}
	}
	if err := os.Chtimes(file.Name(), time.Time{}, expiresAt); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
