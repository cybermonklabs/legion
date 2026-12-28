# The listener's sender limit

[Envoy infrastructure](../README.md)

Each component that runs a listener takes two optional inputs, `senderMessagesPerMinute` and
`senderMessageBurst`: `host:Listener`, `gcp:NatsHub` under `listener`, `gcp:ClusteredNatsHub`
under `listener` or `tailnet.listener`, `gcp:Dispatch` and `aws:WebhookListener`. They limit how many messages
one agent session sends through the listener, on `/v1/messages/send` and `/v1/messages/publish`
together. The component renders `ENVOY_SENDER_MESSAGES_PER_MINUTE` and
`ENVOY_SENDER_MESSAGE_BURST` only when its input is set. An unset rate sets no limit, and an unset
burst equals the rate.

The component refuses these before it registers anything, each with an error that names the
input's path, as `tailnet.listener.senderMessageBurst is given without
tailnet.listener.senderMessagesPerMinute, and the listener refuses a burst with no rate when it
boots`:

- a `senderMessagesPerMinute` outside 1 to 60000. The listener reads 0 as no limit, but a
  component refuses it, because an unset rate is how an operator sets no limit.
- a `senderMessageBurst` below 1.
- a `senderMessageBurst` with no `senderMessagesPerMinute`, which the listener refuses when it
  starts.

The listener keeps one count for each sending session. The count starts at the burst and gains
one message every 60 seconds divided by the rate, up to the burst. The counts are the listener
process's own. So each listener keeps its own counts, each of `gcp:Dispatch`'s `listenerReplicas`
pods included, and a restart fills each count again.

The sender is the session that a secrets-broker token proves, else the request's
`source_session`. The listener does not count a message with another `source`, such as
`dispatch` or `envoy`. It does not count a message with no sender either, which is how the Legion
daemon sends its notices.

A secrets-broker token names the session that the listener counts. A caller that presents one
and names another session in the body gets `403`. A caller that the listener admits on a bearer, or
with no credential where `/v1` is open, names the sender itself in `source_session`. Such a caller
can send under another session's id and spend that session's count, which then takes up to
`burst × 60 ÷ rate` seconds to fill again. That caller can already send messages as that session.

A token does not make a message with another `source` count. The agents' own Envoy tools send
the source `agent` and give the agent no argument for it, so the limit counts each of their
messages that has a sender. A caller that writes its own request can give another source, so the
limit is not a security boundary.

A message that finds its sender's count at 0 is answered HTTP `429`. The listener does not store
it, keep it for a later holder of a role or report a wake for it. `Retry-After` gives the whole
seconds, rounded up and at least 1, until the count holds one message again. The JSON body holds
`reason: "sender_rate_limited"`, `retry_after_seconds`, `messages_per_minute`, `burst`, and an
`error` that is this sentence with the values filled in:

```text
Your sending is rate limited. This message was not sent. This listener lets one session send <rate> messages a minute and <burst> at once. You can send it again after <seconds> seconds.
```

Where a value in the sentence is 1, its noun is singular: `1 message a minute`, `after 1 second`.
The request's log line has the outcome `sender_rate_limited` and the field `sender`.
The clients show the refusal's sentence.
The [role publisher retry rules](../../docs/architecture.md#role-publisher-retries) describe how the general client, Legion's stall teller and phase reminder handle refusals and retry waits.

A counted message costs one when the listener stores it, may have stored it (any answer after an
earlier forward of the same role send, or a `503` after the listener sent the message to the
stream and no acknowledgement came: the write's did not arrive in time, or the connection's loss
took it and no resend answered) or reports a wake for it. When the connection's loss takes a
publish's acknowledgement, the bus sends the publish again under the same `Nats-Msg-Id` once the
connection is back, within the request's budget, so the stream keeps one copy. A write under an
expected sequence and a write with no `Nats-Msg-Id` are sent once and answer the loss. Under a
held lock, or on the session consumers' client, whose callers all hold one, the caller sends the
publish again itself once the connection is back; a send there that went to a connection the
client had already replaced sent nothing, and is made at once on the current connection when it is
up, or answers the loss, unsent, when it is down. `/v1/messages/send` and `/v1/messages/publish`
answer that `503` with `code: "maybe_stored"` and `Retry-After: 1`. A retry under the same
event-naming key answers the stored copy with `duplicate: true` and costs nothing if the first send
landed, or one for a role send that the listener forwards to a live holder again. If another live session holds the role by then, the retry stores a copy for that session too, without `duplicate`, and costs one. If the first send stored nothing, the retry stores the first copy and costs one. A role
send's `504` costs one whether or not a forward went out, also when the window ended before the
first forward. A refusal before any store or wake report, such as a `400`, `403`, `413` or
a `503` before the listener sent anything (one while it waits for NATS to reconnect), costs
nothing. A repeat the listener recognises costs nothing too: the stream's `duplicate` answer to
a send or a topic publish, a repeat of a role message kept for the role's next holder, and a repeat of a role forward the route
made in the last 10 minutes. So does an echo, a role message from the session that holds the role.
A `duplicate` that answers the listener's own second send, the bus's resend after the connection's
loss took the first send's answer or a publish made again after an unanswered send was refused as
still in process, costs one, since the first may have stored the message. A role send's
echo, repeat or `403` costs nothing only while the send has made no forward, since an earlier
forward may have stored the message. A repeat that finds the count at 0 is refused as a new
message is. The listener's own two settings are on the documentation site's
[Envoy page](https://cybermonklabs.github.io/legion/dispatch/envoy/#the-sender-limit).
