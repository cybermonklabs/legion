package githubrest

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

func TestNativeReceiptGraphQLUsesSharedPricing(t *testing.T) {
	// Not parallel: SetTransport owns the process-wide HTTP client.
	for _, row := range []struct {
		name, suffix, outcome string
		zero, missing         bool
	}{
		{"answer", "", "priced", false, false},
		{"priced_error", `,"errors":[{"type":"NOT_FOUND","message":"a field is absent"}]`, "priced", false, false},
		{"zero", "", "priced", true, false},
		{"unpriced", "", "unpriced", false, true},
		{"timeout", `,"errors":[{"type":"TIMEOUT","message":"query timed out"}]`, "timeout", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture, err := os.ReadFile("../../../envoy/githubrate/testdata/native/pass.json")
			if err != nil {
				t.Fatal(err)
			}
			var manifest githubrate.NativeManifest
			if err := json.Unmarshal(fixture, &manifest); err != nil {
				t.Fatal(err)
			}
			price := *manifest.Budgets[1].Limit
			if row.zero {
				price = 0
			}
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/graphql" {
					githubtest.Unexpected(t, w, r)
					return
				}
				if row.missing {
					_, _ = fmt.Fprint(w, `{"data":{}}`)
				} else {
					_, _ = fmt.Fprintf(w, `{"data":{"rateLimit":{"cost":%d}}%s}`, price, row.suffix)
				}
			}})
			var logs testlog.Buffer
			stream, err := githubrate.NewReceiptStream(githubrate.ProcessIdentity{Program: "daemon", Process: "daemon-0", Instance: "test-native", Revision: manifest.Revision},
				slog.New(slog.NewJSONHandler(&logs, nil)), time.Now)
			if err != nil {
				t.Fatal(err)
			}
			counter := githubrate.NewCounter()
			counter.Register("invented-token", "101")
			counter.SetReceiptStream(stream)
			SetTransport(counter.Transport(nil))
			t.Cleanup(func() { SetTransport(nil) })
			var data any
			err = (Client{Token: "invented-token", API: GraphQLEndpoint(base)}).GraphQL(t.Context(), "query { rateLimit { cost } }", nil, &data)
			if row.suffix != "" && err == nil {
				t.Fatal("the received GraphQL error was suppressed")
			}
			stream.Close()
			var priced githubrate.Receipt
			for _, line := range strings.Split(logs.String(), "\n") {
				var receipt githubrate.Receipt
				if json.Unmarshal([]byte(line), &receipt) == nil && receipt.Kind == "price" {
					priced = receipt
				}
			}
			if priced.Outcome != row.outcome || row.missing && priced.Amount != nil ||
				!row.missing && (priced.Amount == nil || *priced.Amount != price) {
				t.Fatalf("shared daemon price = %+v, want %s/%d; error %v\n%s", priced, row.outcome, price, err, logs.String())
			}
		})
	}
}
