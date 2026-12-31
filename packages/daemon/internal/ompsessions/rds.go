package ompsessions

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/rds/auth"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	rdsRegion = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+$`)
	rdsLabel  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// ValidateRDS checks the settings used for both the IAM token and the verified PostgreSQL connection.
func (d Database) ValidateRDS() error {
	if !rdsRegion.MatchString(d.Region) || len(d.Region) > 63 {
		return errors.New("region must be an AWS region name")
	}
	domain := d.Region + ".rds.amazonaws.com"
	if strings.HasPrefix(d.Region, "cn-") {
		domain += ".cn"
	}
	instance, native := strings.CutSuffix(d.Host, "."+domain)
	name, id, _ := strings.Cut(instance, ".")
	if !native || !rdsLabel.MatchString(name) || !rdsLabel.MatchString(id) {
		return errors.New("host must be a native RDS DNS endpoint in the configured region")
	}
	if d.Port == 0 {
		return errors.New("port must be between 1 and 65535")
	}
	if !validRDSIdentifier(d.Name) {
		return errors.New("name must be a PostgreSQL database name of 1 to 63 bytes without slashes or control characters")
	}
	if !validRDSIdentifier(d.User) {
		return errors.New("user must be a PostgreSQL login name of 1 to 63 bytes without slashes or control characters")
	}
	if !filepath.IsAbs(d.CAFile) || strings.ContainsFunc(d.CAFile, unicode.IsControl) {
		return errors.New("ca_file must be an absolute path to the trusted RDS CA bundle")
	}
	return nil
}

func validRDSIdentifier(value string) bool {
	return value != "" && len(value) <= 63 && utf8.ValidString(value) && value == strings.TrimSpace(value) &&
		!strings.ContainsRune(value, '/') && !strings.ContainsFunc(value, unicode.IsControl)
}

// RDSLogin opens PostgreSQL connections with the trusted process's AWS credential provider.
type RDSLogin struct {
	config *pgconn.Config
}

// NewRDSLogin loads the AWS workload configuration for the session database's region.
func NewRDSLogin(ctx context.Context, database Database) (*RDSLogin, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(database.Region))
	if err != nil {
		return nil, errors.New("load AWS workload configuration for RDS IAM authentication")
	}
	return newRDSLogin(database, cfg.Credentials)
}

func newRDSLogin(database Database, credentials aws.CredentialsProvider) (*RDSLogin, error) {
	if err := database.ValidateRDS(); err != nil {
		return nil, err
	}
	if os.Getenv("PGSERVICE") != "" {
		return nil, errors.New("the RDS session proxy needs PGSERVICE unset; set the daemon database's service in its connection string")
	}
	bundle, err := os.ReadFile(database.CAFile)
	if err != nil {
		return nil, fmt.Errorf("read the trusted RDS CA bundle: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(bundle) {
		return nil, errors.New("the trusted RDS CA bundle contains no PEM certificate")
	}
	// ParseConfig supplies pgx's defaults. Set every connection and TLS input before replacing them with the RDS settings.
	config, err := pgconn.ParseConfig("host=localhost port=5432 user=postgres dbname=postgres password='' passfile='' " +
		"sslmode=disable sslrootcert='' sslnegotiation=postgres sslcertmode=disable connect_timeout=15 target_session_attrs=read-write " +
		"channel_binding=disable require_auth=password min_protocol_version=3.0 max_protocol_version=3.0")
	if err != nil {
		return nil, errors.New("initialize the RDS PostgreSQL connection configuration")
	}
	config.Host, config.Port, config.Database, config.User = database.Host, database.Port, database.Name, database.User
	config.TLSConfig = &tls.Config{ServerName: database.Host, RootCAs: roots, MinVersion: tls.VersionTLS12}
	config.RuntimeParams = nil
	endpoint := net.JoinHostPort(database.Host, strconv.Itoa(int(database.Port)))
	config.AfterNetConnect = func(ctx context.Context, attempt *pgconn.Config, conn net.Conn) (net.Conn, error) {
		attempt.Password = ""
		secure, ok := conn.(*tls.Conn)
		if !ok || secure.HandshakeContext(ctx) != nil {
			return conn, errRDSTLS
		}
		token, err := auth.BuildAuthToken(ctx, endpoint, database.Region, database.User, credentials)
		if err != nil {
			return conn, errRDSToken
		}
		attempt.Password = token
		return conn, nil
	}
	return &RDSLogin{config: config}, nil
}

var (
	errRDSTLS   = errors.New("verify the RDS server's TLS certificate")
	errRDSToken = errors.New("sign the RDS IAM token with the AWS workload identity")
)

// Connect creates a physical connection and uses an IAM token only during startup.
func (l *RDSLogin) Connect(ctx context.Context, runtimeParams map[string]string) (*pgconn.PgConn, error) {
	config := l.config.Copy()
	config.RuntimeParams = maps.Clone(runtimeParams)
	defer func() { config.Password = "" }()
	conn, err := pgconn.ConnectConfig(ctx, config)
	switch {
	case err == nil:
		return conn, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, errRDSTLS):
		return nil, errRDSTLS
	case errors.Is(err, errRDSToken):
		return nil, errRDSToken
	default:
		return nil, fmt.Errorf("connect to the RDS session database at %s:%d with verified TLS and IAM authentication", config.Host, config.Port)
	}
}
