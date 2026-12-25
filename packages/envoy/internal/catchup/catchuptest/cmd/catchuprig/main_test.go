//go:build natslive

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The plan, applied to a fresh catch-up cluster as the TypeScript rig applies it (each store in
// order with its consumers, then allow_atomic on the atomic stream, then the head source's
// consumer and the source), holds every stream and consumer catchuptest.CreateStores makes, each
// as the members hold it, so the head source's consumer settings, which the plan writes out
// because catchuptest.AttachHeadSource exports them nowhere, cannot drift from it unseen. Its
// Dispatch body is catchuptest's step-on body, and its settings name each one catchuptest.Environ
// writes, the identity and the context cap with Environ's values.
func TestThePlanAppliedAsTheRigAppliesItHoldsWhatCreateStoresMakes(t *testing.T) {
	var out bytes.Buffer
	if err := writePlan(&out); err != nil {
		t.Fatalf("render the plan: %v", err)
	}
	var p plan
	decoder := json.NewDecoder(&out)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&p); err != nil {
		t.Fatalf("decode the plan: %v", err)
	}
	config := testnats.CatchupClusterConfig{ResponseThreshold: time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond}
	made := catchuptest.StartCatchupCluster(t, config)
	catchuptest.CreateStores(t, made)
	named := map[string]string{
		p.Settings.URLs:              "",
		p.Settings.Identity:          p.Identity,
		p.Settings.TokenFile:         "",
		p.Settings.ContextCap:        strconv.Itoa(p.ContextCap),
		p.Settings.DispatchHealthURL: "",
	}
	for _, entry := range catchuptest.Environ(t, made) {
		name, value, _ := strings.Cut(entry, "=")
		want, ok := named[name]
		if !ok {
			t.Errorf("catchuptest.Environ writes %s, which the plan's settings do not name", name)
		} else if want != "" && value != want {
			t.Errorf("catchuptest.Environ writes %s=%s, and the plan gives it %s", name, value, want)
		}
	}
	planned := catchuptest.StartCatchupCluster(t, config)
	apply(t, planned, p)
	want, got := held(t, made), held(t, planned)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the plan applied holds\n%s\nwant what catchuptest.CreateStores makes:\n%s", indented(t, got), indented(t, want))
	}
	var gotBody, wantBody bytes.Buffer
	if err := json.Compact(&gotBody, p.DispatchHealthz); err != nil {
		t.Fatalf("the plan's Dispatch body: %v", err)
	}
	if err := json.Compact(&wantBody, catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOnState)); err != nil {
		t.Fatalf("catchuptest's step-on body: %v", err)
	}
	if gotBody.String() != wantBody.String() {
		t.Errorf("the plan's Dispatch body is %s, want catchuptest's step-on body %s", gotBody.String(), wantBody.String())
	}
}

// Each control route makes its one call of a reader's own method, and a body with a field the
// route does not know, or another method, is refused and calls nothing.
func TestEachControlRouteCallsItsReadersMethod(t *testing.T) {
	histories, chains := catchuptest.NewHistories(), catchuptest.NewChains()
	handler := controlHandler(histories, chains)
	send := func(method, route, body string) int {
		t.Helper()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(method, route, strings.NewReader(body)))
		return recorder.Code
	}
	ctx := context.Background()

	if code := send(http.MethodPost, "/histories/set", `{"sid":"ses_set","reading":{"Head":"head-1","Baseline":{"Name":"legacy","Version":"1"}}}`); code != http.StatusNoContent {
		t.Errorf("/histories/set answered %d, want %d", code, http.StatusNoContent)
	}
	want := catchup.ProfileReading{Head: "head-1", Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}}
	if got, err := histories.ReadProfile(ctx, "ses_set"); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("after /histories/set the history reads %+v (%v), want %+v", got, err, want)
	}

	if code := send(http.MethodPost, "/histories/fail", `{"sid":"ses_fail","error":"the chain's store did not answer"}`); code != http.StatusNoContent {
		t.Errorf("/histories/fail answered %d, want %d", code, http.StatusNoContent)
	}
	if _, err := histories.ReadProfile(ctx, "ses_fail"); err == nil || err.Error() != "the chain's store did not answer" {
		t.Errorf("after /histories/fail the history reads error %v, want the one the route named", err)
	}

	end := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	if code := send(http.MethodPost, "/chains/set", `{"sid":"ses_chain","rows":[{"Successor":"ses_chain","Predecessor":"ses_before","EffectiveEnd":"2026-12-23T00:00:00Z","State":"gone"}]}`); code != http.StatusNoContent {
		t.Errorf("/chains/set answered %d, want %d", code, http.StatusNoContent)
	}
	rows := []catchup.ChainRow{{Successor: "ses_chain", Predecessor: "ses_before", EffectiveEnd: end, State: catchup.PredecessorGone}}
	if page, err := chains.ReadChain(ctx, "ses_chain", ""); err != nil || !reflect.DeepEqual(page.Rows, rows) {
		t.Errorf("after /chains/set the chain reads %+v (%v), want the rows %+v", page, err, rows)
	}

	if code := send(http.MethodPost, "/chains/failpage", `{"sid":"ses_chain","offset":0,"error":"the role service did not answer"}`); code != http.StatusNoContent {
		t.Errorf("/chains/failpage answered %d, want %d", code, http.StatusNoContent)
	}
	if _, err := chains.ReadChain(ctx, "ses_chain", ""); err == nil || err.Error() != "the role service did not answer" {
		t.Errorf("after /chains/failpage the chain's first page reads error %v, want the one the route named", err)
	}

	if code := send(http.MethodPost, "/histories/set", `{"sid":"ses_unknown","reading":{"Head":"head-2","Baseline":{"Name":"native","Version":"1"}},"extra":1}`); code != http.StatusBadRequest {
		t.Errorf("/histories/set with an unknown field answered %d, want %d", code, http.StatusBadRequest)
	}
	if code := send(http.MethodGet, "/histories/set", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("a GET of /histories/set answered %d, want %d", code, http.StatusMethodNotAllowed)
	}
	if got, err := histories.ReadProfile(ctx, "ses_unknown"); err != nil || !reflect.DeepEqual(got, catchuptest.CreatedNative()) {
		t.Errorf("after a refused /histories/set the history reads %+v (%v), want a session created native", got, err)
	}
}

