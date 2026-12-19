# Reconnect reader fixtures

## Captured session and connection fixtures

The four JSON fixtures below are minimal, sanitized captures from the completed `heartbeat-stopped-idle` base run `20261212T234933Z`.
The base run failed at `delivery`, as required by the stopped-heartbeat negative control; these captures are not evidence of successful recovery.

The production-code base was `2a5eadb3a7f3ad2ebe366222dd3cd577d55c2e9b`, and the driver revision was `ac7e085bac0a324bf251c5993e551dd3d90c2fd6`.
The listener was `legion-envoy-v36.11.0` at `7bcce70e8c1946a079667a6686fcf328aceffeb7`, with the rig's production session age of two hours.
The captured session's plugin build was `@sjawhar/pi-envoy@16.12.1`.
The base run used the stopped-heartbeat fault seam and the head rig shim, as recorded by the run.

Neutral capture command, with the caller supplying the evidence directory and the rig's required environment:

```sh
SESSION_RECONNECT_EVIDENCE_DIR="<evidence-directory>" bash scripts/e2e/session-reconnect.sh --end heartbeat-stopped --state idle --base-commit 2a5eadb3a7f3ad2ebe366222dd3cd577d55c2e9b
```

| Fixture | Raw capture | Retained decoded fields |
| --- | --- | --- |
| `sessions-live.json` | `sessions-1.json`, `GET /v1/sessions?include=unresponsive` | `session_id`, `state`, `last_seen`, `roles`, `topics` |
| `sessions-unresponsive.json` | `sessions-5.json`, the same endpoint after the session became unresponsive | The same fields, including the unchanged `last_seen` and retained role and topics |
| `sessions-absent.json` | `sessions-24.json`, the final read after the clean stop | The real empty list `[]` |
| `connz.json` | `connz-1.json`, `GET /connz?auth=true&limit=1024` | `connections` with `cid`, `name`, `start` for the harness and target session |

Session and role identifiers are replaced consistently, including their occurrences in topics and the connection name.
`last_seen` remains an integer in Unix milliseconds.
Connection CIDs, start timestamps and the plugin build suffix are unchanged.
Undecoded fields and other connections are omitted, including machine, hostname, path, account and server metadata.
The existing reader tests keep their nonempty-list missing-session and connection-name-prefix controls by querying these captures for other identifiers, without inserting invented rows into the captured fixtures.
Raw captures remain in private run evidence.

## Captured wait transcript

`transcript-wait.jsonl` is a minimal, sanitized capture from the completed `heartbeat-stopped-wait` base run `20261213T002828Z`.
It used the production-code base, driver revision and pinned listener recorded above.
Like the idle base run, it failed at `delivery` as required by the stopped-heartbeat negative control; it is not recovery-pass evidence.

```sh
SESSION_RECONNECT_EVIDENCE_DIR="<evidence-directory>" bash scripts/e2e/session-reconnect.sh --end heartbeat-stopped --state wait --base-commit 2a5eadb3a7f3ad2ebe366222dd3cd577d55c2e9b
```

The reduction retains the background bash call and result, all wait calls and results from the first open wait through its message interruption, and the first two required numbered-message cards.
Earlier waits returned without a message before the final wait was interrupted; none was closed by fixture construction.
Retained fields are record type and timestamp, message role and tool name, tool-call IDs, text content, the wait result's `interrupted` flag, and the cards' custom type and `event_id`.
Session headers, unrelated records, tool arguments, runtime/model metadata and other undecoded fields are omitted.
Tool and event IDs and message markers are replaced consistently; each card's rendered ID agrees with its metadata ID.
Timestamps and file order are unchanged, including the interrupted result appearing before the first card in the file while its timestamp is one millisecond later.
Reader tests check card identity, message markers, call/result pairing and wait transitions rather than rendered wording or fixed entry indexes.
The incomplete-final-write test compares all previously parsed entries, without fixing the fixture's entry count.


## Captured watchdog stderr

`pane-watchdog.txt` is a minimal, sanitized projection of `pane-stopped.raw`, captured on 2026-12-13 by the temporary `TestTheWatchdogPayloadProbeLive` producer.
The raw pane's SHA-256 is `5527e9c65d83c5c6a8d49456b5d9bf73ac6b586c241f337958afde0f0ca31dd8`.
The producer ran the real Oh My Pi RPC host, plugin, worker shim, pinned listener and grants, and NATS, with a scripted model.
It captured one restart, one recovery and a later ordinary stop in the same session and launch.
It produced no `registration-failed` record, and none has been added.

The source was merge `3b46a50e950f6f66d13c96bfe1e0d209a8276f2f` plus the frozen feature patch with SHA-256 `4f20048b5444e40eae5e5a5372b0364ead7c6db46b45ac892e764e349d104579`, taken from working copy `6b13b1eaa7d9a5555173dbfb4c7d357c1602b081`.
The temporary producer source had SHA-256 `50b6f55a3094b0cfd487393b26b025f8da3aeb43d912445164d157633494dffc`.
That watchdog behavior was subsequently pushed at `a6fcc3d9e5a061c0db75e1f1462811dfdbbb6add` with type, comment and formatting changes; the capture did not run at that pushed head.

