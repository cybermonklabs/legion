"""Register the real Pi subagent-save fixture or prepare its product-bound negative control. Starts nothing."""
import argparse
import difflib
import hashlib
import json
from pathlib import Path
import re
import subprocess

SOURCE = "packages/pi-envoy/extensions/envoy.ts"
INBOX = "packages/pi-envoy/src/subagent-inbox.ts"
STORE = "packages/pi-envoy/src/host-records.ts"
ENDED = "packages/pi-envoy/src/ended-subagent-mail.ts"
FIXTURE = "scripts/e2e/lib/host-records-pi-child-save.ts"
HOLD = "scripts/e2e/lib/host-records-pi-child-save-hold.ts"
# The last product head without the wait: its noteSubagentWrite reports a line as written at once.
WITHOUT_THE_WAIT = "a284c746e1291d489bf8e5fdcd6be17253790366"
# The end of SubagentInbox.#savePending: the save has begun, and only its confirmation settles the message.
SAVE_BEGUN = (
    "    void pending.saving.catch((error: unknown) => {\n"
    "      if (!pending.ended.signal.aborted) pending.written.reject(error);\n"
    "    });\n"
)
PARENT_SAVE = '"a task subagent took this message"'
CASES = {
    "pi-child-save": {
        "run": "piChildSave",
        "source": INBOX,
        "control": "pi-child-save-no-wait-for-the-subagent",
        "red": "Envoy was answered done for a task subagent's mail before the subagent's own save was confirmed",
        "stage": " (refused)",
        "file": "child-save.jsonl",
        "row": 'stage.name "refused", route "direct": tries >= 1, one exact child exposure, parent.completion set and modelRequests >= 1, sibling direct and topic saved once, early not empty; SQL has fault "sql-write-refusal" and childRows 0; file has fault "confirmation-refusal", childRows 1 and faultEvents containing injected refused for these exact words',
    },
    "pi-ended-child": {
        "run": "piEndedChild",
        "source": SOURCE,
        "control": "pi-ended-child-whole-group-identity",
        "red": "The parent was told again of a message whose notice was already saved",
        "stage": "",
        "file": "ended-subagent.json",
        "row": "qualified true, restarted B tell-group matched by identity.eventId, groupContainsFirst true, jointNotice true, firstRows >= 2, both host receipts before B notice, B receipt before group, group before B notice, cut journal holds one A parent notice and no A completion; file additionally needs a qualified true row-watch cut, SQL its held completion insert",
    },
}


def refuse(message):
    raise SystemExit(f"REFUSED {message}")


def git(repo, *args):
    result = subprocess.run(["git", "-C", str(repo), *args], capture_output=True)
    if result.returncode:
        refuse(f"git {' '.join(args[:2])}: {result.stderr.decode().strip()}")
    return result.stdout


def immutable(repo, value):
    if not re.fullmatch(r"[0-9a-f]{40}", value):
        refuse(f"{value!r} is not an immutable full commit")
    if git(repo, "rev-parse", "--verify", f"{value}^{{commit}}").decode().strip() != value:
        refuse(f"{value} does not identify the supplied commit")


def register(root):
    file = root / "host-records-pi-schedules.ts"
    for name in (FIXTURE, HOLD):
        if not (root / Path(name).name).is_file():
            refuse(f"copy {Path(name).name} to {root} before registration")
    text = file.read_text()
    anchor = 'import { receiptTime, reconnectLosses } from "./host-records-pi-receipt";'
    table = 'const table: readonly (Omit<PiSchedule, "host"> & { readonly run?: Run })[] = [\n'
    for token in (anchor, table):
        if text.count(token) != 1:
            refuse(f"{file} has {text.count(token)} registration anchors for {token!r}")
    if any(f'name: "{name}"' in text for name in CASES) or "host-records-pi-child-save" in text:
        refuse(f"{file} already registers a subagent fixture")
    runs = ", ".join(case["run"] for case in CASES.values())
    rows = "".join(f'  {{ case: "lost-record", name: "{name}", placement: ["local"], run: {case["run"]} }},\n' for name, case in CASES.items())
    changed = text.replace(anchor, f'import {{ {runs} }} from "./host-records-pi-child-save";\n' + anchor)
    file.write_text(changed.replace(table, table + rows))
    for name in CASES:
        print(f"registered pi/local/lost-record/{name}; requires HOST_RECORDS_PI_STORAGE=file or sql")


