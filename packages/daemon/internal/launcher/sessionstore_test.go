package launcher

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// INFRA-9380: an actor reaches the session store's pooler only through a passthrough that takes TLS the
// client starts at once (sslnegotiation=direct) and routes by the server name of its ClientHello, which
// names the pooler with no final dot, while the actor's login names the pooler's host with one (staging's
// is 10p60ugg7adkg.3ox1wqqol43du.global.sql-psa.goog.). No relay runs for an actor: the role's Oh My Pi
// reads the login itself. Here the pinned Oh My Pi reads a login, as role-init writes it, that names a
// fake pooler as "localhost." with sslmode=verify-full and the pooler's CA. The pooler closes any
// connection whose first byte is not a TLS handshake record or whose ClientHello does not name
// "localhost", and carries the others on to a real Postgres. Every connection the pooler sees starts TLS
// at once and names "localhost", and Oh My Pi creates its session table through it. The control is the
// former pin, whose Bun SQL client sends a Postgres SSLRequest first.
func TestAnActorRolesOhMyPiReachesThePoolerWithTLSStartedAtOnce(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	plain := testdb.PlainDatabase(t, "legion_launcher_pooler")
	database, err := pgx.ParseConfig(plain)
	if err != nil {
		t.Fatal(err)
	}
	pooler := startPoolerFake(t, func(ctx context.Context) (net.Conn, error) {
		network, address := "tcp", net.JoinHostPort(database.Host, strconv.Itoa(int(database.Port)))
		if strings.HasPrefix(database.Host, "/") {
			network, address = "unix", filepath.Join(database.Host, ".s.PGSQL."+strconv.Itoa(int(database.Port)))
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	})
	password := cmp.Or(database.Password, "unused-under-trust")
	if sessionTables(t, plain) {
		t.Fatal("the new database already holds omp_session_files, so the check below proves nothing")
	}
	dsnFile := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsnFile, []byte(pooler.login(database.User, password, database.Database)), 0o600); err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	testbin.OMPHome(t, omp, home)
	cmd := exec.CommandContext(testwait.Context(t), omp, "session", "lease", "--", "pooler-test")
	cmd.Dir = home
	cmd.Env = append(testbin.OMPEnviron(home),
		ompsessions.StorageVariable+"="+ompsessions.SQLStorage, ompsessions.DSNFileVariable+"="+dsnFile)
	output, _ := cmd.CombinedOutput()

	hellos := pooler.hellos()
	if len(hellos) == 0 {
		t.Fatalf("the pooler saw no connection; Oh My Pi printed: %s", output)
	}
	for i, hello := range hellos {
		if hello.first != tlsHandshakeRecord {
			t.Fatalf("connection %d to the pooler began with byte %#x, not a TLS handshake record (%#x): its client did not start TLS at once; Oh My Pi printed: %s",
				i, hello.first, tlsHandshakeRecord, output)
		}
		if hello.serverName != "localhost" {
			t.Fatalf("connection %d to the pooler named %q in its ClientHello (read %t), want \"localhost\", with no final dot; Oh My Pi printed: %s",
				i, hello.serverName, hello.parsed, output)
		}
	}
	if !sessionTables(t, plain) {
		t.Fatalf("Oh My Pi did not create omp_session_files through the pooler; it printed: %s", output)
	}
}

const tlsHandshakeRecord = 0x16

// poolerFake is a session store pooler behind an actor's egress passthrough: the passthrough routes a
// connection only when its first bytes are a TLS ClientHello whose server name is the pooler's host,
// "localhost", and then the pooler serves TLS with a certificate for that host and carries the
// connection on to upstream. It listens on 127.0.0.1 and, where the host has it, on ::1 at the same
// port, as "localhost." can resolve to either.
type poolerFake struct {
	t        *testing.T
	port     string
	config   *tls.Config
	caFile   string
	upstream func(context.Context) (net.Conn, error)

	mu   sync.Mutex
	seen []poolerHello
}

type poolerHello struct {
	first      byte
	serverName string
	parsed     bool
}

func startPoolerFake(t *testing.T, upstream func(context.Context) (net.Conn, error)) *poolerFake {
	t.Helper()
	cert, caPEM := localhostCertificate(t)
	caFile := filepath.Join(t.TempDir(), "pooler-ca.pem")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	listeners := []net.Listener{listener}
	if v6, err := net.Listen("tcp", net.JoinHostPort("::1", port)); err == nil {
		listeners = append(listeners, v6)
	} else {
		t.Logf("the pooler fake listens on 127.0.0.1 only: %v", err)
	}
	p := &poolerFake{t: t, port: port, caFile: caFile, upstream: upstream,
		config: &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"postgresql"}, MinVersion: tls.VersionTLS12}}
	ctx, cancel := context.WithCancel(context.Background())
	var served sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		for _, l := range listeners {
			_ = l.Close()
		}
		served.Wait()
	})
	for _, l := range listeners {
		served.Add(1)
		go func() {
			defer served.Done()
			for {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				served.Add(1)
				go func() {
					defer served.Done()
					p.serve(ctx, conn)
				}()
			}
		}()
	}
	return p
}

