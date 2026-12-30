# Pi whole-old-container lease proof

This is the separate, real-container proof for the old-pod decision on INFRA-8612.
The existing `pi-old-host-fence` local case remains an additional check; it is not this proof.

The recorded local pass on product `a284c746` (`ev-c-a284c746-sql-plain/tester-old-host`) does not prove that `OMP_SESSION_EXCLUSIVE=1` ended the old host, nor that the old host sends no late `done`. Its gate returned promises that nothing handled once a save was refused. `old-host-ended-stderr.log` shows two `[Unhandled Rejection] SessionLeaseLostError` blocks before the stop line. That fatal path also exits 1, and it runs the plugin's shutdown, which closes the relay. The local case needs a new run with the repaired gate before it counts for either claim.

No build, type check, Docker command, host run, workflow run, commit, or push was performed while preparing these files.
The parent must qualify and run them.
The product and driver revisions are command arguments, not defaults.
Use the parent's authorized full product SHA, not any revision named during preparation.

## What runs

The existing GitHub scratch route builds the product's actual NATS, listener, Dispatch, development issuer, and daemon fixture programs. It includes `calloutd`. It uses the existing `host-records-stack.sh`, `host-records-pi-install.sh`, packed plugin, `.omp-pin`, and the archive digest in `worker.Dockerfile`. The stack receives its mandatory locked Claude package metadata through the existing `claudeInstall()` helper, but installs or starts no Claude host for this Pi-only run. The driver adds no second remote execution service and uses no kind cluster.

The driver's `host-records*` files replace the product's whole set, as `sched.sh` does. Every other helper that they read, such as `rig.sh`, `held-port.py`, `dispatch-identity.sh` and `pack-plugin.sh`, is the product's own. The workflow fails if the fixture commit changes any other path.

A pinned Ubuntu host image contains the pinned Oh My Pi release, the packed Pi plugin, Bun, and the bundled stage. It does not inherit the PostgreSQL image or any `VOLUME`. The stage compares the release portion of the full pin with `omp --version`, which omits the build suffix. It preserves the full pin in `ready.json`; the installer's archive digest check identifies the exact build. The stage's model is the existing scripted Messages fixture; it substitutes only model answers, never a session save or lease.

The controller creates an internal Docker bridge. It joins the dedicated test PostgreSQL container under `test-pg`. NATS, the listener and Dispatch listen on loopback, and their forwarders listen only on that bridge's gateway address, never on `0.0.0.0`. The two actual host containers have different hostnames, writable layers, PID namespaces, and mount namespaces. Each has one CPU, 2 GiB RAM, a 256-process limit, no added capabilities, and no host PID namespace or bind mounts. The controller rejects every Docker mount, including an inherited anonymous volume. The Docker network cannot route outside the isolated fixture network.

Both hosts receive the same ordinary fixture credentials and services. Only PostgreSQL stores their shared durable journal. The new host receives its stage selector, session ID, dedicated SQL DSN, ordinary fixture endpoints and credentials, and the pinned harness version. It receives no message marker, journal path, old home, runtime directory, process state, extension gate, or old evidence. It resumes by session ID and derives the journal from SQL. Each host writes a fresh `config.yml` with `session.storage: sql` and `session.sql.dsnFile: /run/pi/sql-dsn`. The controller and stage reject ambient `OMP_SESSION_SQL_DSN_FILE` and `OMP_SESSION_SQL_DSN`; neither uses the agent's session database.

Evidence leaves each host only through `docker cp` from its own `/evidence`. These readouts are never copied into the replacement. There is no shared evidence mount. The one release signal is copied into the old container only, after the replacement has settled the message. All held saves wait on one promise for that signal, so they reach the store in the order in which Oh My Pi made them. The gate returns each save's own promise to Oh My Pi and marks its rejection as handled, as the store's own `_queueAppend` does, so a refused save cannot end the host by itself.

## Required schedule and selectors

`candidate` and `reclaims-control` are separate invocations with fresh databases and evidence directories. Neither selector resets a journal to turn failure into success.

