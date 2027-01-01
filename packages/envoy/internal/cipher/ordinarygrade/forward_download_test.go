package ordinarygrade

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

// downloadTestBody is a storage answer's body whose read fails with read and whose close fails
// with closeErr.
type downloadTestBody struct {
	read, closeErr error
}

func (b downloadTestBody) Read([]byte) (int, error) { return 0, b.read }

func (b downloadTestBody) Close() error { return b.closeErr }

// A signed download that fails is unknown evidence that names its step, by the GitHub path that
// redirected, and the class of its failure, never the failure's own text, which can carry the
// signed URL, its host or a token: a storage request that failed, a transport that gave no answer
// or an answer with no body, and a failed read of the answer. A read that fails keeps its class
// when the close after it fails too.
func TestForwardDownloadFailureNamesItsStepAndClassAlone(t *testing.T) {
	t.Parallel()
	const (
		secret = "synthetic-signed-value-7c2e"
		token  = "synthetic-token-4b9d"
		host   = "productionresultssa4.blob.core.windows.net"
	)
	location := "https://" + host + "/actions-results/log?sig=" + secret
	// leak is error text as a transport can write it, with the signed URL and a token in it.
	leak := errors.New("Get \"" + location + "\": Bearer " + token)
	closeFailure := &net.OpError{Op: "close", Net: "tcp", Err: leak}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	step := "ordinary grade forward evidence unknown: read the download that GitHub's " + fixtureProducer + " redirected to"
	for _, tc := range []struct {
		name string
		ctx  context.Context
		// answer is the storage transport's answer to the signed request.
		answer func() (*http.Response, error)
		want   string
	}{
		{name: "a storage host that refuses the connection",
			answer: func() (*http.Response, error) { return nil, &net.OpError{Op: "dial", Net: "tcp", Err: leak} },
			want:   step + ": could not be reached"},
		{name: "a storage host that does not resolve",
			answer: func() (*http.Response, error) { return nil, &net.DNSError{Err: leak.Error(), Name: host} },
			want:   step + ": could not be resolved"},
		{name: "a storage request that timed out",
			answer: func() (*http.Response, error) {
				return nil, &url.Error{Op: "Get", URL: location, Err: fmt.Errorf("%w: %w", context.DeadlineExceeded, leak)}
			},
			want: step + ": did not answer in time"},
		{name: "a failed TLS handshake",
			answer: func() (*http.Response, error) { return nil, &tls.CertificateVerificationError{Err: leak} },
			want:   step + ": failed its TLS handshake"},
		{name: "a request whose caller left", ctx: cancelled,
			answer: func() (*http.Response, error) { return nil, fmt.Errorf("%w: %w", context.Canceled, leak) },
			want:   step + ": was cancelled before it answered"},
		{name: "another transport failure",
			answer: func() (*http.Response, error) { return nil, leak },
			want:   step + ": gave no usable HTTP answer"},
		{name: "no answer",
			answer: func() (*http.Response, error) { return nil, nil },
			want:   step + ": the transport gave no answer"},
		{name: "an answer with no body",
			answer: func() (*http.Response, error) { return &http.Response{StatusCode: http.StatusOK}, nil },
			want:   step + ": the answer has no body"},
		{name: "an answer cut short whose close fails too",
			answer: func() (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, ContentLength: -1,
					Body: downloadTestBody{read: fmt.Errorf("%s: %w", location, io.ErrUnexpectedEOF), closeErr: closeFailure}}, nil
			},
			want: step + ": read the answer: ended its answer early"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newForwardRig(t, nil)
			r.currentRun()
			r.record(fixtureJobs, fixtureList("jobs", fixtureMerge(2)))
			p := r.permit(fixtureProducer)
			upstream, err := http.NewRequest(http.MethodGet, githubAPI+fixtureProducer, nil)
			if err != nil {
				t.Fatal(err)
			}
			redirect := &http.Response{Request: upstream, StatusCode: http.StatusFound, Header: http.Header{"Location": {location}}}
			called := 0
			transport := roundtrip.Func(func(request *http.Request) (*http.Response, error) {
				called++
				if request.URL.String() != location {
					t.Errorf("storage request to %s; want the signed location", request.URL)
				}
				return tc.answer()
			})
			ctx := tc.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			_, err = r.forward.FollowDownload(ctx, p, redirect, transport)
			if called != 1 || !errors.Is(err, ErrForwardUnknown) {
				t.Fatalf("download = %v after %d storage calls; want unknown evidence after one", err, called)
			}
			got := err.Error()
			for _, leaked := range []string{secret, token, host, "?"} {
				if strings.Contains(got, leaked) {
					t.Fatalf("download failure %q carries %q", got, leaked)
				}
			}
			if got != tc.want {
				t.Fatalf("download failure = %q; want %q", got, tc.want)
			}
		})
	}
}
