package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestG12ForkOfRemoteWindowAnthropic(t *testing.T) {
	checkG12ForkOfRemoteWindow(t, together, "anthropic-messages")
}

func TestG12ForkOfRemoteWindowResponses(t *testing.T) {
	checkG12ForkOfRemoteWindow(t, together, "openai-responses")
}

func TestG12ForkOfRemoteWindowAnthropicSplit(t *testing.T) {
	checkG12ForkOfRemoteWindow(t, apart, "anthropic-messages")
}

func TestG12ForkOfRemoteWindowResponsesSplit(t *testing.T) {
	checkG12ForkOfRemoteWindow(t, apart, "openai-responses")
}

func checkG12ForkOfRemoteWindow(t *testing.T, m mode, api string) {
	t.Helper()
	const prior = "g12 remote continued source"
	r, c, parent := startCompactionCase(t, m, api, false, nil, []mockFields{g12FixedReply(prior)})
	compactionPrompt(t, c, parent, compactSeed+" "+compactFact)
	compactionPrompt(t, c, parent, strings.Repeat("ordinary ledger entries ", 2000))
	tail := g12UnseenTail(t, r, parent)
	cp, stored := mustCompact(t, r, parent, "remote", event.MethodRemote, r.events(parent))
	checkG12CheckpointIndex(t, r, stored, cp)
	if cp.CoversToSeq >= tail {
		t.Fatalf("compaction covered unseen input %d at boundary %d", tail, cp.CoversToSeq)
	}
	const question = "g12 remote question"
	compactionPrompt(t, c, parent, prior)
	fork, forkCP := g12Question(t, r, c, parent, question)
	base := readBTWWire(t, g12ModelRequest(t, r, prior, "d8-model", ""))
	got := readBTWWire(t, g12ModelRequest(t, r, question, "d8-model", ""))
	responses := api == "openai-responses"
	g12CheckTail(t, base)
	g12CheckTail(t, got)
	a, b := g12NativeItems(t, base, responses), g12NativeItems(t, got, responses)
	if len(a) != 1 || len(b) != 1 || !bytes.Equal(a[0], b[0]) {
		t.Fatalf("fork did not replay the source's single native %s item (source=%d, fork=%d)", api, len(a), len(b))
	}
	checkBTWPrefix(t, base, got, responses)
	first := r.events(fork)[0]
	raw := compactionRaw(t, r, stored)
	if !forkCP.RemoteItem() || len(raw) == 0 || !bytes.Equal(compactionRaw(t, r, first), raw) {
		t.Fatal("fork checkpoint did not preserve the source's committed remote bytes")
	}
	checkG12CheckpointIndex(t, r, first, forkCP)
}

func TestG12ForkOfSnapcompactWindow(t *testing.T) {
	checkG12ForkOfSnapcompactWindow(t, together)
}

func TestG12ForkOfSnapcompactWindowSplit(t *testing.T) {
	checkG12ForkOfSnapcompactWindow(t, apart)
}