1. Run the old host with `OMP_SESSION_EXCLUSIVE=1` and wait for its registration at the listener. Send a warm message. Require the old container's own NATS capture to hold `done` on that message's reply subject. Without that, a later count of no `done` would prove nothing. Then arm the `beforeAppend` gate through a Pi extension.
2. Publish a unique real relay message. Require its durable hand-over note, the actual unsaved card, and an assistant entry waiting behind that card. Check the scripted model actually received the marker and the relay has no durable answer yet.
3. `docker pause` the whole old container. Preserve its Docker state and held lines. Wait for the actual SQL lease heartbeat to expire without updating that lease.
4. Start a fresh replacement container and wait for its own registration. Require its actual SQL lease to have another holder, a later acquisition time and the replacement container's host name, and its session journal path to match the old journal. The PID is not compared: each container has its own PID namespace, so both hosts can have the same one. Wait up to 180 seconds for its `done`, then up to 180 seconds for its answer and a journal that stays the same for 15 seconds. Require one message card with R10's repeat warning, one completion naming that card, and none of the old held entry IDs in SQL.
5. Copy the release signal only to the paused old container. Read the SQL journal again and require it to equal the settled one. Then `docker unpause` the old container.
6. Wait until the old Oh My Pi exits, or until a held entry is in SQL. In both selectors, require the old host's stderr to hold no `[Unhandled Rejection]` before any check of its exit or its answers. Then require SQL to hold no held entry ID, including those of entries queued after the thaw, and exactly one card.
7. Require the first held save to be refused with `SessionLeaseLostError` that names this session and journal, no `saved` row, exit code 1 and one open-elsewhere line that names the replacement container's host. Require the SQL journal to be byte-for-byte the one read just before the unpause. This also covers a write of the old host that never reached the gate.
8. Check the old host's confirmations in two independent places. Its own NATS capture must show no new `done` on any reply subject. The relay must show no `done` for any copy of the held message that came before the replacement started. `received`, `progress`, a refusal and `nak` are allowed in both.
9. Require the replacement to run on and keep its lease. Replay the actual delivery, and check again for one card, one completion and no held entry ID.

For `reclaims-control`, the same schedule runs through step 4. The controller then pauses the replacement and returns the existing lease row to the old holder, with its original PID and acquisition time and a current heartbeat, as the local negative control does. It does not manufacture a save, replace the journal, or insert a fake success.

The control does not expect a `saved` row. The replacement has already appended to the journal, so the store refuses the old host's first append with `SessionWriteConflictError`, because the size that it states is out of date. Oh My Pi then reads the journal again, keeps the replacement's entries, and writes the whole transcript, with the held entries in it. That write does not pass the gate. The oracle therefore looks for the held entry IDs in SQL, whichever way they got there.

The workflow accepts the control only if all of these are true:

- the controller exits 1, with one error, from the proof phase;
- the error's message is exactly `An unsaved line of the old container entered SQL after its replacement took the session`;
- `old-thawed-observation.json` lists at least one such entry;
- the first save ended, and not with `SessionLeaseLostError`.

The controller reports a leaked entry before it checks anything else about the journal, and does not read the lease row first. The old host can delete that row when it shuts down, and a missing row must not hide the leak.

A refused save alone, a missed boundary, a timeout, a setup failure or a cleanup failure does not qualify the control.

## Parent integration and qualification

Run the generic driver assembly first. Apply only this overlay afterwards:

```sh
T=/legion/scratch/tmp/tester
L="$T/later"
python3 "$L/pi-old-pod-wire.py" "$QUALIFIED_TREE/scripts/e2e/lib"
```

The overlay copies these owned sources and this document.
It checks helper interfaces but does not edit the existing old-host case, matrices, relay driver, product code, or other helpers.
The parent must include the new `.sh`, `.Dockerfile`, `.py`, and document in its immutable driver tree; the existing TypeScript wildcard alone is insufficient.
The existing strict `remote-qualify.sh` includes these two standalone TypeScript entrypoints:

- `scripts/e2e/lib/host-records-pi-old-pod-stage.ts`
- `scripts/e2e/lib/host-records-pi-old-pod-controller.ts`

Set `TESTER_RUNNER_QUALIFIER` to that existing strict script, including its exit-zero TypeScript requirement and incompatible-assignment negative control.
The launcher reads its exact bytes before creating preparation output and embeds those bytes in the generated workflow.
It records the qualifier SHA-256, the actual launcher SHA-256, every immutable driver overlay source SHA-256, and the source-hash recipe in `preparation.json`.
The source hashes use exact blob bytes, not decoded or newline-normalized text.
No local qualifier path is embedded in the workflow or receipt.

The parent still performs shell/Python qualification without executing the launcher.
Include `pi-old-pod-fence.sh` in shell syntax validation and compile `pi-old-pod-wire.py` plus the embedded launcher Python.
Review and parse the generated workflow from a preparation with `PUSH` unset.
The remote strict qualifier bundles the relay and type-checks both standalone entrypoints.
The image-context step then bundles the standalone stage.
The parent must exercise that bundled stage in the remote container; its generated extension passes filesystem functions explicitly so bundler import renaming cannot change the gate.

The smallest functional case is this two-container/one-database schedule. A local process freeze cannot demonstrate the disk and namespace boundary. All functional execution belongs on the GitHub scratch machine, not the shared 16 GiB issue pod.