// apply makes p's stores on cluster as the TypeScript rig makes them (test/native/cluster.ts in
// packages/envoy-client): each stream with its consumers in the plan's order, once every member
// holds every member's statistics, as catchuptest.Create waits; then allow_atomic on the atomic
// stream; then the head source's consumer and the target's source.
func apply(t *testing.T, cluster *testnats.CatchupCluster, p plan) {
	t.Helper()
	conn := cluster.Connect(t, 0, cluster.Operator)
	legacy, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	for _, s := range p.Stores {
		stream := s.Stream
		testwait.Until(t, "the meta leader to place the plan's "+stream.Name, func() (error, bool) {
			cluster.AwaitReady(t)
			_, err := legacy.AddStream(&stream, natsgo.Context(testnats.Context(t)))
			var refusal *natsgo.APIError
			if errors.As(err, &refusal) && refusal.ErrorCode == 10005 {
				return err, false
			}
			if err != nil {
				t.Fatalf("make the plan's %s: %v", stream.Name, err)
			}
			return nil, true
		})
		cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, stream.Name)
		for _, consumer := range s.Consumers {
			if _, err := legacy.AddConsumer(stream.Name, &consumer, natsgo.Context(testnats.Context(t))); err != nil {
				t.Fatalf("make the plan's durable %s of %s: %v", consumer.Durable, stream.Name, err)
			}
		}
	}
	update := func(name string, change func(*jetstream.StreamConfig)) {
		stream, err := js.Stream(testnats.Context(t), name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		config := stream.CachedInfo().Config
		change(&config)
		if _, err := js.UpdateStream(testnats.Context(t), config); err != nil {
			t.Fatalf("update %s: %v", name, err)
		}
		cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, name)
	}
	update(p.AtomicStream, func(config *jetstream.StreamConfig) { config.AllowAtomicPublish = true })
	if _, err := js.CreatePushConsumer(testnats.Context(t), p.HeadSource.Stream, p.HeadSource.Consumer); err != nil {
		t.Fatalf("make the plan's head source consumer: %v", err)
	}
	update(p.HeadSource.Target, func(config *jetstream.StreamConfig) {
		source := p.HeadSource.Source
		config.Sources = []*jetstream.StreamSource{&source}
	})
}

// heldStream is a stream as cluster's members hold it, with each of its consumers by name.
type heldStream struct {
	Config    jetstream.StreamConfig
	Consumers map[string]jetstream.ConsumerConfig
}

// held is every stream of cluster's store account, by name, with its identity, which each
// declaration draws afresh, left out.
func held(t *testing.T, cluster *testnats.CatchupCluster) map[string]heldStream {
	t.Helper()
	js, err := jetstream.New(cluster.Connect(t, 0, cluster.Operator), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	streams := map[string]heldStream{}
	names := js.StreamNames(testnats.Context(t))
	for name := range names.Name() {
		stream, err := js.Stream(testnats.Context(t), name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		config := stream.CachedInfo().Config
		if _, ok := config.Metadata[consumernames.StreamIdentityMetadataKey]; ok {
			config.Metadata[consumernames.StreamIdentityMetadataKey] = ""
		}
		consumers := map[string]jetstream.ConsumerConfig{}
		list := stream.ListConsumers(testnats.Context(t))
		for info := range list.Info() {
			consumers[info.Name] = info.Config
		}
		if err := list.Err(); err != nil {
			t.Fatalf("list the consumers of %s: %v", name, err)
		}
		streams[name] = heldStream{Config: config, Consumers: consumers}
	}
	if err := names.Err(); err != nil {
		t.Fatalf("list the streams: %v", err)
	}
	return streams
}

func indented(t *testing.T, value any) string {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("encode %T: %v", value, err)
	}
	return string(data)
}
