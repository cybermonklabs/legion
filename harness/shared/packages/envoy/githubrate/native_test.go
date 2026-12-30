package githubrate

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

type nativeTransport func(*http.Request) (*http.Response, error)

func (f nativeTransport) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

type nativePanickingHandler struct {
	slog.Handler
	kind string
}

func (h nativePanickingHandler) Handle(ctx context.Context, record slog.Record) error {
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "kind" && attr.Value.String() == h.kind {
			panic("receipt handler failed")
		}
		return true
	})
	return h.Handler.Handle(ctx, record)
}

// If this test fails because it is brittle, delete it.
func TestNativeReceiptAnswerPanicReleasesStreamLock(t *testing.T) {
	for _, kind := range []string{"answer", "unanswered"} {
		t.Run(kind, func(t *testing.T) {
			identity := ProcessIdentity{Program: "dispatch", Process: "host-a", Instance: "instance-a", Revision: "revision-a"}
			var out logtest.Buffer
			handler := nativePanickingHandler{Handler: slog.NewJSONHandler(&out, nil), kind: kind}
			stream := NewReceiptStream(identity, slog.New(handler), time.Now)
			counter := NewCounter()
			counter.SetReceiptStream(stream)
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.invalid/repos/acme/widgets", nil)
			if err != nil {
				t.Fatal(err)
			}
			transport := counter.Transport("", nativeTransport(func(*http.Request) (*http.Response, error) {
				if kind == "unanswered" {
					return nil, io.ErrUnexpectedEOF
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, nil
			}))
			func() {
				defer func() {
					if recover() == nil {
						t.Error("receipt handler did not panic")
					}
				}()
				_, _ = transport.RoundTrip(request)
			}()
			checkpoint := make(chan struct{})
			go func() {
				stream.Checkpoint()
				close(checkpoint)
			}()
			select {
			case <-checkpoint:
			case <-time.After(5 * time.Second):
				t.Fatal("receipt handler panic blocked the next checkpoint")
			}
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			var last Receipt
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil || last.Kind != "checkpoint" {
				t.Fatalf("last receipt = %s (%v), want a checkpoint", lines[len(lines)-1], err)
			}
		})
	}
}

func TestNativeGraphQLPriceRequiresAnExplicitInteger(t *testing.T) {
	for _, row := range []struct {
		name, body string
		price      int64
		ok         bool
	}{
		{"zero", `{"data":{"rateLimit":{"cost":0}}}`, 0, true},
		{"multiple_points", `{"data":{"rateLimit":{"cost":7}}}`, 7, true},
		{"missing", `{"data":{"rateLimit":{}}}`, 0, false},
		{"null", `{"data":{"rateLimit":{"cost":null}}}`, 0, false},
		{"negative", `{"data":{"rateLimit":{"cost":-1}}}`, 0, false},
		{"fractional", `{"data":{"rateLimit":{"cost":1.5}}}`, 0, false},
		{"malformed", `{"data":`, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			price, ok := GraphQLCost([]byte(row.body))
			if price != row.price || ok != row.ok {
				t.Fatalf("price = %d/%t, want %d/%t", price, ok, row.price, row.ok)
			}
		})
	}
}
