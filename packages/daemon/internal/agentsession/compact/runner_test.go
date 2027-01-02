package compact

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
)

type testMethod struct {
	name Name
	run  func(Input) Result
}

func (m testMethod) Name() Name                                      { return m.name }
func (m testMethod) Available(Input) (bool, string)                  { return true, "" }
func (m testMethod) Run(_ context.Context, in Input) (Result, error) { return m.run(in), nil }

func TestRunnerKeepsSmallest(t *testing.T) {
	t.Parallel()
	r := Runner{Methods: map[Name]Method{
		"first": testMethod{"first", func(Input) Result { return Result{TokensAfter: 90} }},
		"best":  testMethod{"best", func(Input) Result { return Result{TokensAfter: 81} }},
		"last":  testMethod{"last", func(Input) Result { return Result{TokensAfter: 85} }},
	}}
	name, res, tried, ok := r.Run(t.Context(), Input{Threshold: 100}, []Name{"first", "best", "last"})
	if !ok || name != "best" || res.TokensAfter != 81 {
		t.Fatalf("got %s (%d tokens, ok=%t), want best (81 tokens)", name, res.TokensAfter, ok)
	}
	want := []event.Attempt{
		{Method: "first", Outcome: "too_little", TokensAfter: 90, Detail: "left the request at about 90 tokens, above the recovery band 80"},
		{Method: "best", Outcome: "chosen", Detail: "above headroom", TokensAfter: 81},
		{Method: "last", Outcome: "too_little", TokensAfter: 85, Detail: "left the request at about 85 tokens, above the recovery band 80"},
	}
	if !reflect.DeepEqual(tried, want) {
		t.Fatalf("attempts = %+v; want %+v", tried, want)
	}
}

func TestRunnerReadableFromShake(t *testing.T) {
	t.Parallel()
	original := []event.Item{event.Text(event.RoleUser, "original")}
	shaken := []event.Item{event.Text(event.RoleUser, "shaken")}
	for _, tc := range []struct {
		name  string
		order []Name
		want  []event.Item
	}{
		{"after shake", []Name{"shake", "x", "later"}, shaken},
		{"without shake", []Name{"x", "later"}, original},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Runner{Methods: map[Name]Method{
				"shake": testMethod{"shake", func(Input) Result { return Result{TokensAfter: 85, WindowItems: shaken} }},
				"x":     testMethod{"x", func(in Input) Result { return Result{TokensAfter: 80, WindowItems: in.Readable} }},
				"later": testMethod{"later", func(Input) Result { t.Fatal("a method ran after a result met headroom"); return Result{} }},
			}}
			name, res, _, ok := r.Run(t.Context(), Input{Threshold: 100, Readable: original}, tc.order)
			if !ok || name != "x" || !reflect.DeepEqual(res.WindowItems, tc.want) {
				t.Fatalf("got %s, %+v (ok=%t); want x with %+v", name, res.WindowItems, ok, tc.want)
			}
		})
	}
}

func TestOrder(t *testing.T) {
	t.Parallel()
	def, err := agentdef.Parse([]byte("---\nname: test\nmodel: fake/model\n---\n"))
	if err != nil {
		t.Fatal(err)
	}
	explicit := def
	explicit.Compaction = []event.Method{"new_window", "shake"}
	for _, tc := range []struct {
		name       string
		def        agentdef.Definition
		deployment []Name
		request    string
		want       []Name
	}{
		{"default", def, nil, "", []Name{"shake", "remote", "snapcompact", "handoff", "soft"}},
		{"deployment", def, []Name{"soft", "shake", "soft"}, "", []Name{"soft", "shake"}},
		{"definition", explicit, []Name{"soft"}, "", []Name{"new_window", "shake"}},
		{"requested", explicit, []Name{"soft"}, "handoff", []Name{"handoff"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Order(tc.def, tc.deployment, tc.request)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("order = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	if _, err := Order(def, nil, "bogus"); err == nil || !strings.Contains(err.Error(), `"bogus"`) {
		t.Fatalf("got %v; want an error naming the rejected method %q", err, "bogus")
	}
}

func TestShakeKeepsFramesAndReferences(t *testing.T) {
	t.Parallel()
	frames := make([][]byte, 2)
	for i := range frames {
		img := image.NewGray(image.Rect(0, 0, 1, 1))
		img.Pix[0] = byte(i)
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		frames[i] = buf.Bytes()
	}
	item := event.Item{Type: event.ItemMessage, Role: event.RoleUser, Content: event.Parts{
		{Type: "input_image", ImageURL: "legion-frame:0"},
		{Type: "input_image", ImageURL: "legion-frame:1"},
	}}
	ev, err := event.New(event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodSnapcompact, CoversToSeq: 39, WindowItems: []event.Item{item}, Frames: len(frames),
	})
	if err != nil {
		t.Fatal(err)
	}
	window, err := reqctx.WindowOf(ev, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := window.SetFrames(frames); err != nil {
		t.Fatal(err)
	}
	res, err := NewShake(reqctx.ShakeOptions{}).Run(t.Context(), Input{
		Source: window, CoversTo: 39, Estimate: func(Name, Result) (int, error) { return 0, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(res.Frames, frames, bytes.Equal) {
		t.Fatalf("shake returned %d frames; want both opening frames, unchanged and in order", len(res.Frames))
	}
	if len(res.WindowItems) != 1 {
		t.Fatalf("shake returned %d items, want one opening message", len(res.WindowItems))
	}
	got := res.WindowItems[0].Content
	if len(got) != 2 || got[0].ImageURL != "legion-frame:0" || got[1].ImageURL != "legion-frame:1" {
		t.Fatalf("shake's opening content = %+v; want both frame references in order", got)
	}
}
