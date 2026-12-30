"""Cut one snapshot of way A's model into the files of tests/models/way-a, or check files that were cut before.

usage: python3 -I split-model.py [--verify] <snapshot.qnt> <sha256 of the snapshot> <repository>

It reads beside itself: clean-comments.py and rewrites.txt (comments), faults.txt (each planted fault with its runs),
refused.txt (where the form refuses a fault's step), sessions.txt (scripts for one session, and their text for two),
skipped.txt (runs that the repository leaves out), own-runs.qnt (runs of planted faults that the source lacks), groups.txt (the test files of the core's runs), searches.json (the manifest's models, and how many faults and runs
one part of a module's scripts holds) and readme.md (the README around its tables).
It writes the model's files, the fault patches, the README and parts.json in tests/models/way-a, the models of
tests/models/manifest.json whose ids start with way-a-, and tests/models/way_a_legs.bzl.
It finds each part by its module's name. It writes nothing when the snapshot has another sha256, when a fault or a
module has no place, or when a replacement does not match. --verify compares each definition in the repository's files
with the snapshot's, comments left out, prints every difference that the cut makes, and fails on any other.
"""
import collections
import hashlib
import json
import math
import os
import re
import subprocess
import sys
import tempfile
import textwrap

HERE = os.path.dirname(os.path.abspath(__file__))
DIR = "tests/models/way-a"
FAULTS = "waFault"
CORE = "wayA"
SEARCHES = "way_a_searches.qnt"
MODE = re.compile(r'(  pure val MODE = )"(batch|single-own)"')
SUFFIX = {"wayABehindRuns": "Behind", "wayARowRuns": "Row", "wayAStaysRuns": "Stays", "wayARecoveryRuns": "Rec"}
TOKEN = re.compile(r'"[^"]*"|[A-Za-z_]\w*(?:::\w+)*|\d+|\s+|.', re.S)
DEF = re.compile(r"^  (?:pure )?(run|action|val|def|var|const|type|temporal|assume|nondet)\s+(\w+)")
WIDTH = 120


def fail(text):
    sys.exit("split-model: " + text)


def bare(text):
    return re.sub(r"//[^\n]*", "", text)


def tokens(text):
    return [t for t in TOKEN.findall(bare(text)) if not t.isspace()]


def snake(module):
    return re.sub(r"(?<=[a-z])(?=[A-Z])|(?<=A)(?=[A-Z][a-z])", "_", module).lower()


def file_of(module):
    return "way_a_fault.qnt" if module == FAULTS else snake(module) + ".qnt"


Def = collections.namedtuple("Def", "kind name comment text")


class Module:
    def __init__(self, name, comment, lines):
        self.name, self.comment = name, comment
        self.text = "\n".join(lines)
        self.imports = [l for l in lines if re.match(r"^  import ", l)]
        self.on = [re.match(r"^  import (\w+)", l).group(1) for l in self.imports]
        self.defs, held = [], []
        body, i = lines[1:-1], 0
        while i < len(body):
            line = body[i]
            if re.match(r"^  import ", line):
                i += 1
                continue
            head = DEF.match(line)
            if not head:
                if line.strip() and not re.match(r"^\s*//", line):
                    fail(f"{name}: cannot read the line {line!r}")
                held.append(line)
                i += 1
                continue
            j = i + 1
            depth = bare(line).count("{") - bare(line).count("}")
            while j < len(body) and (depth > 0 or re.match(r"^ {3,}\S", body[j]) and not re.match(r"^\s*//", body[j])
                                     or re.match(r"^  [}\])]", body[j]) or re.match(r"^ {3,}//", body[j])):
                depth += bare(body[j]).count("{") - bare(body[j]).count("}")
                j += 1
            self.defs.append(Def(head.group(1), head.group(2), held, "\n".join(body[i:j])))
            held, i = [], j
        self.vars = [d.name for d in self.defs if d.kind == "var"]


def modules(source):
    lines, out, held, i = source.split("\n"), [], [], 0
    while i < len(lines):
        head = re.match(r"^module (\w+)", lines[i])
        if not head:
            held.append(lines[i])
            i += 1
            continue
        j = i + 1
        while not lines[j].startswith("}"):
            j += 1
        while held and not held[0].strip():
            held.pop(0)
        while held and not held[-1].strip():
            held.pop()
        out.append(Module(head.group(1), held, lines[i:j + 1]))
        held, i = [], j + 1
    if any(l.strip() for l in held):
        fail("text after the last module")
    return out


def table(name, width):
    rows = []
    for line in open(os.path.join(HERE, name)).read().split("\n"):
        if line.strip() and not line.startswith("#"):
            row = [c.strip() for c in line.split(" | ")]
            rows.append(row + [""] * (width - len(row)))
    return rows


def steps(text):
    """Split a chain into its first part and the arguments of its calls: [first, (name, argument), ...]."""
    out, depth, start, i, quoted = [], 0, 0, 0, False
    while i < len(text):
        c = text[i]
        if c == '"':
            quoted = not quoted
        if not quoted:
            call = re.match(r"\.(then|expect)\(", text[i:]) if depth == 0 else None
            if call:
                if not out:
                    out.append(text[start:i].strip())
                j, d = i + call.end(), 1
                q = False
                while d:
                    if text[j] == '"':
                        q = not q
                    if not q:
                        d += text[j] in "([{"
                        d -= text[j] in ")]}"
                    j += 1
                out.append((call.group(1), text[i + call.end():j - 1].strip()))
                i = start = j
                continue
            depth += c in "([{"
            depth -= c in ")]}"
        i += 1
    if text[start:].strip():
        out.append(text[start:].strip())
    return out


