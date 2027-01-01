package main

import (
	"strings"
	"testing"
)

func TestNATSSubjectForwardedThroughHTTPBody(t *testing.T) {
	w := subjectFixture(t, map[string]string{"fixture.go": `package fixture
import (
 "bytes"
 "encoding/json"
 "net/http"
 "strconv"

 "github.com/nats-io/nats.go"
)

type MessageBody struct { IdempotencyKey string }
type PublishRequest struct { MessageBody; Topic string }
type Envelope struct { Topic string }
type UnrelatedRequest struct { Topic string }

type sender struct { runToken string }

func newSender(run int) sender { return sender{runToken: strconv.Itoa(run)} }

func (s sender) post(c *http.Client, base string) {
 body, _ := json.Marshal(PublishRequest{Topic: "fixture.runs." + s.runToken + ".state"})
 req, _ := http.NewRequest(http.MethodPost, base+"/messages/publish", bytes.NewReader(body))
 c.Do(req)
}

func trigger(c *http.Client, base string, run int) { newSender(run).post(c, base) }

func unrelated(c *http.Client, base string) {
 body, _ := json.Marshal(UnrelatedRequest{Topic: "fixture.wrong"})
 req, _ := http.NewRequest(http.MethodPost, base+"/messages/publish", bytes.NewReader(body))
 c.Do(req)
}

func nonpost(c *http.Client, base string) {
 body, _ := json.Marshal(PublishRequest{Topic: "fixture.wrong-method"})
 req, _ := http.NewRequest(http.MethodGet, base+"/messages/publish", bytes.NewReader(body))
 c.Do(req)
}

func unpublished(base string) {
 body, _ := json.Marshal(PublishRequest{Topic: "fixture.never-sent"})
 http.NewRequest(http.MethodPost, base+"/messages/publish", bytes.NewReader(body))
}

func envelope(topic string) Envelope { return Envelope{Topic: topic} }
func read(r *http.Request, into any) { json.NewDecoder(r.Body).Decode(into) }
func retry(publish func()) { publish() }
func send(publish func(Envelope), item *Envelope) { retry(func() { publish(*item) }) }

func handler(nc *nats.Conn) http.HandlerFunc {
 return func(_ http.ResponseWriter, r *http.Request) {
  var request PublishRequest
  nc.Publish(request.Topic, []byte("before decoding"))
  read(r, &request)
  item := envelope(request.Topic)
  publish := func(item Envelope) {
   if request.IdempotencyKey != "" {
    nc.Publish(item.Topic, []byte("keyed"))
    return
   }
   nc.Publish(item.Topic, nil)
  }
  send(publish, &item)
 }
}

func install(mux *http.ServeMux, nc *nats.Conn) {
 mux.HandleFunc("POST /messages/publish", handler(nc))
}
`})
	rows := w.nats()
	vias := natsResourceVias(t, rows, `nc.Publish(item.Topic, nil)`)
	var resolved []via
	for _, v := range vias {
		if v.Name != "" {
			resolved = append(resolved, v)
		}
	}
	if len(resolved) != 1 || resolved[0].Name != "fixture.runs.*.state" || !resolved[0].Pattern ||
		resolved[0].Role != "publish" || resolved[0].Waits || !strings.Contains(resolved[0].How, "POST /messages/publish") {
		t.Fatalf("want the subject carried by the matched POST, got %+v", vias)
	}
	for _, keyed := range natsResourceVias(t, rows, `nc.Publish(item.Topic, []byte("keyed"))`) {
		if keyed.Name != "" {
			t.Fatalf("an empty idempotency key cannot reach the keyed publication: %+v", keyed)
		}
	}
	for _, early := range natsResourceVias(t, rows, `nc.Publish(request.Topic, []byte("before decoding"))`) {
		if early.Name != "" {
			t.Fatalf("a later decode cannot supply this publication: %+v", early)
		}
	}
}
