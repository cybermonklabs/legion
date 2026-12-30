"""Wire the exact returned-card image/Stop proof into an assembled driver, or bind an old-C control. Starts nothing."""
import argparse
import hashlib
import difflib
import json
from pathlib import Path
import re
import subprocess

OLD = "a284c746e1291d489bf8e5fdcd6be17253790366"
WRONG_OUTCOME = "4c52249713cc42f7b4675ac6a397fbeb20d3c684"
SOURCE = "packages/pi-envoy/extensions/envoy.ts"
FIXTURE = "scripts/e2e/lib/host-records-pi-own-picture-stop.ts"
PROOF = "scripts/e2e/controls/host-records/pi.patch"
RED = "Pi Stop must suppress its own returned picture card durably"


def refuse(text):
    raise SystemExit(f"REFUSED {text}")


def replace(text, old, new, label):
    if text.count(old) != 1:
        refuse(f"{label} has {text.count(old)} exact anchors for {old!r}; refit without guessing")
    return text.replace(old, new)


def wire(root):
    schedule = root / "host-records-pi-schedules.ts"
    gate = root / "host-records-dispatch-gate.ts"
    fixture = root / "host-records-pi-own-picture-stop.ts"
    if not fixture.is_file():
        refuse(f"copy the fixture to {fixture} first")
    text = schedule.read_text()
    if 'name: "own-picture-stop"' in text or 'name: "own-picture-returned-card"' in text:
        refuse("the returned-picture schedules are already registered")
    text = replace(text,
        'import { receiptTime, reconnectLosses } from "./host-records-pi-receipt";',
        'import { piOwnPictureReturnedCard, piOwnPictureStop } from "./host-records-pi-own-picture-stop";\n'
        'import { receiptTime, reconnectLosses } from "./host-records-pi-receipt";',
        str(schedule))
    text = replace(text,
        'const table: readonly (Omit<PiSchedule, "host"> & { readonly run?: Run })[] = [\n',
        'const table: readonly (Omit<PiSchedule, "host"> & { readonly run?: Run })[] = [\n'
        '  { case: "stop", name: "own-picture-returned-card", placement: ["local"], run: piOwnPictureReturnedCard },\n'
        '  { case: "stop", name: "own-picture-stop", placement: ["local"], run: piOwnPictureStop },\n',
        str(schedule))
    original = gate.read_text()
    if 'readonly acceptReads:' in original or 'readonly pictureReads:' in original:
        refuse("the gate's own-picture observers are already installed")
    for required in ('| "holds-pictures"', 'readonly pictures: string[] = [];', 'letGo(picture: string)'):
        if required not in original:
            refuse(f"run the existing wire.py first; the gate lacks {required!r}")
    changed = replace(original,
        '  readonly tries: AnswerTry[] = [];\n',
        '  readonly tries: AnswerTry[] = [];\n'
        '  readonly acceptReads: { at: number; message: string; attempt: number; path: string; method: string; status?: number; answer?: Json; endedAt?: number }[] = [];\n'
        '  readonly pictureReads: { at: number; path: string; releasedAt?: number; closedAt?: number }[] = [];\n'
        '  holdsPicture(read: DispatchGate["pictureReads"][number]): boolean {\n'
        '    return this.state === "holds-pictures" && read.releasedAt === undefined &&\n'
        '      read.closedAt === undefined && !this.free.has(read.path);\n'
        '  }\n'
        '  /** Reads the whole answer to a take as it comes, so that it is known also while the route keeps it back. */\n'
        '  private async wholeAnswer(\n'
        '    response: IncomingMessage,\n'
        '    read: DispatchGate["acceptReads"][number]\n'
        '  ): Promise<Buffer> {\n'
        '    const parts: Buffer[] = [];\n'
        '    for await (const part of response) parts.push(part);\n'
        '    const whole = Buffer.concat(parts);\n'
        '    try { read.answer = JSON.parse(whole.toString("utf8")) as Json; }\n'
        '    catch { read.answer = { unreadable: true }; }\n'
        '    read.endedAt = Date.now();\n'
        '    this.note({ kind: "own-picture-accept", ...read });\n'
        '    return whole;\n'
        '  }\n', str(gate))
    changed = replace(changed,
        '    const asked = ACCEPT.exec(target.pathname)?.[1];\n',
        '    const ownAccept = /^\\/api\\/v\\d+\\/(?:messages|comments)\\/([^/]+)\\/deliveries\\/(\\d+)\\/(?:accept|state)$/.exec(target.pathname);\n'
        '    const acceptRead: DispatchGate["acceptReads"][number] | undefined =\n'
        '      ownAccept === null || request.method === "GET" ? undefined : {\n'
        '        at: Date.now(), message: ownAccept[1]!, attempt: Number(ownAccept[2]),\n'
        '        path: target.pathname, method: request.method ?? "",\n'
        '      };\n'
        '    if (acceptRead !== undefined) this.acceptReads.push(acceptRead);\n'
        '    const asked = ACCEPT.exec(target.pathname)?.[1];\n', str(gate))
    changed = replace(changed,
        '    if (request.method === "GET" && target.pathname.includes("/artifacts/")) {\n'
        '      this.pictures.push(target.pathname);\n'
        '      while (this.state === "holds-pictures" && !this.free.has(target.pathname))\n'
        '        await this.changed.promise;\n'
        '    }\n',
        '    if (request.method === "GET" && target.pathname.includes("/artifacts/")) {\n'
        '      this.pictures.push(target.pathname);\n'
        '      const picture: DispatchGate["pictureReads"][number] = { at: Date.now(), path: target.pathname };\n'
        '      this.pictureReads.push(picture);\n'
        '      this.note({ kind: "own-picture-read", ...picture });\n'
        '      answer.once("close", () => {\n'
        '        picture.closedAt = Date.now();\n'
        '        this.note({ kind: "own-picture-closed", ...picture });\n'
        '      });\n'
        '      while (this.state === "holds-pictures" && !this.free.has(target.pathname))\n'
        '        await this.changed.promise;\n'
        '      picture.releasedAt = Date.now();\n'
        '      this.note({ kind: "own-picture-released", ...picture });\n'
        '    }\n', str(gate))
    changed = replace(changed,
        '        const status = response.statusCode ?? 502;\n',
        '        const status = response.statusCode ?? 502;\n'
        '        let taken: Promise<Buffer> | undefined;\n'
        '        if (acceptRead !== undefined) {\n'
        '          acceptRead.status = status;\n'
        '          taken = this.wholeAnswer(response, acceptRead);\n'
        '          taken.catch((error: unknown) =>\n'
        '            this.note({ kind: "own-picture-accept-failed", ...acceptRead, error: String(error) })\n'
        '          );\n'
        '        }\n', str(gate))
    changed = replace(changed,
        '        const passOn = (): void => {\n',
        '        const passOn = (): void => {\n'
        '          if (taken !== undefined) {\n'
        '            void taken\n'
        '              .then((whole) => {\n'
        '                answer.writeHead(status, response.headers);\n'
        '                answer.end(whole);\n'
        '              })\n'
        '              .catch(() => answer.destroy());\n'
        '            return;\n'
        '          }\n', str(gate))
    gate.write_text(changed)
    schedule.write_text(text)
    print("registered pi/local/stop/{own-picture-returned-card,own-picture-stop}; the gate observes pictures and forwards each accept answer from one buffer; no product changes")


