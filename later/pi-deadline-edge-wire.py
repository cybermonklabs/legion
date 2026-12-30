"""Wire real Pi deadline schedules or emit source-guarded proof/control patches. Starts nothing."""
import argparse
import difflib
import hashlib
import json
from pathlib import Path
import re
import subprocess

PROOF_SOURCE = "packages/pi-envoy/src/host-records-proof.ts"
RUNTIME = "packages/pi-envoy/src/record-runtime.ts"
EXTENSION = "packages/pi-envoy/extensions/envoy.ts"
RECORD_DELIVERY = "packages/envoy-client/src/host/record-delivery.ts"
RECORDS_OUTAGE = "packages/envoy-client/src/host/records-outage.ts"
RELAY_FRAME = "packages/envoy/internal/bus/relay_frame.go"
PROOF_PATCH = "scripts/e2e/controls/host-records/pi.patch"
FAULTY = "a284c746e1291d489bf8e5fdcd6be17253790366"
FAULTY_PROOF_SHA256 = "88be0d234cf07f42a5855b5a2ce3a21764c531921ac21ba5dab02e9f32bde0d9"
CANDIDATE_PROOF_SHA256 = "8db75c8ce2f0306e610fcc9f973a622b9437f0366068ca367afdef7cff13d00d"
CANDIDATE_PROOF_BLOB = "6e6d5955cfb81f76a7819090dc89082564fd2f8d"
FAULTY_PROOF_BLOB = "d5233478459d1ce5ac877d52979d130cbf168999"
CANDIDATE_DEADLINE = "owner.records.silentMs(input.silentSince) + input.silentBefore"
FAULTY_DEADLINE = "owner.records.silentMs() - input.silentAtTake"
DEADLINE_REPLY = "The command was not run: this session could not start it within 60 seconds. Send it as a new message to run it."
SELECTORS = ["handled/command-deadline-hung", "handled/command-deadline-slow-refusal"]
RED = "Pi deadline edge: an accepted command whose store question exceeded one minute must have shell count 0"


def refuse(message):
    raise SystemExit(f"REFUSED {message}")


def git(repo, *args):
    result = subprocess.run(["git", "-C", str(repo), *args], capture_output=True)
    if result.returncode:
        refuse(f"git {' '.join(args[:2])}: {result.stderr.decode().strip()}")
    return result.stdout


def immutable(repo, value):
    if not re.fullmatch(r"[0-9a-f]{40}", value):
        refuse(f"{value!r} is not a full immutable commit")
    if git(repo, "rev-parse", "--verify", f"{value}^{{commit}}").decode().strip() != value:
        refuse(f"{value} is not the named commit")


def replace(text, old, new, name):
    if text.count(old) != 1:
        refuse(f"{name}: expected one exact source anchor, found {text.count(old)}: {old!r}")
    return text.replace(old, new)


def patch(path, before, after):
    return f"diff --git a/{path} b/{path}\n" + "".join(difflib.unified_diff(
        before.splitlines(True), after.splitlines(True), f"a/{path}", f"b/{path}"))


def register(root):
    fixture = root / "host-records-pi-deadline-edge.ts"
    schedules = root / "host-records-pi-schedules.ts"
    if not fixture.is_file():
        refuse(f"copy {fixture.name} into the driver before registration")
    source = schedules.read_text()
    anchor = 'import { receiptTime, reconnectLosses } from "./host-records-pi-receipt";'
    table = 'const table: readonly (Omit<PiSchedule, "host"> & { readonly run?: Run })[] = [\n'
    if "command-deadline-hung" in source or "command-deadline-slow-refusal" in source:
        refuse("deadline schedules are already registered")
    source = replace(source, anchor,
        'import { piDeadlineEdge } from "./host-records-pi-deadline-edge";\n' + anchor,
        str(schedules))
    rows = ''.join('  { case: "handled", name: "command-deadline-%s", placement: ["local"], run: (scenarios, dir) => piDeadlineEdge(scenarios, dir, "%s") },\n' % (kind, kind)
                   for kind in ("hung", "slow-refusal"))
    source = replace(source, table, table + rows, str(schedules))
    gate = (root / "host-records-dispatch-gate.ts").read_text()
    for token in ('  | "answers-accepts-late"\n', 'state === "answers-accepts-late"', 'this.changed.promise.then(passOn)',
                  'triesOf(message: string): AnswerTry[]'):
        if gate.count(token) != 1:
            refuse(f"the composed Dispatch gate has no exact accepted-before-save interface: {token}")
    host = (root / "host-records-pi-host.ts").read_text()
    for token in ('async control(operation: string, action = "hold", eventId?: string)',
                  'start.storage ?? (process.env.HOST_RECORDS_PI_STORAGE === "sql" ? "sql" : "file")',
                  'record(join(dir, "actual-storage.jsonl"), { storage: this.storage, placement });'):
        if host.count(token) != 1:
            refuse(f"the composed PiHost does not expose the required existing interface: {token}")
    helpers = root / "host-records-codex-code-mode.ts"
    if not helpers.is_file():
        refuse(f"the driver has no {helpers.name}, whose refusal helpers the deadline fixture imports")
    refusals = helpers.read_text()
    for token in ('export function premise(holds: unknown, otherwise: string): asserts holds {',
                  'export async function asSetup<T>(work: Promise<T>): Promise<T> {',
                  'export async function reached<T>('):
        if refusals.count(token) != 1:
            refuse(f"the driver's refusal helpers do not have the required interface: {token}")
    if (root / "host-records-relay-wire.ts").read_text().count(
            'headers: Object.fromEntries(message.headers ?? []),') != 1:
        refuse("the driver's Relay does not keep the frame headers that carry the command's stored time")
    schedules.write_text(source)
    print("registered " + " ".join("pi/local/" + value for value in SELECTORS))


