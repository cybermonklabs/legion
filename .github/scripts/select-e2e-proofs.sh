#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."

python3 <<'PY'
import collections
import json
import os
import pathlib

LIST_FILE = ".github/e2e-scripts.json"
PROOF_DIR = "scripts/e2e"
# The events e2e.yaml starts on: a dispatch of one proof, and the nightly.
EVENTS = ("workflow_dispatch", "schedule")

Key = collections.namedtuple("Key", "name kind holds carry")


def a_string(value):
    return isinstance(value, str)


def a_boolean(value):
    return isinstance(value, bool)


def a_whole_number(value):
    # Python counts a boolean as an int, and `"timeout_minutes": true` is no limit.
    return isinstance(value, int) and not isinstance(value, bool)


def a_list_of_strings(value):
    return isinstance(value, list) and all(isinstance(item, str) for item in value)


def as_given(value):
    return value


# The matrix e2e.yaml's proof job runs: one line per key a hosted row gives it, with the kind of
# value that key holds and how the entry carries it. This is the one list of those keys. A key
# added here is a key every hosted row must then carry, with a value of that kind.
MATRIX = (
    Key("script", "a string", a_string, as_given),
    Key("go_version_file", "a string", a_string, as_given),
    Key("apt", "a list of strings", a_list_of_strings, " ".join),
    Key("bun", "a boolean", a_boolean, as_given),
    Key("omp", "a boolean", a_boolean, as_given),
    Key("jj", "a boolean", a_boolean, as_given),
    Key("evidence_variable", "a string", a_string, as_given),
    Key("timeout_minutes", "a whole number", a_whole_number, as_given),
)

# What each list holds, and the order the rows are read in.
LISTS = {
    "hosted": "one row for every scripts/e2e/*.sh a GitHub-hosted runner can run",
    "elsewhere": "one row for every other scripts/e2e/*.sh, with the needs its own header states",
}

KINDS = {
    dict: "an object",
    list: "a list",
    str: "a string",
    bool: "a boolean",
    int: "a whole number",
    float: "a number",
    type(None): "null",
}


def kind_of(value):
    return KINDS.get(type(value), "a value this script cannot name")


def refuse(*problems, about=LIST_FILE):
    """Print one error line per problem, and fail. `about` is the file a reader must open."""
    prefix = f"::error file={about}::" if about else "::error::"
    for problem in problems:
        print(f"{prefix}{problem}")
    raise SystemExit(1)


event = os.environ.get("EVENT", "")
output = os.environ.get("GITHUB_OUTPUT", "")
if not event:
    refuse("EVENT is empty. Give this script the event that started the run, as e2e.yaml's "
           "select job does.", about=None)
if event not in EVENTS:
    refuse(f"EVENT is {event!r}, and e2e.yaml starts on {' and '.join(EVENTS)} alone. Give this "
           f"script one of those, as e2e.yaml's select job does.", about=None)
if not output:
    refuse("GITHUB_OUTPUT is empty. Give this script the file to write the matrix to, as a "
           "GitHub runner does.", about=None)

try:
    text = pathlib.Path(LIST_FILE).read_text(encoding="utf-8")
except OSError as error:
    refuse(f"this script cannot read the file ({error.strerror}). Write it as an object with a "
           f'"hosted" list and an "elsewhere" list.')

try:
    data = json.loads(text)
except json.JSONDecodeError as error:
    refuse(f"this file is no JSON: {error}. Fix the syntax at that line.")

if not isinstance(data, dict):
    refuse(f"this file holds {kind_of(data)} at the top level. Write an object with a "
           f'"hosted" list and an "elsewhere" list.')

problems = [f'this file has no "{name}" list. Write "{name}" as a list of rows, {remedy}.'
            for name, remedy in LISTS.items() if not isinstance(data.get(name), list)]
if problems:
    refuse(*problems)

# Each list by script name, as the rest of this script reads it, and every row the shape of a row.
rows = {name: {} for name in LISTS}
problems = []
for name in LISTS:
    for index, row in enumerate(data[name]):
        if not isinstance(row, dict):
            problems.append(f"{name}[{index}] is {kind_of(row)}, not an object. Write every row "
                            f'as an object whose "script" names a file of {PROOF_DIR}/.')
            continue
        if not isinstance(row.get("script"), str):
            problems.append(f'{name}[{index}] has no "script" string. Give the row a "script" '
                            f"naming a file of {PROOF_DIR}/.")
            continue
        rows[name][row["script"]] = row