func checkG12ForkOfSnapcompactWindow(t *testing.T, m mode) {
	t.Helper()
	const textOnly = "g12 snapcompact text-only question"
	const prior = "g12 snapcompact continued source"
	r, c, parent := startCompactionCase(t, m, "anthropic-messages", true, nil, []mockFields{
		compactionRule("g12-snap-seed", compactSeed, mockFields{"text": strings.Repeat("earlier assistant notes ", 900) + compactFact + strings.Repeat(" later assistant notes", 900)}),
		g12FixedReply(prior),
		{"name": "foreign-failure", "match": textOnly, "model": "d8-model", "steps": []mockFields{{"fail": "unavailable"}}},
	})
	compactionPrompt(t, c, parent, compactSeed)
	if !slices.ContainsFunc(r.events(parent), func(ev event.Event) bool {
		return ev.Kind == event.KindModelReply && bytes.Contains(ev.Body, []byte(compactFact))
	}) {
		t.Fatal("snapcompact fixture never committed the seed fact")
	}
	compactionPrompt(t, c, parent, strings.Repeat("ordinary ledger entries ", 2000))
	tail := g12UnseenTail(t, r, parent)
	cp, stored := mustCompact(t, r, parent, "snapcompact", event.MethodSnapcompact, r.events(parent))
	checkG12CheckpointIndex(t, r, stored, cp)
	if cp.CoversToSeq >= tail {
		t.Fatalf("compaction covered unseen input %d at boundary %d", tail, cp.CoversToSeq)
	}
	frames, err := r.log.Frames(r.ctx, parent, stored.Seq)
	if err != nil || len(frames) == 0 || len(frames) != cp.Frames {
		t.Fatalf("snapcompact stored %d frames, checkpoint names %d, error %v", len(frames), cp.Frames, err)
	}
	wantImages := make([]string, len(frames))
	for i, png := range frames {
		wantImages[i] = base64.StdEncoding.EncodeToString(png)
	}
	const vision = "g12 snapcompact vision question"
	compactionPrompt(t, c, parent, prior)
	fork, forkCP := g12Question(t, r, c, parent, vision)
	checkG12CheckpointIndex(t, r, r.events(fork)[0], forkCP)
	base := readBTWWire(t, g12ModelRequest(t, r, prior, "d8-model", ""))
	got := readBTWWire(t, g12ModelRequest(t, r, vision, "d8-model", ""))
	g12CheckTail(t, base)
	g12CheckTail(t, got)
	if !slices.Equal(wantImages, g12Images(t, base)) || !slices.Equal(wantImages, g12Images(t, got)) {
		t.Fatal("the source and vision fork did not replay the same nonempty set of stored frames")
	}
	checkBTWPrefix(t, base, got, false)
	g12Question(t, r, c, parent, textOnly)
	g12ModelRequest(t, r, textOnly, "d8-model", "unavailable")
	request := readBTWWire(t, g12ModelRequest(t, r, textOnly, "d8-fallback", ""))
	g12CheckTail(t, request)
	wantCovered := fmt.Sprintf("read events 1-%d with the history tool", cp.CoversToSeq)
	if len(g12Images(t, request)) != 0 || !slices.ContainsFunc(request.Messages, func(item json.RawMessage) bool {
		return bytes.Contains(item, []byte(wantCovered))
	}) {
		t.Fatalf("text-only fallback should omit its images and name the source range %q", wantCovered)
	}

	const reopened = "g12 snapcompact ordinary fork"
	explore, _ := r.forkSession(c, parent, fmt.Sprintf("after:%d", r.forkState(c, parent).HeadSeq))
	func() {
		defer r.requireNoDeniedReads()
		release := r.denyReads(parent)
		defer release()
		reader := r.dial()
		reader.load(t, explore, r.workDir)
		compactionPrompt(t, reader, explore, reopened)
	}()
	wire := readBTWWire(t, g12ModelRequest(t, r, reopened, "d8-model", ""))
	g12CheckTail(t, wire)
	if !slices.Equal(wantImages, g12Images(t, wire)) {
		t.Fatal("fork could not replay copied frames with parent events and index denied")
	}
}

func g12FixedReply(prompt string) mockFields {
	return compactionRule("g12-prior", prompt, mockFields{"text": "The compacted source continued."})
}

const g12Tail = "G12-UNSEEN-TAIL-ONCE"