def prepare(args):
    immutable(args.repo, args.product)
    immutable(args.repo, args.driver)
    changed = git(args.repo, "diff", "--name-only", args.product, args.driver).decode().splitlines()
    if any(not name.startswith("scripts/e2e/") for name in changed):
        refuse("the driver differs from its product outside scripts/e2e; qualify a product-matched driver")
    runtime = git(args.repo, "show", f"{args.product}:{RUNTIME}").decode()
    extension = git(args.repo, "show", f"{args.product}:{EXTENSION}").decode()
    fixture = git(args.repo, "show", f"{args.driver}:scripts/e2e/lib/host-records-pi-deadline-edge.ts")
    if RED.encode() not in fixture:
        refuse("the immutable driver has no deadline shell-count behavior oracle")
    record_delivery = git(args.repo, "show", f"{args.product}:{RECORD_DELIVERY}").decode()
    if record_delivery.count(f'  "{DEADLINE_REPLY}";') != 1:
        refuse("the exact command deadline explanation changed; independently refit the behavior oracle")
    if extension.count('return await refuseCommand(delivery, address, COMMAND_LATE_REPLY, "not_sent");') != 1:
        refuse("the actual late-command refusal path changed; independently refit")
    deadline_expression = FAULTY_DEADLINE if args.mode == "faulty-origin" else CANDIDATE_DEADLINE
    other_expression = CANDIDATE_DEADLINE if args.mode == "faulty-origin" else FAULTY_DEADLINE
    deadline_condition = f"    if ({deadline_expression} >= COMMAND_START_LIMIT_MS)\n"
    deadline_function = (
        '  const checkCommandTime = (owner: Relay, input: PendingDispatchInput | undefined): void => {\n'
        '    if (input === undefined) return;\n'
        + deadline_condition +
        '      throw new CommandLateError();\n'
        '  };\n'
    )
    if extension.count(deadline_function) != 1 or extension.count(deadline_condition) != 1:
        refuse(f"the {args.mode} checkCommandTime source changed; independently refit its exact expression")
    if f"    if ({other_expression} >= COMMAND_START_LIMIT_MS)\n" in extension:
        refuse("the product contains the other mode's deadline condition; no fallback is permitted")
    positive_fixture_sha256 = None
    if args.mode == "faulty-origin":
        if args.product != FAULTY:
            refuse(f"faulty-origin mode accepts only the authentic faulty product {FAULTY}")
        if args.proof is None or args.positive_driver is None:
            refuse("faulty-origin mode requires --proof and the matching candidate's --positive-driver")
        immutable(args.repo, args.positive_driver)
        positive_fixture = git(args.repo, "show",
            f"{args.positive_driver}:scripts/e2e/lib/host-records-pi-deadline-edge.ts")
        if fixture != positive_fixture:
            refuse("the faulty-origin and candidate drivers do not contain identical fixture bytes")
        positive_fixture_sha256 = hashlib.sha256(positive_fixture).hexdigest()
        faulty_runtime = (
            '    refused: (answer) => {\n'
            '      silentFrom ??= Date.now();\n'
            '      options.outage.refused(answer, RECORDS_PLACE);\n'
            '    },\n'
            '    answered: () => {\n'
            '      silentBefore = silentMs();\n'
            '      silentFrom = undefined;\n'
            '      options.outage.answered();\n'
            '    },'
        )
        faulty_warning = git(args.repo, "show", f"{args.product}:{RECORDS_OUTAGE}").decode()
        for source, token, name in (
            (runtime, faulty_runtime, RUNTIME),
            (record_delivery, 'const SILENCE_MS = 5_000;', RECORD_DELIVERY),
            (record_delivery, '          refuse({ kind: "unavailable", reason });', RECORD_DELIVERY),
            (faulty_warning, '    began ??= at;', RECORDS_OUTAGE),
            (faulty_warning, '    if (at - Math.max(began, heldSince) <= TOLD_AFTER_MS) return;', RECORDS_OUTAGE),
        ):
            if source.count(token) != 1:
                refuse(f"the authentic faulty-origin source changed in {name}: {token!r}")
    elif args.product == FAULTY:
        refuse("use --mode faulty-origin for the authentic faulty product, not a candidate pass")
    for token in ('const records = createEntryRecords(host, options.manager);',
                  'await settled<{ readonly kind: string }>(() => store.append(binding, [record]));'):
        if runtime.count(token) != 1:
            refuse(f"the product's actual append boundary changed; independently refit {token!r}")
    queued = 'owner.records.save("command-state", { identity, command: turn.body, state: "queued" })'
    if extension.count(queued) != 1:
        refuse("the product's accepted queued-command save changed; independently refit")
    relay_frame = git(args.repo, "show", f"{args.product}:{RELAY_FRAME}").decode()
    clock_origin = (
        (extension, '        input.silentAtTake = owner.records.silentMs();\n', EXTENSION),
    ) if args.mode == "faulty-origin" else (
        (extension, '        input.silentSince = Date.now();\n', EXTENSION),
        (extension, '    silentBefore: 0,\n', EXTENSION),
        (runtime, '(total, { from, until }) => total + Math.max(0, until - Math.max(since, from)),', RUNTIME),
        (runtime, 'Math.max(0, Date.now() - Math.max(since, silentFrom))', RUNTIME),
    )
    for source, token, name in (
        *clock_origin,
        (relay_frame, 'header.Set(RelayHeaderStoredAt, storedAt.UTC().Format(time.RFC3339Nano))', RELAY_FRAME),
    ):
        if source.count(token) != 1:
            refuse(f"the source of the companions' time bound changed in {name}; independently refit {token!r}")
    proof_bytes = args.proof.read_bytes() if args.proof else git(args.repo, "show", f"{args.product}:{PROOF_PATCH}")
    proof = proof_bytes.decode()
    expected_proof_sha256 = FAULTY_PROOF_SHA256 if args.mode == "faulty-origin" else CANDIDATE_PROOF_SHA256
    proof_sha256 = hashlib.sha256(proof_bytes).hexdigest()
    if proof_sha256 != expected_proof_sha256:
        refuse(f"{args.mode} requires proof patch SHA-256 {expected_proof_sha256}, got {proof_sha256}; "
            "use the product-matched committed patch or an explicit --proof with those exact bytes")
    for token in ('+  | "append"', '+    const point = { binding, recordIds: saved.map(({ id }) => id), identity: identityIn(saved) };',
                  '+      const refused = await hostRecordsProof("append", point);',
                  '+      return refused ?? { pending: append() };'):
        if proof.count(token) != 1:
            refuse(f"the exact proof patch append seam changed: {token!r}")
    original = proof.split(f"+++ b/{PROOF_SOURCE}\n", 1)
    if len(original) != 2:
        refuse("the product proof patch has no isolated host-records-proof.ts addition")
    section = original[1].split("\ndiff --git ", 1)[0].splitlines()
    if not section or not section[0].startswith("@@ -0,0 +1,"):
        refuse("the proof patch must add its helper as one complete new file")
    body = section[1:]
    if not body or any(not line.startswith("+") for line in body):
        refuse("the proof helper patch contains context/deletions or unknown structure")
    before = "\n".join(line[1:] for line in body) + "\n"
    after = replace(before,
        '  readonly recordIds?: readonly string[];\n',
        '  readonly recordIds?: readonly string[];\n  readonly recordKinds?: readonly string[];\n'
        '  readonly commandStates?: readonly string[];\n  readonly commands?: readonly string[];\n', PROOF_SOURCE)
    after = replace(after,
        '  const { binding, identity, row, recordIds } = point;\n',
        '  const { binding, identity, row, recordIds, recordKinds, commandStates, commands } = point;\n', PROOF_SOURCE)
    after = replace(after,
        '    ...(recordIds === undefined ? {} : { recordIds }),\n',
        '    ...(recordIds === undefined ? {} : { recordIds }),\n'
        '    ...(recordKinds === undefined ? {} : { recordKinds }),\n'
        '    ...(commandStates === undefined ? {} : { commandStates }),\n'
        '    ...(commands === undefined ? {} : { commands }),\n', PROOF_SOURCE)
    after = replace(after,
        '  await appendFile(join(directory, "events.jsonl"), `${JSON.stringify(event)}\\n`, { mode: 0o600 });\n  for (;;) {\n',
        '  const note = async (phase: string, at = Date.now()): Promise<void> => {\n'
        '    await appendFile(join(directory, "events.jsonl"), `${JSON.stringify({ ...event, at, phase })}\\n`, { mode: 0o600 });\n'
        '  };\n'
        '  await note("entered", event.at);\n'
        '  let held = false;\n'
        '  for (;;) {\n', PROOF_SOURCE)
    after = replace(after,
        '      if (error instanceof Error && "code" in error && error.code === "ENOENT") return undefined;\n',
        '      if (error instanceof Error && "code" in error && error.code === "ENOENT") {\n'
        '        if (held) await note("released");\n'
        '        return undefined;\n'
        '      }\n', PROOF_SOURCE)
    after = replace(after,
        '      return undefined;\n    }\n    if (control.action === "unavailable") {\n',
        '      if (held) await note("released");\n'
        '      return undefined;\n    }\n    if (control.action === "unavailable") {\n'
        '      await note("refused");\n', PROOF_SOURCE)
    after = replace(after,
        '    if (control.action !== "hold") return undefined;\n    await delay(CONTROL_POLL_MS);\n',
        '    if (control.action !== "hold") {\n'
        '      if (held) await note("released");\n'
        '      return undefined;\n'
        '    }\n'
        '    if (!held) {\n'
        '      held = true;\n'
        '      await note("held");\n'
        '    }\n'
        '    await delay(CONTROL_POLL_MS);\n', PROOF_SOURCE)
    after = replace(after,
        '    const point = { binding, recordIds: saved.map(({ id }) => id), identity: identityIn(saved) };\n',
        '    const point = {\n'
        '      binding, recordIds: saved.map(({ id }) => id), identity: identityIn(saved),\n'
        '      recordKinds: saved.map(({ kind }) => kind),\n'
        '      commandStates: saved.flatMap(({ kind, payload }) =>\n'
        '        kind === "command-state" && "state" in payload ? [String(payload.state)] : []),\n'
        '      commands: saved.flatMap(({ kind, payload }) =>\n'
        '        kind === "command-state" && "command" in payload ? [String(payload.command)] : []),\n'
        '    };\n', PROOF_SOURCE)
    mutation = None
    disabled_condition = f"    if ({deadline_expression} >= Number.POSITIVE_INFINITY)\n"
    if args.mode == "candidate":
        mutation = patch(EXTENSION, extension, replace(extension,
            deadline_condition, disabled_condition, "candidate checkCommandTime counter-only control"))
    supplement = patch(PROOF_SOURCE, before, after)
    args.out.mkdir(parents=True, exist_ok=False)
    (args.out / "pi-product-proof.patch").write_bytes(proof_bytes)
    (args.out / "pi-deadline-proof-observation.patch").write_text(supplement)
    if mutation is not None:
        (args.out / "pi-deadline-disabled.patch").write_text(mutation)
    manifest = {
        "product": args.product, "driver": args.driver,
        "mode": args.mode,
        "positiveDriver": args.positive_driver,
        "positiveFixtureSha256": positive_fixture_sha256,
        "selectors": SELECTORS, "stores": ["file", "sql"],
        "productRuntimeSha256": hashlib.sha256(runtime.encode()).hexdigest(),
        "productExtensionSha256": hashlib.sha256(extension.encode()).hexdigest(),
        "driverFixtureSha256": hashlib.sha256(fixture).hexdigest(),
        "proofSource": str(args.proof.resolve()) if args.proof else f"{args.product}:{PROOF_PATCH}",
        "proofSha256": proof_sha256,
        "expectedProofSha256": expected_proof_sha256,
        "proofGitBlob": FAULTY_PROOF_BLOB if args.mode == "faulty-origin" else CANDIDATE_PROOF_BLOB,
        "deadlineSource": {
            "path": EXTENSION, "function": "checkCommandTime",
            "expression": deadline_expression, "condition": deadline_condition.rstrip(),
            "matchedFunctionOccurrences": 1, "matchedConditionOccurrences": 1,
            "sha256": hashlib.sha256(extension.encode()).hexdigest(),
            "observation": "Exact immutable source match only; the positive proof adds no clock evaluation or mutation.",
        },
        "observationSha256": hashlib.sha256(supplement.encode()).hexdigest(),
        "mutationSha256": None if mutation is None else hashlib.sha256(mutation.encode()).hexdigest(),
        "productOrder": ["pi-product-proof.patch", "pi-deadline-proof-observation.patch"],
        "counterOnlyControlOrder": None if mutation is None else [
            "pi-product-proof.patch", "pi-deadline-proof-observation.patch", "pi-deadline-disabled.patch"],
        "seam": {"operation": "append", "recordKind": "command-state", "state": "queued",
                 "identity": "actual relay event id, Dispatch message id/attempt, session binding and unchanged record ids"},
        "slowRefusal": "hold the actual append promise for 4.0–4.5s, then use the existing proof unavailable return on every retry until 62.25–62.75s",
        "hung": "one actual append promise receives no answer until 61.25–61.75s",
        "companions": {
            "hung": ["within-minute: unanswered for 2.0–2.5s", "near-under-minute: unanswered for 57.0–57.5s"],
            "slow-refusal": ["within-minute: unanswered for 2.0–2.5s"],
            "expected": "Shell count 1, command_outcome=ran, the real shell output and no outage warning, each in a fresh session before the long case.",
            "lowerBound": "Only near-under-minute, so only hung, tells a deadline near 60s from a much shorter one.",
        },
        "saveAnswersBefore": {
            "companions": "storedAt + 59.5s",
            "hung": "openedAt + 65s",
            "slowRefusal": "the earlier of openedAt + 64s and the first refusal + 60s",
            "openedAt": "Recorded just before the held Dispatch acceptance answer is released, so before the product can ask for the save.",
            "storedAt": "The Envoy-Stored-At header of the command's relay frame, or the driver's receipt of it if earlier. No product counts silence from before it, so the bound includes any silence in the acceptance-attempt save.",
        },
        "verdicts": {
            "refused": "The run did not reach or keep its boundary: setup, storage selection, opening the Dispatch gate, proof reads and controls up to the release, a missing or other held save, a refusal in the hung hold, a release or answered save outside its time, or a companion's deadline reply sent at storedAt + 60s or later with no shell run and no card.",
            "fail": "The product broke a requirement. After the release this includes no new question to the store, or no finished save, within 30s each, and a companion's deadline reply sent before storedAt + 60s.",
        },
        "counterOnlyControl": None if mutation is None else {
            "source": EXTENSION, "old": deadline_condition.rstrip(), "new": disabled_condition.rstrip(),
            "scope": "Disables this enforcement condition. Proves shell-counter sensitivity, not clock origin.",
        },
        "originControl": {
            "product": FAULTY, "mutation": "none",
            "expectedBehaviorFailure": RED, "expectedShellCount": 1,
            "required": "Each selector and store has every companion green (hung: 2s and 57s; slow-refusal: 2s), reaches the timed actual save in the long case, then fails the shell-count-0 assertion with real shell output.",
            "fixturePairing": "Candidate and faulty-origin runs must use byte-identical fixture source.",
        },
        "notQualified": ["refused", "setup timeout", "missing held identity", "timing guard", "no retry or finished save after the release", "warning-only failure", "another red", "any companion not green"],
        "unobserved": ["strict types", "bundle", "patch application", "real Pi schedules", "warning cadence", "negative-control sensitivity"],
    }
    (args.out / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")
    print(json.dumps(manifest, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    registration = commands.add_parser("register")
    registration.add_argument("lib", type=Path)
    preparation = commands.add_parser("prepare")
    preparation.add_argument("--repo", required=True, type=Path)
    preparation.add_argument("--product", required=True)
    preparation.add_argument("--driver", required=True)
    preparation.add_argument("--mode", choices=("candidate", "faulty-origin"), default="candidate")
    preparation.add_argument("--positive-driver",
        help="full candidate driver commit; required in faulty-origin mode for identical-fixture comparison")
    preparation.add_argument("--proof", type=Path)
    preparation.add_argument("--out", required=True, type=Path)
    args = parser.parse_args()
    if args.action == "register":
        register(args.lib)
    else:
        prepare(args)


if __name__ == "__main__":
    main()