def one_line(text):
    return re.sub(r"\s*\n\s*", " ", text)


def chain(first, rest, indent):
    """Lay out a chain within the line's width."""
    lines, line = [], indent + one_line(first)
    for name, argument in rest:
        piece = f".{name}({one_line(argument)})"
        if len(line) + len(piece) > WIDTH or name == "expect" and lines:
            lines.append(line)
            line = indent + "  " + piece
        else:
            line += piece
    return "\n".join(lines + [line])


def broken(run, prop, holds):
    """The property that a fault's run names, from what the run expects on the fault's copy."""
    expects = steps(run.text.split("=", 1)[1])[-1]
    if prop:
        return prop
    if expects[0] != "expect":
        fail(f"{run.name}: no expectation at its end")
    for name in re.findall(r"\bnot\((\w+)\)", expects[1]):
        if name in holds:
            return name
    return ""


def turn(run, fault, prop, refused):
    """A fault's run ends with the property broken. Turned, it ends with the property: it passes on the form and fails
    on the fault's copy. Where the form refuses a step of the fault, only the fault's copy takes it and what follows."""
    head, body = run.text.split("=", 1)
    parts = steps(body)
    rest = parts[1:-1]
    first = parts[0]
    if refused:
        marker, other = refused
        if marker == "*":
            whole = chain(first, rest, "").replace("\n", " ")
            first, rest = f'if (FAULT == "{fault}") {re.sub(r" +(?=[.]then[(])", "", re.sub(r" +", " ", whole))} else {other}', []
            first = "(" + first + ")"
        else:
            marker, _, nth = marker.partition("#")
            at = [n for n, (_, a) in enumerate(rest) if one_line(a).startswith(marker)][int(nth or 1) - 1:]
            if not at:
                fail(f"{run.name}: no step {marker}")
            tail = rest[at[0]:]
            taken = re.sub(r" +(?=\.then\()", "", re.sub(r" +", " ", chain(tail[0][1], tail[1:], "").replace("\n", " ")))
            rest = rest[:at[0]] + [("then", f'if (FAULT == "{fault}") {taken} else noStep')]
    text = chain(first, rest + [("expect", prop)], "    ")
    short = f"{head.rstrip()} = {text.strip()}"
    if "\n" not in text and len(short) <= WIDTH:
        return short
    return f"{head.rstrip()} =\n{wrap_code(text)}"


def wrap_code(text):
    out = []
    for line in text.split("\n"):
        while len(line) > WIDTH:
            indent = re.match(r" *", line).group(0)
            cut = max(line.rfind(".then(", 0, WIDTH), line.rfind(" else ", 0, WIDTH))
            if cut <= len(indent) + 8:
                break
            out.append(line[:cut].rstrip())
            line = indent + "  " + line[cut:].strip()
        out.append(line)
    return "\n".join(out)


def rename(name, suffix):
    if name.endswith("Test"):
        return name
    if suffix and name.endswith(suffix) or name.endswith(("Single", "Finding", "Row")):
        return name + "Test"
    return name


def renamed(source):
    """A rewrite for each comment's name of a run that the test files give another name."""
    comments = "\n".join(re.findall(r"(?m)^\s*//(.*)$", source))
    for m in modules(source):
        for d in m.defs if m.name.endswith("Runs") else []:
            new = rename(d.name, SUFFIX.get(m.name))
            if d.kind == "run" and new != d.name and re.search(rf"\b{d.name}\b", comments):
                yield f"{d.name} => {new}\n"


def for_two_sessions(source, say=lambda text: None):
    """The source with the scripts of sessions.txt written for the two sessions of SESSIONS."""
    byname = {d.name: d for m in modules(source) for d in m.defs}
    for name, old, new in table("sessions.txt", 3):
        if name not in byname or source.count(byname[name].text) != 1:
            fail(f"sessions.txt: {name} is not one definition of the snapshot")
        new = new.replace("\\n", "\n")
        form = r"\s*".join(map(re.escape, re.findall(r"\S+?(?=[.]then|$)|\S+", old)))
        text, count = re.subn(rf" *{form}" if new[0] == "\n" else form, lambda _: new, byname[name].text)
        if count != 1:
            fail(f"sessions.txt: {name} holds {old!r} {count} times")
        source = source.replace(byname[name].text, text)
        say(f"for two sessions: {name} has {' '.join(new.split())} for {old}")
    return source


def own_runs():
    """The runs of own-runs.qnt with the fault and the property that each belongs to, and the text of them all."""
    text, own = open(os.path.join(HERE, "own-runs.qnt")).read(), {}
    text = text[text.index("\n\n") + 2:].rstrip("\n")
    for d in modules("module own {\n" + text + "\n}\n")[0].defs:
        faults = re.findall(r"^  // Fault ([a-z0-9-]+):", "\n".join(d.comment), re.M)
        props = re.findall(r"\.expect\((\w+)\)$", d.text)
        if d.kind != "run" or len(faults) != 1 or len(props) != 1:
            fail(f"own-runs.qnt: {d.name} does not name one fault in its comment and expect one property at its end")
        own[d.name] = (faults[0], props[0])
    return own, text


