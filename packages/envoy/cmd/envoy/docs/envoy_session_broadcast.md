## envoy session broadcast

Send a direct message to each session in a filtered snapshot.

```
envoy session broadcast [flags]
```

### Options

```
      --all-machines           Select sessions on every machine
      --dir string             Select sessions whose working directory contains this text
      --dry-run                Read and show the listener snapshot without sending
      --fields string          Select comma-separated field names or JSON Pointers
  -h, --help                   help for broadcast
      --invocation-id string   UUID from which recipient keys are derived; defaults to a generated UUID
      --json                   Print JSON
      --local                  Select sessions on this machine, the default: ENVOY_MACHINE_ID, else HOSTNAME, else the host name
      --machine string         Select sessions on this machine ID; otherwise this machine
      --message string         Message text, available outside an agent session
      --message-file string    Read message from PATH, or from stdin with -
      --title string           Select sessions whose title contains this text
      --untitled               Include untitled sessions
```

### SEE ALSO

* [envoy session](envoy_session.md)	 - Find sessions and send direct messages