def git(repo, *args):
    result = subprocess.run(["git", "-C", str(repo), *args], capture_output=True)
    if result.returncode:
        refuse(f"git {' '.join(args[:2])}: {result.stderr.decode().strip()}")
    return result.stdout


def immutable(repo, commit):
    if not re.fullmatch(r"[0-9a-f]{40}", commit):
        refuse(f"{commit!r} is not an immutable full commit")
    if git(repo, "rev-parse", "--verify", f"{commit}^{{commit}}").decode().strip() != commit:
        refuse(f"{commit!r} is not the supplied commit")


def old_control(args):
    immutable(args.repo, args.driver)
    immutable(args.repo, OLD)
    immutable(args.repo, args.positive_product)
    immutable(args.repo, WRONG_OUTCOME)
    fixture = git(args.repo, "show", f"{args.driver}:{FIXTURE}")
    if (RED.encode() not in fixture or b'exact-card-path.json' not in fixture or
            b'HOST_RECORDS_PI_OWN_PICTURE_HISTORY' not in fixture or
            b'expected stop-not-known, not withdrawn' not in fixture or
            b'ACCEPT_STALE' not in fixture):
        refuse("the immutable driver lacks the fixed-outcome and genuine never-submitted card oracles")
    product = git(args.repo, "show", f"{OLD}:{SOURCE}")
    for rule in (
        b'const needsReservation = canWithdraw && !owner.attempts.has(key);',
        b'owner.heldInputs.delete(claim);',
        b'if (accepted === undefined) {\n          const card = await cardPictures({ rendered, session });',
    ):
        if rule not in product:
            refuse("the named genuine a284c746 control no longer identifies the reviewed card path")
    files = git(args.repo, "ls-tree", "-r", "--name-only", args.driver, "scripts/e2e").decode().splitlines()
    selected = [name for name in files if Path(name).name.startswith("host-records") or "/host-records-claude/" in name]
    if FIXTURE not in selected:
        refuse("the exact fixture is absent from the driver's e2e tree")
    changed_files = git(args.repo, "diff", "--name-only", args.positive_product, args.driver).decode().splitlines()
    if any(not name.startswith("scripts/e2e/") for name in changed_files):
        refuse("the supplied qualified driver changes product files relative to the positive product")
    if git(args.repo, "show", f"{args.driver}:{SOURCE}") != git(args.repo, "show", f"{args.positive_product}:{SOURCE}"):
        refuse("the driver does not retain the supplied positive product's actual extension")
    args.out.mkdir(parents=True, exist_ok=True)
    patch = bytearray()
    old_files = set(git(args.repo, "ls-tree", "-r", "--name-only", OLD, "scripts/e2e").decode().splitlines())
    for name in selected:
        content = git(args.repo, "show", f"{args.driver}:{name}")
        old = git(args.repo, "show", f"{OLD}:{name}") if name in old_files else None
        if old == content:
            continue
        tree = git(args.repo, "ls-tree", args.driver, "--", name).decode()
        mode = tree.split()[0]
        if mode not in ("100644", "100755"):
            refuse(f"unsupported driver entry mode {mode} for {name}")
        diff = "".join(difflib.unified_diff(
            (old or b"").decode().splitlines(True), content.decode().splitlines(True),
            f"a/{name}" if old is not None else "/dev/null", f"b/{name}",
        ))
        patch.extend(f"diff --git a/{name} b/{name}\n".encode())
        if old is None:
            patch.extend(f"new file mode {mode}\n".encode())
        patch.extend(diff.encode())
    overlay = args.out / "own-picture-driver-on-a284c746.patch"
    overlay.write_bytes(patch)
    proof = git(args.repo, "show", f"{OLD}:{PROOF}")
    proof_file = args.out / "pi-a284c746-product-proof.patch"
    proof_file.write_bytes(proof)
    manifest = {
        "controlProduct": OLD, "positiveProduct": args.positive_product, "driver": args.driver,
        "productSource": SOURCE, "productSourceSha256": hashlib.sha256(product).hexdigest(),
        "fixtureSha256": hashlib.sha256(fixture).hexdigest(),
        "overlay": {"path": str(overlay), "sha256": hashlib.sha256(patch).hexdigest(), "files": selected},
        "proof": {"source": f"{OLD}:{PROOF}", "path": str(proof_file), "sha256": hashlib.sha256(proof).hexdigest()},
        "composeOn": OLD, "compositionOrder": [str(overlay)],
        "proofCompositionOrder": [str(overlay), str(proof_file)],
        "selectors": ["stop/own-picture-returned-card", "stop/own-picture-stop"],
        "stores": ["file", "sql"], "modes": ["steer", "aside"], "expectedBehaviorFailure": RED,
        "histories": ["submitted"],
        "fixedOutcome": "stop-not-known",
        "noStopRepeatWarning": True,
        "neverSubmittedControl": {
            "environment": "HOST_RECORDS_PI_OWN_PICTURE_HISTORY=never-submitted",
            "fixedOutcome": "withdrawn",
            "noStopRepeatWarning": False,
            "premise": "real mailbox pause before publication; real attempt age exceeds 60 seconds; first process dies without a delivery or submission; the same paused consumers survive restart; no first-handling proof; Dispatch itself answers ACCEPT_STALE before the same own-picture card is held; no accepted_at, typed submission, hand-over, row, model request or effect",
            "notRun": True,
        },
        "additionalWrongOutcomeControl": {
            "product": WRONG_OUTCOME,
            "history": "submitted",
            "environment": "HOST_RECORDS_PI_OWN_PICTURE_HISTORY=submitted",
            "selector": "stop/own-picture-stop",
            "expectedFixedOutcome": "stop-not-known",
            "predictedWrongOutcome": "withdrawn",
            "requiredFaults": [
                "the Stop's withdrawn list falsely names the previously submitted message: expected stop-not-known, not withdrawn",
                "while the picture is held: wrong durable Stop outcome: expected stop-not-known, the record and Dispatch say withdrawn",
            ],
            "requiredNoEscape": ["while the picture is held", "after the picture loads", "after the restart and the replay"],
            "requiredWitness": "the same valid submitted-before-kill and held-own-picture cut as the positive row, with one original submission and none on resume; matching no-Stop companion is green with repeat warning true; real never-submitted Stop and no-Stop rows are green with withdrawn and repeat warning false",
            "requiredCounter": "one row and one effect",
            "requiredRetry": "one card row, a model request and at most one effect",
            "notQualified": ["a refused or pre-cut failure", "a red without the exact unknown-versus-withdrawn faults", "a store, network or host error alone", "missing stage, companion, counter or Retry evidence"],
            "notRun": True,
        },
        # The last field is the listener's commit. It stays empty, so that each product runs with its own listener.
        "matrix": [
            f"own-picture-{name}-{mode}-{store}|pi|||HOST_RECORDS_PI_STORAGE={store} HOST_RECORDS_PI_INPUT_MODE={mode} HOST_RECORDS_PI_OWN_PICTURE_HISTORY=submitted|stop/{schedule}|"
            for store in ("file", "sql")
            for mode in ("steer", "aside")
            for name, schedule in (("companion", "own-picture-returned-card"), ("stop", "own-picture-stop"))
        ],
        "requiredCauseEvidence": [
            "accepted-before-kill.json", "exact-card-path.json", "before-stop.json", "stop.jsonl",
            "stop-answered-while-picture-held.json", "after-image-open.json", "after-restart-and-replay.json",
            "counter-proof.json", "own-picture-stop-verdict.json",
        ],
        "requiredWitness": "Dispatch accepted this attempt in the selected mode; the first process logged one successful typed-input submission while its busy turn ran (Steer grows the typed queue; Aside does not); the resumed process neither accepted nor submitted it again and asked for its own picture; both companions were received and unsettled before the Stop; the picture was still held when the Stop's outcome was read",
        "requiredFaults": ["while the picture is held: no durable Stop outcome", "after the picture loads: the returned card escaped"],
        "requiredCounter": "counter-proof.json: a new message of the person has one row and one effect",
        "retry": "the control sends no Retry once its card escaped, since a Retry in the same mode is then a repeat; the positive product must have retry-after-replay.json with one row and a model request: submitted is a card with at most one effect, never-submitted is the person's own turn with one effect",
        "notQualified": [
            "a refused run", "a verdict without both required faults", "a failure of prepare or of a companion alone",
            "a store, network or host error after the Stop without the required faults", "a missing verdict",
            "a missing or failed counter proof",
            "a Stop row whose no-Stop companion of the same store and mode is not green",
        ],
        "productMutation": None,
        "notRun": True,
    }
    (args.out / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")
    print(json.dumps(manifest, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(dest="action", required=True)
    registration = actions.add_parser("register")
    registration.add_argument("lib", type=Path)
    control = actions.add_parser("old-control")
    control.add_argument("--repo", type=Path, required=True)
    control.add_argument("--driver", required=True)
    control.add_argument("--positive-product", required=True)
    control.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    if args.action == "register":
        wire(args.lib)
    else:
        old_control(args)


if __name__ == "__main__":
    main()
