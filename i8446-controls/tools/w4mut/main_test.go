package main

import (
	"strings"
	"testing"
)

func TestMutationRules(t *testing.T) {
	src := `package bus
import "github.com/nats-io/nats.go"
func (w *window) request(item any) (func() error,error) {
 if err := w.expired(); err != nil { return nil,err }
 data,err := json.Marshal(item)
 if err != nil { return nil,err }
 if err := w.pinToSend(); err != nil { return nil,err }
 msg := &nats.Msg{Data:data, Header:nats.Header{nats.MsgIdHdr:{"id"},nats.ExpectedStreamHdr:{"stream"}}}
 if err := w.checkPayload(msg); err != nil { return nil,err }
 replies := make(chan *nats.Msg,4)
 sub,err := w.conn.ChanSubscribe("inbox",replies)
 if err != nil { return nil,err }
 return nil,nil
}
func (w *window) expired() error { if w.deadline()!=nil { return ErrWindowDeadline }; return nil }
`
	p, err := parseSources(map[string][]byte{"x.go": []byte(src)})
	if err != nil {
		t.Fatal(err)
	}
	ms, err := generate(p)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, m := range ms {
		kinds[m.Kind]++
		if m.Kind == "move-after" && !strings.Contains(string(m.Body), "_ = sub.Unsubscribe()") {
			t.Fatal("moved check does not synchronously release its subscription")
		}
		if m.Kind == "drop-header" && !strings.Contains(string(m.Body), "key != nats.") {
			t.Fatal("drop does not filter the weighed copy")
		}
	}
	if kinds["drop-header"] != 2 || kinds["move-after"] != 1 || kinds["swap-deadline"] != 1 || kinds["blocked"] == 0 {
		t.Fatalf("rules = %v", kinds)
	}
}

// A check that saves its verdict and returns it after a deadline read moves with that return: a
// move past the subscribe carries both and releases the subscription, and the mutant parses.
func TestASavedVerdictMovesWithItsReturn(t *testing.T) {
	src := `package bus
import "github.com/nats-io/nats.go"
func (w *window) request(item any) (func() error,error) {
 if err := w.pinToSend(); err != nil { return nil,err }
 msg := &nats.Msg{Header:nats.Header{nats.MsgIdHdr:{"id"}}}
 sizeErr := w.checkPayload(msg)
 if err := w.expired(); err != nil { return nil,err }
 if sizeErr != nil { return nil,sizeErr }
 replies := make(chan *nats.Msg,4)
 sub,err := w.conn.ChanSubscribe("inbox",replies)
 if err != nil { return nil,err }
 return nil,nil
}
func (w *window) expired() error { if w.deadline()!=nil { return ErrWindowDeadline }; return nil }
`
	p, err := parseSources(map[string][]byte{"x.go": []byte(src)})
	if err != nil {
		t.Fatal(err)
	}
	ms, err := generate(p)
	if err != nil {
		t.Fatal(err)
	}
	moved := 0
	for _, m := range ms {
		if m.Kind != "move-after" {
			continue
		}
		moved++
		body := string(m.Body)
		if _, err := parseSources(map[string][]byte{"x.go": m.Body}); err != nil {
			t.Fatalf("mutant does not parse: %v\n%s", err, body)
		}
		check, verdict, subscribe := strings.Index(body, "sizeErr := w.checkPayload"), strings.Index(body, "if sizeErr != nil"), strings.Index(body, "w.conn.ChanSubscribe")
		if subscribe < 0 || check < subscribe || verdict < check {
			t.Fatalf("the check and its verdict did not both move past the subscribe:\n%s", body)
		}
		if !strings.Contains(body[verdict:], "_ = sub.Unsubscribe()") {
			t.Fatalf("the moved verdict does not release the subscription:\n%s", body)
		}
	}
	if moved != 1 {
		t.Fatalf("%d move-after mutants, want 1", moved)
	}
}

// The form that answers the size first on an already pinned window returns the saved verdict, so the
// mutant builds and answers it before the deadline.
func TestTheDeadlineFirstFormReturnsASavedVerdict(t *testing.T) {
	src := `package bus
import "github.com/nats-io/nats.go"
func (w *window) send(item any) (func() error,error) {
 if err := w.expired(); err != nil { return nil,err }
 if err := w.pinToSend(); err != nil { return nil,err }
 msg := &nats.Msg{Header:nats.Header{nats.MsgIdHdr:{"id"}}}
 sizeErr := w.checkPayload(msg)
 if err := w.expired(); err != nil { return nil,err }
 if sizeErr != nil { return nil,sizeErr }
 return w.sendJetStream(msg)
}
func (w *window) expired() error { if w.deadline()!=nil { return ErrWindowDeadline }; return nil }
`
	p, err := parseSources(map[string][]byte{"x.go": []byte(src)})
	if err != nil {
		t.Fatal(err)
	}
	ms, err := generate(p)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range ms {
		if m.Kind != "swap-deadline" || !strings.Contains(m.Change, "already pinned window") {
			continue
		}
		found = true
		body := string(m.Body)
		guard := strings.Index(body, "lifeEnded() != nil")
		end := strings.Index(body[max(guard, 0):], "\n\t\t}\n")
		if guard < 0 || end < 0 || !strings.Contains(body[guard:guard+end], "if sizeErr != nil") {
			t.Fatalf("the pinned-window form does not return the saved verdict:\n%s", body)
		}
	}
	if !found {
		t.Fatal("no pinned-window form generated")
	}
}

func TestRejectsExtraOverlayChange(t *testing.T) {
	head := []byte("package p\nfunc f() {}\n")
	change := patch{0, 0, "// why\n"}
	body, err := apply(head, []patch{change})
	if err != nil {
		t.Fatal(err)
	}
	if err := verify(head, body, []patch{change}); err != nil {
		t.Fatal(err)
	}
	if err := verify(head, append(body, []byte("var extra int\n")...), []patch{change}); err == nil {
		t.Fatal("unrelated change accepted")
	}
}