def with_own_runs(source):
    """The source with the runs of own-runs.qnt at the end of the core's runs."""
    return re.sub(rf"(?ms)^(module {CORE}Runs \{{\n.*?)^\}}$", lambda m: m[1] + "\n" + own_runs()[1] + "\n}", source, count=1)


def cut(source):
    """The files that the snapshot's cleaned text becomes: {file: text}, with what the manifest needs to know."""
    mods = modules(source)
    byname = {m.name: m for m in mods}
    if FAULTS not in byname or CORE not in byname:
        fail(f"no module {FAULTS} or no module {CORE}")
    root = {}

    def rooted(name):
        if name not in byname:
            fail(f"no module {name}")
        if name not in root:
            on = [i for i in byname[name].on if i != FAULTS]
            if len(on) > 1:
                fail(f"{name} imports {on}: it has no single part")
            root[name] = rooted(on[0]) if on else name
        return root[name]

    for m in mods:
        rooted(m.name)
    core = byname[CORE]
    found = MODE.findall(core.text)
    if len(found) != 1:
        fail(f"{CORE} has {len(found)} values of MODE to set, not one")
    core.text = MODE.sub(r'\1"single-own"', core.text)

    header = byname[FAULTS].comment
    gap = header.index("") if "" in header else 0
    header, byname[FAULTS].comment = header[:gap], header[gap + 1:]

    def home(name):
        """The file of a module. Quint flattens each module of a file, so the core stands alone in its own."""
        return SEARCHES if root[name] == CORE != name else file_of(root[name])

    texts, order = {}, collections.OrderedDict()
    for m in mods:
        if not m.name.endswith("Runs"):
            order.setdefault(home(m.name), []).append(m)
    for name, ms in order.items():
        ms.sort(key=lambda m: m.name != root[m.name])
        out = ["// -*- mode: Bluespec; -*-"] + ([l for l in header if "-*-" not in l] + [""] if name == file_of(CORE) else [])
        for m in ms:
            text = m.text
            for on in m.on:
                if home(on) != home(m.name):
                    text = re.sub(rf"(?m)^(  import {on}\.\*)$", rf'\1 from "./{home(on)[:-4]}"', text)
            out += m.comment + [text, ""]
        texts[name] = "\n".join(out).rstrip("\n") + "\n"

    code = bare(source)
    named = set(re.findall(r'FAULT\s*(?:==|!=)\s*"([a-z0-9-]+)"', code))
    for group in set(re.findall(r"\b(\w+)\.contains\(FAULT\)", code)):
        members = re.findall(rf"\bpure val {group}\b[^=]*= Set\(([^()]*)\)", code)
        if len(members) != 1:
            fail(f"{group} names faults and is not one set of names")
        named |= set(re.findall(r'"([a-z0-9-]+)"', members[0]))
    named = sorted(named)
    rows = {r[0]: r for r in table("faults.txt", 5)}
    if sorted(rows) != named:
        fail(f"faults.txt lacks {sorted(set(named) - set(rows))} and has {sorted(set(rows) - set(named))} too many")
    refused = {r[0]: (r[1], r[2]) for r in table("refused.txt", 3)}
    fault_of, added, chosen = {}, collections.defaultdict(list), {}
    for name, _, tests, _, _ in rows.values():
        for t in tests.split():
            if ">" in t:
                added[t.split(">")[0]].append((name, t.split(">")[1]))
                continue
            if "=" in t:
                t, chosen[t.split("=")[0]] = t.split("=")
            if t in fault_of:
                fail(f"{t} belongs to {fault_of[t]} and to {name}")
            fault_of[t] = name

    skipped = {r[0] for r in table("skipped.txt", 2)}
    left = skipped - {d.name for m in mods for d in m.defs}
    if left:
        fail(f"skipped.txt names runs that the snapshot lacks: {sorted(left)}")
    groups = [(r[0], re.compile(r[1])) for r in table("groups.txt", 2)]
    spec = json.load(open(os.path.join(HERE, "searches.json")))
    own = own_runs()[0]
    turned, tests_in, owned, unused = {}, collections.OrderedDict(), collections.defaultdict(list), set(refused)
    for m in mods:
        if not m.name.endswith("Runs"):
            continue
        base, holds = byname[root[m.name]], {d.name for d in byname[root[m.name]].defs if d.kind == "val"}
        holds |= {d.name for d in m.defs if d.kind == "val"}
        runs = [d for d in m.defs if d.kind == "run"]
        parts = collections.OrderedDict()
        if m.name == CORE + "Runs":
            for d in runs:
                group = next((g for g, p in groups if p.search(d.name)), None)
                if not group:
                    fail(f"groups.txt has no place for {d.name}")
                parts.setdefault(f"way_a_{group}_test", []).append(d)
        else:
            parts[snake(m.name[:-4]) + "_test"] = runs
        pieces = collections.OrderedDict()
        for name, defs in parts.items():
            out = []
            for d in defs:
                if d.name in skipped:
                    continue
                new, fault = rename(d.name, SUFFIX.get(m.name)), fault_of.get(d.name)
                text = d.text
                if d.name in own:
                    fault, prop = own[d.name]
                    if fault not in rows or prop not in holds:
                        fail(f"own-runs.qnt: {d.name}: no fault {fault} or no property {prop}")
                    turned[f"{m.name}.{d.name}"] = (fault, prop, new, name)
                elif fault:
                    prop = chosen[d.name] if chosen.get(d.name) in holds else broken(d, rows[fault][3], holds)
                    if not prop or rows[fault][4]:
                        turned[f"{m.name}.{d.name}"] = (fault, "", new, name)
                        unused.discard(d.name)
                        continue
                    text = turn(d, fault, prop, refused.get(d.name))
                    unused.discard(d.name)
                    turned[f"{m.name}.{d.name}"] = (fault, prop, new, name)
                text = re.sub(rf"^  run {d.name}\b", f"  run {new}", text)
                out.append(Def("run", new, d.comment, text))
                for other, prop in added.pop(d.name, []):
                    if prop not in holds:
                        fail(f"{d.name}: no property {prop} for {other}")
                    more = re.sub(r"(Case\w*|Fault\w*)?Test$", "", new) + "".join(w.capitalize() for w in other.split("-")) + "Test"
                    parts_of = steps(d.text.split("=", 1)[1])
                    out.append(Def("run", more, [f'  // Fault "{other}" breaks {prop} in the same steps.'],
                                   f"  run {more} =\n" + chain(parts_of[0], parts_of[1:-1] + [("expect", prop)], "    ")))
                    turned[f"{m.name}.{d.name}>{other}"] = (other, prop, more, name)
            faults = {new: (fault, prop) for fault, prop, new, where in turned.values() if where == name and prop}
            models = [e for e in spec["models"] if name[6:-5] in e["tests"]]
            if out and not models:
                fail(f"searches.json names no model for {name}")
            of_model = collections.defaultdict(list)
            for d in out:
                prop = faults.get(d.name, ("", ""))[1]
                of_model[next((e["id"] for e in models if not prop or prop in e["holds"] or e["holds"] == "core"), "")].append(d)
            if "" in of_model:
                fail(f"no model of {name} holds what these runs break: {[d.name for d in of_model['']]}")
            limit = spec["parts"].get(base.name, spec["parts"]["other"])
            for e in models:
                cuts = parted(of_model[e["id"]], {n: f for n, (f, _) in faults.items()}, limit) if of_model[e["id"]] else []
                file = name[:-5] if e is models[0] else stem(e)
                for n, cut in enumerate(cuts, 1):
                    piece = f"{file}_{n}_test" if len(cuts) > 1 else f"{file}_test"
                    pieces[piece] = cut
                    owned[e["id"]].append(piece)
            at = {d.name: piece for piece, cut in pieces.items() for d in cut}
            for key, (fault, prop, new, where) in turned.items():
                if where == name:
                    turned[key] = (fault, prop, new, at.get(new, name))
        imports, helpers = [f'  import {base.name}.* from "./{file_of(base.name)[:-4]}"'], [d for d in m.defs if d.kind != "run"]
        alone = len(pieces) == 1
        if not alone:
            shared = snake(m.name[:-4]) + "_runs"
            texts[shared + ".qnt"] = lay_out(m.name, imports, helpers, m.comment)
            imports = imports + [f'  import {m.name}.* from "./{shared}"']
        for name, out in pieces.items():
            head, out = list(imports), (helpers if alone else []) + out
            if any("FAULT ==" in d.text for d in out):
                head.append(f'  import {FAULTS}.* from "./way_a_fault"')
            if any("else noStep" in d.text for d in out):
                sets = ", ".join(f"{v}'\0=\0{v}" for v in base.vars)
                out.insert(0, Def("action", "noStep", textwrap.wrap(
                    "Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the "
                    "form this one stands for them.", WIDTH, initial_indent="  // ", subsequent_indent="  // "),
                    "\n".join(textwrap.wrap(f"action noStep: bool = all {{ {sets} }}", WIDTH, initial_indent="  ",
                                            subsequent_indent="    ")).replace("\0", " ")))
            texts[name + ".qnt"] = lay_out(name, head, out, m.comment if alone else [])
            tests_in[name] = m.name
    if added:
        fail(f"faults.txt adds a run to {sorted(added)}, which the snapshot lacks")
    if unused:
        fail(f"refused.txt names runs that no fault has: {sorted(unused)}")
    lost = set(fault_of) - {t.split(".")[1] for t in turned}
    if lost:
        fail(f"faults.txt names runs that the snapshot lacks: {sorted(lost)}")
    return texts, rows, turned, tests_in, owned, byname, root


