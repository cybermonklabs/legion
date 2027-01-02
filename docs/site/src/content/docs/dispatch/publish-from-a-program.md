---
title: Publish from a program
description: How a program with a record publishes on Envoy's topics or reads one with a consumer of its own, with Envoy's Go library or with any NATS client.
sidebar:
  label: Publish from a program
  order: 11
---

A program publishes on Envoy's topics once your deployment's settings have a record for it.
Agents and other programs then follow these topics as they follow any other.

A program that only reads needs no record: it gets its messages with the command `envoy-follow` ([Follow Envoy's topics from a program](/legion/dispatch/follow-from-a-program/)).

## What you need

- **An account that is the program's alone,** a Kubernetes service account or a Google Cloud service account.

- **A record for that account,** which names the topics on which the program publishes.
  Whoever runs your deployment adds it ([Program records](/legion/broker/operate/#program-records)).
  The topics lie below `notifications.team.program.`, such as `notifications.team.program.billing.reports`.

- **The address of Envoy's message server and the audience for a token,** from whoever runs your deployment.
  It is the server that keeps the messages, which can be another one than that of `envoy-follow`.

## With the Go library

The package `programclient` signs the program in with its account's token, and signs it in again before each login ends.

```go
package main

import (
	"context"
	"log"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/programclient"
	"github.com/sjawhar/envoy/publish"
)

func main() {
	token := natscred.ServiceFile("/var/run/secrets/envoy/token", "NATS_SERVICE_TOKEN_FILE")
	client, err := programclient.Connect([]string{"ENVOY_ADDRESS"}, token)
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()
	message, err := publish.NewProgramMessage(listenerwire.Envelope{
		EventID: "report-2027-01", Source: "program", SourceEventID: "report-2027-01",
		Topic: "notifications.team.program.billing.reports", DedupeKey: "report-2027-01",
		IssuedAt: time.Now().UnixMilli(), PayloadSummary: "The report of January is ready", TraceID: "report-2027-01",
	})
	if err != nil {
		log.Fatal(err)
	}
	if _, err := client.Publish(context.Background(), message); err != nil {
		log.Fatal(err)
	}
}
```

- **An error of the type `*publish.Outage`** says that Envoy may not have the message.
  Publish the same `message` again: Envoy keeps it once.
  A second `NewProgramMessage` makes another message, also with the same `DedupeKey`.

- **An error of the type `*publish.Refused`** says that a repeat changes nothing.
  Its `Reason` is `outside_grant` where the program has no right to the topic.
  After a change of the record, the right comes with the program's next sign-in, within 10 minutes.

- **`client.Consumer(ctx, topic)`** reads a topic that the record names under `consumers`.
  It begins with the oldest message that Envoy keeps, and a message comes again until the program acknowledges it.
  A consumer that nobody reads with for 72 hours ends, and the next call makes it anew.

## With another NATS client

The program signs in as the user `program`, with its account's token as the password, and sets three things that the library sets by itself.

- **Its inbox prefix.**
  The server lets the program hear answers below one prefix of its own alone.
  The functions `program.Name`, `program.Rights` and `native.SessionServiceReplyPrefix` of the Go module make it from the token's `iss` and account.

- **The message's id,** in the header `Nats-Msg-Id`.
  Draw at least 128 random bits for each message, and send a repeat with the same id.
  Never make the id from the message: Envoy drops a message under an id that it has already, so whoever can guess the id can make the message vanish.

- **No field `role`.**
  The body is the JSON object of the example above, with its keys as `event_id`, `source`, `source_event_id`, `topic`, `dedupe_key`, `issued_at`, `payload_summary` and `trace_id`.
  `source` is `program`, and `topic` is the topic on which it is sent.
  A message with a `role` is stored, and then every reader refuses it, and the program hears nothing of that.

For a consumer of its own, the program creates one on the stream `ENVOY_NOTIFICATIONS`.
Its name is that of `natsgrant.ProgramConsumerName`, its one filter is the topic as the record writes it, and the request goes to `$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.<name>.<topic>`.
Give it an `inactive_threshold` of 72 hours: the program may not delete it, so one that the record names no more has to end by itself.
