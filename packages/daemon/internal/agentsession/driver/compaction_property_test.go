package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// A 1×1 PNG, for image-heavy windows.
const onePixelPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

// generatedWindow is one window an automatic compaction may meet, and how the driver is set.
type generatedWindow struct {
	window   reqctx.Window
	head     event.WindowHead
	coversTo int64
	at       int
	order    []event.Method
	cfg      Config
	route    modelcall.Route
}

// generateWindow draws a window from rng: a fixed part small or large; exchanges of text, calls
// and results, some results huge and some image-heavy; a boundary that leaves the newest results
// unread, or covers everything, or almost nothing; each method order; Oh My Pi's settings or none.
func generateWindow(t *testing.T, rng *rand.Rand) generatedWindow {
	t.Helper()
	g := generatedWindow{}
	role := "You code."
	if rng.IntN(3) == 0 {
		role += strings.Repeat(" Follow the house rules.", 200+rng.IntN(800))
	}
	g.head = reqctx.WindowHead(reqctx.Head{Role: role}, nil)
	g.window = reqctx.Window{Checkpoint: &event.Checkpoint{WindowHead: &g.head}}
	seq := int64(0)
	add := func(kind event.Kind, author event.Author, body any) int64 {
		ev, err := event.New(kind, author, body)
		if err != nil {
			t.Fatal(err)
		}
		seq++
		ev.Seq = seq
		g.window.Append(ev)
		return seq
	}
	images := rng.IntN(4) == 0
	text := func(n int) string { return strings.Repeat("word ", n) }
	built := int64(0)
	exchanges := 1 + rng.IntN(8)
	var reads []int64 // the seq of each result
	for x := range exchanges {
		items := []event.Item{event.Text(event.RoleUser, text(5+rng.IntN(400)))}
		if images {
			for range 1 + rng.IntN(5) {
				items[0].Content = append(items[0].Content, event.Part{Type: "input_image", ImageURL: "data:image/png;base64," + onePixelPNG})
			}
		}
		add(event.KindInput, event.AuthorGateway, event.Input{DeliveryID: fmt.Sprint("d", x), Source: event.SourceACP, Wake: true, Items: items})
		built = seq
		for step := range 1 + rng.IntN(3) {
			n := rng.IntN(3)
			reply := []event.Item{{Type: event.ItemMessage, Role: event.RoleAssistant, Content: event.Parts{{Type: "output_text", Text: text(3 + rng.IntN(200))}}}}
			var ids []string
			for c := range n {
				id := fmt.Sprintf("c%d_%d_%d", x, step, c)
				args, _ := json.Marshal(map[string]string{"command": "work"})
				reply = append(reply, event.Item{Type: event.ItemFunctionCall, CallID: id, Name: "bash", Arguments: string(args)})
				ids = append(ids, id)
			}
			add(event.KindModelReply, event.AuthorDriver, event.ModelReply{Provider: "anthropic", API: string(agentloop.AnthropicMessages),
				Model: "m1", Items: reply, RequestSeq: built})
			for _, id := range ids {
				add(event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{CallID: id, Name: "bash", Args: json.RawMessage(`{"command":"work"}`),
					Placement: event.PlacementExecutor})
			}
			for _, id := range ids {
				size := 10 + rng.IntN(2000)
				if rng.IntN(8) == 0 {
					size = 40000 + rng.IntN(60000) // one huge result
				}
				result := event.CallToolResult{Content: []event.Content{{Type: "text", Text: text(size / 5)}}}
				if images {
					result.Content = append(result.Content, event.Content{Type: "image", Data: onePixelPNG, MimeType: "image/png"})
				}
				reads = append(reads, add(event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: id, Status: event.StatusOK, Result: result}))
			}
			built = seq
			if n == 0 {
				break
			}
		}
	}
	// The boundary: everything, all but the newest results (unread), or almost nothing.
	switch rng.IntN(3) {
	case 0:
		g.coversTo = seq
	case 1:
		g.coversTo = 1
	default:
		g.coversTo = seq
		if len(reads) > 0 {
			g.coversTo = reads[len(reads)-1] - 1
		}
	}
	g.order = [][]event.Method{{event.MethodShake}, {event.MethodSoft}, {event.MethodShake, event.MethodSoft}}[rng.IntN(3)]
	window := []int{8000, 32000, 200000}[rng.IntN(3)]
	g.route = modelcall.Route{Model: agentloop.Model{ID: "m1"}, Entry: agentdef.ModelEntry{ContextWindow: window, Vision: true}}
	g.at = int(float64(window) * windowShare)
	g.cfg = Config{OutputTokens: DefaultOutputTokens, ModelTime: DefaultModelTime,
		Model: func(context.Context, agentloop.CallRequest) (agentloop.CallResult, error) {
			return say("The coder worked through the task."), nil
		}}
	if rng.IntN(2) == 0 {
		g.cfg.ShakeProtectTokens, g.cfg.ShakeMinSavings, g.cfg.KeepRecentTokens = DefaultShakeProtectTokens, DefaultShakeMinSavings, DefaultKeepRecentTokens
	}
	return g
}