def parted(runs, faults, limit):
    """Cut the runs of one test file into parts. Quint hands the whole model to its evaluator again for each run, and loads
    it again for each fault, so the number of both decides how long a target takes."""
    units = []
    for d in runs:
        if units and d.comment and "in the same steps" in d.comment[0]:
            units[-1].append(d)
        else:
            mine = next((u for u in units if d.name in faults and faults[d.name] in {faults.get(e.name) for e in u}), None)
            mine.append(d) if mine else units.append([d])
    planted = lambda us: len({faults[d.name] for u in us for d in u if d.name in faults})
    count = lambda us: sum(map(len, us))
    parts = [[] for _ in range(max(1, math.ceil(planted(units) / limit["faults"]), math.ceil(len(runs) / limit["runs"])))]
    for unit in sorted(units, key=lambda u: not planted([u])):
        min(parts, key=lambda us: (planted(us), count(us)) if planted([unit]) else count(us)).append(unit)
    if any(planted(us) > limit["faults"] for us in parts):
        fail(f"a part has more than {limit['faults']} faults")
    return [[d for d in runs if d in sum(us, [])] for us in parts]


def lay_out(name, imports, defs, comment):
    out = ["// -*- mode: Bluespec; -*-"] + comment + [f"module {name} {{"] + imports
    for n, d in enumerate(defs):
        out += ([] if n or d.comment[:1] == [""] else [""]) + d.comment + [d.text]
    return "\n".join(out).rstrip("\n") + "\n}\n"


