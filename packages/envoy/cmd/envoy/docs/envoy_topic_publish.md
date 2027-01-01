## envoy topic publish

Publish a message to an Envoy topic.

```
envoy topic publish TOPIC [flags]
```

### Options

```
      --fields string            Select comma-separated field names or JSON Pointers
  -h, --help                     help for publish
      --idempotency-key string   Key to use for this message; defaults to a generated UUID
      --json                     Print JSON
      --keep                     Control retention when supplied; omitted uses the listener default
      --message string           Message text, available outside an agent session
      --message-file string      Read message from PATH, or from stdin with -
      --payload-json string      Structured JSON payload data
```

### SEE ALSO

* [envoy topic](envoy_topic.md)	 - Publish messages and manage topic subscriptions

