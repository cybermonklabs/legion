package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/mergestate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type heldBody struct {
	io.Reader
	reading, sent chan struct{}
}

func (b *heldBody) Read(p []byte) (int, error) {
	select {
	case <-b.reading:
	default:
		close(b.reading)
	}
	<-b.sent
	return b.Reader.Read(p)
}

// The pod that holds the delivery lease here serves no GitHub route and so scans no pull request.
// A mark is then the work of the pod that answered the push.
func TestAPodWithoutTheDeliveryLeaseMarksEachPushItAnswersUntilItsStop(t *testing.T) {
	t.Parallel()
	const machine = "merge-state-pushes"
	binary, uri := cmdtest.Build(t, "envoy-listener"), testnats.URL(t)
	startListenerProcess(t, binary, uri, machine, "ENVOY_INSTANCE_ID=pod-a").waitHealthy(t)
	standby := startListenerProcess(t, binary, uri, machine, "ENVOY_INSTANCE_ID=pod-b",
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET="+webhookTestSecret, "ENVOY_VERDICT_APP_ID=123")
	standby.waitStandby(t, "pod-a")

	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	if err := mergestate.Open(ctx, client, 1); err != nil {
		t.Fatal(err)
	}
	bucket := &mergestate.Bound{Client: client}
	pull := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	seeded, err := json.Marshal(mergestate.Record{PullRequest: pull, Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Create(mergestate.Key(pull), seeded); err != nil {
		t.Fatal(err)
	}
	marks := func() uint64 {
		t.Helper()
		value, _, err := bucket.Get(mergestate.Key(pull))
		if err != nil {
			t.Fatal(err)
		}
		var r mergestate.Record
		if err := json.Unmarshal(value, &r); err != nil {
			t.Fatal(err)
		}
		return r.OwedSeq
	}
	openNotes := func() (open []string) {
		t.Helper()
		if err := bucket.Scan(ctx, "merge_push.>", func(key string, value []byte) error {
			if string(value) != "[]" {
				open = append(open, key+" "+string(value))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return open
	}

	push := []byte(`{"ref":"refs/heads/main","repository":{"name":"widgets","full_name":"acme/widgets","owner":{"login":"acme"}},"sender":{"login":"someone","type":"User"}}`)
	addr := fmt.Sprintf("127.0.0.1:%d", standby.port)
	sent := 0
	testwait.UntilPolling(t, healthPoll, "the standby to mark the pull request on the branch of a push it answered", func() (string, bool) {
		sent++
		answer := postWebhook(t, ctx, addr, "/webhook/github", githubHeaders(webhookTestSecret, fmt.Sprintf("push-%d", sent), push), push)
		if answer.status != http.StatusOK {
			t.Fatalf("the standby answered push %d with status %d %s", sent, answer.status, answer.body)
		}
		return fmt.Sprintf("%d pushes answered, notes open: %v", sent, openNotes()), marks() > 0
	})
	testwait.UntilPolling(t, healthPoll, "the standby to end the notes of the pushes it answered", func() ([]string, bool) {
		open := openNotes()
		return open, len(open) == 0
	})
	before := marks()

	last := &heldBody{Reader: bytes.NewReader(push), reading: make(chan struct{}), sent: make(chan struct{})}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/webhook/github", last)
	if err != nil {
		t.Fatal(err)
	}
	request.ContentLength = int64(len(push))
	request.Header.Set("Expect", "100-continue")
	for name, value := range githubHeaders(webhookTestSecret, "push-at-the-stop", push) {
		request.Header.Set(name, value)
	}
	transport := &http.Transport{ExpectContinueTimeout: time.Hour}
	t.Cleanup(transport.CloseIdleConnections)
	send := sync.OnceFunc(func() { close(last.sent) })
	t.Cleanup(send)
	answered := make(chan string, 1)
	go func() {
		response, err := transport.RoundTrip(request)
		if err != nil {
			answered <- err.Error()
			return
		}
		defer response.Body.Close()
		answered <- response.Status
	}()
	testwait.Receive(t, "the standby to read the body of its last push", last.reading)
	standby.Terminate(t)
	testwait.UntilPolling(t, 10*time.Millisecond, "the stopping standby to close its port", func() (string, bool) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		if err != nil {
			return err.Error(), true
		}
		return "the port still answers", conn.Close() != nil
	})
	send()
	if status := testwait.Receive(t, "the answer to the push at the stop", answered); !strings.HasPrefix(status, "200") {
		t.Fatalf("the stopping standby answered its last push with %s", status)
	}
	standby.WaitExit(t, "SIGTERM")
	if after, open := marks(), openNotes(); after == before || len(open) != 0 {
		t.Errorf("the push at the stop took the pull request from mark %d to %d and left the notes %v, want at least one more mark and no note", before, after, open)
	}
}