REPORT = f"{DIR}/private-wait.json"  # The record of a long search, which this script neither writes nor deletes.
PATCH = """{why}
--- a/{path}
+++ b/{path}
@@ -{start},{count} +{start},{count} @@
{body}
"""


def patch(text, fault, why):
    lines = text.rstrip("\n").split("\n")
    at = [i for i, l in enumerate(lines) if l == '  pure val FAULT = "none"']
    if len(at) != 1:
        fail(f"{FAULTS} has {len(at)} lines that set FAULT to none, not one")
    lo, hi = max(0, at[0] - 3), min(len(lines), at[0] + 4)
    body = []
    for i in range(lo, hi):
        body += ["-" + lines[i], f'+  pure val FAULT = "{fault}"'] if i == at[0] else [" " + lines[i]]
    return PATCH.format(why=why, path=f"{DIR}/way_a_fault.qnt", start=lo + 1, count=hi - lo, body="\n".join(body))


def stem(entry):
    return entry.get("family", entry["id"]).replace("-", "_")


def numbered(entry, files):
    """The models of one entry: one for each part of its scripted runs."""
    if not any(re.search(r"_\d+_test$", f) for f in files):
        return [{**entry, "tests": files}]
    return [{**entry, "id": f"{entry['id']}-{n}", "family": entry["id"], "tests": [f],
             "protocol": f"{entry['protocol']} Part {n} of {len(files)} of its scripted runs."} for n, f in enumerate(files, 1)]


def wrapper(entry, byname):
    """The module that a manifest model names: the validator reads the properties in that module's own text."""
    of, search = byname[entry["of"]], entry.get("search")
    source = f'from "./{file_of(of.name)[:-4]}"'
    init, step = entry.get("init", "s::init"), entry.get("step", "s::step")
    if step == "stay":
        step = "all { " + ", ".join(f"m::{v}' = m::{v}" for v in of.vars) + " }"
    out = ["// -*- mode: Bluespec; -*-"]
    named = f"each model {entry['family']}-<number>" if "family" in entry else f"model {entry['id']}"
    out += textwrap.wrap(f"The search of {named} in tests/models/manifest.json: where it starts, how it goes on, and what holds "
                         "at each step.", WIDTH, initial_indent="// ", subsequent_indent="// ")
    out += [f"module {stem(entry)}_checks {{", f"  import {of.name} as m {source}"]
    out += [f"  import {search} as s {source}"] if search else []
    out += textwrap.wrap(f"action init: bool = {init}", WIDTH, initial_indent="  ", subsequent_indent="    ")
    out += textwrap.wrap(f"action step: bool = {step}", WIDTH, initial_indent="  ", subsequent_indent="    ")
    known = {d.name for d in of.defs if d.kind == "val"}
    for prop in entry["holds"]:
        if prop not in known:
            fail(f"{entry['id']}: {of.name} has no property {prop}")
        out.append(f"  val {prop}: bool = m::{prop}")
    out.append("}")
    return "\n".join(out) + "\n"


def whole(entry, byname):
    """The module that TLC searches whole, in a file of its own: Quint flattens every module of a file, and it cannot flatten
    the named import of the model in the checks module."""
    name = byname[entry["of"]].name
    out = ["// -*- mode: Bluespec; -*-", f"// The start of model {entry['id']} with the steps that TLC searches whole.",
           "// Quint cannot flatten a named import of the model, so the first module imports it whole, and the searched module",
           "// defines each property by its own name.",
           f"module {stem(entry)}_steps_tlc {{", f'  import {name}.* from "./{file_of(name)[:-4]}"']
    out += [f"  action whole{part.capitalize()}: bool = {entry['tlc'][part]}" for part in ("init", "step")]
    out += [f"  val whole{prop}: bool = {prop}" for prop in entry["holds"]]
    out += ["}", "", f"module {stem(entry)}_tlc {{", f"  import {stem(entry)}_steps_tlc.*"]
    out += [f"  action {part}: bool = whole{part.capitalize()}" for part in ("init", "step")]
    out += [f"  val {prop}: bool = whole{prop}" for prop in entry["holds"]] + ["}"]
    return "\n".join(out) + "\n"