def ended_tell(source, commit):
    opening = '    tell: async ({ text, cutMessages }, messages) => {'
    ending = '    connectedEpoch: () => {'
    if source.count(opening) != 1 or source.count(ending) != 1:
        refuse(f"{SOURCE} at {commit} no longer has one ended-mail tell boundary; pass --rule and --without")
    start, stop = source.index(opening), source.index(ending)
    if stop <= start:
        refuse(f"{SOURCE} at {commit} has reversed ended-mail tell boundaries")
    return source[start:stop]


def proof(args):
    """Observe real group membership in the host process; change no product branch, timer or reply."""
    immutable(args.repo, args.product)
    source = git(args.repo, "show", f"{args.product}:{ENDED}").decode()
    anchor = "      stands = await this.#host.tell(notice, messages);"
    if source.count(anchor) != 1:
        refuse(f"{ENDED} at {args.product} has {source.count(anchor)} production tell calls; refit the observer")
    log = (
        '      const childSaveProof = process.env.LEGION_HOST_RECORDS_PROOF_DIR;\n'
        '      if (childSaveProof !== undefined) {\n'
        '        try {\n'
        '          appendChildSaveProof(`${childSaveProof}/child-save-groups.jsonl`,'
        ' `${JSON.stringify({ at: Date.now(), pid: process.pid, step: "tell-group", topic: mail.topic,'
        ' messages: messages.map(({ key, identity }) => ({ key, identity })) })}\\n`);\n'
        '        } catch {\n'
        '          // A missing observer row refuses the fixture; it must not change the production tell.\n'
        '        }\n'
        '      }\n'
    )
    changed = source.replace(anchor, log + anchor)
    changed = 'import { appendFileSync as appendChildSaveProof } from "node:fs";\n' + changed
    diff = "".join(difflib.unified_diff(source.splitlines(True), changed.splitlines(True), f"a/{ENDED}", f"b/{ENDED}"))
    patch = f"diff --git a/{ENDED} b/{ENDED}\n{diff}".encode()
    args.out.mkdir(parents=True, exist_ok=True)
    destination = args.out / "pi-child-save-group-observer.patch"
    destination.write_bytes(patch)
    manifest = {
        "product": args.product,
        "source": ENDED,
        "sourceSha256": hashlib.sha256(source.encode()).hexdigest(),
        "patch": str(destination),
        "patchSha256": hashlib.sha256(patch).hexdigest(),
        "observer": "the actual #tell message-key set, identities, topic and host pid immediately before the unchanged production host.tell call",
        "unchanged": ["group membership", "timers", "notice identity", "save and completion waits", "relay answers"],
        "requiredFor": "pi/local/lost-record/pi-ended-child",
        "stores": ["file", "sql"],
        "matrixEnvironment": ["HOST_RECORDS_PI_STORAGE=file", "HOST_RECORDS_PI_STORAGE=sql"],
        "composeAfter": "candidate pi.patch on a separately recorded held product; never driver-overlay.patch",
        "schema": {
            "at": "Date.now(), milliseconds",
            "pid": "the real Oh My Pi process pid",
            "step": "tell-group",
            "topic": "the exact restored child address subject",
            "messages": [{"key": "serialized namesOf(identity) text array; not a raw event id", "identity": {"eventId": "handled event identity; preserve all other real fields"}}],
        },
        "constructorPrerequisite": "EndedSubagentMail uses #tell with mail.topic, messages of SubagentMessage carrying HandledIdentity.eventId, and one unchanged await this.#host.tell(notice, messages); saved A may be filtered before this call, so green requires a group containing B and records A presence for control cause evidence",
    }
    (args.out / "proof-manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")
    print(json.dumps(manifest, indent=2))


