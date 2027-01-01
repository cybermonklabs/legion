## envoy topic publish

Publish a message to an Envoy topic.

```
envoy topic publish TOPIC [flags]
```

### Options

```
      --expects-reply string     Whether the sender expects a reply
      --expires-at int           When the message expires, in milliseconds since 1970 (UTC)
      --fields string            Select comma-separated field names or JSON Pointers
  -h, --help                     help for publish
      --idempotency-key string   Key to use for this message; defaults to a generated UUID
      --in-reply-to string       ID of the message this one answers
      --json                     Print JSON
      --keep                     Control retention when supplied; omitted uses the listener default
      --message string           Message text, available outside an agent session
      --message-file string      Read message from PATH, or from stdin with -
      --payload-json string      Structured JSON payload data
      --supersedes string        ID of an earlier message this one replaces
      --urgency string           How urgent the message is
```

### SEE ALSO

* [envoy topic](envoy_topic.md)	 - Publish messages and manage topic subscriptions

