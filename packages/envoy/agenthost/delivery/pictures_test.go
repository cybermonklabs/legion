package delivery

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
)

var png = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")

type slowFetcher struct {
	mu      sync.Mutex
	gates   map[string]chan struct{}
	sizes   map[string]int
	fetched []string
}

func (f *slowFetcher) Fetch(ctx context.Context, link PictureLink) ([]byte, error) {
	f.mu.Lock()
	f.fetched = append(f.fetched, link.Slug)
	gate, size := f.gates[link.Slug], f.sizes[link.Slug]
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
	if size == 0 {
		size = len(png)
	}
	return append(bytes.Clone(png), make([]byte, size-len(png))...), nil
}

type pictureSink struct {
	fakeSink
	pictures map[string][]Picture
}

func (s *pictureSink) DeliverPictures(ctx context.Context, m abi.Message, pictures []Picture, settled func(abi.Evidence)) error {
	s.mu.Lock()
	if s.pictures == nil {
		s.pictures = map[string][]Picture{}
	}
	s.pictures[m.ID] = pictures
	s.mu.Unlock()
	return s.Deliver(ctx, m, settled)
}

func link(slug string) string {
	return "![a picture](dispatch://INFRA-1/artifact/" + slug + "@v1)"
}

func TestASlowPictureHoldsUpOnlyTheLaterWordsOfPersons(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		fetcher := &slowFetcher{gates: map[string]chan struct{}{"slow": gate}}
		inbound, sink := newInbound(), &pictureSink{fakeSink: fakeSink{answer: abi.Applied}}
		engine, err := New(Config{Session: session, Inbound: inbound, Sink: sink, Store: &memStore{}, Pictures: fetcher})
		if err != nil {
			t.Fatal(err)
		}
		engine.load(t.Context())
		engine.Receive(frameOf("stream-1", 1, "r1", personMail("m1", "look "+link("slow"))))
		engine.Receive(frameOf("stream-1", 2, "r2", personMail("m2", "and then this")))
		engine.Receive(frameOf("stream-1", 3, "r3", agentMail("agent-1")))
		synctest.Wait()
		shown := sink.messages()
		if len(shown) != 1 || !strings.Contains(shown[0].Text, "hello agent-1") {
			t.Fatalf("while the picture loads the host was shown %+v; want the agent's message alone", shown)
		}
		close(gate)
		synctest.Wait()
		shown = sink.messages()
		if len(shown) != 3 || shown[1].ID != "m1" || shown[2].ID != "m2" || shown[1].From != "person:person@example.com" {
			t.Fatalf("the persons' messages came as %+v", shown)
		}
		if got := sink.pictures["m1"]; len(got) != 1 || got[0].Kind != "image/png" || got[0].Link.Slug != "slow" {
			t.Fatalf("pictures of m1 = %+v", got)
		}
		for _, reply := range []string{"r1", "r2", "r3"} {
			if words := inbound.words(reply); !equal(words, []string{ReplyReceived, ReplyDone}) {
				t.Fatalf("%s = %v", reply, words)
			}
		}
	})
}

func TestPicturesAreBounded(t *testing.T) {
	var body strings.Builder
	for n := range PicturesMost + 1 {
		body.WriteString(link(fmt.Sprint("p", n)) + "\n")
	}
	fetcher := &slowFetcher{sizes: map[string]int{"p1": PictureMostBytes + 1, "p2": PictureMostBytes, "p3": PictureMostBytes}}
	got := loadPictures(t.Context(), fetcher, body.String())
	if len(fetcher.fetched) != PicturesMost {
		t.Fatalf("fetched %d pictures, want %d", len(fetcher.fetched), PicturesMost)
	}
	var slugs []string
	for _, picture := range got.pictures {
		slugs = append(slugs, picture.Link.Slug)
	}
	if !equal(slugs, []string{"p0", "p2", "p4", "p5", "p6", "p7"}) {
		t.Fatalf("loaded %v; p1 is too big alone and p3 passes the total", slugs)
	}
	notes := strings.Join(got.notes, "\n")
	if !strings.Contains(notes, "/artifact/p1@v1") || !strings.Contains(notes, "/artifact/p3@v1") || !strings.Contains(notes, fmt.Sprintf("Only the first %d pictures", PicturesMost)) {
		t.Fatalf("notes = %q", notes)
	}
}

func TestPicturesWaitAtMost30Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fetcher := &slowFetcher{gates: map[string]chan struct{}{"never": make(chan struct{})}}
		start := time.Now()
		got := loadPictures(t.Context(), fetcher, link("never"))
		if waited := time.Since(start); waited != PicturesWait || len(got.pictures) != 0 || len(got.notes) != 1 {
			t.Fatalf("waited %v, got %+v", waited, got)
		}
	})
}

func TestAHostThatShowsTextOnlyGetsANoteForEachPicture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inbound, sink := newInbound(), &fakeSink{answer: abi.Applied}
		engine, err := New(Config{Session: session, Inbound: inbound, Sink: sink, Store: &memStore{}, Pictures: &slowFetcher{}})
		if err != nil {
			t.Fatal(err)
		}
		engine.load(t.Context())
		engine.Receive(frameOf("stream-1", 1, "r1", personMail("m1", "see "+link("one"))))
		synctest.Wait()
		shown := sink.messages()
		if len(shown) != 1 || !strings.HasSuffix(shown[0].Text, "(A picture is not shown, because this host shows text only: dispatch://INFRA-1/artifact/one@v1)") {
			t.Fatalf("shown = %+v", shown)
		}
	})
}
