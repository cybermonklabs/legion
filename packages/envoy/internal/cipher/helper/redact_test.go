//go:build linux

package helper

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

func TestABrokerCallErrorNamesNoCredentialTheURLCarries(t *testing.T) {
	t.Parallel()
	s, err := newSession(1, 1, "runtime", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	np := `"` + redact.NotPrinted + `": `
	plain := httptest.NewServer(http.NotFoundHandler())
	defer plain.Close()
	closing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			conn.Close()
		}
	}))
	defer closing.Close()
	overHTTPS := "https://" + strings.TrimPrefix(plain.URL, "http://")
	refused := testport.Refused(t)
	for _, row := range []struct{ name, base, want string }{
		{"a refused address", "http://" + refused, `Post "http://` + refused + `/v1/enrollments//renew": dial tcp ` + refused + `: connect: connection refused`},
		{"an HTTPS address a plain server answers", overHTTPS, `Post "` + overHTTPS + `/v1/enrollments//renew": http: server gave HTTP response to HTTPS client`},
		{"a server that closes the connection", closing.URL, `Post "` + closing.URL + `/v1/enrollments//renew": EOF`},
		{"a user and password in the address", "http://" + "tokuser9f3:hunter2pw@" + refused, "Post " + np + "connection refused"},
		{"a token in the query", "http://" + refused + "/?token=qtok77", "Post " + np + "connection refused"},
		{"a password with an invalid escape", "http://" + "tokuser9f3:hunter2pw%zz@127.0.0.1:1", "parse " + np + "not a valid URL"},
		{"an address with no scheme", "tokuser9f3:hunter2pw@127.0.0.1:1", "Post " + np + "the request failed"},
		{"an address with one slash", "http:/tokuser9f3:hunter2pw@127.0.0.1:1", "Post " + np},
		{"a password holding an escaped address", "http://ada@corp.example:hunter2pw%40127.0.0.1:1", np},
	} {
		t.Run(row.name, func(t *testing.T) {
			b := &Broker{URL: cipheraddr.New(row.base), HTTP: &http.Client{Timeout: 5 * time.Second}}
			_, _, err := b.Renew(context.Background(), s)
			if err == nil {
				t.Fatal("renew against a broker that never answers succeeded")
			}
			if !strings.Contains(err.Error(), row.want) {
				t.Fatalf("renew error %q; want it to name %s", err, row.want)
			}
			for _, secret := range []string{"tokuser9f3", "hunter2pw", "qtok77", "%zz", "ada@"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("renew error %q names %q", err, secret)
				}
			}
		})
	}
}
