package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// What a broker asks Google when it reads a group: its own credential's token endpoint, IAM's
// generateAccessToken, which it impersonates the reader account at, and the Directory's member
// list. Each of the three is a stand-in of this run's own, every value in them a fixture, and
// together they let a local stack serve group membership with the broker unmodified.
//
// IAM is the one Google host the broker reaches by name, so it is served under TLS of this run's
// own authority and reached through a CONNECT proxy of this run's own, which tunnels that one host
// and refuses every other. The token endpoint and the Directory are reached at the addresses the
// credentials file and BROKER_DIRECTORY_URL name, so they need neither.
const (
	googleIAMHostname     = "iamcredentials.googleapis.com"
	directoryMembersScope = "https://www.googleapis.com/auth/admin.directory.group.member.readonly"
	directoryTokenPath    = "/token"
	directoryMintPrefix   = "/v1/projects/-/serviceAccounts/"
	directoryMintSuffix   = ":generateAccessToken"

	// The two fixture tokens: the one the broker's own credential reads, and the one IAM mints for
	// the reader account, which the Directory then wants. Neither is a credential of anything.
	directoryOwnToken    = "fixture-own-google-token"
	directoryReaderToken = "fixture-directory-reader-token"
)

// groupFlags are the --group entries, each <group address>=<member>,...; a repeated group adds its
// members to the ones already named.
type groupFlags map[string][]string

func (f groupFlags) String() string { return "" }

func (f groupFlags) Set(value string) error {
	group, members, ok := strings.Cut(value, "=")
	group = strings.TrimSpace(group)
	if !ok || group == "" {
		return errors.New("want <group address>=<member>,...")
	}
	if !strings.Contains(group, "@") {
		return fmt.Errorf("%q is no group address: want its bare address, as a policy's group:<address> names it", group)
	}
	for _, member := range strings.Split(members, ",") {
		member = strings.TrimSpace(member)
		if member == "" {
			continue
		}
		if !strings.Contains(member, "@") {
			return fmt.Errorf("%q is no member address", member)
		}
		if !slices.Contains(f[group], member) {
			f[group] = append(f[group], member)
		}
	}
	if _, named := f[group]; !named {
		f[group] = nil
	}
	return nil
}

// googleDirectoryStand is the three stand-ins and the files a broker needs to use them.
type googleDirectoryStand struct {
	account string
	groups  map[string][]string

	mu    sync.Mutex
	calls []directoryCall
	// log, where serve opened one, holds each call as a JSON line, so a driver in another process
	// reads which groups a broker asked for.
	log io.Writer
}

// directoryCall is one thing a broker asked, recorded in the order it was asked. A token is never
// among its fields.
type directoryCall struct {
	What   string `json:"what"`
	Detail string `json:"detail"`
	Status int    `json:"status"`
}

func (s *googleDirectoryStand) record(what, detail string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	call := directoryCall{What: what, Detail: detail, Status: status}
	s.calls = append(s.calls, call)
	if s.log != nil {
		if line, err := json.Marshal(call); err == nil {
			_, _ = s.log.Write(append(line, '\n'))
		}
	}
}

// Calls is what the broker has asked so far.
func (s *googleDirectoryStand) Calls() []directoryCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

