# Captures of the found 950/1011 control's own output (hook v3)

These four captures are the reader's fixtures, and the first two are also plan v119's checks in the
pod before any Job (the architect's steps 2 and 3, dispatch://INFRA-8446/comment/c659d996-b250-4b9f-89ad-26ffd69da67d).
Each is one native local run in INFRA-8446's issue pod on 2026-12-12, with
`control-950-1011-hold.patch` v3 where the tree is forced. None is a result of the control, and
none counts toward the twelve invocations of the builds Job.

Each ran from `packages/envoy` of its tree with the bound script's command, but without `-race`
and with the go caches of the pod (`GOCACHE=/legion/go/build GOMODCACHE=/legion/go/mod`):

```
timeout 2400 env CGO_ENABLED=1 GOGC=20 GOMAXPROCS=2 GOFLAGS=-p=1 GODEBUG=checkfinalizers=1 \
  go test -p=1 -count=1 -v -timeout 30m -run '^<test>$' ./cmd/listener/ > <capture>.log 2>&1
echo $? > <capture>.exit
```

| Capture | Tree | Test | Exit | Wall seconds, and what it shows |
| --- | --- | --- | --- | --- |
| `reverted-forced-capture` | M (`1e3411a725aa98b28411e009695bfb2ee2eee475`) with `8937-production.patch` reversed, then `control-950-1011-hold.patch` v3 | `TestMessageHandlersAnswerAMessageNATSCannotTakeWholeWith413` | 1 | 60; both subtests answer 503 after both holds, held_reads=1 each |
| `fixed-forced-capture` | M with `control-950-1011-hold.patch` v3 | `TestMessageHandlersAnswerAMessageNATSCannotTakeWholeWith413` | 0 | 188; both subtests answer 413, nothing held |
| `original-950-capture` | M | `TestMessageHandlersAnswerAMessageNATSCannotTakeWholeWith413` | 0 | 174 |
| `original-1011-capture` | M | `TestSendAnswersServiceUnavailableWhenTheBusRefusesThePublish` | 0 | 13 |

`GODEBUG=checkfinalizers=1` reaches the go command and the compiler too, so each log opens with
their `checkfinalizers:` lines and the `# <package>` line the go command prints before each
compiler's output; the test binary's own output follows.