func g12UnseenTail(t *testing.T, r *rig, sid uuid.UUID) int64 {
	t.Helper()
	in, err := event.New(event.KindInput, event.AuthorGateway, event.Input{
		Source: event.SourceACP, DeliveryID: g12Tail, Items: []event.Item{event.Text(event.RoleUser, g12Tail)},
	})
	if err != nil {
		t.Fatal(err)
	}
	seq, _, err := r.log.AppendInput(r.ctx, sid, event.Actor{Kind: event.ActorPerson, ID: "e2e-owner@example.com"}, in, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

func g12CheckTail(t *testing.T, request btwWireRequest) {
	t.Helper()
	var count int
	for _, group := range [...][]json.RawMessage{request.Messages, request.Input} {
		for _, item := range group {
			count += bytes.Count(item, []byte(g12Tail))
			if bytes.Contains(item, []byte(compactFact)) {
				t.Fatal("recall request saw the seed fact in plain conversation")
			}
		}
	}
	if count != 1 {
		t.Fatalf("unseen input present %d times, want exactly once", count)
	}
}

func g12NativeItems(t *testing.T, request btwWireRequest, responses bool) []json.RawMessage {
	t.Helper()
	items := request.Input
	if !responses {
		for _, msg := range request.Messages {
			var row struct{ Content json.RawMessage }
			if err := json.Unmarshal(msg, &row); err != nil {
				t.Fatal(err)
			}
			if bytes.HasPrefix(row.Content, []byte("[")) {
				var blocks []json.RawMessage
				if err := json.Unmarshal(row.Content, &blocks); err != nil {
					t.Fatal(err)
				}
				items = append(items, blocks...)
			}
		}
	}
	var native []json.RawMessage
	for _, item := range items {
		var itemType struct{ Type string }
		if err := json.Unmarshal(item, &itemType); err != nil {
			t.Fatal(err)
		}
		if itemType.Type == "compaction" {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(item, &fields); err != nil {
				t.Fatal(err)
			}
			delete(fields, "cache_control")
			delete(fields, "prompt_cache_breakpoint")
			canonical, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			native = append(native, canonical)
		}
	}
	return native
}

func g12Images(t *testing.T, request btwWireRequest) []string {
	t.Helper()
	var images []string
	for _, msg := range request.Messages {
		var row struct{ Content json.RawMessage }
		if err := json.Unmarshal(msg, &row); err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(row.Content, []byte("[")) {
			continue
		}
		var blocks []struct {
			Type   string
			Source struct{ Data string }
		}
		if err := json.Unmarshal(row.Content, &blocks); err != nil {
			t.Fatal(err)
		}
		for _, item := range blocks {
			if item.Type == "image" {
				images = append(images, item.Source.Data)
			}
		}
	}
	return images
}

func g12ModelRequest(t *testing.T, r *rig, prompt, model, failure string) modelRequest {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("completed %s request for %q with failure %q", model, prompt, failure), func() (modelRequest, bool) {
		for _, req := range r.model.requests(t) {
			if (req.Prompt == prompt || strings.HasSuffix(req.Prompt, "\n"+prompt)) && req.Model == model && req.Fail == failure && !req.Canceled {
				return req, true
			}
		}
		return modelRequest{}, false
	})
}

func g12Question(t *testing.T, r *rig, c *client, parent uuid.UUID, question string) (uuid.UUID, event.Checkpoint) {
	t.Helper()
	before := r.forkState(c, parent).HeadSeq
	answer := forkExtension[legionacp.BTWResult](r, c, legionacp.MethodBTW, legionacp.BTWParams{SessionID: parent.String(), Question: question})
	if answer.Code != string(event.CodeDone) || answer.Answer == "" || answer.SessionID == parent.String() {
		t.Fatalf("invalid separate fork answer: %+v", answer)
	}
	fork, err := uuid.Parse(answer.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	r.trackSession(fork)
	if r.forkState(c, parent).HeadSeq != before {
		t.Fatal("by-the-way question changed the compacted source log")
	}
	return fork, r.requireForkCheckpoint(fork, parent, before)
}

func checkG12CheckpointIndex(t *testing.T, r *rig, ev event.Event, cp event.Checkpoint) {
	t.Helper()
	refs, err := r.log.Checkpoints(r.ctx, ev.Session)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(refs, func(ref sessionlog.CheckpointRef) bool {
		return ref.Seq == ev.Seq && ref.Method == cp.Method && ref.CoversTo == cp.CoversToSeq
	}) {
		t.Fatalf("checkpoint %d (%s) missing from the checkpoint index", ev.Seq, cp.Method)
	}
}
