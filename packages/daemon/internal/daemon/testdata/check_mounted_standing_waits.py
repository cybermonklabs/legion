#!/usr/bin/env python3
"""Check captured mounted wait reads; --self-test exercises only the checker."""
import argparse
import copy
from datetime import datetime, timezone
import json
import re
import sys


ROWS = {
    "retained": ("position", "attempt"),
    "task": ("taskAttempt", "taskLaunch"),
}


def require(condition, tag):
    if not condition:
        raise ValueError(tag)


def timestamp(value):
    match = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)", value)
    require(match is not None, "timestamp-format")
    second, fraction, offset = match.groups()
    instant = datetime.fromisoformat(second + offset.replace("Z", "+00:00"))
    return instant.astimezone(timezone.utc), (fraction or "").ljust(9, "0")


def normalized(row, kind):
    names = ("id", "issue", "generation", "kind", "task", "claim", "waitingOn", *ROWS[kind])
    return tuple(row[k] for k in names) + tuple(timestamp(row[k]) for k in ("declaredAt", "wakeAt"))


def read_issue(view, want, unavailable, tag):
    require(view.get("key") == tag[0], "wrong-issue")
    require(view.get("taskWaitsUnavailable", False) is unavailable, "unavailable-versus-empty")
    if not unavailable:
        require("taskWaitsUnavailable" not in view, "spurious-unavailable-key")
    observed = view.get("waits", [])
    ids = [row["id"] for row in observed]
    require(len(ids) == len(set(ids)) and set(ids) == {w["id"] for w in want}, "standing-identities")
    for row in observed:
        expected = next(w for w in want if w["id"] == row["id"])
        kind = "task" if expected["kind"] == "task" else "retained"
        try:
            matches = normalized(row, kind) == normalized(expected, kind)
        except (KeyError, TypeError, ValueError):
            matches = False
        require(matches, "standing-fields")
        if tag[1] == "older":
            require("taskAttempt" not in row and "taskLaunch" not in row, "unsupported-older-wait-key")


def read_text(text, rows, issue, unavailable):
    lines = [line for line in text.splitlines() if line.startswith("wait ")]
    require(len(lines) == len(rows), "plain-wait-count")
    markers = [line for line in text.splitlines() if line == f"task waits unavailable: {issue}"]
    require(len(markers) == int(unavailable), "plain-unavailable-versus-empty")
    for row in rows:
        matches = [line for line in lines if line.startswith(f"wait {row['id']}: ")]
        require(len(matches) == 1, "plain-wait-identity")
        line = matches[0]
        if row["kind"] == "task":
            attempt = f"attempt {row['taskAttempt']} launch {row['taskLaunch']}"
        else:
            attempt = f"{row['kind']} {row['position']} attempt {row['attempt']}"
        prefix = f"wait {row['id']}: {issue} task {row['task']} {attempt}, claim {row['claim']}; declared "
        suffix = f"; {row['waitingOn']}"
        require(line.startswith(prefix) and line.endswith(suffix), "plain-standing-fields")
        declared, sep, wake = line[len(prefix):-len(suffix)].partition("; wake ")
        require(bool(sep), "plain-standing-fields")
        try:
            exact = timestamp(declared) == timestamp(row["declaredAt"]) and timestamp(wake) == timestamp(row["wakeAt"])
        except (TypeError, ValueError):
            exact = False
        require(exact, "plain-wait-time")