def catalogue(rows, turned, tests_in, owned, byname, texts):
    """The manifest's models with their faults; adds each model's wrapper to the texts."""
    spec = json.load(open(os.path.join(HERE, "searches.json")))
    placed, out, legs = {}, [], []
    covered = set()
    for entry in [part for entry in spec["models"] for part in numbered(entry, owned[entry["id"]])]:
        if entry["holds"] == "core":
            entry["holds"] = spec["core"]
        of, tests = entry["of"], entry["tests"]
        covered |= set(tests)
        if any(d.name == "init" for d in byname[of].defs):
            main, module = file_of(of), of
        else:
            main, module = f"{stem(entry)}_checks.qnt", f"{stem(entry)}_checks"
            texts[main] = wrapper(entry, byname)
            if "tlc" in entry:
                texts[f"{stem(entry)}_tlc.qnt"] = whole(entry, byname)
        faults = []
        for fault in rows:
            runs = collections.OrderedDict()
            for _, (f, prop, new, where) in turned.items():
                if f == fault and where in tests and prop in entry["holds"]:
                    runs.setdefault(prop, []).append(new)
            if fault in placed or not runs:
                continue
            prop = min(runs, key=entry["holds"].index)
            placed[fault] = (entry["id"], prop, runs[prop])
            faults.append({"name": fault, "patch": f"{DIR}/faults/{fault}.patch", "violates": prop, "tests": runs[prop]})
        for fault, prop in entry.get("searched", {}).items():
            if fault not in rows or prop not in entry["holds"]:
                fail(f"{entry['id']}: no fault {fault} or no property {prop}")
            if fault in placed:
                fail(f"{entry['id']}: {placed[fault][0]} already has the fault {fault}")
            placed[fault] = (entry["id"], prop, [])
            faults.append({"name": fault, "patch": f"{DIR}/faults/{fault}.patch", "violates": prop})
        bounds = {k: entry[k] for k in ("samples", "steps") if k in entry}
        seed = entry.get("seed", "0x" + hashlib.sha256(entry["id"].encode()).hexdigest()[:4])
        names = [f["name"] for f in faults]
        if "exhaustive" in entry:
            ci, deep = {"limit": entry.get("limit", "55s"), "exhaustive": entry["exhaustive"]}, {"exhaustive": entry["exhaustive"]}
        else:
            ci = {"limit": entry.get("limit", "55s"), "simulate": {"seed": seed, **bounds}}
            deep = {"simulate": {"samples": bounds["samples"] * (1 if entry.get("step") == "stay" else 100), "steps": bounds["steps"]}}
            if "tlc" in entry:
                ci["exhaustive"] = deep["exhaustive"] = {"main": f"{stem(entry)}_tlc.qnt", "module": f"{stem(entry)}_tlc",
                                                         **{k: v for k, v in entry["tlc"].items() if k not in ("init", "step")}}
            if of == CORE:
                ci["legs"] = [{"name": "types", "stages": ["typecheck"]},
                              {"name": "checks", "stages": ["test", "simulate"]} if tests else {"name": "search", "stages": ["simulate"]}]
        cpus = 2 if "exhaustive" in ci else max(2, min(4, len(names)))
        for leg in ci.get("legs", [{"name": ""}]):
            cpu = {"types": 2, "checks": 4}.get(leg["name"], cpus)
            legs.append((entry["id"] + ("/" + leg["name"] if leg["name"] else ""), cpu, "exhaustive" in ci))
        out.append({
            "id": entry["id"], "kind": "quint", "protocol": entry["protocol"], "owner": spec["owner"], "dir": DIR, "code": spec["code"],
            "quint": {"main": main, "module": module, "tests": [t + ".qnt" for t in tests]},
            "properties": [{"name": p, "kind": "hold"} for p in entry["holds"]],
            "faults": faults, "depths": {"ci": ci, "deep": deep}, "inputs": [],
        })
    if set(tests_in) - covered:
        fail(f"searches.json names no model for {sorted(set(tests_in) - covered)}")
    lost = {f for f, prop, _, _ in turned.values() if prop} - set(placed)
    if lost:
        fail(f"no model of searches.json holds the property that these faults break: {sorted(lost)}")
    return out, placed, legs


def dump(value, indent, key, last):
    """JSON in the repository's layout: a value stands on one line where that fits."""
    pad = "  " * indent
    scalar = lambda x: not isinstance(x, (dict, list))
    small = lambda x: scalar(x) or isinstance(x, list) and all(map(scalar, x))
    text = json.dumps(value, ensure_ascii=False)
    if isinstance(value, dict) and value:
        text = "{ " + ", ".join(f"{json.dumps(k)}: {json.dumps(v, ensure_ascii=False)}" for k, v in value.items()) + " }"
        if indent >= 4 and all(map(small, value.values())) and len(pad + key + text) + (not last) <= WIDTH:
            return text
        items = [f"{json.dumps(k)}: " + dump(v, indent + 1, json.dumps(k) + ": ", n == len(value) - 1) for n, (k, v) in enumerate(value.items())]
        return "{\n" + ",\n".join(pad + "  " + i for i in items) + "\n" + pad + "}"
    if isinstance(value, list) and value and not (all(map(scalar, value)) and len(pad + key + text) + (not last) <= WIDTH):
        if len(value) == 1 and isinstance(value[0], dict):
            one = "[" + dump(value[0], 9, "", True) + "]"
            if "\n" not in one and len(pad + key + one) + (not last) <= WIDTH:
                return one
        items = [dump(v, indent + 1, "", n == len(value) - 1) for n, v in enumerate(value)]
        return "[\n" + ",\n".join(pad + "  " + i for i in items) + "\n" + pad + "]"
    return text


