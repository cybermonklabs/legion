## envoy session send

Send a direct message to one session.

```
envoy session send SESSION [flags]
```

### Options

```
      --expects-reply string     Whether the sender expects a reply
      --expires-at int           When the message expires, in milliseconds since 1970 (UTC)
      --fields string            Select comma-separated field names or JSON Pointers
  -h, --help                     help for send
      --idempotency-key string   Key to use for this message; defaults to a generated UUID
      --in-reply-to string       ID of the message this one answers
      --json                     Print JSON
      --message string           Message text, available outside an agent session
      --message-file string      Read message from PATH, or from stdin with -
      --supersedes string        ID of an earlier message this one replaces
      --urgency string           How urgent the message is
```

### SEE ALSO

* [envoy session](envoy_session.md)	 - Find sessions and send direct messages

