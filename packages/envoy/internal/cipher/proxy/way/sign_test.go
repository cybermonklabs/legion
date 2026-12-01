// packages/envoy/internal/cipher/proxy/way/sign_test.go
//
// The sign row's code through Inject, on a Call each test builds from a request signed as a
// command's own AWS client signs it, with the grant's placeholder key pair.
package way

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/slot"
)

// The real key pair behind the airlock and the placeholders the command holds in its place.
const (
	signHost         = "aws.example.com"
	signRealKeyID    = "AKI" + "AREALKEYID0000000"
	signRealSecret   = "the-real-aws-secret-access-key"
	signRealSession  = "the-real-aws-session-token"
	signRegion       = "us-east-1"
	signEmptyPayload = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

var (
	signKeyPlaceholder     = placeholder.Prefix + "awsKeyIdAwsKeyIdAwsKeyIdAwsKey01"
	signSecretPlaceholder  = placeholder.Prefix + "awsSecretAwsSecretAwsSecretAws01"
	signSessionPlaceholder = placeholder.Prefix + "awsSessionAwsSessionAwsSession01"
)

// signCall is a Call of request, signed with the placeholder key pair and its session token as a
// command's AWS client signs it, the grant's placeholders and real values beside it, and the
// headers as the decision read them.
func signCall(t *testing.T, request *http.Request) *Call {
	t.Helper()
	credentials := aws.Credentials{AccessKeyID: signKeyPlaceholder, SecretAccessKey: signSecretPlaceholder, SessionToken: signSessionPlaceholder}
	if err := v4.NewSigner().SignHTTP(t.Context(), credentials, request, signEmptyPayload, "execute-api", signRegion, time.Now().UTC()); err != nil {
		t.Fatalf("sign the request with the placeholder key: %v", err)
	}
	return &Call{
		Request:   request,
		Slot:      slot.AWSAccessKeyID,
		Authority: signHost,
		Placeholders: map[string]string{
			slot.AWSAccessKeyID: signKeyPlaceholder, slot.AWSSecretAccessKey: signSecretPlaceholder, slot.AWSSessionToken: signSessionPlaceholder,
		},
		Secret: Secret{Slots: map[string]string{
			slot.AWSAccessKeyID: signRealKeyID, slot.AWSSecretAccessKey: signRealSecret, slot.AWSSessionToken: signRealSession,
		}},
		Sent: request.Header.Clone(),
		Now:  time.Now,
	}
}

// signedSeen is the call Out sends, as a service receives it.
func signedSeen(c *Call, out Out) proxyrulestest.Request {
	return proxyrulestest.Request{Method: c.Request.Method, Path: c.Request.URL.Path, Query: out.RawQuery, Host: c.Authority, Header: out.Header}
}

// inject runs the sign row's code on c, failing t on a refusal, and gives its budget back when t
// ends.
func inject(t *testing.T, c *Call) Out {
	t.Helper()
	out, refusal := newSign(0).Inject(context.Background(), c)
	if refusal != nil {
		t.Fatalf("Inject refused %+v; want the call signed again", refusal)
	}
	if out.Release != nil {
		t.Cleanup(out.Release)
	}
	return out
}

// TestInjectSignsWithTheRealKey: the call leaves signed with the real key id, secret key and
// session token, as the Signature Version 4 specification checks it, with no placeholder left.
func TestInjectSignsWithTheRealKey(t *testing.T) {
	c := signCall(t, httptest.NewRequest(http.MethodGet, "https://"+signHost+"/v1/things?b=2&a=1", nil))
	out := inject(t, c)
	if err := proxyrulestest.VerifySigV4(signedSeen(c, out), signRealKeyID, signRealSecret, signRealSession); err != nil {
		t.Fatalf("the call Inject signed does not verify with the real key: %v", err)
	}
	if slot, answers := (&sign{}).Claims(c); slot != c.Slot || answers {
		t.Errorf("Claims = %q, %v; want the call's slot, unclaimed", slot, answers)
	}
	if refusal := (&sign{}).Admit(c); refusal != nil {
		t.Errorf("Admit = %+v; want nil", refusal)
	}
}

// TestInjectRefusesSignatureVersion4a: a call signed with Signature Version 4a is refused, naming
// the scheme, since the airlock signs again with Version 4 alone.
func TestInjectRefusesSignatureVersion4a(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "https://"+signHost+"/v1/things", nil)
	c := signCall(t, request)
	request.Header.Set("Authorization", SigV4aScheme+" Credential="+signKeyPlaceholder+"/20260101/"+signRegion+"/s3/aws4_request, SignedHeaders=host;x-amz-date, Signature="+strings.Repeat("0", 96))
	_, refusal := newSign(0).Inject(context.Background(), c)
	want := "refusing Signature Version 4a (" + SigV4aScheme + "): the airlock signs again with Signature Version 4 alone"
	if refusal == nil || refusal.Status != http.StatusForbidden || refusal.Code != CodeAWSSignature || refusal.Reason != want {
		t.Fatalf("Inject = %+v; want 403 %s %q", refusal, CodeAWSSignature, want)
	}
}