def splice(manifest, entries):
    """The manifest with these models in place of those whose ids start with way-a-, all else untouched."""
    end = "\n    }\n  ]\n}\n"
    if not manifest.endswith(end):
        fail("the manifest does not end as this script expects")
    at = manifest.find(',\n    {\n      "id": "way-a-')
    kept = manifest[:at] if at >= 0 else manifest[:-len("\n  ]\n}\n")]
    if re.search(r'"id": "(?!way-a-)', manifest[len(kept):]):
        fail("another model stands after the first way-a- model")
    return kept + "".join(",\n    " + dump(e, 2, "", True) for e in entries) + "\n  ]\n}\n"


def readme(rows, placed, turned, entries, texts, byname):
    cell = lambda names: ", ".join(f"`{n}`" for n in names)
    parts = ["| File | Modules |", "| --- | --- |"]
    parts += [f"| [`{f}`]({f}) | {cell(re.findall(r'(?m)^module (\w+)', texts[f]))} |" for f in sorted(texts)]
    models = ["| Model | Properties | Search at `ci` | Planted faults |", "| --- | --- | --- | --- |"]
    families = collections.OrderedDict()
    for e in entries:
        families.setdefault(re.sub(r"-\d+$", "", e["id"]), []).append(e)
    for of_family in families.values():
        e, planted = of_family[0], sum(len(e["faults"]) for e in of_family)
        ci = e["depths"]["ci"]
        random = ci.get("simulate", {})
        how = [] if not random else ["the start state"] if random["steps"] == 1 else [f"{random['samples']} runs of {random['steps']} steps"]
        how = ", and ".join(["whole"] * ("exhaustive" in ci) + how)
        ids = " to ".join(f"`{e['id']}`" for e in of_family[::max(1, len(of_family) - 1)])
        how += " for each" if len(of_family) > 1 else ""
        models.append(f"| {ids} | {cell(p['name'] for p in e['properties'])} | {how} | {planted} |")
    faults = ["| Fault | Label | Model | Property that it breaks |", "| --- | --- | --- | --- |"]
    faults += [f"| `{f}` | {rows[f][1]} | `{placed[f][0]}` | `{placed[f][1]}` |" for f in rows if f in placed]
    none = ["| Fault | Label | Why |", "| --- | --- | --- |"]
    none += [f"| `{f}` | {rows[f][1]} | {rows[f][4] or 'No scripted run shows a broken property.'} |" for f in rows if f not in placed]
    text = open(os.path.join(HERE, "readme.md")).read()
    for name, lines in (("parts", parts), ("models", models), ("faults", faults), ("untargeted", none)):
        if text.count(f"@{name}@") != 1:
            fail(f"readme.md needs one @{name}@")
        text = text.replace(f"@{name}@", "\n".join(lines))
    return text


def bazel(legs):
    out = ['"""The parts of the way-a models that ci runs, with the processors that each asks for."""', ""]
    for name, why, tlc in (("WAY_A_LEGS", "", False), ("WAY_A_TLC_LEGS", "# TLC needs Java.", True)):
        out += ([why] if why else []) + [name + " = {"] + [f'    "{i}": ["cpu:{c}"],' for i, c, t in legs if t == tlc] + ["}", ""]
    return "\n".join(out)


def compare(name, old, new, notes):
    a, b = tokens(old), tokens(new)
    if a != b:
        for i, (x, y) in enumerate(zip(a + [""], b + [""])):
            if x != y:
                fail(f"{name} differs at token {i}: {' '.join(a[i - 5:i + 8])!r} against {' '.join(b[i - 5:i + 8])!r}")
    notes[name] = len(a)


def verify(source, texts, repository, turned):
    """Read the committed files anew and compare each definition with the snapshot's own text."""
    snapshot = {m.name: m for m in modules(source)}
    skipped = dict(table("skipped.txt", 2))
    files = {}
    for f in sorted(os.listdir(os.path.join(repository, DIR))):
        if f.endswith(".qnt"):
            for m in modules(open(os.path.join(repository, DIR, f)).read()):
                if m.name in files:
                    fail(f"two files hold {m.name}")
                files[m.name] = (f, m)
    tests = {n: fm for n, fm in files.items() if n.endswith(("_test", "Runs"))}
    checks = {n for n in files if n.endswith(("_checks", "_tlc"))}
    plain = {n for n in snapshot if not n.endswith("Runs")}
    if set(files) - set(tests) - checks != plain:
        fail(f"modules differ: {sorted((set(files) - set(tests) - checks) ^ plain)}")
    counted = 0
    for name in sorted(plain):
        f, m = files[name]
        old, new = snapshot[name], m
        if [re.sub(r" from .*", "", i) for i in new.imports] != old.imports:
            fail(f"{name}: its imports differ")
        if [d.name for d in old.defs] != [d.name for d in new.defs]:
            fail(f"{name}: its definitions differ")
        for a, b in zip(old.defs, new.defs):
            text = a.text
            if name == CORE and a.name == "MODE" and text != b.text:
                print(f"changed: {name}.MODE from {text.split('=')[1].strip()} to {b.text.split('=')[1].strip()}")
                text = MODE.sub(r'\1"single-own"', text)
            compare(f"{name}.{a.name}", text, b.text, {})
            counted += 1
    print(f"{len(plain)} modules hold the same {counted} definitions")
    have = {}
    for n, (f, m) in tests.items():
        for d in m.defs:
            if (d.name in have and d.name != "noStep"):
                have.setdefault("two:" + d.name, d)
            have[(n, d.name)] = d
    same = new = 0
    for m in snapshot.values():
        if not m.name.endswith("Runs"):
            continue
        for d in m.defs:
            if d.kind == "run" and f"{m.name}.{d.name}" in turned:
                new += 1
                continue
            if d.name in skipped:
                print(f"skipped: {m.name}.{d.name}: {skipped[d.name]}")
                continue
            name = rename(d.name, SUFFIX.get(m.name)) if d.kind == "run" else d.name
            hits = [k for k in have if isinstance(k, tuple) and k[1] == name]
            if not any(tokens(re.sub(rf"^  run {d.name}\b", f"  run {name}", d.text)) == tokens(have[k].text) for k in hits):
                fail(f"{m.name}.{d.name}: no test file holds it")
            same += 1
    print(f"the test files hold the same {same} runs and helpers; {new} runs of planted faults are turned:")
    for old, (fault, prop, name, where) in sorted(turned.items(), key=lambda t: t[1]):
        print(f"  {fault}: {old} -> " + (f"{where}.{name} expects {prop}" if prop else "no run: it breaks no property"))