def read_dispatch(text, rows, retained_unavailable=False, unclaimed=()):
    sections = {"Retained waits": [], "Task waits": []}
    observed_unavailable = set()
    current = None
    for line in text.splitlines():
        if current and line.startswith("- "):
            sections[current].append(line[2:].split(" · "))
            continue
        current = None
        for name in sections:
            if line == name + ":":
                current = name
                break
            if line.startswith(name + ": "):
                observed_unavailable.add(name)
    require(observed_unavailable == ({"Retained waits"} if retained_unavailable else set()),
            "dispatch-unavailable-versus-empty")
    for name, lines in sections.items():
        expected = [row for row in rows if (row["kind"] == "task") == (name == "Task waits")]
        require(len(lines) == len(expected), "dispatch-wait-count")
        for row in expected:
            matching = [parts for parts in lines if f"wait {row['id']}" in parts]
            require(len(matching) == 1, "dispatch-wait-identity")
            parts = matching[0]
            if name == "Task waits":
                if retained_unavailable:
                    claim = "claim unavailable"
                elif row["id"] in unclaimed:
                    claim = "claim unknown"
                else:
                    claim = f"claim {row['claim']}"
                keys = (row["task"], f"attempt {row['taskAttempt']}", f"launch {row['taskLaunch']}",
                        f"session {row['dispatchSession']}", claim, f"wait {row['id']}")
                if parts[-1] in ("own job: yes", "own job: no"):
                    parts = parts[:-1]
            else:
                keys = (json.dumps(row["task"], ensure_ascii=False), f"{row['kind']} {row['position']} attempt {row['attempt']}",
                        f"claim {row['claim']}", f"wait {row['id']}")
            n = len(keys)
            require(tuple(parts[:n]) == keys and len(parts) == n + 3, "dispatch-standing-fields")
            require(parts[n] == json.dumps(row["waitingOn"], ensure_ascii=False), "dispatch-wait-reason")
            require(parts[n + 1].startswith("declared ") and parts[n + 2].startswith("due "), "dispatch-wait-time-fields")
            try:
                exact = (timestamp(parts[n + 1][9:]) == timestamp(row["declaredAt"])
                         and timestamp(parts[n + 2][4:]) == timestamp(row["wakeAt"]))
            except (TypeError, ValueError):
                exact = False
            require(exact, "dispatch-wait-time")


def read_stage(stage, issue, rows, unavailable=False, dispatch_rows=None, unclaimed=()):
    for surface, view in (("read_record", stage["tool"]["record"]),
                          ("state", stage["state"]["issues"][issue])):
        read_issue(view, rows, unavailable, (issue, surface))
    retained = [row for row in rows if row["kind"] != "task"]
    for view in (stage["olderRecord"], stage["olderState"]["issues"][issue]):
        require("taskWaitsUnavailable" not in view, "unsupported-older-issue-key")
        try:
            read_issue(view, retained, False, (issue, "older"))
        except ValueError as error:
            raise ValueError("older-visibility:" + str(error)) from None
    read_text(stage["plain"], rows, issue, unavailable)
    read_dispatch(stage["dispatchIssue"], rows if dispatch_rows is None else dispatch_rows, unclaimed=unclaimed)


