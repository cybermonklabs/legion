package executor

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
)

func TestMCPResultBoundsJSONRPCError(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("x", 200000)
	raw := []byte(`{"code":-32603,"message":"` + text + `"}`)
	result, chunks, err := MCPResult(event.AuthorExecutor, "call", mcpclient.Outcome{Status: mcpclient.StatusError, Raw: raw}, errors.New(text))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(result.Raw, raw) || !bytes.Equal(bytes.Join(chunks, nil), raw) {
		t.Fatal("the RPC error bytes did not survive chunking")
	}
	body, err := event.Decode[event.ToolResult](result.Body)
	if err != nil {
		t.Fatal(err)
	}
	if body.Status != event.StatusError || !body.Result.IsError || body.OutputRef == nil || body.OutputRef.To != len(chunks) {
		t.Fatalf("RPC error result did not retain its error and output reference: %+v", body)
	}
	p := result.OutputPreview
	if p == nil || len(p.Head) != HeadTail || len(p.Tail) != HeadTail || p.Omitted != len(text)-2*HeadTail {
		t.Fatal("the RPC error result did not bound its model-visible text")
	}
}
