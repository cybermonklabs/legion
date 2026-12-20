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