def check_case(case, order):
    common = {
        "issue", "retained", "native", "both", "survivor", "restarted",
        "unavailable", "empty", "dispatchFallbacks",
    }
    extra = (
        {"replacement", "replacementRestart"} if order == "native-first" else
        {"waitReasonVisibility", "foreignWait", "localSibling", "foreignOnly", "foreignWithLocal"}
    )
    require(common | extra <= case.keys(), "missing-required-observation")
    retained, native = case["retained"], case["native"]
    issue = case["issue"]
    require(retained["issue"] == native["issue"] == issue and retained["waitingOn"] == native["waitingOn"]
            and retained["id"] != native["id"] and retained["claim"] != native["claim"]
            and retained["wakeAt"] != native["wakeAt"], "independent-same-reason-population")
    require(retained["kind"] != "task" and native["kind"] == "task", "wrong-wait-sources")
    require(timestamp(retained["declaredAt"]) < timestamp(retained["wakeAt"])
            and timestamp(native["declaredAt"]) < timestamp(native["wakeAt"]), "invalid-declaration-times")
    both = case["both"]
    read_stage(both, issue, (retained, native))
    for outage in case["dispatchFallbacks"]:
        read_dispatch(outage, (native,), retained_unavailable=True)
    require(len(case["dispatchFallbacks"]) == 2, "dispatch-fallback-population")
    survivor = native if order == "retained-first" else retained
    read_stage(case["survivor"], issue, (survivor,))
    require(case["restarted"]["boot"] != both["boot"], "daemon-did-not-restart")
    read_stage(case["restarted"], issue, (survivor,))
    read_stage(case["unavailable"], issue, (retained,), True, (retained, native))
    read_stage(case["empty"], issue, ())
    receipts = [case[stage]["receiptDigest"] for stage in ("both", "survivor", "restarted", "empty")]
    if order == "native-first":
        replacement = case["replacement"]
        standing = case["replacementRestart"]
        require(replacement["id"] != native["id"] and replacement["taskAttempt"] == native["taskAttempt"] and
                replacement["taskLaunch"] == native["taskLaunch"] + 1 and replacement["waitingOn"] != native["waitingOn"] and
                timestamp(replacement["declaredAt"]) < timestamp(replacement["wakeAt"]), "replacement-wait-identity")
        require(standing["boot"] == case["restarted"]["boot"] != case["survivor"]["boot"], "replacement-restart-identity")
        read_stage(standing, issue, (retained, replacement))
        receipts.append(standing["receiptDigest"])
    else:
        privacy = case["waitReasonVisibility"]
        visible_reason = f"the blocker {privacy['blocker']}"
        visible = (dict(retained, waitingOn=visible_reason), dict(native, waitingOn=visible_reason))
        withheld = (dict(retained, waitingOn="Wait reason withheld"), dict(native, waitingOn="Wait reason withheld"))
        read_dispatch(privacy["public"], visible)
        read_dispatch(privacy["owner"], visible)
        require(privacy["blocker"] not in privacy["private"], "private-reason-leaked")
        read_dispatch(privacy["private"], withheld)
        foreign, sibling = case["foreignWait"], case["localSibling"]
        require(foreign["id"] != sibling["id"] and foreign["taskAttempt"] != sibling["taskAttempt"] and
                foreign["claim"] != sibling["claim"], "foreign-sibling-identity")
        read_stage(case["foreignOnly"], issue, (), True, (foreign,), unclaimed={foreign["id"]})
        read_stage(case["foreignWithLocal"], issue, (sibling,), True, (foreign, sibling), unclaimed={foreign["id"]})
    require(receipts[0] and len(set(receipts)) == 1, "historical-import-receipt-changed")


def check(pack):
    require(set(pack) == {"retained-first", "native-first"}, "missing-ending-order")
    for name, case in pack.items():
        check_case(case, name)


