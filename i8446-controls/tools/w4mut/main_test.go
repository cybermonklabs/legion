package main

import (
	"strings"
	"testing"
)

// Only the sends this pull request's table weighs get plants: each header of a weighed stored send
// is dropped from its weight once, the window's saved verdict is returned before its second
// deadline read, and a send the table does not weigh gets none.
func TestOnlyTheWeighedSendsGetPlants(t *testing.T) {
	src := `package bus
import "github.com/nats-io/nats.go"
func (c *Client) publishStoredEnvelope(item any) error {
 msg := &nats.Msg{Header:nats.Header{nats.MsgIdHdr:{"id"},KeptKeepForHeader:{"3h"}}}
 if err := c.checkSend(msg); err != nil { return err }
 return nil
}
func (c *Client) PublishCoreContext(item any) error {
 msg := &nats.Msg{Header:nats.Header{nats.MsgIdHdr:{"id"}}}
 if err := c.checkSend(msg); err != nil { return err }
 return nil
}
func (w *window) checkSend(msg *nats.Msg) error {
 tooLarge := w.client.checkSend(msg)
 if err := w.expired(); err != nil { return err }
 return tooLarge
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
		if strings.HasPrefix(m.ID, "Client-PublishCoreContext-") {
			t.Errorf("%s plants a send the table does not weigh", m.ID)
		}
	}
	if len(kinds) != 2 || kinds["drop-header"] != 2 || kinds["swap-deadline"] != 1 {
		t.Fatalf("rules = %v, want 2 drop-header and 1 swap-deadline", kinds)
	}
	for _, m := range ms {
		if m.Kind != "swap-deadline" {
			continue
		}
		body := string(m.Body)
		early, read := strings.Index(body, "if tooLarge != nil { return tooLarge }"), strings.Index(body, "w.expired()")
		if early < 0 || read < 0 || early > read {
			t.Fatalf("the swap does not return the saved verdict before the deadline read:\n%s", body)
		}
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