The host pin was `github:cybermonklabs/oh-my-pi@18.18.6-sami.20261212-072304`.
The listener was `legion-envoy-v36.11.0` at `7bcce70e8c1946a079667a6686fcf328aceffeb7`, with a two-hour session age.
The grants were `envoy-infra-v10.181.0` at `8ab38252238f5c627bc406cd5e0a08d33d7ad2be`.
Only the selected claim received `ENVOY_HEARTBEAT_MS=250`, `ENVOY_HEARTBEAT_STOP_AFTER_MS=50` and `ENVOY_REGISTRATION_WATCHDOG_MS=1000`.
The wrapper used `GOGC=20`, `GOMAXPROCS=2` and `LIVE_RIG_TEST_TIMEOUT=20m`, with no base-plugin or prebuilt-binary override.

The following library invocation records the producer command after its wrapper prepared the checkout, pinned host and isolated rig inputs.
It is provenance only: the temporary probe and its wrapper are not checked-in tests.

```sh
. "<probe-checkout>/scripts/e2e/lib/live-rig.sh"
live_rig_proof 'D7 producer probe (not w4)' d7-producer-probe '^TestTheWatchdogPayloadProbeLive$' "<evidence-directory>" pass standin
```

The projection retains only the actual shim spawn, watchdog restart, watchdog recovery, shim shutdown and watchdog stop lines, in that order.
The session UUID is replaced consistently with `session-one`, the spawned child's PID with `4242`, and the executable path with `/usr/bin/omp`.
Generation `2`, inactivity ages `1028` and `1029` ms, window `1000` ms, recovery restart count `1` and episode duration `17` ms are unchanged.
The later ordinary stop retains `restarts=0 episode_ms=0`.
The harness-state summary, agent events and terminal recovery instructions are omitted, including their profile and runtime metadata.
Raw captures and full provenance remain in private run evidence.

The reader test extracts the RPC-prefix records from this mixed pane log, correlates them with the spawned child and checks recovery-before-stop ordering and the captured numeric fields.
Its altered-prefix controls exclude embedded shim/profile messages, while a malformed-field control leaves validation to the later parser.
This supplementary short-window capture is payload-route evidence, not a full `w4` run, a default-window or real-model recovery proof, or evidence of deployed Cloud Logging ingestion.

## Captured renewal stderr

`pane-renewal.txt` replaces the illustrative pane with a minimal, sanitized projection from the completed `renewal-unanswered-wait` base run `20261213T043159Z`.
The source pane and its retained `pane-renewal-unanswered-wait.log` copy both have SHA-256 `18ccc5e000bce0667119593c5a40c01e3070628b823b8d7658823c9c7ed037a6`.
The production-code base was `2a5eadb3a7f3ad2ebe366222dd3cd577d55c2e9b`, and the driver was `ac7e085bac0a324bf251c5993e551dd3d90c2fd6`.
The run reused the head rig shim after the base/head production-source equivalence check and used the actual Cipher executable from that head.
It used Oh My Pi `18.18.6-sami.20261212-024039`, the listener and grants pins recorded above, a two-hour listener session age and the real model gateway.
It is base measurement evidence, not a head watchdog-recovery result.

```sh
SESSION_RECONNECT_EVIDENCE_DIR="<evidence-directory>" bash scripts/e2e/session-reconnect.sh --end renewal-unanswered --state wait --base-commit 2a5eadb3a7f3ad2ebe366222dd3cd577d55c2e9b
```

The projection keeps the actual key-generation, child-spawn, enrollment, renewer-start, renewal-timeout and shim-shutdown lines, in their original order.
There is one child spawn and one renewer start; no replacement launch or invented additional spawn was added.
The executable is replaced with `/usr/bin/omp`, the key identifier with `key-one`, the key directory with `/var/lib/agent-secrets/keys`, the child PID with `4242` and the renewer PID with `4343`.
The enrollment becomes `enrollment-one` both in its enrollment line and the renewal URL.
The broker endpoint becomes `http://127.0.0.1:40000`, including its bare address and `AGENT_SECRETS_URL` occurrences.
Agent/tool events, profile recovery instructions and the rig's background-process cleanup record are omitted.
The ordinary shim shutdown remains as context that the reader excludes.

The pane retains the actual timeout category and `retrying in 2s` diagnostic.
The accompanying private broker observations show the unanswered request ending about 30 seconds after arrival and the next request, for the same enrollment, answered about two seconds later.
The 30-second duration is not stated in the pane line, so no timeout-duration text was inserted into this fixture.
Raw captures, broker timings, launch identity and full provenance remain in private run evidence.

The reader test checks the single captured child's PID, ordered selection of key/spawn/enrollment/renewer/timeout records, enrollment correlation in the renewal URL, and the retained retry diagnostic.
It excludes the unrelated shutdown record and retains the malformed-PID control outside the captured fixture.

## Proofs still pending

The supplementary watchdog capture does not replace the full default-window stopped-heartbeat proof.