def control_input():
    issue = "WAIT-1"
    retained = dict(id="retained-01", issue=issue, generation=7, kind="step", task="legacy-check", position=3, attempt=2,
                    claim="retained-claim", waitingOn="the check result",
                    declaredAt="2000-01-01T00:00:00.123Z", wakeAt="2000-01-01T04:00:00Z")
    native = dict(id="native-02", issue=issue, generation=7, kind="task", task="native-check", taskAttempt="native-attempt-7",
                  taskLaunch=2, claim="native-claim", dispatchSession="native-session", waitingOn="the check result",
                  declaredAt="2000-01-01T01:00:00.456Z", wakeAt="2000-01-01T03:00:00Z")
    replacement = dict(id="native-03", issue=issue, generation=7, kind="task", task="native-check",
                       taskAttempt="native-attempt-7", taskLaunch=3, claim="replacement-claim",
                       dispatchSession="replacement-session", waitingOn="replacement check",
                       declaredAt="2000-01-01T01:01:00.89Z", wakeAt="2000-01-01T03:05:00Z")
    plain = {
        "retained-01": "wait retained-01: WAIT-1 task legacy-check step 3 attempt 2, claim retained-claim; declared 2000-01-01T00:00:00.123Z; wake 2000-01-01T04:00:00Z; the check result",
        "native-02": "wait native-02: WAIT-1 task native-check attempt native-attempt-7 launch 2, claim native-claim; declared 2000-01-01T01:00:00.456Z; wake 2000-01-01T03:00:00Z; the check result",
        "native-03": "wait native-03: WAIT-1 task native-check attempt native-attempt-7 launch 3, claim replacement-claim; declared 2000-01-01T01:01:00.89Z; wake 2000-01-01T03:05:00Z; replacement check",
    }
    dispatch_lines = {
        "retained-01": 'Retained waits:\n- "legacy-check" · step 3 attempt 2 · claim retained-claim · wait retained-01 · "the check result" · declared 2000-01-01T00:00:00.123Z · due 2000-01-01T04:00:00Z',
        "native-02": 'Task waits:\n- native-check · attempt native-attempt-7 · launch 2 · session native-session · claim native-claim · wait native-02 · "the check result" · declared 2000-01-01T01:00:00.456Z · due 2000-01-01T03:00:00Z',
        "native-03": 'Task waits:\n- native-check · attempt native-attempt-7 · launch 3 · session replacement-session · claim replacement-claim · wait native-03 · "replacement check" · declared 2000-01-01T01:01:00.89Z · due 2000-01-01T03:05:00Z',
    }
    fallback_line = dispatch_lines["native-02"].replace("claim native-claim", "claim unavailable")

    def stage(rows, boot=1, unavailable=False):
        new = {"key": issue, "waits": [dict(row) for row in rows]}
        if unavailable:
            new["taskWaitsUnavailable"] = True
        old = {"key": issue, "waits": [dict(row) for row in rows if row["kind"] != "task"]}
        text = [plain[row["id"]] for row in rows]
        if unavailable:
            text.append("task waits unavailable: WAIT-1")
        return {"tool": {"record": copy.deepcopy(new)}, "state": {"issues": {issue: new}},
                "olderRecord": copy.deepcopy(old), "olderState": {"issues": {issue: old}},
                "dispatchIssue": "\n".join(dispatch_lines[row["id"]] for row in ([retained, native] if unavailable else rows)),
                "receiptDigest": "control-receipt", "boot": boot, "plain": "\n".join(text)}

    pack = {
        name: {"issue": issue, "retained": dict(retained), "native": dict(native), "both": stage([retained, native]),
               "survivor": stage([last]), "restarted": stage([last], boot=2), "unavailable": stage([retained], unavailable=True), "empty": stage([]),
               "dispatchFallbacks": ["Retained waits: unavailable\n" + fallback_line] * 2}
        for name, last in (("retained-first", native), ("native-first", retained))
    }
    both_public = pack["retained-first"]["both"]["dispatchIssue"]
    visible = both_public.replace('"the check result"', '"the blocker HIDE-1"')
    pack["retained-first"]["waitReasonVisibility"] = {
        "blocker": "HIDE-1",
        "public": visible,
        "owner": visible,
        "private": both_public.replace('"the check result"', '"Wait reason withheld"'),
    }
    foreign = dict(id="foreign-04", issue=issue, generation=7, kind="task", task="foreign-check",
                   taskAttempt="foreign-attempt", taskLaunch=1, claim="foreign-claim",
                   dispatchSession="foreign-session", waitingOn="external check",
                   declaredAt="2000-01-01T01:02:00.01Z", wakeAt="2000-01-01T04:10:00Z")
    foreign_line = '- foreign-check · attempt foreign-attempt · launch 1 · session foreign-session · claim unknown · wait foreign-04 · "external check" · declared 2000-01-01T01:02:00.01Z · due 2000-01-01T04:10:00Z'
    foreign_only = stage([], boot=2, unavailable=True)
    foreign_only["dispatchIssue"] = "Task waits:\n" + foreign_line
    foreign_with_local = stage([native], boot=2, unavailable=True)
    foreign_with_local["dispatchIssue"] = dispatch_lines["native-02"] + "\n" + foreign_line
    pack["retained-first"].update(foreignWait=foreign, localSibling=native, foreignOnly=foreign_only, foreignWithLocal=foreign_with_local)
    pack["native-first"].update(replacement=replacement, replacementRestart=stage([retained, replacement], boot=2))
    return pack


