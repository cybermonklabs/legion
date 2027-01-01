package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redirects"
)

const enrollTimeout = 30 * time.Second

type enrollReport struct {
	CredentialID   string    `json:"credential_id"`
	EnrollmentID   string    `json:"enrollment_id"`
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
}

func runEnrollPod(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dev-airlock-stands enroll-pod", flag.ContinueOnError)
	fs.SetOutput(stderr)
	url := fs.String("url", "", "the broker's base `<url>`, which is also the request object's audience")
	service := fs.String("service", "legion-daemon", "the service `<name>` BROKER_SERVICE_LOGINS lists the registrar account for")
	tokenFile := fs.String("token-file", "", "`<path>` of the registrar account's projected ServiceAccount token")
	podTokenFile := fs.String("pod-token-file", "", "`<path>` of the pod's own projected token, for the broker's audience")
	podUID := fs.String("pod-uid", "", "the pod's `<uid>`, which its token must name")
	thumbprint := fs.String("thumbprint", "", "the `<thumbprint>` of the session's signing key, as agent-secrets keygen printed it")
	session := fs.String("session", "", "the Envoy `<session id>` the broker notifies about this session's requests")
	slot := fs.String("slot", "", "which of the pod's independent enrolments this is, for a pod that holds several")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsageError
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "dev-airlock-stands enroll-pod: unexpected argument %q\n", fs.Arg(0))
		return exitUsageError
	}
	for _, required := range []struct{ flag, value string }{
		{"--url", *url}, {"--token-file", *tokenFile}, {"--pod-token-file", *podTokenFile},
		{"--pod-uid", *podUID}, {"--thumbprint", *thumbprint},
	} {
		if required.value == "" {
			fmt.Fprintf(stderr, "dev-airlock-stands enroll-pod: %s is required\n", required.flag)
			return exitUsageError
		}
	}
	base := cipherclient.WithoutTrailingSlashes(*url)
	if err := cipheraddr.New(base).RefuseProxiedLocalhost("--url"); err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands enroll-pod: %v\n", err)
		return exitUsageError
	}
	registrarToken, err := readToken(*tokenFile)
	if err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands enroll-pod: %v\n", err)
		return 1
	}
	podToken, err := readToken(*podTokenFile)
	if err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands enroll-pod: %v\n", err)
		return 1
	}

	key, err := proof.NewKey()
	if err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands enroll-pod: generate the launcher key: %v\n", err)
		return 1
	}
	request, err := record.Sign(key, base, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: *service, Service: *service},
	}, "", "", nil, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands enroll-pod: sign the request object: %v\n", err)
		return 1
	}
	var login struct {
		CredentialID string `json:"credential_id"`
	}
	if err := call(ctx, http.MethodPost, base+"/v1/launcher-credentials/token", nil,
		map[string]string{"token": registrarToken, "request": request}, &login); err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands enroll-pod: the service login: %v\n", err)
		return 1
	}
	if login.CredentialID == "" {
		fmt.Fprintln(stderr, "dev-airlock-stands enroll-pod: the service login answered no credential_id")
		return 1
	}

	body := map[string]any{
		"kind": "pod", "runtime_id": *podUID, "thumbprint": *thumbprint, "pod_token": podToken,
	}
	if *slot != "" {
		body["slot"] = *slot
	}
	if *session != "" {
		body["session_id"] = *session
	}
	signed, err := proof.SignLauncher(key, login.CredentialID, http.MethodPost, base+"/v1/enrollments", time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands enroll-pod: sign the launcher proof: %v\n", err)
		return 1
	}
	var enrolled struct {
		EnrollmentID   string    `json:"enrollment_id"`
		LeaseExpiresAt time.Time `json:"lease_expires_at"`
	}
	if err := call(ctx, http.MethodPost, base+"/v1/enrollments", map[string]string{"Proof": signed}, body, &enrolled); err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands enroll-pod: the enrolment: %v\n", err)
		return 1
	}
	if enrolled.EnrollmentID == "" {
		fmt.Fprintln(stderr, "dev-airlock-stands enroll-pod: the enrolment answered no enrollment_id")
		return 1
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(enrollReport{
		CredentialID: login.CredentialID, EnrollmentID: enrolled.EnrollmentID, LeaseExpiresAt: enrolled.LeaseExpiresAt,
	}); err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands enroll-pod: write the report: %v\n", err)
		return 1
	}
	return 0
}

func readToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("the token file %s is empty", path)
	}
	return token, nil
}

func call(ctx context.Context, method, url string, headers map[string]string, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, enrollTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	answer, err := redirects.Refused(http.DefaultClient).Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = answer.Body.Close() }()
	read, err := io.ReadAll(io.LimitReader(answer.Body, 1<<20))
	if err != nil {
		return err
	}
	if answer.StatusCode != http.StatusOK && answer.StatusCode != http.StatusCreated {
		return fmt.Errorf("%s %s answered %d: %s", method, url, answer.StatusCode, read)
	}
	return json.Unmarshal(read, out)
}
