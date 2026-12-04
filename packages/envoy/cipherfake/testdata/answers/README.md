# The real broker's answers, by member shape

Each file here is the real secrets broker's answer to the request of one `contract` row of
`../answer-inventory.tsv` (its `capture` column names the file): `{"status": <status>, "body": <body>}`.
`TestTheFakeAnswersAsTheBrokerDoes` (`../../conformance_test.go`) sends each row's request to the
real broker, `internal/cipher/ciphertest.NewRig` (the real `internal/cipher/api.Register` on
Postgres), and holds the answer to its file: the same status, the same refusal `code`, the same
members at every depth, each of the same JSON type, and the same value for `state`, `kind`, `event`
and `granted`. Because the fake writes the broker's own wire types (`internal/cipher/wire`,
`internal/cipher/oauthwire`), a member renamed in one of them would change the fake and the broker
together; these files are what fails then, naming the member.

## Writing them

From `packages/envoy`, against a Postgres server whose login may create databases:

```sh
BROKER_TEST_DATABASE_URL=postgres://<login>@<host>:<port>/<database>?sslmode=disable \
  go test -count=1 ./cipherfake -run '^TestTheFakeAnswersAsTheBrokerDoes$' -update-broker-answers
```

The flag rewrites every file from the real broker's answers instead of comparing them, and still
compares the fake with the broker. Every file here was written by that command. Its target is the
broker of the same tree, `internal/cipher/api` at the commit these files are committed with, and no
system outside the repository: write them again in the change that changes an answer of the broker.

## Normalization

Volatile values are written as one fixed value each (`normalizeAnswer` in `../../conformance_test.go`),
so a file written again changes only where a member's name, its JSON type or one of the values above
changed. Member names and JSON types are kept as the broker answered them.

- The broker's own origin, `http://127.x.y.z:<port>` of the test's server, is `http://broker.example`.
- A time (RFC 3339) is `2026-01-01T00:00:00Z`.
- A UUID (a grant, credential or sign-in id, inside a runtime id too) is all zeros.
- A SHA-256 in hex (a record id, a rules version, inside an `approve_url` too) is 64 zeros.
- A JWK thumbprint (43 base64url characters: `jkt`, `thumbprint`) is 43 `A`s.
- A token's `exp` is `1767225600`.

Every other value is the broker's: the people, hosts, secret names, reasons and session ids each
row seeds are fixed in the test.
