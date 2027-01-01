package beside

import (
	"bufio"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

func TestDispatchViewsTheAgent(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	require.Contains(t, p.registered(t).Capabilities, "acp")
	nc := testnats.Connect(t, p.server.NATSURL())
	view := func() {
		t.Helper()
		viewer, err := acprelay.Dial(testwait.Context(t), nc, hubSession)
		require.NoError(t, err)
		defer func() { require.NoError(t, viewer.Close()) }()
		_, err = io.WriteString(viewer, `{"jsonrpc":"2.0","id":1,"method":"`+acp.AgentMethodInitialize+`","params":{"protocolVersion":1}}`+"\n")
		require.NoError(t, err)
		line, err := bufio.NewReader(viewer).ReadString('\n')
		require.NoError(t, err)
		require.Contains(t, line, `"protocolVersion":1`)
	}
	view()
	p.killProgram(t)
	p.startProgram(t)
	testwait.Eventually(t, "the program to serve viewers again", func() bool {
		viewer, err := acprelay.Dial(testwait.Context(t), nc, hubSession)
		return err == nil && viewer.Close() == nil
	})
	view()
}

// The program ends with the agent. Who views the agent then still gets its last lines, and then the end.
func TestAViewerGetsTheAgentsLastLines(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	viewer, err := acprelay.Dial(testwait.Context(t), testnats.Connect(t, p.server.NATSURL()), hubSession)
	require.NoError(t, err)
	_, err = io.WriteString(viewer, `{"jsonrpc":"2.0","id":1,"method":"`+acp.AgentMethodInitialize+`","params":{"protocolVersion":1}}`+"\n")
	require.NoError(t, err)
	lines := bufio.NewReader(viewer)
	_, err = lines.ReadString('\n')
	require.NoError(t, err)
	last := strings.Repeat(`{"jsonrpc":"2.0","method":"last","params":{"text":"`+strings.Repeat("x", 1<<10)+`"}}`+"\n", 200)
	p.sayEnded()
	p.mu.Lock()
	for c := range p.clients {
		if c.joined {
			_ = c.conn.Close()
			continue
		}
		go func() {
			_, _ = io.WriteString(c.conn, last)
			_ = c.conn.Close()
		}()
	}
	p.mu.Unlock()
	got, err := io.ReadAll(lines)
	require.ErrorIs(t, err, io.EOF)
	require.True(t, string(got) == last, "%d of %d bytes came", len(got), len(last))
	p.program.WaitExit(t, "the agent's end")
}

// Dispatch hears first, and Envoy only then: a program that ends in between reports it again.
func TestDispatchHearsWhatBecameOfAPersonsMessage(t *testing.T) {
	t.Parallel()
	message, post := fromPerson(t, "d1", "ana@example.com", "Please start."), dispatchFrame(t, "a direct post: a reply in the conversation")
	postID := readDispatchEvent(post.Payload).Payload.ID
	for _, row := range []struct {
		name            string
		e               listenerwire.Envelope
		id              string
		never, at, want string
	}{
		{"saved", message, "d1", "", "PUT /api/v2/messages/d1/deliveries/2/state", `{"actor":{"kind":"session","id":"` + hubSession + `"},"state":"saved"}`},
		{"never taken", message, "d1", "plan_mode", "POST /api/v2/messages/d1/replies", `{"actor":{"kind":"session","id":"` + hubSession + `"},"attempt":2,"error":"it begins with /plan, and an agent of Legion does not go into plan mode. It does not go in when you send it again"}`},
		{"given up", message, "d1", "program_died", "POST /api/v2/messages/d1/replies", `{"actor":{"kind":"session","id":"` + hubSession + `"},"attempt":2,"error":"the agent's program ended three times while it began to work on it, so it is not tried again. If you send it again, it counts as a new message"}`},
		{"a post, saved", post, postID, "", "PUT /api/v2/comments/" + postID + "/deliveries/2/state", `{"actor":{"kind":"session","id":"` + hubSession + `"},"state":"saved"}`},
		{"a post, never taken", post, postID, "plan_mode", "POST /api/v2/comments/" + postID + "/direct-replies", `{"actor":{"kind":"session","id":"` + hubSession + `"},"attempt":2,"error":"it begins with /plan, and an agent of Legion does not go into plan mode. It does not go in when you send it again"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			var mu sync.Mutex
			var heard []string
			answers := []int{http.StatusServiceUnavailable, http.StatusOK}
			p := startPod(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method+" "+r.URL.Path != row.at {
					http.NotFound(w, r)
					return
				}
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				defer mu.Unlock()
				heard = append(heard, string(body))
				w.WriteHeader(answers[min(len(heard), len(answers))-1])
				_, _ = io.WriteString(w, "{}")
			}))
			if row.never != "" {
				p.mu.Lock()
				p.never[row.id] = row.never
				p.mu.Unlock()
			}
			p.begin()
			p.sendEvent(t, row.e, asDelivery("steer"))
			if row.never == "" {
				p.awaitWaiting(t, 1)
				testwait.Span(t, 100*time.Millisecond, "a report would come at once, and nothing says that it does not")
				mu.Lock()
				require.Empty(t, heard, "Dispatch hears of a message that is not in the conversation")
				mu.Unlock()
				p.save()
			}
			p.awaitConfirmed(t)
			mu.Lock()
			defer mu.Unlock()
			require.Len(t, heard, 2, "the program confirmed to Envoy before Dispatch took its report")
			for _, each := range heard {
				require.JSONEq(t, row.want, each)
			}
		})
	}
}
