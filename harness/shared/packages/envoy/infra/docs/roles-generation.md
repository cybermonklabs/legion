# `envoy-infra roles generation`

[Envoy infrastructure](../README.md) · [Published release rehearsal](../README.md#the-released-command)

`envoy-infra roles generation` raises and reads a role's holder generation, which package `rolegeneration` keeps in one Cloud Storage object outside the NATS store.
A recovery raises it before the role service serves again, and a NATS store restored from a backup cannot roll it back.
No program reads this object yet, and the role service of `packages/envoy/cmd/role-service` needs no such step.

```sh
envoy-infra roles generation advance --object gs://<bucket>/<name> --recovery-id <id> [--create-at <n>]
envoy-infra roles generation show --object gs://<bucket>/<name>
```

Both commands require `--object`, the object's `gs://<bucket>/<name>`, with a bucket and an object name, which may hold more slashes.
`advance` also requires `--recovery-id`.
Neither flag has a default.

`advance` raises the generation by one for the recovery `--recovery-id` names, and prints the generation the object then holds, a decimal on one line.
That is the logical count, never the object's Cloud Storage generation.
It reads the object first: where the object's `recovery_id` is already `--recovery-id`, it changes nothing and prints the current generation, so a recovery that runs it again makes no second step.
Otherwise it writes the generation plus 1, `--recovery-id`, state `moving`, and `from` and `stamp` null.
With no object it exits 1 and says to give `--create-at <n>`: only `--create-at` creates.
It refuses an object already at 9007199254740991 (2^53-1) and writes nothing.

`--create-at <n>` makes `advance` only create.
Where no object exists, it writes generation `<n>`, `--recovery-id` and state `moving` with `ifGenerationMatch=0` and no read before it, and prints `<n>`.
Where an object exists, Cloud Storage answers that write with 412 and leaves the object as it is; `advance` then reads the object and prints its generation, whatever its `recovery_id`, and never turns the 412 into an advance.
So a repeated create never advances the generation.
`<n>` is a decimal from 1 to 9007199254740991; any other value is a usage error.

`show` prints the object as one JSON object on one line: the body's five fields at the top level, `from` and `stamp` null when unset, and `object_generation`, the object's Cloud Storage generation as a decimal string.
It is a string because a JSON reader that keeps numbers as doubles would round a Cloud Storage generation above 2^53.
`object_generation` is never written to the object.

```json
{"generation":2,"recovery_id":"<id>","state":"moving","from":null,"stamp":null,"object_generation":"1765000000000000"}
```

Both commands take Application Default Credentials, as the Cloud Storage client finds them, and print no part of them.
`STORAGE_EMULATOR_HOST`, which the client honours, points them at a fake instead.
Neither command opens a NATS connection or reaches the role service, so a recovery runs them with neither up.

A usage error prints the error and the usage, and echoes no word or value given; `--help` prints the usage and exits 0.
Exit `0` means the command printed its line.
Exit `1` means a refusal (no object for `advance` without `--create-at`, an object at the highest generation), an unreadable body, a failed request, a credential the client cannot use among them, or a failed print.
Exit `2` means a usage error: a word other than `generation`, a subcommand other than `advance` or `show`, a flag the subcommand does not take or a value it cannot parse, a word after the flags, a missing `--object` or `--recovery-id`, an `--object` that is not `gs://<bucket>/<name>`, or a `--create-at` outside 1 to 9007199254740991.

### The generation object

The object's body is compact JSON with exactly five keys, in this order:

| Key | Value |
| --- | --- |
| `generation` | The holder generation, an integer from 1 to 9007199254740991 (2^53-1), the largest integer a JSON reader that keeps numbers as doubles reads exactly. It only rises. |
| `recovery_id` | The recovery that wrote the generation, a non-empty string, which makes an advance idempotent. |
| `state` | `moving`, which an advance or a create writes, while the role service has not finished its move to the generation; `serving`, which the role service writes once it has. |
| `from` | The generation a move copied from: null until a move sets it, and 0 when the move had no source. |
| `stamp` | The stamp the role service wrote when its move ended, a string, or null until then. |

Every update is a compare-and-set on the object's Cloud Storage generation, which never repeats.
`advance` reads the body and that number, then writes with `ifGenerationMatch` set to the number, so its write lands only on the copy it was decided from.
A 412 means another writer changed the object since: `advance` reads it again and decides again, until a write lands, the object's `recovery_id` is `--recovery-id`, or the command is interrupted.
A create is a write with `ifGenerationMatch=0`.
Neither command writes a lower generation.
`advance` refuses, with exit 1 and before any upload, a write whose body would be over 64 KiB, such as one with a recovery id that long, so no write stores a body the commands then refuse to read; its error identifies a refused write and the encoded size, not an unreadable object.

Both commands read the body whole and refuse, with exit 1, a body that is not exactly this, and neither writes over it: anything but valid UTF-8 holding one JSON object with exactly the five keys, each once, then only white space; a `generation` that is not an integer literal of digits alone from 1 to 9007199254740991; a `from` that is neither null nor such a literal from 0 to 9007199254740991; an empty `recovery_id`; a `state` other than `moving` or `serving`; a `stamp` that is neither null nor a string; and a body over 64 KiB.
