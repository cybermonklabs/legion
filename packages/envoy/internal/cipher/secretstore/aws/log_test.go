// The AWS SDK's own log: it writes WARN lines to the process's stderr itself, past every message
// the writer words, so the clients loadClients builds must log nothing.

package aws_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	sdkconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	awsstore "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws/awstest"
)

// captureStderr is what fn writes to the process's stderr, os.Stderr itself, while it runs.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	read := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		read <- string(b)
	}()
	saved := os.Stderr
	os.Stderr = w
	func() {
		defer func() {
			os.Stderr = saved
			_ = w.Close()
		}()
		fn()
	}()
	return <-read
}

// TestTheAWSSDKsOwnLogWritesNothing: the AWS SDK logs a response's Date header it cannot parse,
// quoted whole, as a WARN line on the process's stderr, and whoever answers at AWS_ENDPOINT_URL
// writes that header: here a made-up secret. A call through the clients loadClients builds writes
// none of it. Controls: the stand-in answered the call, which succeeded; the capture sees a line
// written to the process's stderr; and the same call through a client the SDK builds with its
// default logger writes the planted header there, so the SDK still logs that line and the row
// tests what it claims.
func TestTheAWSSDKsOwnLogWritesNothing(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at log_test.go:70); it replaces a value of the whole process (aws_test.captureStderr, os.Stderr set at log_test.go:38).
	planted := "hunter2pw-" + "datehdr-" + "8e1f"
	var called atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called.Store(true)
		w.Header().Set("Date", planted)
		w.Header().Set("Content-Type", "text/xml")
		_, _ = w.Write([]byte(`<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult>` +
			`<Arn>arn:aws:iam::111122223333:user/ada</Arn><UserId>AIDAEXAMPLE</UserId><Account>111122223333</Account>` +
			`</GetCallerIdentityResult><ResponseMetadata><RequestId>r5</RequestId></ResponseMetadata></GetCallerIdentityResponse>`))
	}))
	t.Cleanup(srv.Close)
	awstest.SignInOnly(t)
	t.Setenv("AWS_ENDPOINT_URL", srv.URL)
	const seen = "control: a line the capture sees"
	var callErr error
	written := captureStderr(t, func() {
		fmt.Fprintln(os.Stderr, seen)
		_, identity, _, err := awsstore.LoadClients(context.Background(), "us-east-1")
		if err != nil {
			callErr = err
			return
		}
		_, callErr = identity.GetCallerIdentity(context.Background(), &sts.GetCallerIdentityInput{})
	})
	if callErr != nil || !called.Load() {
		t.Fatalf("control: the call through the stand-in failed (%v) or never reached it, so the row is blind", callErr)
	}
	wantNamedNotPrinted(t, "the process's stderr", written, []string{seen}, planted, "Date header")
	t.Run("control: the SDK's default logger writes the planted header", func(t *testing.T) {
		var callErr error
		written := captureStderr(t, func() {
			cfg, err := sdkconfig.LoadDefaultConfig(context.Background(), sdkconfig.WithRegion("us-east-1"))
			if err != nil {
				callErr = err
				return
			}
			_, callErr = sts.NewFromConfig(cfg).GetCallerIdentity(context.Background(), &sts.GetCallerIdentityInput{})
		})
		if callErr != nil {
			t.Fatalf("the call failed: %v", callErr)
		}
		if !strings.Contains(written, planted) {
			t.Fatalf("the SDK's default logger wrote %q, without the planted Date header, so the row above no longer tests the SDK's own log", written)
		}
	})
}