def control(args):
    case = CASES[args.case]
    if (args.rule is None) != (args.without is None):
        refuse("--rule and --without belong together")
    path = args.source or case["source"]
    if args.rule is None and path != case["source"]:
        refuse(f"the automatic control of {args.case} applies only to {case['source']}; another source needs --rule and --without")
    for commit in (args.product, args.driver):
        immutable(args.repo, commit)
    changed = git(args.repo, "diff", "--name-only", args.product, args.driver).decode().splitlines()
    foreign = [file for file in changed if not file.startswith("scripts/e2e/")]
    if foreign:
        refuse(f"the driver changes product files: {foreign}")
    source = git(args.repo, "show", f"{args.product}:{path}").decode()
    fixture = git(args.repo, "show", f"{args.driver}:{FIXTURE}")
    if case["red"].encode() not in fixture:
        refuse(f"the driver has no behavior oracle for {args.case}")
    extra_changes = []
    extra_patch = ""
    if args.rule is None:
        if args.case == "pi-child-save":
            rule, without = SAVE_BEGUN, SAVE_BEGUN + "    pending.written.resolve();\n"
            if source.count(rule) != 1:
                refuse(f"{INBOX} at {args.product} has {source.count(rule)} ends of #savePending, not one; refit before use, or pass --rule and --without")
        else:
            tell = ended_tell(source, args.product)
            group_identity = (
                '        const eventId = `ended-subagent.${createHash("sha256")\n'
                '          .update(\n'
                '            JSON.stringify(\n'
                '              identities.map((identity) => namesOf(identity).map(({ text }) => text)).sort()\n'
                '            )\n'
                '          )\n'
                '          .digest("hex")}`;'
            )
            if tell.count(group_identity) != 1:
                refuse("the candidate ended-mail tell has no single pinned whole-group notice identity; refit before use")
            rule = (
                '      if (!isEnded && (await owner.records.shown(identity)) !== undefined) {\n'
                '        await owner.records.complete(identity, {\n'
                '          kind: "passed-over",\n'
                '          shown: false,\n'
                '          reason: "the parent of the subagent was told of this message",\n'
                '        });\n'
                '        isEnded = true;\n'
                '      }\n'
            )
            without = ""
            group_source = git(args.repo, "show", f"{args.product}:{ENDED}").decode()
            repeat_filter = "    if (repeated.length > 0) messages = repeated;\n"
            if group_source.count(repeat_filter) != 1:
                refuse("the candidate ended-mail repeated-message partition is not at its pinned source boundary; refit before use")
            group_mutated = group_source.replace(repeat_filter, "")
            extra_patch = f"diff --git a/{ENDED} b/{ENDED}\n" + "".join(
                difflib.unified_diff(
                    group_source.splitlines(True), group_mutated.splitlines(True), f"a/{ENDED}", f"b/{ENDED}"
                )
            )
            extra_changes.append({
                "source": ENDED,
                "sourceSha256": hashlib.sha256(group_source.encode()).hexdigest(),
                "old": repeat_filter,
                "new": "",
                "purpose": "retain the real A+B group instead of partitioning the already handed-over A from B",
            })
    else:
        rule, without = args.rule.read_text(), args.without.read_text()
    if source.count(rule) != 1 or rule == without:
        refuse(f"{path} has the rule {source.count(rule)} times, or the control changes nothing; refit before use")
    mutated = source.replace(rule, without)
    if source.count(PARENT_SAVE) != mutated.count(PARENT_SAVE):
        refuse("the control changes the parent's own record of the message; it may remove only the named rule")
    diff = "".join(difflib.unified_diff(source.splitlines(True), mutated.splitlines(True), f"a/{path}", f"b/{path}"))
    patch = (f"diff --git a/{path} b/{path}\n{diff}" + extra_patch).encode()
    args.out.mkdir(parents=True, exist_ok=True)
    mutation = args.out / f"{case['control']}.patch"
    mutation.write_bytes(patch)
    manifest = {
        "product": args.product,
        "driver": args.driver,
        "source": path,
        "sourceSha256": hashlib.sha256(source.encode()).hexdigest(),
        "driverFixtureSha256": hashlib.sha256(fixture).hexdigest(),
        "driverHoldSha256": hashlib.sha256(git(args.repo, "show", f"{args.driver}:{HOLD}")).hexdigest(),
        "selector": f"lost-record/{args.case}",
        "mutation": {
            "path": str(mutation),
            "sha256": hashlib.sha256(patch).hexdigest(),
            "from": "--rule" if args.rule else ("candidate end of SubagentInbox.#savePending, after its save has begun" if args.case == "pi-child-save" else "candidate pre-group saved-notice filter and repeated-message partition; candidate whole-group sha256 notice identity retained"),
            "old": rule,
            "new": without,
            "additionalChanges": extra_changes,
        },
        "unchanged": [STORE, PARENT_SAVE],
        "composeOn": args.driver,
        "compositionOrder": [str(mutation)],
        "expectedBehaviorFailure": case["red"] + case["stage"],
        "requiredCauseEvidence": {"file": case["file"], "row": case["row"]},
        "observerProductRequired": args.case == "pi-ended-child",
        "observerComposition": (
            "candidate pi.patch, then the separately hash-bound proof observer on a dedicated held product; never driver-overlay.patch"
            if args.case == "pi-ended-child" else None
        ),
        "notQualified": ["refused", "setup not reached", "missing verdict", "another failure", "positive companion not green"],
        "stores": ["file", "sql"],
        "matrixEnvironment": ["HOST_RECORDS_PI_STORAGE=file", "HOST_RECORDS_PI_STORAGE=sql"],
        "storeProofPrerequisites": {
            "file": "real local child journals named by the installed observer; no fabricated journal or append hold; pi-ended-child must qualify one row-watch cut after A's durable parent notice and before A completion, or refuse",
            "sql": "exclusive real Pi session storage; isolated test PostgreSQL with both journal tables and trigger/sequence privileges; pi-ended-child holds A's actual completion insert",
        },
        "historicalSource": WITHOUT_THE_WAIT if args.case == "pi-child-save" else None,
        "historicalSourceSha256": hashlib.sha256(
            git(args.repo, "show", f"{WITHOUT_THE_WAIT}:{SOURCE}")
        ).hexdigest() if args.case == "pi-child-save" else None,
        "scope": (
            "begin the candidate's own save in SubagentInbox.#savePending, then call pending.written.resolve() at once, so nothing waits for its confirmation; preserve the save and its retries, SubagentInbox's callers, close and the parent's completion write"
            if args.case == "pi-child-save"
            else "remove the pre-group per-message saved-notice filter and the repeated-only group partition; retain the candidate tell callback, whole-group sha256 notice identity, notice confirmation, hand-over saves, completion writes and all timers"
        ),
    }
    (args.out / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")
    print(json.dumps(manifest, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    registration = commands.add_parser("register")
    registration.add_argument("lib", type=Path)
    mutation = commands.add_parser("control")
    observer = commands.add_parser("proof")
    observer.add_argument("--repo", type=Path, required=True)
    observer.add_argument("--product", required=True)
    observer.add_argument("--out", type=Path, required=True)
    mutation.add_argument("--case", choices=list(CASES), default="pi-child-save")
    mutation.add_argument("--repo", type=Path, required=True)
    mutation.add_argument("--product", required=True)
    mutation.add_argument("--driver", required=True)
    mutation.add_argument("--out", type=Path, required=True)
    mutation.add_argument("--source", help="product file that holds the rule; the case's own file without it")
    mutation.add_argument("--rule", type=Path, help="file with the exact product text of the rule")
    mutation.add_argument("--without", type=Path, help="file with the same text less that rule")
    args = parser.parse_args()
    if args.action == "register":
        register(args.lib)
    elif args.action == "proof":
        proof(args)
    else:
        control(args)


if __name__ == "__main__":
    main()
