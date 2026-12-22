"""Check stock Playwright output; this is not the browser-lane cost reader."""

import base64
import copy
import json
from pathlib import Path
import sys
from zipfile import ZipFile

NAME = "dispatch-first-page-v1"
FIRST = "measures the first load, not commit or a later navigation"
SUITE_HOOK = "owns a load before ordinary automatic test fixtures"
EXPECTED = {
    "declared Node-only row": {"kind": "no-page"},
    "undeclared Node-only row": {"kind": "unobserved"},
    FIRST: {"kind": "load", "page": "/issues/:id/spec"},
    "late load belongs to the previous attempt": {"kind": "unobserved"},
    "declared reused row": {"kind": "reused-page"},
    "undeclared reused row": {"kind": "unobserved"},
    SUITE_HOOK: {"kind": "load", "page": "/suite-hook"},
}


def descend(entries, child):
    for entry in entries:
        yield entry
        yield from descend(entry.get(child, []), child)


def only(items, message):
    assert len(items) == 1, f"{message}: got {len(items)}, expected one"
    return items[0]


def body(attachment, field):
    return json.loads(base64.b64decode(attachment[field], validate=True))


def check(events):
    titles = {}
    begins = {}
    ends = {}
    steps = {}
    durations = {}
    attached = {}
    for event in events:
        params = event.get("params", {})
        if params is None:
            continue
        method = event["method"]
        if method == "onProject":
            for entry in descend(params["project"]["suites"], "entries"):
                if "testId" in entry:
                    titles[entry["testId"]] = entry["title"]
        elif method in ("onTestBegin", "onTestEnd"):
            result = params["result"]
            test_id = params["testId"] if method == "onTestBegin" else params["test"]["testId"]
            key = (test_id, result["id"])
            results = begins if method == "onTestBegin" else ends
            assert key not in results, f"duplicate {method} {key}"
            results[key] = result
        elif method in ("onAttach", "onStepBegin", "onStepEnd"):
            key = (params["testId"], params["resultId"])
            if method == "onAttach":
                attached.setdefault(key, []).extend(params["attachments"])
            elif method == "onStepBegin":
                steps.setdefault(key, []).append(params["step"])
            else:
                step = params["step"]
                durations[key, step["id"]] = step["duration"]

    assert len(begins) == len(EXPECTED), f"fixture enumeration: {len(begins)} attempts"
    assert begins.keys() == ends.keys() and attached.keys() <= begins.keys()
    assert {titles[key[0]] for key in begins} == EXPECTED.keys()
    rows = {}
    for key, begin in begins.items():
        title = titles[key[0]]
        assert begin["retry"] == 0 and ends[key]["status"] == "passed", title
        attachments = attached.get(key, [])
        marker = only([a for a in attachments if a["name"] == NAME], f"{title}: load receipt")
        assert marker["contentType"] == "application/json", title
        payload = body(marker, "base64")
        start = next(s for s in steps[key] if s["title"] == "Before Hooks" and "parentStepId" not in s)
        end = next(s for s in steps[key] if s["title"] == "After Hooks" and "parentStepId" not in s)
        result = {"testId": key[0], "resultId": key[1], "receipt": payload}
        if EXPECTED[title]["kind"] == "load":
            at = payload["loadEpochMs"]
            assert begin["startTime"] <= start["startTime"] <= at < end["startTime"], f"{title}: load outside attempt hook window"
            assert at <= start["startTime"] + durations[key, start["id"]], f"{title}: load after before hook"
            if title == FIRST:
                gap = body(only([a for a in attachments if a["name"] == "gap"], title), "base64")
                assert start["startTime"] <= gap["before"] < at <= gap["after"], f"{title}: load did not split labelled requests"
                result["gap"] = gap
            assert {k: v for k, v in payload.items() if k != "loadEpochMs"} == EXPECTED[title], title
        else:
            assert payload == EXPECTED[title], (title, payload)
            if payload["kind"] in ("no-page", "reused-page"):
                request = body(only([a for a in attachments if a["name"] == "node-request"], title), "base64")
                assert start["startTime"] <= request < end["startTime"], title
                result["nodeRequestEpochMs"] = request
        rows[title] = result
    return rows


def refused(events, expected):
    try:
        check(events)
    except AssertionError as error:
        assert expected in str(error), str(error)
        return str(error)
    raise AssertionError(f"control accepted: {expected}")


def main(directory):
    blob = only(list((directory / "blob-report").glob("*.zip")), "stock blob")
    with ZipFile(blob) as archive:
        events = [json.loads(line) for line in archive.read("report.jsonl").splitlines()]
    rows = check(events)
    report = json.loads((directory / "playwright-report.json").read_text())
    titles = {}
    for suite in descend(report["suites"], "suites"):
        for spec in suite.get("specs", []):
            result = only(only(spec["tests"], spec["title"])["results"], spec["title"])
            assert result["status"] == "passed", spec["title"]
            marker = only([a for a in result["attachments"] if a["name"] == NAME], spec["title"])
            assert marker["contentType"] == "application/json"
            titles[spec["title"]] = body(marker, "body")
    assert titles == {title: row["receipt"] for title, row in rows.items()}

    def marker_for(event, title):
        params = event.get("params")
        return (
            event["method"] == "onAttach"
            and any(a["name"] == NAME for a in params["attachments"])
            and params["testId"] == rows[title]["testId"]
            and params["resultId"] == rows[title]["resultId"]
        )

    first = only([event for event in events if marker_for(event, FIRST)], FIRST)
    only(first["params"]["attachments"], "the first load's attachment event")
    missing = [event for event in events if event is not first]
    assert len(missing) == len(events) - 1
    controls = {"missing": refused(missing, f"{FIRST}: load receipt")}
    swapped = copy.deepcopy(events)
    first, second = (
        only([event for event in swapped if marker_for(event, title)], title)["params"]
        for title in (FIRST, SUITE_HOOK)
    )
    only(second["attachments"], "the suite-hook load's attachment event")
    for field in ("testId", "resultId"):
        first[field], second[field] = second[field], first[field]
    controls["swapped"] = refused(swapped, f"{FIRST}: load outside attempt hook window")
    summary = json.dumps({"rows": rows, "controls": controls}, indent=2)
    (directory / "witness.json").write_text(summary + "\n")
    print(summary)


if __name__ == "__main__":
    main(Path(sys.argv[1]))
