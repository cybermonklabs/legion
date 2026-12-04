# The real listener's answers, by member shape

Each file here is the Envoy listener's answer to the request of one `contract` row of
`../../../../listenerfake/testdata/answer-inventory.tsv` (its `capture` column names the file):
`{"status": <status>, "retry_after": <Retry-After, left out for none>, "body": <body>}`.
`TestTheFakeListenerAnswersAsTheListenerDoes` (`../../fake_listener_contract_test.go`) sends each
row's request to the listener's real `/v1` handler (`registerV1Routes` over the test's own NATS,
with every store open; the list copies held before their first read for the refilling rows; the
starting gate still closed for the send's `service starting`) and to the fake
(`packages/envoy/listenerfake`), and holds the real answer to its file: the same status, the same
`Retry-After`, the same refusal `code`, the same members at every depth, each of the same JSON type,
and the same value for `state`, `holder_state`, `reason` and `recipient_state`. Because the fake
writes `listenerwire`'s own types, a member renamed in one of them would change the fake and the
listener together; these files are what fails then, naming the member.

## Writing them

From `packages/envoy`:

```sh
go test -count=1 ./cmd/listener -run '^TestTheFakeListenerAnswersAsTheListenerDoes$' -update-fake-listener-answers
```

The flag rewrites every file from the listener's answers instead of comparing them, and still
compares the fake with the listener. A row that sends more than one request writes its file from
the first and holds the others to it. Every file here was written by that command. Its target is
the listener of the same tree, `cmd/listener` at the commit these files are committed with, on the
in-process NATS server `internal/testnats` runs, and no system outside the repository: write them
again in the change that changes an answer of the listener.

## Normalization

Volatile values are written as one fixed value each (`normalizeListenerAnswer` in
`../../fake_listener_contract_test.go`), so a file written again changes only where a member's name,
its JSON type or one of the values above changed. Member names and JSON types are kept as the
listener answered them.

- A time in epoch milliseconds (`last_seen`, `updated_at`, `issued_at`, `expires_at`, `kept_at`,
  and one a message names, as a lapsed holder's `error` does) is `1767225600000`.
- A claim's `claim_revision`, which counts the role bucket's writes, is `1` where it is not `0`.
- An RFC 3339 time (`started_at`, `recorded_at`, `replaced_at`) is `2026-01-01T00:00:00Z`.
- An id the listener mints, 32 hex digits (`event_id`, `source_event_id`, `trace_id`), is 32 zeros.

Every other value is the listener's: the session ids, titles, directories, hosts, roles, topics,
Legion agents and idempotency keys each row seeds are fixed in the test.