## Parent launch commands

After the parent has qualified an immutable driver commit containing all owned sources, set both required configuration inputs:

- `TESTER_RAW_RECIPIENT`: one standard public age X25519 recipient matching `age1[qpzry9x8gf2tvdw0s3jn54khce6mua7l]{58}`.
  Never supply a private identity.
  The recipient is public configuration and is embedded in the scratch workflow and preparation receipt.
  Its private identity remains outside GitHub and is needed only for the parent's later decryption and review.

- `TESTER_RUNNER_QUALIFIER`: the path to the parent's existing strict `remote-qualify.sh`.
  This script must retain its exact selector, bundle, exit-zero type-check, type-counterexample, and clean-tree checks.
  It selects `handled/after-answer` for validation only and starts no host.

Both inputs are required even with `PUSH` unset.
The launcher rejects a missing or malformed recipient and an unreadable or empty qualifier before creating its output directory or scratch commit objects.

```sh
# Both values must be complete 40-character immutable SHAs.
# PRODUCT_SHA is the currently authorized final product/proof build, not an old base.
# QUALIFIED_DRIVER_SHA is the parent's driver after integrating and qualifying these files.
# OMP_AGENT_ID must identify the parent tester session for commit trailers.
export TESTER_RAW_RECIPIENT="$PUBLIC_AGE_RECIPIENT"
export TESTER_RUNNER_QUALIFIER="$L/remote-qualify.sh"
PUSH=1 bash "$L/pi-old-pod-fence.sh" "$WORKSPACE" "$PRODUCT_SHA" "$QUALIFIED_DRIVER_SHA" candidate "$T/pi-old-pod-candidate"
PUSH=1 bash "$L/pi-old-pod-fence.sh" "$WORKSPACE" "$PRODUCT_SHA" "$QUALIFIED_DRIVER_SHA" reclaims-control "$T/pi-old-pod-control"
```

Only the parent may run these commands.
Without `PUSH=1`, the launcher prepares private-index scratch commit objects and `preparation.json` but pushes nothing and creates no success manifest.
The scratch branch includes selector, product SHA, driver SHA, and a random suffix.
The launcher never force-pushes.
`manifest.json` is written only after `git push` exits successfully.
A push rejection leaves no successful manifest; prepare a new invocation instead of overwriting a remote branch.

The generated workflow preserves this order:

1. Check out the exact fixture; verify branch, fixture, and changed-path bindings; record the source tree, overlay entries, binding, and preparation receipt under `$RUNNER_TEMP/pi-old-pod`.
   Reconstruct the embedded qualifier as `$RUNNER_TEMP/pi-old-pod-qualifier.sh` and verify its SHA-256.
2. Set up Bun and install the existing runner prerequisites plus pinned Ubuntu package `age=1.1.1-1ubuntu0.24.04.3`.
   Use age itself to validate the public recipient by encrypting empty input, and record the installed package and executable hash.
3. Run `bun install --frozen-lockfile --ignore-scripts`, then the existing contract generator.
4. Verify the qualifier SHA-256 again, then run its exact embedded bytes with step-local `HOST_KIND=pi`, `CASES=handled/after-answer`, `EXTRA=''`, and `BASE=''`.
   This validates selection without starting a host.
   The same qualifier requires a zero-exit strict TypeScript check that includes the standalone stage and controller, and requires its deliberate incompatible assignment to fail with `TS2322`.
5. Only after qualification succeeds, set up Go and build the exact fixture programs.
   Prepare the pinned Pi install and packed-plugin image context, then build one host image through the existing pinned `docker/build-push-action`.
   Preserve the existing read-only BuildKit cache and use the same immutable image ID for both hosts.
6. Run the selected actual-container schedule and its unchanged candidate or `reclaims-control` assertions.
   Keep controller stdout, stderr, and assertion payloads out of public workflow logs.
7. With `if: always()`, capture remaining host evidence before the existing emergency cleanup.
8. With `if: always()`, stream the raw directory through tar directly to pinned age and finalize the safe transport receipt.
9. With `if: always()`, upload only the explicit ciphertext, transport, and prehost qualification paths below.
   The final required job accepts only `needs.proof.result == success`.

The two hosts run serially through the required boundary, with only the frozen old host retained during replacement.
Docker construction and every Go/Bun build happen only on the GitHub runner.
The workflow uses a 45-minute safety timeout; the schedule itself has a 20-minute bound.
These are safety bounds, not measured performance claims.
No speed baseline, queue-to-merge baseline, or measured speed result is available from this preparation; the parent records those from the actual run and retains every existing required check.