func writeDirectoryJSON(w http.ResponseWriter, status int, body any) {
	payload, err := json.Marshal(body)
	if err != nil {
		http.Error(w, `{"error":{"code":500}}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
}

func directoryError(w http.ResponseWriter, status int, reason string) {
	writeDirectoryJSON(w, status, map[string]any{"error": map[string]any{
		"code": status, "status": reason, "errors": []map[string]string{{"reason": reason}},
	}})
}

// plainHandler serves the broker's own credential endpoint and the Directory, both in plain HTTP:
// the broker reaches each at an address this stand names, so neither needs a certificate.
func (s *googleDirectoryStand) plainHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+directoryTokenPath, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, maxAnswerBody))
		s.record("own-token", "", http.StatusOK)
		writeDirectoryJSON(w, http.StatusOK, map[string]any{
			"access_token": directoryOwnToken, "token_type": "Bearer", "expires_in": 3600,
		})
	})
	mux.HandleFunc("GET /admin/directory/v1/groups/{group}/members", func(w http.ResponseWriter, r *http.Request) {
		group := r.PathValue("group")
		switch {
		case r.Header.Get("Authorization") != "Bearer "+directoryReaderToken:
			s.record("members", group, http.StatusUnauthorized)
			directoryError(w, http.StatusUnauthorized, "authError")
		default:
			members, served := s.groups[group]
			if !served {
				s.record("members", group, http.StatusNotFound)
				directoryError(w, http.StatusNotFound, "notFound")
				return
			}
			s.record("members", group, http.StatusOK)
			listed := make([]map[string]string, 0, len(members))
			for _, member := range members {
				listed = append(listed, map[string]string{
					"email": member, "type": "USER", "status": "ACTIVE", "role": "MEMBER",
				})
			}
			writeDirectoryJSON(w, http.StatusOK, map[string]any{"members": listed})
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.record("unserved", r.Method+" "+r.URL.Path, http.StatusNotFound)
		directoryError(w, http.StatusNotFound, "notFound")
	})
	return mux
}

// mintHandler serves IAM's generateAccessToken for the reader account alone, and only under the
// broker's own token: a mint of any other account, or with any other credential, is refused as
// Google refuses it.
func (s *googleDirectoryStand) mintHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			Scope    []string `json:"scope"`
			Lifetime string   `json:"lifetime"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, maxAnswerBody)).Decode(&asked)
		path, _ := url.PathUnescape(r.URL.Path)
		account := strings.TrimSuffix(strings.TrimPrefix(path, directoryMintPrefix), directoryMintSuffix)
		switch {
		case r.Method != http.MethodPost || !strings.HasPrefix(path, directoryMintPrefix) || !strings.HasSuffix(path, directoryMintSuffix):
			s.record("mint", r.Method+" "+path, http.StatusNotFound)
			directoryError(w, http.StatusNotFound, "notFound")
		case r.Header.Get("Authorization") != "Bearer "+directoryOwnToken:
			s.record("mint", account, http.StatusUnauthorized)
			directoryError(w, http.StatusUnauthorized, "UNAUTHENTICATED")
		case account != s.account:
			s.record("mint", account, http.StatusForbidden)
			directoryError(w, http.StatusForbidden, "PERMISSION_DENIED")
		case !slices.Contains(asked.Scope, directoryMembersScope):
			s.record("mint", account+" without the members scope", http.StatusForbidden)
			directoryError(w, http.StatusForbidden, "PERMISSION_DENIED")
		default:
			s.record("mint", account, http.StatusOK)
			writeDirectoryJSON(w, http.StatusOK, map[string]string{
				"accessToken": directoryReaderToken,
				"expireTime":  time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			})
		}
	})
}

// directoryAuthority is one certificate authority of this run and one leaf it signs for IAM's
// hostname, with the authority's own certificate in PEM for the broker's SSL_CERT_FILE.
func directoryAuthority(hostname string) (authorityPEM []byte, leaf tls.Certificate, err error) {
	authorityKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	authority := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "dev-airlock-stands google directory authority"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(48 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	authorityDER, err := x509.CreateCertificate(rand.Reader, authority, authority, &authorityKey.PublicKey, authorityKey)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	parent, err := x509.ParseCertificate(authorityDER)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: hostname},
		DNSNames:     []string{hostname},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(48 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, template, parent, &leafKey.PublicKey, authorityKey)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	leafKeyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	leaf, err = tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: leafKeyDER}),
	)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authorityDER}), leaf, nil
}

// tunnelDirectoryMint tunnels one CONNECT to IAM's hostname and refuses every other target, so a
// broker that reaches any other host through this proxy is answered 403 and recorded.
func (s *googleDirectoryStand) tunnelDirectoryMint(client net.Conn, upstream string) {
	defer func() { _ = client.Close() }()
	buffered := bufio.NewReader(client)
	request, err := http.ReadRequest(buffered)
	if err != nil || request.Method != http.MethodConnect {
		return
	}
	if request.Host != googleIAMHostname+":443" {
		s.record("tunnel", request.Host, http.StatusForbidden)
		_, _ = io.WriteString(client, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
		return
	}
	s.record("tunnel", request.Host, http.StatusOK)
	server, err := net.Dial("tcp", upstream)
	if err != nil {
		_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	defer func() { _ = server.Close() }()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(server, buffered)
		if half, ok := server.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		}
	}()
	_, _ = io.Copy(client, server)
	<-done
}

