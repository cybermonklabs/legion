## envoy session send

Send a direct message to one session.

```
envoy session send SESSION [flags]
```

### Options

```
      --fields string            Select comma-separated field names or JSON Pointers
  -h, --help                     help for send
      --idempotency-key string   Key to use for this message; defaults to a generated UUID
      --json                     Print JSON
      --message string           Message text, available outside an agent session
      --message-file string      Read message from PATH, or from stdin with -
```

### SEE ALSO

* [envoy session](envoy_session.md)	 - Find sessions and send direct messages