// TestInjectSignsWithoutCipherRepository: Cipher-Repository, which the command's signature covered,
// leaves the call before it is signed again, so the service never reads it and the new signature
// does not name it.
func TestInjectSignsWithoutCipherRepository(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "https://"+signHost+"/v1/things", nil)
	request.Header.Set(proxyrules.CipherRepositoryHeader, "acme/widgets")
	c := signCall(t, request)
	out := inject(t, c)
	if got := out.Header.Values(proxyrules.CipherRepositoryHeader); len(got) != 0 {
		t.Errorf("the call left with %s %v; want none", proxyrules.CipherRepositoryHeader, got)
	}
	if authorization := out.Header.Get("Authorization"); strings.Contains(strings.ToLower(authorization), strings.ToLower(proxyrules.CipherRepositoryHeader)) {
		t.Errorf("the new signature %q names %s; want it signed without", authorization, proxyrules.CipherRepositoryHeader)
	}
	if err := proxyrulestest.VerifySigV4(signedSeen(c, out), signRealKeyID, signRealSecret, signRealSession); err != nil {
		t.Errorf("the call does not verify with the real key: %v", err)
	}
}

// TestTheScanIsTheSentHeadersLessTheSignersOwn: the leftover scan of a signed call reads every
// header the command sent but the three the signer writes back.
func TestTheScanIsTheSentHeadersLessTheSignersOwn(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "https://"+signHost+"/v1/things", nil)
	request.Header.Set("X-Extra", "the command's own")
	c := signCall(t, request)
	out := inject(t, c)
	if got := out.Scan.Get("X-Extra"); got != "the command's own" {
		t.Errorf("Out.Scan's X-Extra = %q; want the header the command sent", got)
	}
	for _, name := range []string{"Authorization", "X-Amz-Date", "X-Amz-Security-Token"} {
		if got := out.Scan.Values(name); len(got) != 0 {
			t.Errorf("Out.Scan holds %s %v; want none of the signer's own headers", name, got)
		}
	}
	if c.Sent.Get("Authorization") == "" {
		t.Error("Inject took Authorization out of the call's Sent headers; want them left as the decision read them")
	}
}

// advancingBody is a request body whose first Read moves *now on by step, as the read of a slow
// upload takes wall time, and says it did.
type advancingBody struct {
	now   *time.Time
	step  time.Duration
	r     io.Reader
	moved bool
}

func (b *advancingBody) Read(p []byte) (int, error) {
	if !b.moved {
		*b.now = b.now.Add(b.step)
		b.moved = true
	}
	return b.r.Read(p)
}

// TestTheSignatureIsDatedWhenTheBodyHasBeenRead: a call with no X-Amz-Content-Sha256 has its body
// read and hashed, after any wait for the hashing budget, before it is signed again, and the new
// signature is dated by the clock at that moment, as main signed it: a slow upload or a call that
// waited for the budget leaves with the time it leaves, since AWS refuses an X-Amz-Date more than
// 15 minutes from its own. The clock moves 20 minutes while the body is read, across midnight, so
// both the date-time and the credential scope's date show which moment was read. The control is
// in the test: the body was read, so the clock did move.
func TestTheSignatureIsDatedWhenTheBodyHasBeenRead(t *testing.T) {
	before := time.Date(2026, time.January, 1, 23, 50, 0, 0, time.UTC)
	now := before
	const body = `{"Action":"GetCallerIdentity"}`
	read := &advancingBody{now: &now, step: 20 * time.Minute, r: strings.NewReader(body)}
	request := httptest.NewRequest(http.MethodPost, "https://"+signHost+"/v1/things", nil)
	c := signCall(t, request)
	request.Body, request.ContentLength = io.NopCloser(read), int64(len(body))
	request.Header.Del("X-Amz-Content-Sha256")
	c.Now = func() time.Time { return now }

	out := inject(t, c)
	if !read.moved {
		t.Fatal("the control failed: Inject read no body, so the clock never moved")
	}
	after := before.Add(20 * time.Minute)
	if got, want := out.Header.Get("X-Amz-Date"), after.Format("20060102T150405Z"); got != want {
		t.Errorf("the call was signed at X-Amz-Date %s; want %s, the time once its body was read, not %s, the time before", got, want, before.Format("20060102T150405Z"))
	}
	scope := "Credential=" + signRealKeyID + "/" + after.Format("20060102") + "/" + signRegion + "/execute-api/aws4_request"
	if authorization := out.Header.Get("Authorization"); !strings.Contains(authorization, scope) {
		t.Errorf("the new signature is %q; want it to name the scope %q, of the date once the body was read", authorization, scope)
	}
}
