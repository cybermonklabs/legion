## envoy session list

List live Envoy sessions.

```
envoy session list [flags]
```

### Options

```
      --all              Read every matching session in one answer with no limit and return items and total
      --dir string       Select sessions whose working directory contains this text
      --fields string    Select comma-separated field names or JSON Pointers
  -h, --help             help for list
      --json             Print JSON
      --limit int        Sessions in the one bounded answer, from 1 to 1000 (default 100)
      --local            Select sessions on this machine: ENVOY_MACHINE_ID, else HOSTNAME, else the host name
      --machine string   Select sessions on this machine ID; otherwise list every machine
      --subagents        Include subagent sessions
      --title string     Select sessions whose title contains this text
      --untitled         Accepted for the shape of session broadcast; untitled sessions are listed with it and without it
```

### SEE ALSO

* [envoy session](envoy_session.md)	 - Find sessions and send direct messages

