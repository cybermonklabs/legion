package awsbody

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/smithy-go/middleware"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The row of TestAClosedBodysWriteToStillFailsAnAnsweredCall without Client holds only if the
// operation reads the answer after the connection is closed. heldWrite.Close takes two steps: it
// closes the connection, and it reports the close (closed), which letGo waits for before the
// operation reads the answer. If the report comes first, the operation can read the whole answer
// from the open socket between the two steps. The call is then answered, and the row fails with
// "without Client: InvokeModel = <nil>" (envoy-go leg 5, job 141204720944). This test holds the
// rig at that step: once heldWrite has reported the close, the connection's own Close waits until
// the call has returned (gatedClose). So a heldWrite that reports before it closes fails this test
// on every run, and not only when the scheduler lets the read in first.
func TestAnAnswerIsNotReadWholeBetweenTheCloseSteps(t *testing.T) {
	t.Parallel()
	answer := bytes.Repeat([]byte("a"), 256<<10)
	held := &heldWrite{release: make(chan struct{}), closed: make(chan struct{})}
	returned := make(chan struct{})
	_, err := invokeInTheForcedOrder(t, answer, held, func(conn net.Conn) net.Conn {
		return &gatedClose{Conn: conn, closed: held.closed, returned: returned}
	}, false)
	close(returned)
	if !held.didHold() {
		t.Fatalf("the request's write was never held after its last byte (err %v): the order was not forced", err)
	}
	reported, written := held.written()
	if !reported {
		t.Fatalf("net/http never reported the request written (InvokeModel = %v): the order was not forced", err)
	}
	if !errors.Is(written, io.EOF) {
		t.Fatalf("without Client: net/http reported the request write as %v, want smithy-go's closed body's io.EOF, so this test forced nothing (InvokeModel = %v)", written, err)
	}
	if !errors.Is(err, net.ErrClosed) {
		t.Fatalf("without Client: InvokeModel = %v, want the read of the answer to fail on the closed connection: "+
			"letGo let the answer be read whole before heldWrite had closed the connection", err)
	}
}

// gatedClose is the connection under heldWrite in TestAnAnswerIsNotReadWholeBetweenTheCloseSteps.
// When heldWrite has already reported its Close (closed), gatedClose's Close waits until the call
// has returned (returned) before it closes the connection. When the report has not come yet, the
// Close goes through at once.
type gatedClose struct {
	net.Conn
	closed   <-chan struct{}
	returned <-chan struct{}
}

func (g *gatedClose) Close() error {
	select {
	case <-g.closed:
		if _, err := testwait.ReceiveInHelper("gatedClose.Close", "InvokeModel to return, with heldWrite's close reported and the connection still open", g.returned); err != nil {
			return errors.Join(err, g.Conn.Close())
		}
	default:
	}
	return g.Conn.Close()
}

// invokeInTheForcedOrder makes the call of TestAClosedBodysWriteToStillFailsAnAnsweredCall in the
// order that test's comment describes, and returns what InvokeModel returned. The server reads
// the whole request body and answers 200 with answer. The client has no retry and dials through
// held. Under held is the dialled connection, or what wrap returns for it when wrap is not nil.
// When through is true, the client sends through Client. The deserialize step lets the held write
// go (letGo) after smithy-go's HTTP handler has returned.
func invokeInTheForcedOrder(t *testing.T, answer []byte, held *heldWrite, wrap func(net.Conn) net.Conn, through bool) (*bedrockruntime.InvokeModelOutput, error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
	}))
	t.Cleanup(server.Close)

	wrote := make(chan error, 1)
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) { wrote <- info.Err },
	})
	cfg := aws.Config{
		Region:      "us-west-2",
		Credentials: credentials.NewStaticCredentialsProvider("test-access-key", "test-secret-key", ""),
		Retryer:     func() aws.Retryer { return aws.NopRetryer{} },
		HTTPClient: awshttp.NewBuildableClient().WithTransportOptions(func(transport *http.Transport) {
			dial := (&net.Dialer{}).DialContext
			transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := dial(ctx, network, address)
				if err != nil {
					return nil, err
				}
				if wrap != nil {
					conn = wrap(conn)
				}
				held.Conn = conn
				return held, nil
			}
		}),
		// Innermost in the deserialize step: it runs once smithy-go's HTTP handler has
		// returned, after its Close of the request body, and before the operation reads
		// the response body.
		APIOptions: []func(*middleware.Stack) error{func(stack *middleware.Stack) error {
			return stack.Deserialize.Add(middleware.DeserializeMiddlewareFunc("releaseHeldWrite",
				func(ctx context.Context, in middleware.DeserializeInput, next middleware.DeserializeHandler) (middleware.DeserializeOutput, middleware.Metadata, error) {
					out, metadata, err := next.HandleDeserialize(ctx, in)
					if err != nil {
						return out, metadata, err
					}
					return out, metadata, held.letGo(wrote)
				}), middleware.After)
		}},
	}
	client := bedrockruntime.NewFromConfig(cfg, func(o *bedrockruntime.Options) {
		o.BaseEndpoint = aws.String(server.URL)
		if through {
			o.HTTPClient = Client(o.HTTPClient)
		}
	})
	body := []byte(`{"pad":"` + strings.Repeat("x", 64<<10) + `",` + endMark)

	return client.InvokeModel(ctx, &bedrockruntime.InvokeModelInput{
		ModelId:     aws.String("forced-order"),
		Body:        body,
		ContentType: aws.String("application/json"),
	})
}