def self_test():
    def replace_rendered(old, new, stage="both"):
        def mutate(case):
            observed = case[stage]
            require(old in observed["dispatchIssue"], "wrong-control-pattern")
            observed["dispatchIssue"] = observed["dispatchIssue"].replace(old, new, 1)
        return mutate

    def exchange_rendered(first, second, stage):
        def mutate(case):
            observed = case[stage]
            require(first in observed["dispatchIssue"] and second in observed["dispatchIssue"], "wrong-control-pattern")
            observed["dispatchIssue"] = (observed["dispatchIssue"].replace(first, "\0", 1)
                                         .replace(second, first, 1).replace("\0", second, 1))
        return mutate

    def show_fallback_claim(case):
        require("claim unavailable" in case["dispatchFallbacks"][0], "wrong-control-pattern")
        case["dispatchFallbacks"][0] = case["dispatchFallbacks"][0].replace("claim unavailable", "claim native-claim", 1)

    controls = [
        ("first-only", "standing-identities", lambda c: c["both"]["tool"]["record"]["waits"].pop()),
        ("swap-claim", "standing-fields", lambda c: c["both"]["tool"]["record"]["waits"][1].update(claim=c["retained"]["claim"])),
        ("read-time", "standing-fields", lambda c: c["both"]["tool"]["record"]["waits"][1].update(declaredAt="2000-01-01T02:00:00Z")),
        ("no-reason", "standing-fields", lambda c: c["both"]["tool"]["record"]["waits"][1].pop("waitingOn")),
        ("no-deadline", "standing-fields", lambda c: c["both"]["tool"]["record"]["waits"][1].pop("wakeAt")),
        ("stale-receipt-after-end", "standing-identities", lambda c: c["survivor"]["tool"]["record"]["waits"].append(c["retained"])),
        ("wrong-next-attempt", "standing-fields", lambda c: c["restarted"]["tool"]["record"]["waits"][0].update(taskAttempt="next-attempt")),
        ("old-client-leak", "unsupported-older-issue-key", lambda c: c["both"]["olderRecord"].update(taskWaitsUnavailable=False)),
        ("old-client-new-row", "older-visibility:standing-identities", lambda c: c["both"]["olderRecord"]["waits"].append(c["native"])),
        ("empty-without-read", "unavailable-versus-empty", lambda c: c["unavailable"]["tool"]["record"].pop("taskWaitsUnavailable")),
        ("incomplete-issue-read", "dispatch-wait-count", lambda c: c["both"].update(dispatchIssue="Task waits:" + c["both"]["dispatchIssue"].split("Task waits:", 1)[1])),
        ("rendered-missing-task", "dispatch-standing-fields", replace_rendered('- "legacy-check" · ', "- ")),
        ("rendered-missing-step", "dispatch-standing-fields", replace_rendered("step 3 attempt 2 · ", "")),
        ("rendered-missing-attempt", "dispatch-standing-fields", replace_rendered("attempt native-attempt-7 · ", "")),
        ("rendered-missing-wait-id", "dispatch-wait-identity", replace_rendered("wait native-02", "wait")),
        ("rendered-missing-reason", "dispatch-standing-fields", replace_rendered('"the check result" · ', "")),
        ("rendered-wrong-reason", "dispatch-wait-reason", replace_rendered('"the check result"', '"another check"')),
        ("rendered-missing-declaration", "dispatch-standing-fields", replace_rendered("declared 2000-01-01T00:00:00.123Z · ", "")),
        ("rendered-missing-deadline", "dispatch-standing-fields", replace_rendered(" · due 2000-01-01T03:00:00Z", "")),
        ("rendered-read-time", "dispatch-wait-time", replace_rendered("2000-01-01T01:00:00.456Z", "2000-01-01T01:00:01Z")),
        ("rendered-altered-nanosecond", "dispatch-wait-time", replace_rendered("2000-01-01T00:00:00.123Z", "2000-01-01T00:00:00.123000001Z")),
        ("rendered-wrong-deadline", "dispatch-wait-time", replace_rendered("2000-01-01T03:00:00Z", "2000-01-01T04:00:00Z")),
        ("record-missing-generation", "standing-fields", lambda c: c["both"]["tool"]["record"]["waits"][1].pop("generation")),
        ("record-wrong-generation", "standing-fields", lambda c: c["both"]["tool"]["record"]["waits"][1].update(generation=8)),
        ("state-missing-generation", "standing-fields", lambda c: c["both"]["state"]["issues"][c["issue"]]["waits"][0].pop("generation")),
        ("state-wrong-generation", "standing-fields", lambda c: c["both"]["state"]["issues"][c["issue"]]["waits"][1].update(generation=8)),
        ("plain-truncated-declaration", "plain-wait-time", lambda c: c["both"].update(plain=c["both"]["plain"].replace("00:00:00.123Z", "00:00:00Z"))),
        ("plain-duplicate", "plain-wait-count", lambda c: c["both"].update(plain=c["both"]["plain"] + "\n" + c["both"]["plain"])),
        ("replacement-wrong-generation", "standing-fields", lambda c: c["replacementRestart"]["tool"]["record"]["waits"][1].update(generation=8)),
        ("replacement-wrong-plain-deadline", "plain-wait-time", lambda c: c["replacementRestart"].update(plain=c["replacementRestart"]["plain"].replace("03:05:00Z", "03:06:00Z"))),
        ("private-retained-reason-leaked", "private-reason-leaked", lambda c: c["waitReasonVisibility"].update(private=c["waitReasonVisibility"]["private"].replace('"Wait reason withheld"', '"the blocker HIDE-1"', 1))),
        ("private-native-reason-leaked", "private-reason-leaked", lambda c: c["waitReasonVisibility"].update(private=c["waitReasonVisibility"]["private"].rsplit('"Wait reason withheld"', 1)[0] + '"the blocker HIDE-1"' + c["waitReasonVisibility"]["private"].rsplit('"Wait reason withheld"', 1)[1])),
        ("authorized-reason-withheld", "dispatch-wait-reason", lambda c: c["waitReasonVisibility"].update(owner=c["waitReasonVisibility"]["private"])),
        ("foreign-wait-shown-empty", "unavailable-versus-empty", lambda c: c["foreignOnly"]["tool"]["record"].pop("taskWaitsUnavailable")),
        ("foreign-wait-hides-local-sibling", "standing-identities", lambda c: c["foreignWithLocal"]["state"]["issues"][c["issue"]]["waits"].pop()),
        ("rendered-wrong-claim", "dispatch-standing-fields", replace_rendered("claim native-claim", "claim retained-claim")),
        ("rendered-missing-claim", "dispatch-standing-fields", replace_rendered("claim native-claim · ", "")),
        ("replacement-earlier-launch-claim", "dispatch-standing-fields",
         replace_rendered("claim replacement-claim", "claim native-claim", stage="replacementRestart")),
        ("exchanged-native-claims", "dispatch-standing-fields",
         exchange_rendered("claim native-claim", "claim unknown", stage="foreignWithLocal")),
        ("foreign-claim-guessed", "dispatch-standing-fields",
         replace_rendered("claim unknown", "claim foreign-claim", stage="foreignOnly")),
        ("fallback-claim-shown", "dispatch-standing-fields", show_fallback_claim),
    ]
    for order in ("retained-first", "native-first"):
        pack = control_input()
        del pack[order]
        try:
            check(pack)
        except ValueError as err:
            require(str(err) == "missing-ending-order", "wrong-order-control-failure")
            print(f"REJECT missing-{order} missing-ending-order")
        else:
            raise ValueError("missing-order-survived:" + order)
    controls.append(("replacement-observation-missing", "missing-required-observation", lambda c: c.pop("replacementRestart")))
    controls.append(("privacy-observation-missing", "missing-required-observation", lambda c: c.pop("waitReasonVisibility")))
    for name, expected, mutate in controls:
        pack = control_input()
        mutate(pack["native-first" if name.startswith("replacement-") else "retained-first"])
        try:
            check(pack)
        except ValueError as err:
            require(str(err) == expected, "wrong-control-failure:" + name + ":" + str(err))
            print(f"REJECT {name} {expected}")
        else:
            raise ValueError("control-survived:" + name)
    check(control_input())
    print(f"CHECKER_ONLY rejected={len(controls) + 2} accepted_orders=2 mounted_orders=0")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--self-test", action="store_true")
    args = parser.parse_args()
    if args.self_test:
        self_test()
    else:
        check(json.load(sys.stdin))
        print("READ_ASSERTIONS ending_orders=2 stages_per_order=5 replacement_restart=1 private_wait_reason=1 foreign_sibling_cases=2")


if __name__ == "__main__":
    try:
        main()
    except (KeyError, TypeError, ValueError) as error:
        sys.exit(str(error))