// login names the pooler as "localhost.", with a final dot, as the staging pooler's host has one.
func (p *poolerFake) login(user, password, database string) string {
	query := url.Values{"sslmode": {"verify-full"}, "sslnegotiation": {"direct"}, "sslrootcert": {p.caFile}}
	return (&url.URL{Scheme: "postgres", User: url.UserPassword(user, password), Host: "localhost.:" + p.port,
		Path: "/" + database, RawQuery: query.Encode()}).String()
}

func (p *poolerFake) hellos() []poolerHello {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]poolerHello(nil), p.seen...)
}

func (p *poolerFake) serve(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetReadDeadline(time.Now().Add(waitBound(p.t)))
	header := make([]byte, 5)
	if _, err := io.ReadFull(conn, header[:1]); err != nil {
		return
	}
	hello := poolerHello{first: header[0]}
	var record []byte
	if header[0] == tlsHandshakeRecord {
		if _, err := io.ReadFull(conn, header[1:]); err == nil {
			record = make([]byte, binary.BigEndian.Uint16(header[3:]))
			if _, err := io.ReadFull(conn, record); err == nil {
				hello.serverName, hello.parsed = helloServerName(record)
			}
		}
	}
	p.mu.Lock()
	p.seen = append(p.seen, hello)
	p.mu.Unlock()
	if !hello.parsed || hello.serverName != "localhost" {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	served := tls.Server(&replayConn{Conn: conn, pending: append(header, record...)}, p.config)
	if err := served.HandshakeContext(ctx); err != nil || p.upstream == nil {
		return
	}
	upstream, err := p.upstream(ctx)
	if err != nil {
		p.t.Logf("the pooler fake could not reach its upstream: %v", err)
		return
	}
	defer upstream.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(upstream, served)
		_ = upstream.Close()
	}()
	_, _ = io.Copy(served, upstream)
	_ = conn.Close()
	<-done
}

// helloServerName reads the host_name of the server_name extension of the ClientHello that record, the
// body of one TLS handshake record, holds.
func helloServerName(record []byte) (string, bool) {
	r := helloReader{b: record}
	if r.byte() != 1 { // ClientHello
		return "", false
	}
	body := r.sub(3)
	body.skip(2 + 32) // legacy_version, random
	body.sub(1)       // legacy_session_id
	body.sub(2)       // cipher_suites
	body.sub(1)       // legacy_compression_methods
	extensions := body.sub(2)
	for extensions.ok && len(extensions.b) > 0 {
		kind := extensions.uint(2)
		data := extensions.sub(2)
		if kind != 0 {
			continue
		}
		names := data.sub(2)
		for names.ok && len(names.b) > 0 {
			nameType := names.byte()
			name := names.sub(2)
			if nameType == 0 && name.ok {
				return string(name.b), true
			}
		}
	}
	return "", false
}

type helloReader struct {
	b  []byte
	ok bool
}

func (r *helloReader) skip(n int) []byte {
	if r.b == nil || len(r.b) < n {
		r.b, r.ok = nil, false
		return nil
	}
	taken := r.b[:n]
	r.b = r.b[n:]
	return taken
}

func (r *helloReader) uint(n int) int {
	value := 0
	for _, b := range r.skip(n) {
		value = value<<8 | int(b)
	}
	return value
}

func (r *helloReader) byte() int { return r.uint(1) }

func (r *helloReader) sub(lengthBytes int) helloReader {
	n := r.uint(lengthBytes)
	body := r.skip(n)
	return helloReader{b: body, ok: body != nil}
}

type replayConn struct {
	net.Conn
	pending []byte
}

func (c *replayConn) Read(b []byte) (int, error) {
	if len(c.pending) > 0 {
		n := copy(b, c.pending)
		c.pending = c.pending[n:]
		return n, nil
	}
	return c.Conn.Read(b)
}

// localhostCertificate is a self-signed certificate for "localhost" and its PEM, which verifies it.
func localhostCertificate(t *testing.T) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// sessionTables says whether dsn's database holds Oh My Pi's session table.
func sessionTables(t *testing.T, dsn string) bool {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var present bool
	if err := conn.QueryRow(ctx, "select to_regclass('omp_session_files') is not null").Scan(&present); err != nil {
		t.Fatal(err)
	}
	return present
}
