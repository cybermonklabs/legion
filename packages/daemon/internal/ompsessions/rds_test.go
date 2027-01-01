package ompsessions

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/jackc/pgx/v5/pgproto3"
)

const testRDSHost = "sessions.abc123.us-west-2.rds.amazonaws.com"

func TestRDSLoginUsesItsOwnCAFile(t *testing.T) {
	_, authority := rdsTestCert(t, testRDSHost)
	dir := t.TempDir()
	caFile := filepath.Join(dir, "rds-ca.pem")
	if err := os.WriteFile(caFile, authority, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGSSLROOTCERT", filepath.Join(dir, "unrelated-daemon-ca.pem"))
	_, err := newRDSLogin(Database{
		Host: testRDSHost, Port: 5432, Region: "us-west-2", CAFile: caFile,
		Name: "legion_sessions", User: "legion_writer",
	}, nil)
	if err != nil {
		t.Fatalf("configure RDS login with its own CA: %v", err)
	}
}

func TestRDSLoginSignsEachTLSConnectionAndClearsItsToken(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name, serverName               string
		trusted, tls, refuse, readOnly bool
		connections                    int
	}{
		{name: "two physical connections", serverName: testRDSHost, trusted: true, tls: true, connections: 2},
		{name: "read-only server", serverName: testRDSHost, trusted: true, tls: true, readOnly: true, connections: 1},
		{name: "wrong server name", serverName: "other.abc123.us-west-2.rds.amazonaws.com", trusted: true, tls: true, connections: 1},
		{name: "untrusted certificate", serverName: testRDSHost, tls: true, connections: 1},
		{name: "server refuses TLS", serverName: testRDSHost, trusted: true, connections: 1},
		{name: "database echoes rejected token", serverName: testRDSHost, trusted: true, tls: true, refuse: true, connections: 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			cert, authority := rdsTestCert(t, scenario.serverName)
			if !scenario.trusted {
				_, authority = rdsTestCert(t, testRDSHost)
			}
			caFile := filepath.Join(t.TempDir(), "rds-ca.pem")
			if err := os.WriteFile(caFile, authority, 0o600); err != nil {
				t.Fatal(err)
			}
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			var minted int
			credentials := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				minted++
				return aws.Credentials{AccessKeyID: "FIXTUREACCESS" + strconv.Itoa(minted), SecretAccessKey: "fixture-secret"}, nil
			})
			login, err := newRDSLogin(Database{
				Host: testRDSHost, Port: 5432, Region: "us-west-2", CAFile: caFile,
				Name: "legion_sessions", User: "legion_writer",
			}, credentials)
			if err != nil {
				t.Fatal(err)
			}
			var dials int
			dial := login.config.DialFunc
			login.config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				dials++
				return dial(ctx, network, address)
			}
			login.config.LookupFunc = func(_ context.Context, host string) ([]string, error) {
				if host != testRDSHost {
					return nil, errors.New("lookup did not use the native RDS endpoint")
				}
				return []string{listener.Addr().String()}, nil
			}
			for n := 1; n <= scenario.connections; n++ {
				wantAuth := scenario.tls && scenario.trusted && scenario.serverName == testRDSHost
				serverDone := make(chan error, 1)
				go func() {
					serverDone <- serveRDSLogin(&tls.Config{Certificates: []tls.Certificate{cert}}, listener, scenario.tls, wantAuth, scenario.refuse, scenario.readOnly, n)
				}()
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				conn, err := login.Connect(ctx, nil)
				cancel()
				if conn != nil {
					state, err := conn.Hijack()
					if err != nil {
						t.Fatal(err)
					}
					if state.Config.Password != "" {
						t.Error("the established connection retained its IAM token")
					}
					_ = state.Conn.Close()
				}
				if wantAuth && !scenario.refuse && !scenario.readOnly {
					if err != nil || conn == nil {
						t.Fatal("a verified and authenticated connection failed")
					}
				} else if err == nil || conn != nil || strings.Contains(err.Error(), "DBUser=") {
					t.Fatal("the connection did not fail closed with a secret-free error")
				}
				select {
				case err := <-serverDone:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("the PostgreSQL fixture did not finish")
				}
				if wantAuth && minted != n || !wantAuth && minted != 0 {
					t.Fatalf("credentials retrieved %d times after attempt %d, verified TLS %t", minted, n, wantAuth)
				}
				if dials != n {
					t.Fatalf("attempt %d opened %d physical connections, want one dial per attempt and no TLS fallback", n, dials)
				}
			}
		})
	}
}

