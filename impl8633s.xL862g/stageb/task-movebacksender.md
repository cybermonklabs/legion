# The move-back sender check, to INFRA-7057 spec v120

Workspace: /legion/scratch/tmp/ws-mbs (jj workspace `mbs`), at the pushed stage-b head e0f6bc98.
Read /legion/scratch/tmp/impl8633s.xL862g/stageb/context.md whole first. Its rules bind you: the build lock, the comment rule, no time.Sleep, tests well inside 60 s, background wip pushes, and the report form.

## What changes

`listenerwire.CheckMoveBackSender` (packages/envoy/listenerwire/moveback_sender.go, test moveback_sender_test.go) refuses a request on `envoy.fanout.v1.moveback` that the operator entry of BROKER_NATS_SERVICES did not send. It reads the `Nats-Request-Info` that nats-server appends. Today it requires `acc` = CLIENTS, `user` = "service", a `name_tag` that starts with `operator/` and an empty `svc`.

INFRA-7057's spec v120 and Verification v119 are approved (the architect, Envoy 2026-12-24T15:44Z): account CLIENTS, a `name_tag` that starts with `operator/`, `user` equal to `name_tag`, and an empty `svc`. The other refusals stay: the raw-length check against a planted empty line, a key other than one `Nats-Request-Info`, and a value that does not decode. Read INFRA-7057's spec, `dispatch doc-read --issue INFRA-7057 --artifact spec`, for the clause and its words, and quote it in your report.

1. A test first: new vectors in the existing test, failing against today's code.
   - A request whose `user` equals its `name_tag` (`operator/...`) passes.
   - A request whose `user` is "service" with an `operator/` name tag is refused.
   - A request whose `user` and `name_tag` differ is refused.
2. One vector captured once from a live server, written into the test as a literal (the architect, Envoy 15:45Z; INFRA-9901 agreed). The test stays a plain listenerwire unit test: no build tag, no server. Capture it once, outside the test:
   - Use a throwaway Go program under $TMPDIR, not a committed file. It starts an in-process nats-server v2.15.4, the module's own version, with a real auth callout through internal/testnats (`StartWithCallout`, `CalloutAccountsConfig`, and the callout service that the existing callout tests use).
   - The callout admits a client into CLIENTS whose user JWT carries the name tag `operator/<something>` and whose user name it sets equal to that tag, the way the broker's callout does for the operator entry.
   - That client sends a request across an import into the receiving account, as the move-back endpoint's import carries it.
   - Capture the exact raw header block bytes the receiver gets, and their length. The block must hold only the status line and the server's one `Nats-Request-Info` line: send the request with no headers of its own.
   Write those bytes into the test as a Go string literal, with a row whose decoded header and raw length the check accepts. Keep the capture program's source and its output: the commit message carries the command and the output.
   If the in-process callout cannot set the user name equal to the name tag, say so with the code that sets it, and stop that half.
3. Change the check: `user` must equal `name_tag`. Update its doc comment to the new rule. Keep the doc comment true and short; no other comment.
4. Control `controls/moveback-sender-user-service.patch` keeps `user == "service"`. It must fail the captured-vector test and the new user-equals-name-tag row, each by its own command, with `--- FAIL` and no timeout.
5. A changelog fragment in packages/envoy/.changes/unreleased/.

INFRA-9901 takes moveback_sender.go and its test byte for byte, so both must be final when you report. Their content is the whole contract: the test file holds every vector as a literal.

## Writable paths

packages/envoy/listenerwire/moveback_sender.go, moveback_sender_test.go, internal/testnats only where a callout helper the capture needs is missing (name each addition; it stays out of the commit unless I say so), the control, and the fragment. No other committed file.

## Checks

The listenerwire unit tests by name, the control by its own command, `go vet ./listenerwire/`, and gofmt. The report gives each command with its outcome, the capture program's source path, its command and its output (the exact block bytes), every path changed and the pushed wip branch.
