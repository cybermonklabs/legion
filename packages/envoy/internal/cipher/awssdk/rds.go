package awssdk

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/rds/auth"
	"github.com/jackc/pgx/v5/pgconn"
)

const rdsHostSuffix = ".rds.amazonaws.com"

func RDSSignIn(setting, databaseURL string) (bool, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		return false, nil
	}
	query := parsed.Query()
	if parsed.User.Username() == "" && query.Get("user") == "" {
		return false, nil
	}
	if _, hasPassword := parsed.User.Password(); hasPassword || query.Has("password") {
		return false, nil
	}
	var host string
	for _, named := range append(strings.Split(parsed.Host, ","), strings.Split(query.Get("host"), ",")...) {
		hostname := named
		if h, _, err := net.SplitHostPort(named); err == nil {
			hostname = h
		}
		if strings.HasSuffix(strings.ToLower(hostname), rdsHostSuffix) {
			host = hostname
			break
		}
	}
	if host == "" {
		return false, nil
	}
	refuse := func(why string) (bool, error) {
		return false, fmt.Errorf("%s signs in to %s by RDS IAM token, a password to the database for 15 minutes, so it must verify that host: name it alone, with sslmode=verify-full and an sslrootcert file (the broker image ships the RDS CA bundle at /etc/ssl/rds/global-bundle.pem); %s", setting, host, why)
	}
	conn, err := pgconn.ParseConfig(databaseURL)
	if err != nil {
		var parseErr *pgconn.ParseConfigError
		if errors.As(err, &parseErr) && errors.Unwrap(parseErr) != nil {
			err = errors.Unwrap(parseErr)
		} else {
			err = errors.New("its connection settings do not parse")
		}
		return refuse("pgx cannot read it: " + err.Error())
	}
	if conn.Password != "" {
		return false, nil
	}
	attempts := []*pgconn.FallbackConfig{{Host: conn.Host, Port: conn.Port, TLSConfig: conn.TLSConfig}}
	attempts = append(attempts, conn.Fallbacks...)
	for _, attempt := range attempts {
		if !strings.EqualFold(attempt.Host, host) {
			return refuse("it names another host too")
		}
	}
	for _, attempt := range attempts {
		if attempt.TLSConfig == nil || attempt.TLSConfig.InsecureSkipVerify || attempt.TLSConfig.ServerName != attempt.Host {
			return refuse("its sslmode is not verify-full")
		}
		if attempt.TLSConfig.RootCAs == nil {
			return refuse("it names no sslrootcert")
		}
	}
	if system, err := x509.SystemCertPool(); err == nil && conn.TLSConfig.RootCAs.Equal(system) {
		return refuse("its sslrootcert is the system trust store (sslrootcert=system), which holds no RDS CA, so every sign-in would fail")
	}
	return true, nil
}

func DatabaseSignIn(ctx context.Context, iam bool) (func(ctx context.Context, endpoint, user string) (string, error), error) {
	if !iam {
		return nil, nil
	}
	awsCfg, err := LoadConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load the AWS configuration: %w", err)
	}
	return rdsAuthTokens(awsCfg)
}

func rdsAuthTokens(awsCfg aws.Config) (func(ctx context.Context, endpoint, user string) (string, error), error) {
	if awsCfg.Region == "" {
		return nil, errors.New("signing in to the database by RDS IAM token needs an AWS region (AWS_REGION, AWS_DEFAULT_REGION or the shared AWS config), and none is set")
	}
	return func(ctx context.Context, endpoint, user string) (string, error) {
		return auth.BuildAuthToken(ctx, endpoint, awsCfg.Region, user, awsCfg.Credentials)
	}, nil
}