func rdsTestCert(t *testing.T, hostname string) (tls.Certificate, []byte) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{hostname}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func serveRDSLogin(tlsConfig *tls.Config, listener net.Listener, acceptTLS, wantAuth, refuse, readOnly bool, attempt int) error {
	socket, err := listener.Accept()
	if err != nil {
		return err
	}
	defer socket.Close()
	_ = socket.SetDeadline(time.Now().Add(3 * time.Second))
	backend := pgproto3.NewBackend(socket, socket)
	if first, err := backend.ReceiveStartupMessage(); err != nil {
		return err
	} else if _, ok := first.(*pgproto3.SSLRequest); !ok {
		return fmt.Errorf("upstream first message = %T, want an SSLRequest", first)
	}
	if !acceptTLS {
		_, err := socket.Write([]byte("N"))
		return err
	}
	if _, err := socket.Write([]byte("S")); err != nil {
		return err
	}
	secure := tls.Server(socket, tlsConfig)
	if err := secure.Handshake(); err != nil && !wantAuth {
		return nil
	} else if err != nil {
		return err
	} else if !wantAuth {
		return errors.New("the client accepted a bad certificate")
	}
	backend = pgproto3.NewBackend(secure, secure)
	message, err := backend.ReceiveStartupMessage()
	if err != nil {
		return err
	}
	startup, ok := message.(*pgproto3.StartupMessage)
	if !ok || startup.Parameters["user"] != "legion_writer" || startup.Parameters["database"] != "legion_sessions" {
		return errors.New("upstream startup did not name the configured login and database")
	}
	backend.Send(&pgproto3.AuthenticationCleartextPassword{})
	if err := backend.Flush(); err != nil {
		return err
	}
	if err := backend.SetAuthType(pgproto3.AuthTypeCleartextPassword); err != nil {
		return err
	}
	message, err = backend.Receive()
	if err != nil {
		return err
	}
	password, ok := message.(*pgproto3.PasswordMessage)
	if !ok {
		return fmt.Errorf("upstream authentication message = %T, want a password message", message)
	}
	token, err := url.Parse("https://" + password.Password)
	if err != nil || token.Host != testRDSHost+":5432" {
		return errors.New("the token must name the native RDS endpoint and port")
	}
	query := token.Query()
	credential := "FIXTUREACCESS" + strconv.Itoa(attempt) + "/"
	if query.Get("DBUser") != "legion_writer" || query.Get("Action") != "connect" || query.Get("X-Amz-Expires") != "900" ||
		!strings.HasPrefix(query.Get("X-Amz-Credential"), credential) || !strings.Contains(query.Get("X-Amz-Credential"), "/us-west-2/rds-db/aws4_request") {
		return errors.New("the token must use the configured login, region and current credentials")
	}
	if refuse {
		backend.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: "28P01", Message: password.Password})
		return backend.Flush()
	}
	backend.Send(&pgproto3.AuthenticationOk{})
	backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	if err := backend.Flush(); err != nil {
		return err
	}
	message, err = backend.Receive()
	if err != nil {
		return err
	}
	queryMessage, ok := message.(*pgproto3.Query)
	if !ok || queryMessage.String != "show transaction_read_only" {
		return errors.New("the client did not check whether the upstream can write")
	}
	value := "off"
	if readOnly {
		value = "on"
	}
	backend.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
		{Name: []byte("transaction_read_only"), DataTypeOID: 25, DataTypeSize: -1, TypeModifier: -1},
	}})
	backend.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(value)}})
	backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SHOW")})
	backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	return backend.Flush()
}