every_key = ", ".join(key.name for key in MATRIX)
for script, row in rows["hosted"].items():
    missing = [key.name for key in MATRIX if key.name not in row]
    if missing:
        problems.append(f"hosted row {script} lacks {', '.join(missing)}. Add each one: the "
                        f"matrix e2e.yaml's proof job runs reads {every_key}.")
    for key in MATRIX:
        if key.name in row and not key.holds(row[key.name]):
            problems.append(f"hosted row {script} has {key.name} {row[key.name]!r}, which is not "
                            f"{key.kind}. Write {key.name} as {key.kind}.")

# dispatch_only and head_worker_image are keys a row may leave out, and the matrix carries neither:
# head_worker_image is this run's own output, which e2e.yaml's head-worker-image job reads.
for script, row in rows["hosted"].items():
    if "dispatch_only" in row and not a_boolean(row["dispatch_only"]):
        problems.append(f"hosted row {script} has dispatch_only {row['dispatch_only']!r}, which is not "
                        f"a boolean. Write dispatch_only as a boolean, or leave it out.")
    if "head_worker_image" in row and not a_boolean(row["head_worker_image"]):
        problems.append(f"hosted row {script} has head_worker_image {row['head_worker_image']!r}, which "
                        f"is not a boolean. Write head_worker_image as a boolean, or leave it out.")
    elif row.get("head_worker_image") is True and row.get("dispatch_only") is not True:
        problems.append(f"hosted row {script} has head_worker_image true, and its dispatch_only is not "
                        f"true: only a dispatch at a branch's head builds the image, and the nightly, "
                        f"which runs main's head, builds none. Set dispatch_only to true, or leave "
                        f"head_worker_image out.")

for script, row in rows["elsewhere"].items():
    if not isinstance(row.get("needs"), str) or not row["needs"].strip():
        problems.append(f"elsewhere row {script} has no needs text. Write what the script's own "
                        f"header says it needs: e2e.yaml prints that text when it refuses this "
                        f"script.")

if problems:
    refuse(*problems)

hosted = rows["hosted"]
elsewhere = rows["elsewhere"]
listed = set(hosted) | set(elsewhere)
present = sorted(found.name for found in pathlib.Path(PROOF_DIR).glob("*.sh"))

problems = [
    f"{PROOF_DIR}/{name} is in neither list: add it to `hosted` with what a job must "
    f"give it, or to `elsewhere` with what its own header says it needs"
    for name in present
    if name not in listed
] + [
    f"this file names {name}, and {PROOF_DIR}/ does not hold it: delete its row"
    for name in sorted(listed)
    if name not in present
]
if problems:
    refuse(*problems)

if event == "workflow_dispatch":
    asked = os.environ.get("REQUESTED", "").strip()
    name = asked if asked.endswith(".sh") else f"{asked}.sh"
    if name in elsewhere:
        refuse(f"{PROOF_DIR}/{name} is on the elsewhere list of {LIST_FILE}, so this workflow runs "
               f"it nowhere. It needs {elsewhere[name]['needs']}.", about=None)
    if name not in hosted:
        refuse(f"{PROOF_DIR}/{name} is no proof a GitHub-hosted runner can run. Name one of: "
               f"{', '.join(sorted(hosted))}.", about=None)
    chosen = [hosted[name]]
else:  # schedule, the nightly
    chosen = [hosted[name] for name in sorted(hosted) if not hosted[name].get("dispatch_only", False)]

proofs = []
for row in chosen:
    entry = {key.name: key.carry(row[key.name]) for key in MATRIX}
    entry["proof"] = entry["script"][: -len(".sh")]
    proofs.append(entry)

head_worker_image = any(row.get("head_worker_image", False) for row in chosen)

with open(output, "a", encoding="utf-8") as out:
    out.write(f"proofs={json.dumps(proofs)}\n")
    out.write(f"head_worker_image={json.dumps(head_worker_image)}\n")
print(f"{len(proofs)} proof(s): {', '.join(row['script'] for row in proofs)}")
PY