def plan(rows, turned, tests_in, byname, root):
    """Write plan.txt: each fault with its property and runs, or with the test files of its part when it has none."""
    out = []
    of_file = collections.defaultdict(list)
    for name, module in tests_in.items():
        of_file[root[module]].append(name)
    for fault in rows:
        runs = collections.OrderedDict()
        for _, (f, prop, new, where) in turned.items():
            if f == fault and prop:
                runs.setdefault((prop, where), []).append(new)
        for (prop, where), names in runs.items():
            out.append("\t".join([fault, prop, where, "|".join(names)]))
        if not runs:
            homes = sorted({root[m.name] for m in byname.values() if f'"{fault}"' in m.text and not m.name.endswith("Runs")})
            for home in homes:
                out += ["\t".join([fault, "-", where, "-"]) for where in of_file[home]]
    open(os.path.join(HERE, "plan.txt"), "w").write("\n".join(out) + "\n")


def main():
    args = sys.argv[1:]
    check = args[:1] == ["--verify"]
    if len(args) - check != 3:
        sys.exit(__doc__)
    snapshot, want, repository = args[check:]
    raw = open(snapshot, "rb").read()
    sha = hashlib.sha256(raw).hexdigest()
    if sha != want:
        fail(f"{snapshot} has the sha256 {sha}, not {want}")
    with tempfile.TemporaryDirectory() as tmp:
        clean, rewrites = os.path.join(tmp, "clean.qnt"), os.path.join(tmp, "rewrites.txt")
        open(rewrites, "w").write(open(os.path.join(HERE, "rewrites.txt")).read() + "".join(renamed(raw.decode())))
        done = subprocess.run([sys.executable, "-I", os.path.join(HERE, "clean-comments.py"), snapshot, clean, rewrites],
                              capture_output=True, text=True)
        if done.returncode:
            fail("clean-comments.py: " + done.stderr.strip())
        source = with_own_runs(for_two_sessions(open(clean).read()))
    texts, rows, turned, tests_in, owned, byname, root = cut(source)
    entries, placed, legs = catalogue(rows, turned, tests_in, owned, byname, texts)
    texts = {name: texts[name] for name in sorted(texts)}
    out = {f"{DIR}/{name}": text for name, text in texts.items()}
    for fault, (_, prop, _) in placed.items():
        out[f"{DIR}/faults/{fault}.patch"] = patch(texts[file_of(FAULTS)], fault, f"Fault {rows[fault][1]}, `{fault}`, is planted, and {prop} breaks.")
    out[f"{DIR}/README.md"] = readme(rows, placed, turned, entries, texts, byname)
    out[f"{DIR}/parts.json"] = dump({"snapshot": sha, "files": [
        {"name": n, "sha256": hashlib.sha256(t.encode()).hexdigest(), "modules": re.findall(r"(?m)^module (\w+)", t)}
        for n, t in texts.items()]}, 0, "", True) + "\n"
    out["tests/models/manifest.json"] = splice(open(os.path.join(repository, "tests/models/manifest.json")).read(), entries)
    out["tests/models/way_a_legs.bzl"] = bazel(legs)
    folder = os.path.join(repository, DIR)
    have = {os.path.relpath(os.path.join(at, f), repository) for at, _, files in os.walk(folder) for f in files} - {REPORT}
    if check:
        for name, text in out.items():
            if name not in have and name.startswith(DIR) or open(os.path.join(repository, name)).read() != text:
                fail(f"{name} is not what this script writes from the snapshot")
        if have - set(out):
            fail(f"files that this script does not write: {sorted(have - set(out))}")
        verify(with_own_runs(for_two_sessions(raw.decode(), print)), texts, repository, turned)
        return
    os.makedirs(os.path.join(folder, "faults"), exist_ok=True)
    for name in have:
        os.remove(os.path.join(repository, name))
    for name, text in out.items():
        open(os.path.join(repository, name), "w").write(text)
    print(f"wrote {len(texts)} model files, {len(entries)} manifest models with {len(placed)} faults, {len(legs)} test targets")
    plan(rows, turned, tests_in, byname, root)


if __name__ == "__main__":
    main()
