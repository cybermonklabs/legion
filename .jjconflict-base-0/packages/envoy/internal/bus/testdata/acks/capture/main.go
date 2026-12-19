// Command capture records the raw JetStream publish replies used as bus test fixtures.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nats-io/nats.go"
)

const (
	notificationStream = "ENVOY_NOTIFICATIONS"
	otherStream        = "OTHER"
	streamSubjects     = "notifications.agent.>"
	requestSubject     = "notifications.agent.ack-capture"
	requestID          = "ack-capture"
	replyTimeout       = 5 * time.Second
)

func main() {
	url := flag.String("url", "", "URL of a fresh, disposable NATS server with JetStream")
	out := flag.String("out", "", "directory for the captured replies")
	flag.Parse()
	if *url == "" || *out == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*url, *out); err != nil {
		fmt.Fprintf(os.Stderr, "capture: %v\n", err)
		os.Exit(1)
	}
}

func run(url, out string) error {
	conn, err := nats.Connect(url, nats.NoReconnect())
	if err != nil {
		return fmt.Errorf("connect to NATS: %w", err)
	}
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(replyTimeout))
	if err != nil {
		return fmt.Errorf("open JetStream: %w", err)
	}
	create := func(name string) error {
		if _, err := js.AddStream(&nats.StreamConfig{Name: name, Subjects: []string{streamSubjects}}); err != nil {
			return fmt.Errorf("create %s: %w", name, err)
		}
		return nil
	}

	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	if err := create(notificationStream); err != nil {
		return err
	}
	for _, fixture := range []string{"notification-stream.json", "duplicate.json"} {
		if err := captureReply(conn, filepath.Join(out, fixture), ""); err != nil {
			return err
		}
	}
	if err := js.DeleteStream(notificationStream); err != nil {
		return fmt.Errorf("delete %s: %w", notificationStream, err)
	}
	if err := create(otherStream); err != nil {
		return err
	}
	if err := captureReply(conn, filepath.Join(out, "other-stream.json"), ""); err != nil {
		return err
	}
	if err := captureReply(conn, filepath.Join(out, "expected-stream-refused.json"), notificationStream); err != nil {
		return err
	}
	if err := js.DeleteStream(otherStream); err != nil {
		return fmt.Errorf("delete %s: %w", otherStream, err)
	}
	return captureReply(conn, filepath.Join(out, "no-responders.json"), "")
}

func captureReply(conn *nats.Conn, path, expectedStream string) error {
	// RequestMsg and NextMsg turn the 503 reply into ErrNoResponders. Read the first
	// message directly from the inbox channel so the fixture includes its headers.
	inbox := conn.NewInbox()
	replies := make(chan *nats.Msg, 1)
	sub, err := conn.ChanSubscribe(inbox, replies)
	if err != nil {
		return fmt.Errorf("%s: subscribe to reply inbox: %w", path, err)
	}
	defer sub.Unsubscribe()

	msg := &nats.Msg{
		Subject: requestSubject,
		Reply:   inbox,
		Header:  nats.Header{nats.MsgIdHdr: []string{requestID}},
		Data:    []byte(`{}`),
	}
	if expectedStream != "" {
		msg.Header.Set(nats.ExpectedStreamHdr, expectedStream)
	}
	if err := conn.PublishMsg(msg); err != nil {
		return fmt.Errorf("%s: publish request: %w", path, err)
	}

	var reply *nats.Msg
	select {
	case reply = <-replies:
	case <-time.After(replyTimeout):
		return fmt.Errorf("%s: no reply within %s", path, replyTimeout)
	}
	header := reply.Header
	if header == nil {
		header = nats.Header{}
	}
	fixture := struct {
		Data   string      `json:"data"`
		Header nats.Header `json:"header"`
		Status string      `json:"status"`
	}{Data: string(reply.Data), Header: header, Status: header.Get("Status")}
	data, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		return fmt.Errorf("%s: encode reply: %w", path, err)
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}
