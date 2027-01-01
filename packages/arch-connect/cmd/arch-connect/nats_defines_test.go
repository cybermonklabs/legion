package main

import (
	"slices"
	"strings"
	"testing"
)

// A stream definition's vias say defines "stream" and a consumer definition's say "consumer", so
// that the joiner can tell Dispatch's AddConsumer on ENVOY_NOTIFICATIONS (intake_tuning.go:67)
// from the listener's AddStream of it (stream.go:1331); a publish says neither. A definition whose
// config comes from an element of a table, under a test of that element's name, defines only the
// streams the test allows: bustest/fixture.go:46 adds the stream only where row.Name() is
// "KV_"+PrivateProjectsBucket (fixture.go:43), so it defines none of ENVOY_CI_RECEIPTS and the four
// other streams of topology.Declared(). A switch on the name
// (fixture.go:59-60) allows each of its cases, and a function that returns only the element its
// test allows (testnatsstream's ciRow) passes that test on.
func TestNATSDefinitionsSayWhatTheyDefineAndKeepTheirNameGuard(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

type Store struct {
	Stream *nats.StreamConfig
	Bucket *nats.KeyValueConfig
}

func (s Store) Name() string {
	if s.Bucket != nil {
		return "KV_" + s.Bucket.Bucket
	}
	return s.Stream.Name
}

func (s Store) Config() nats.StreamConfig {
	if s.Bucket != nil {
		return nats.StreamConfig{Name: "KV_" + s.Bucket.Bucket, Subjects: []string{"$KV." + s.Bucket.Bucket + ".>"}}
	}
	return *s.Stream
}

func Declared() []Store {
	return []Store{
		{Stream: &nats.StreamConfig{Name: "S_A", Subjects: []string{"a.>"}}},
		{Stream: &nats.StreamConfig{Name: "S_B", Subjects: []string{"b.>"}}},
		{Stream: &nats.StreamConfig{Name: "S_C", Subjects: []string{"c.>"}}},
		{Bucket: &nats.KeyValueConfig{Bucket: "one"}},
	}
}

func ProvisionOne(js nats.JetStreamContext) error {
	for _, row := range Declared() {
		if row.Name() == "KV_"+"one" {
			config := row.Config()
			config.Replicas = 1
			_, err := js.AddStream(&config)
			return err
		}
	}
	return nil
}

func ProvisionTwo(js nats.JetStreamContext) error {
	for _, row := range Declared() {
		switch row.Name() {
		case "S_A", "S_B":
			config := row.Config()
			if _, err := js.AddStream(&config); err != nil {
				return err
			}
		}
	}
	return nil
}

func ciRow() (Store, error) {
	for _, store := range Declared() {
		if store.Name() == "S_C" {
			return store, nil
		}
	}
	return Store{}, nil
}

func ProvisionCI(js nats.JetStreamContext) error {
	row, err := ciRow()
	if err != nil {
		return err
	}
	config := row.Config()
	_, err = js.AddStream(&config)
	return err
}

func ProvisionAll(js nats.JetStreamContext) error {
	for _, row := range Declared() {
		config := row.Config()
		if _, err := js.AddStream(&config); err != nil {
			return err
		}
	}
	return nil
}

func Consume(js nats.JetStreamContext) {
	js.AddConsumer("S_A", &nats.ConsumerConfig{Durable: "reader", FilterSubject: "a.x"})
	js.Publish("a.x", nil)
}
`)
	rows := natsRows(w)
	stores := func(vias []via) []string {
		var out []string
		for _, v := range vias {
			if v.Name != "" {
				out = append(out, v.Store)
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	byFunction := map[string][]string{
		"ProvisionTwo": {"S_A", "S_B"},
		"ProvisionCI":  {"S_C"},
		"ProvisionAll": {"", "S_A", "S_B", "S_C"},
		"ProvisionOne": nil,
	}
	for _, r := range rows {
		if r.Kind != "nats" || len(r.From) != 1 || r.From[0].Expr != "js.AddStream(&config)" {
			continue
		}
		name := r.From[0].Symbol[strings.LastIndex(r.From[0].Symbol, ".")+1:]
		want, ok := byFunction[name]
		if !ok {
			t.Fatalf("unexpected AddStream row in %s: %+v", r.From[0].Symbol, r)
		}
		delete(byFunction, name)
		if got := stores(r.Via); !slices.Equal(got, want) {
			t.Errorf("%s: AddStream defines streams %v, want %v: %+v", name, got, want, r.Via)
		}
		for _, v := range r.Via {
			if v.Defines != "stream" {
				t.Errorf("%s: a stream definition's via must say defines \"stream\": %+v", name, v)
			}
		}
		if name == "ProvisionOne" {
			if len(r.Via) != 1 || r.Via[0].Open == "" || !strings.Contains(r.Via[0].Open, `is "KV_one"`) {
				t.Errorf("ProvisionOne: want one open via naming the guard on \"KV_one\", got %+v", r.Via)
			}
		}
		if name == "ProvisionTwo" || name == "ProvisionCI" {
			for _, v := range r.Via {
				if !strings.Contains(v.How, "the call runs only where") {
					t.Errorf("%s: a kept via must cite the guard: %+v", name, v)
				}
			}
		}
	}
	if len(byFunction) != 0 {
		t.Fatalf("missing AddStream rows: %v", byFunction)
	}
	for _, v := range natsResourceVias(t, rows, `js.AddConsumer("S_A", &nats.ConsumerConfig{Durable: "reader", FilterSubject: "a.x"})`) {
		if v.Defines != "consumer" {
			t.Errorf("a consumer definition's via must say defines \"consumer\": %+v", v)
		}
	}
	for _, v := range natsRowAt(t, rows, `js.Publish("a.x", nil)`).Via {
		if v.Defines != "" {
			t.Errorf("a publish defines nothing: %+v", v)
		}
	}
}