// runGoogleDirectory is the google-directory subcommand: it serves the three stand-ins, writes the
// settings a broker needs into <dir>/env, one NAME=VALUE a line, and serves until it is stopped.
func runGoogleDirectory(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dev-airlock-stands google-directory", flag.ContinueOnError)
	fs.SetOutput(stderr)
	groups := groupFlags{}
	dir := fs.String("dir", "", "write the authority, the credentials file and env into `<path>`, and with none a directory of this run's own")
	account := fs.String("reader-account", "group-reader@fixture-project.iam.gserviceaccount.com",
		"IAM mints the Directory's token for this reader `<account>` alone, and the broker reads it as BROKER_DIRECTORY_ACCOUNT")
	persons := fs.String("persons-group", "", "write BROKER_POLICY_GATE_PERSONS=group:`<address>`, which must be one of the --group addresses")
	fs.Var(groups, "group", "the Directory answers `<group address>=<member>,...` (repeatable; a repeated group adds members)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsageError
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "dev-airlock-stands google-directory: unexpected argument %q\n", fs.Arg(0))
		return exitUsageError
	}
	if len(groups) == 0 {
		fmt.Fprintln(stderr, "dev-airlock-stands google-directory: name at least one --group")
		return exitUsageError
	}
	if *persons != "" {
		if _, served := groups[*persons]; !served {
			fmt.Fprintf(stderr, "dev-airlock-stands google-directory: --persons-group %s is no --group of this stand\n", *persons)
			return exitUsageError
		}
	}
	work := *dir
	if work == "" {
		made, err := os.MkdirTemp("", "dev-airlock-google-")
		if err != nil {
			fmt.Fprintf(stderr, "dev-airlock-stands google-directory: %v\n", err)
			return 1
		}
		work = made
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands google-directory: %v\n", err)
		return 1
	}
	stand := &googleDirectoryStand{account: *account, groups: maps.Clone(groups)}
	lines, stop, err := stand.serve(work)
	if err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands google-directory: %v\n", err)
		return 1
	}
	defer stop()
	if *persons != "" {
		lines = append(lines, "BROKER_POLICY_GATE_PERSONS=group:"+*persons)
	}
	slices.Sort(lines)
	if err := writeDirectoryEnv(filepath.Join(work, "env"), lines); err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands google-directory: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "dev-airlock-stands google-directory: serving %d group(s) for %s; its settings are in %s\n",
		len(groups), *account, filepath.Join(work, "env"))
	<-ctx.Done()
	return 0
}

// writeDirectoryEnv writes the settings whole or not at all, so a reader that finds the file finds
// every line of it.
func writeDirectoryEnv(path string, lines []string) error {
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

// serve starts the three stand-ins and the proxy, and answers the settings a broker needs. stop
// closes all of them.
func (s *googleDirectoryStand) serve(dir string) (lines []string, stop func(), err error) {
	authorityPEM, leaf, err := directoryAuthority(googleIAMHostname)
	if err != nil {
		return nil, nil, fmt.Errorf("the stand's certificate authority: %w", err)
	}
	authorityFile := filepath.Join(dir, "iam-ca.pem")
	if err := os.WriteFile(authorityFile, authorityPEM, 0o600); err != nil {
		return nil, nil, err
	}
	calls, err := os.OpenFile(filepath.Join(dir, "calls.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	s.log = calls
	s.mu.Unlock()
	plain, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	mint, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{leaf}, MinVersion: tls.VersionTLS12})
	if err != nil {
		_ = plain.Close()
		return nil, nil, err
	}
	tunnel, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = plain.Close()
		_ = mint.Close()
		return nil, nil, err
	}
	plainServer := &http.Server{Handler: s.plainHandler(), ReadHeaderTimeout: 10 * time.Second}
	mintServer := &http.Server{Handler: s.mintHandler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = plainServer.Serve(plain) }()
	go func() { _ = mintServer.Serve(mint) }()
	go func() {
		for {
			client, err := tunnel.Accept()
			if err != nil {
				return
			}
			go s.tunnelDirectoryMint(client, mint.Addr().String())
		}
	}()
	base := "http://" + plain.Addr().String()
	credentialsFile := filepath.Join(dir, "credentials.json")
	credentials, err := json.Marshal(map[string]string{
		"type":          "authorized_user",
		"client_id":     "dev-airlock-stands.apps.googleusercontent.example",
		"client_secret": "the-stand-in-google-client-secret",
		"refresh_token": "the-stand-in-google-refresh-token",
		"token_uri":     base + directoryTokenPath,
	})
	if err == nil {
		err = os.WriteFile(credentialsFile, credentials, 0o600)
	}
	stop = func() {
		_ = plainServer.Close()
		_ = mintServer.Close()
		_ = tunnel.Close()
		s.mu.Lock()
		s.log = nil
		s.mu.Unlock()
		_ = calls.Close()
	}
	if err != nil {
		stop()
		return nil, nil, err
	}
	proxyURL := "http://" + tunnel.Addr().String()
	return []string{
		"BROKER_DIRECTORY_ACCOUNT=" + s.account,
		"BROKER_DIRECTORY_URL=" + base,
		"GOOGLE_APPLICATION_CREDENTIALS=" + credentialsFile,
		"HTTPS_PROXY=" + proxyURL,
		"NO_PROXY=",
		"SSL_CERT_FILE=" + authorityFile,
		"https_proxy=" + proxyURL,
		"no_proxy=",
	}, stop, nil
}
