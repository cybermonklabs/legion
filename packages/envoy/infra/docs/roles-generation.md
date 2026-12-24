# `envoy-infra roles generation`

[Envoy infrastructure](../README.md) · [Published release rehearsal](../README.md#the-released-command)

`envoy-infra roles generation` raises and reads a role's holder generation, which package `rolegeneration` keeps in one copy outside the NATS store, the generation authority.
A recovery raises it before the role service serves again, and a NATS store restored from a backup cannot roll it back.

```sh
envoy-infra roles generation advance --object <address> --recovery-id <id> [--create-at <n>]
envoy-infra roles generation show --object <address>
```

The address's scheme picks the store that holds the copy:

- `gs://<bucket>/<name>`, a Cloud Storage object, with a bucket and an object name, which may hold more slashes.
  Production keeps the authority there.
- `postgres://` or `postgresql://`, a Postgres database that holds the authority's tables.
  The one-machine setup and the AWS components keep the authority there.
  The address holds no password: a password file that its `passfile=<path>` names gives it, or, where the address names an Aurora or RDS host (`*.rds.amazonaws.com`) with a user, an RDS IAM token minted for each connection, which needs `sslmode=verify-full` and an `sslrootcert` file.

Both commands require `--object`, the authority's address.
`advance` also requires `--recovery-id`.
Neither flag has a default.

`advance` raises the generation by one for the recovery `--recovery-id` names, and prints the generation the authority then holds, a decimal on one line.
That is the logical count, never a token of the store.
It reads the copy first: where the copy's `recovery_id` is already `--recovery-id`, it changes nothing and prints the current generation, so a recovery that runs it again makes no second step.
Otherwise it writes the generation plus 1, `--recovery-id`, state `moving`, and `from` and `stamp` null.
With no copy it exits 1 and says to give `--create-at <n>`: only `--create-at` creates.
It refuses a copy already at 9007199254740991 (2^53-1) and writes nothing.

`--create-at <n>` makes `advance` only create.
On Postgres it first makes the authority's tables where they are missing, owned by the address's user, and grants the role `role_generation_writer`, which must exist, what the role service needs; where they exist it changes nothing.
Where no copy exists, it writes generation `<n>`, `--recovery-id` and state `moving` with a create that lands only where no copy exists, and no read before it, and prints `<n>`.
Where a copy exists, the store refuses that create and leaves the copy as it is; `advance` then reads the copy and prints its generation, whatever its `recovery_id`, and never turns the refusal into an advance.
So a repeated create never advances the generation.
`<n>` is a decimal from 1 to 9007199254740991; any other value is a usage error.

`show` prints the copy as one JSON object on one line: the body's five fields at the top level, `from` and `stamp` null when unset, and the store's token of the copy, which is never written to it.
For a Cloud Storage object the token is `object_generation`, the object's Cloud Storage generation as a decimal string; it is a string because a JSON reader that keeps numbers as doubles would round a Cloud Storage generation above 2^53.
For Postgres it is `token`, the version's UUID.

```json
{"generation":2,"recovery_id":"<id>","state":"moving","from":null,"stamp":null,"object_generation":"1765000000000000"}
{"generation":2,"recovery_id":"<id>","state":"moving","from":null,"stamp":null,"token":"6f1c0a52-8a2e-4c6b-9f0e-2b7d3c1a9e44"}
```

On Cloud Storage both commands take Application Default Credentials, as the Cloud Storage client finds them, and print no part of them.
`STORAGE_EMULATOR_HOST`, which the client honours, points them at a fake instead.
Neither command opens a NATS connection or reaches the role service, so a recovery runs them with neither up.

A usage error prints the error and the usage, and echoes no word or value given; `--help` prints the usage and exits 0.
Exit `0` means the command printed its line.
Exit `1` means a refusal (no copy for `advance` without `--create-at`, a copy at the highest generation), an unreadable body, a failed request, a credential the client cannot use among them, or a failed print.
Exit `2` means a usage error: a word other than `generation`, a subcommand other than `advance` or `show`, a flag the subcommand does not take or a value it cannot parse, a word after the flags, a missing `--object` or `--recovery-id`, an `--object` that is neither `gs://<bucket>/<name>` nor a `postgres://` address with no password, or a `--create-at` outside 1 to 9007199254740991.

### The stores

Each version of the copy has a token and a creation time, both set by the store.
No two versions get one token: not when a write repeats earlier bytes, and not when the copy is deleted and created again.
Every update is a compare-and-set on the token it read, so a write lands only on the copy it was decided from.
`advance` reads the body and its token, then writes on condition that the token is still current.
A refused condition means another writer changed the copy since: `advance` reads it again and decides again, until a write lands, the copy's `recovery_id` is `--recovery-id`, or the command is interrupted.
Neither command writes a lower generation.

On Cloud Storage the token is the object's generation, which never repeats, and the creation time is that generation's `timeCreated`.
A replace is a write with `ifGenerationMatch` set to the generation read; a create is a write with `ifGenerationMatch=0`; a 412 is the refused condition.

On Postgres the authority is two tables in the database's current schema.
`role_generation_versions` keeps every version, append-only: the server draws each version's token with `gen_random_uuid()` and its creation time with `clock_timestamp()`, and a trigger refuses every update, delete and truncate of a version.
`role_generation_current` holds one row, the token of the current version.
A replace is one statement whose `UPDATE` of that row lands only `WHERE token = <the token read>` and inserts the new version with it; a create is an `INSERT ... ON CONFLICT DO NOTHING` of that row with its first version.
Each read and each write runs in a `READ COMMITTED` transaction of its own; a write that changed no row, a unique conflict or a serialization failure is the refused condition, and a connection lost after the request is an unclear write, which an `advance` run again with the same `--recovery-id` settles.
The tables' owner is the user that ran `--create-at`, the provisioning job's; the role `role_generation_writer` may read both tables, insert a version and move the pointer, and nothing more, and the role service's database user holds that role alone.

### The body

The copy's body is compact JSON with exactly five keys, in this order:

| Key | Value |
| --- | --- |
| `generation` | The holder generation, an integer from 1 to 9007199254740991 (2^53-1), the largest integer a JSON reader that keeps numbers as doubles reads exactly. It only rises. |
| `recovery_id` | The recovery that wrote the generation, a non-empty string, which makes an advance idempotent. |
| `state` | `moving`, which an advance or a create writes, while the role service has not finished its move to the generation; `serving`, which the role service writes once it has. |
| `from` | The generation a move copied from: null until a move sets it, and 0 when the move had no source. |
| `stamp` | The stamp the role service wrote when its move ended, a string, or null until then. |

`advance` refuses, with exit 1 and before any write, a body that would be over 64 KiB, such as one with a recovery id that long, so no write stores a body the commands then refuse to read; its error identifies a refused write and the encoded size, not an unreadable copy.

Both commands read the body whole and refuse, with exit 1, a body that is not exactly this, and neither writes over it: anything but valid UTF-8 holding one JSON object with exactly the five keys, each once, then only white space; a `generation` that is not an integer literal of digits alone from 1 to 9007199254740991; a `from` that is neither null nor such a literal from 0 to 9007199254740991; an empty `recovery_id`; a `state` other than `moving` or `serving`; a `stamp` that is neither null nor a string; and a body over 64 KiB.