## Receipts and failure capture

The controller writes `run/main.json` before deleting either host and rewrites it after cleanup.
It captures Docker inspections and per-host evidence first, even on failure.
The workflow also captures remaining containers before emergency cleanup.
A missing controller summary becomes an explicit workflow failure summary, never a pass.

`$RUNNER_TEMP/pi-old-pod` is sensitive raw evidence: it includes rig credentials, host configuration, controller logs, and the full source-binding and preparation receipts.
It is never an artifact-upload path.
The archive pipeline uses `set -euo pipefail` and streams `tar --exclude='pi-old-pod/run/stack/bin' -czf - -C "$RUNNER_TEMP" pi-old-pod` directly to `age --encrypt --recipient "$TESTER_RAW_RECIPIENT"`.
No plaintext tar file is retained.
Tar and age stderr remain in runner-local files outside the upload staging directory and are not printed.

The distinct staging directory is `$RUNNER_TEMP/pi-old-pod-upload`.
Its public `transport.json` contains only `schema`, the exact `fixture`, `workflow`, `product`, `driver`, and `selector`, plus `rawEncrypted`, `tarExit`, `ageExit`, `ciphertextSHA256`, and `ciphertextBytes`.
It copies no controller summary, error string, host configuration, credential, or other raw value.
`rawEncrypted` describes transport only, not proof acceptance.
The SHA-256 and byte count describe the finalized ciphertext only.

The pipeline first writes `raw-evidence.tar.gz.age.partial`.
Only tar exit 0, age exit 0, and a nonempty regular ciphertext permit promotion to `raw-evidence.tar.gz.age`.
Any packing or encryption failure deletes the partial file, leaves `rawEncrypted: false` with null ciphertext hash and bytes, and fails the job.
The upload action never names the partial file.
Even if finalization fails before deletion, the partial file cannot be uploaded.
An earlier qualification, proof, capture, or encryption failure remains a failed proof job and therefore a failed required job.
No encrypted archive or transport flag can turn it into a pass.

The upload allowlist is exact; it has no directory glob:

- `$RUNNER_TEMP/pi-old-pod-upload/transport.json`
- `$RUNNER_TEMP/pi-old-pod-upload/raw-evidence.tar.gz.age`
- `$RUNNER_TEMP/pi-old-pod-qualifier.sh`
- `$RUNNER_TEMP/resume-driver-qualification/qualification.json`
- `$RUNNER_TEMP/resume-driver-qualification/matrix.txt`
- `$RUNNER_TEMP/resume-driver-qualification/selections.log`
- `$RUNNER_TEMP/resume-driver-qualification/bundle.log`
- `$RUNNER_TEMP/resume-driver-qualification/types.log`
- `$RUNNER_TEMP/resume-driver-qualification/type-control.log`

The qualifier script, type counterexample output, and other listed qualification outputs are nonsecret prehost evidence and remain readable without decryption.
On a packing or encryption failure, only the safe transport JSON and any existing allowlisted prehost qualification files are uploadable.
The artifact keeps the existing seven-day retention.
The parent must decrypt the raw archive and review its receipts before making a runtime or acceptance claim.

Required receipts include:

- source/product/driver/fixture/workflow binding and exact program hashes;
- pinned OMP archive/plugin receipts, stage and Bun hashes, immutable image inspection;
- internal network inspection; created/paused/final Docker inspections with empty mounts;
- both fresh-host `ready.json` records, namespace identities, real RPC state and argv, the actual child's `/proc/<pid>/environ` session settings showing `OMP_SESSION_EXCLUSIVE=1`, and its fixture-only SQL configuration;
- the old held lines, model request, durable hand-over note and pre-pause SQL journal;
- replacement lease and once-only/R10 observation, plus absence of every old held entry ID, including late entries;
- `actual-no-old-save.json`, `old-thawed-observation.json`, complete post-exit held-line evidence and old exit;
- `old-replies.json`, the per-subject `received`/`nak`/`done` counts of the old container's own capture, and `held-delivery-answers.json`, the relay's record of the answers to the held message;
- `before-unpause-journal.jsonl`, `old-thawed-journal.jsonl` and `journal-unchanged.json`, the replay SQL snapshot, replacement liveness, cleanup outcomes;
- control lease-return receipt and the held entries that its old host put in SQL.

Unobserved here: launcher preparation with the new inputs, strict TypeScript and shell/Python qualification, generated workflow parsing, pinned age package availability, recipient validation by age, archive encryption and decryption, the pinned image build, the new host's SQL-config startup, bridge connectivity, both real container runs, the negative control, and final-C runtime behavior.
No acceptance or passing-check claim is made by these sources alone.