// An automatic compaction either does its method's own minimum or writes nothing, over generated
// windows: a large fixed part, a large tail, one huge result, everything unread, image-heavy, each
// method order and setting. A shake makes the next request smaller by its MinSavings (at least a
// token); a soft compaction summarizes at least one covered item (Oh My Pi's prepareCompaction
// makes none otherwise), so its checkpoint holds a summary. A checkpoint that does neither would be
// asked for again at the next step: the loop of a soft compaction with nothing to summarize.
// Control: with that fix removed (reqctx.Soft and the driver's choice), this fails.
func TestAnAutomaticCompactionShrinksTheRequestOrWritesNothing(t *testing.T) {
	var wrote, none int
	for seed := uint64(1); seed <= 400; seed++ {
		g := generateWindow(t, rand.New(rand.NewPCG(seed, 0x34)))
		// A summary's request marks the session's lease (summarizer); a bare lease of no driver takes it.
		s := &session{d: &Driver{cfg: g.cfg}, window: g.window, routes: []modelcall.Route{g.route}, lease: &lease{r: &renewer{}}}
		sizing := s.imageEstimate()
		before := windowHeadTokens(&g.head) + sizing.itemTokens(g.window.Checkpoint.WindowItems)
		kept := windowHeadTokens(&g.head)
		for _, ev := range g.window.Events {
			before += sizing.eventTokens(ev)
			if ev.Seq > g.coversTo {
				kept += sizing.eventTokens(ev)
			}
		}
		c := &compaction{e: core.Compact{CoversTo: g.coversTo}, order: g.order}
		base, now := s.compactionSizes(&g.head, g.coversTo, sizing)
		c.choose(context.Background(), s.methods(g.at, sizing, nil), base, now, g.at, sizing.itemTokens, s.methodMinimum, func(event.Method, error) {})
		if !c.have {
			none++
			continue
		}
		wrote++
		after := kept + sizing.itemTokens(c.best.items)
		summary := slices.ContainsFunc(c.best.items, func(item event.Item) bool { return item.ID == reqctx.SummaryItem("").ID })
		switch min := s.methodMinimum(c.best.method); {
		case c.best.method == event.MethodSoft && !summary:
			t.Errorf("seed %d: soft at covers_to %d wrote a checkpoint that summarizes nothing (order %v, settings %d/%d/%d)",
				seed, g.coversTo, g.order, g.cfg.ShakeProtectTokens, g.cfg.ShakeMinSavings, g.cfg.KeepRecentTokens)
		case c.best.method == event.MethodShake && before-after < min:
			t.Errorf("seed %d: shake at covers_to %d leaves the request at %d tokens from %d, less than its minimum %d smaller (order %v, settings %d/%d/%d)",
				seed, g.coversTo, after, before, min, g.order, g.cfg.ShakeProtectTokens, g.cfg.ShakeMinSavings, g.cfg.KeepRecentTokens)
		}
	}
	if wrote == 0 || none == 0 {
		t.Fatalf("UNKNOWN: %d windows compacted and %d wrote nothing; the generator must reach both", wrote, none)
	}
	t.Logf("%d windows compacted, %d wrote nothing", wrote, none)
}
