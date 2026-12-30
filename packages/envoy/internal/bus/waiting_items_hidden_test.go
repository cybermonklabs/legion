//go:build unix

package bus

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnItemThatTheServerCannotReadHidesNoneBehindIt(t *testing.T) {
	t.Parallel()
	const (
		damaged = waitingItemsSubjects + "damaged"
		behind  = waitingItemsSubjects + "behind"
		leader  = `"cluster":{"name":"hub","leader":"one"}`
	)
	type query struct {
		Seq     uint64 `json:"seq"`
		LastFor string `json:"last_by_subj"`
		Filter  string `json:"subjects_filter"`
	}
	get := func(asked query) string {
		if asked.LastFor == behind || asked.Seq == 7 {
			return `{"message":{"subject":"` + behind + `","seq":7,"data":"dGhlIGl0ZW0=","time":"2026-12-28T00:00:00Z"}}`
		}
		return noStoredMessage
	}
	info := func(asked query) string {
		switch asked.Filter {
		case damaged:
			return `{"total":1,"state":{"messages":2,"subjects":{"` + damaged + `":1}},` + leader + `}`
		case behind:
			return `{"total":1,"state":{"messages":2,"subjects":{"` + behind + `":1}},` + leader + `}`
		}
		return `{"total":2,"state":{"messages":2,"subjects":{"` + damaged + `":1,"` + behind + `":1}},` + leader + `}`
	}
	_, url := testnats.StartConfig(t, "", nil, true)
	hub, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	for call, answer := range map[string]func(query) string{"STREAM.MSG.GET": get, "STREAM.INFO": info} {
		if _, err := hub.Subscribe(jsAPI(call, waitingItemsStream), func(request *nats.Msg) {
			var asked query
			if err := json.Unmarshal(request.Data, &asked); err != nil {
				t.Errorf("%s was asked %q: %v", call, request.Data, err)
			}
			_ = request.Respond([]byte(answer(asked)))
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := hub.Flush(); err != nil {
		t.Fatal(err)
	}

	items := NewWaitingItems(serverClient(t, url))
	item, err := items.Next(testwait.Context(t), 0)
	if err != nil || item.Key != "behind" || item.Revision != 7 || string(item.Data) != "the item" {
		t.Fatalf("read %+v, %v; want the item behind the one that the server cannot read", item, err)
	}
	if item, err = items.Next(testwait.Context(t), item.Revision+1); !errors.Is(err, ErrUnreadableSubject) || errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("read %+v, %v with only the unreadable item left; want ErrUnreadableSubject, not the end of the store", item, err)
	}
}
