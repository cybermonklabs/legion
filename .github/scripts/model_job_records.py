#!/usr/bin/env python3
"""Retain minimal manager-API Job records and their Dispatch acknowledgements.

A record file holds one immutable Job record and its row outcome. A delivery file holds the
check IDs whose result Dispatch stored for that record. A settled file names a commit whose
catalog rows all have terminal, fully acknowledged records. Only deliveries and settlement change.
"""
import hashlib
import json
import os
from pathlib import Path
import re
import sys
import urllib.error
import urllib.parse
import urllib.request

WORKFLOW = ".github/workflows/formal-models-deep-jobs.yaml"
# Alternate only when replacing a snapshot of this same run. A failed upload must
# not delete the selected snapshot before its replacement exists.
SNAPSHOTS = ("formal-models-deep-job-records-a", "formal-models-deep-job-records-b")
RECORD = re.compile(r"[0-9a-f]{64}\.json")
DELIVERY = re.compile(r"[0-9a-f]{64}\.delivered\.json")
SETTLED = re.compile(r"[0-9a-f]{64}\.settled\.json")
CHECK = re.compile(r"[a-z0-9][a-z0-9-]*")
TERMINAL = ("pass", "fail", "noresult", "notrun")


def digest(text):
    return hashlib.sha256(text.encode()).hexdigest()


def record_name(record):
    return digest(record["Job"]["metadata"]["uid"]) + ".json"


def delivery_name(uid):
    return digest(uid) + ".delivered.json"


def settled_name(model, commit):
    return digest(model + "\0" + commit) + ".settled.json"


def instant(value):
    """A sortable UTC instant. Fractions of different lengths still order correctly."""
    match = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z", value if isinstance(value, str) else "")
    if not match:
        raise ValueError("record has an invalid UTC time")
    return match[1], (match[2] or "").ljust(9, "0")


def atomic(path, value):
    path = Path(path)
    temporary = path.with_name(path.name + ".new")
    with temporary.open("w") as stream:
        json.dump(value, stream)
        stream.flush()
        os.fsync(stream.fileno())
    os.replace(temporary, path)


def retained_record(job, outcome):
    """The checked SHA comes from the actual Job annotation, never from an outcome."""
    metadata = job["metadata"]
    annotations = metadata["annotations"]
    labels = metadata["labels"]
    commit = annotations["formal-model/commit"]
    row = annotations["formal-model/row"]
    model = labels["formal-model/model"]
    if (job.get("apiVersion") != "batch/v1" or job.get("kind") != "Job"
            or not metadata.get("name") or not metadata.get("uid")
            or not metadata.get("creationTimestamp") or not re.fullmatch(r"[0-9a-f]{40}", commit)):
        raise ValueError("manager Job record has no immutable name, UID, creation time or checked commit")
    if any(outcome.get(key) != value for key, value in {
            "Model": model, "Depth": "deep", "Row": row, "Commit": commit, "CheckedHead": commit}.items()):
        raise ValueError("manager Job record does not agree with the row outcome and its checked HEAD")
    if outcome.get("Status") not in TERMINAL + ("continues",):
        raise ValueError("Job outcome has no recognized status")
    instant(outcome.get("Written"))
    rows = outcome.get("Rows")
    if not isinstance(rows, list) or not rows:
        raise ValueError("Job outcome has no native check results")
    safe_rows = []
    for check in rows:
        if (not CHECK.fullmatch(check.get("Check", ""))
                or check.get("Status") not in ("PASS", "FAIL", "NORESULT", "NOTRUN", "DEFERRED")):
            raise ValueError("Job outcome has an invalid native check result")
        value = {"Check": check["Check"], "Status": check["Status"]}
        if "Kind" in check:
            if not isinstance(check["Kind"], str) or not re.fullmatch(r"[a-z][a-z0-9_]{0,63}", check["Kind"]):
                raise ValueError("Job outcome has an invalid native result kind")
            value["Kind"] = check["Kind"]
        if "Observation" in check:
            if check["Observation"] not in ("", "observed", "not_observed"):
                raise ValueError("Job outcome has an invalid co-violation observation")
            value["Observation"] = check["Observation"]
        safe_rows.append(value)
    # Never archive the Job's spec, environment, bucket, namespace, account or logs.
    return {"Job": {"apiVersion": job["apiVersion"], "kind": job["kind"], "metadata": {
                "name": metadata["name"], "uid": metadata["uid"], "creationTimestamp": metadata["creationTimestamp"],
                "annotations": {"formal-model/commit": commit, "formal-model/row": row},
                "labels": {"formal-model/model": model}}},
            "Outcome": {"Model": model, "Depth": "deep", "Row": row, "Commit": commit,
                        "CheckedHead": commit, "Status": outcome["Status"], "Written": outcome["Written"], "Rows": safe_rows}}


def read_snapshot(directory, required=False):
    """Answer records, acknowledged checks by Job UID and settled (model, commit) pairs."""
    path = Path(directory)
    files = sorted(p for p in path.rglob("*.json") if p.is_file()) if path.is_dir() else []
    if not files and (required or path.exists()):
        raise ValueError("the selected Job-record snapshot is empty or missing")
    records, deliveries, settled = [], {}, set()
    for file in files:
        try:
            value = json.loads(file.read_text())
            if RECORD.fullmatch(file.name):
                record = retained_record(value["Job"], value["Outcome"])
                if record_name(record) != file.name:
                    raise ValueError("record file name does not bind its Job UID")
                records.append(record)
            elif DELIVERY.fullmatch(file.name):
                uid, checks = value["Uid"], value["Checks"]
                if (not isinstance(uid, str) or delivery_name(uid) != file.name or not isinstance(checks, list)
                        or any(not isinstance(check, str) or not CHECK.fullmatch(check) for check in checks)):
                    raise ValueError("delivery file does not bind its Job UID and check IDs")
                deliveries[uid] = set(checks)
            elif SETTLED.fullmatch(file.name):
                model, commit = value["Model"], value["Commit"]
                if (not isinstance(model, str) or not isinstance(commit, str)
                        or not re.fullmatch(r"[0-9a-f]{40}", commit) or settled_name(model, commit) != file.name):
                    raise ValueError("settled file does not bind its model and commit")
                settled.add((model, commit))
            else:
                raise ValueError("unknown snapshot file")
        except (ValueError, KeyError, TypeError, OSError) as error:
            raise ValueError("the selected Job-record snapshot is unreadable or corrupt: " + file.name) from error
    if set(deliveries) - {record["Job"]["metadata"]["uid"] for record in records}:
        raise ValueError("the selected Job-record snapshot acknowledges a Job it does not retain")
    return records, deliveries, settled


def newest(records):
    """The newest record of each model, commit and row. A newer Job of a row supersedes an older one."""
    chosen = {}
    for record in records:
        outcome, metadata = record["Outcome"], record["Job"]["metadata"]
        key = (outcome["Model"], outcome["Commit"], outcome["Row"])
        order = (instant(outcome["Written"]), metadata["creationTimestamp"], metadata["uid"])
        if key not in chosen or order > chosen[key][0]:
            chosen[key] = (order, record)
    return {key: value[1] for key, value in chosen.items()}


def undelivered(records, deliveries):
    """The newest record of each row with only the checks that Dispatch has not acknowledged."""
    pending = []
    for record in sorted(newest(records).values(), key=lambda value: instant(value["Outcome"]["Written"])):
        done = deliveries.get(record["Job"]["metadata"]["uid"], set())
        rows = [row for row in record["Outcome"]["Rows"] if row["Check"] not in done]
        if rows:
            pending.append({"Job": record["Job"], "Outcome": dict(record["Outcome"], Rows=rows)})
    return pending


def acknowledge(reports_path, results_path, directory):
    """Persist only checks whose result line names its commit, exit 0 and a stored result ID."""
    reports = json.loads(Path(reports_path).read_text()) if Path(reports_path).is_file() else []
    stored = set()
    if Path(results_path).is_file():
        for text in Path(results_path).read_text(errors="replace").splitlines():
            try:
                line = json.loads(text)
            except ValueError:
                continue
            if (isinstance(line, dict) and line.get("exit") == 0 and isinstance(line.get("result_id"), str)
                    and line["result_id"] and isinstance(line.get("commit"), str) and isinstance(line.get("check"), str)):
                stored.add((line["commit"], line["check"]))
    records, deliveries, _ = read_snapshot(directory, required=True)
    by_uid = {record["Job"]["metadata"]["uid"]: record for record in records}
    written = 0
    for report in reports:
        uid = report["Job"]["metadata"]["uid"]
        record = by_uid.get(uid)
        if record is None:
            raise ValueError("a reported Job record is not retained in the snapshot being archived")
        commit = record["Job"]["metadata"]["annotations"]["formal-model/commit"]
        checks = {row["Check"] for row in record["Outcome"]["Rows"]}
        acked = {row["Check"] for row in report["Outcome"]["Rows"] if row["Check"] in checks and (commit, row["Check"]) in stored}
        if acked - deliveries.get(uid, set()):
            deliveries[uid] = deliveries.get(uid, set()) | acked
            atomic(Path(directory) / delivery_name(uid), {"Uid": uid, "Checks": sorted(deliveries[uid])})
            written += len(acked)
    return written


class GitHub:
    def __init__(self, repository, token):
        if not re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", repository):
            raise ValueError("GITHUB_REPOSITORY must name the reporting repository")
        if not token:
            raise ValueError("GITHUB_TOKEN with Actions read permission is required for Job-record snapshots")
        self.base = os.environ.get("GITHUB_API_URL", "https://api.github.com").rstrip("/")
        self.repository = repository
        self.token = token

    def request(self, url, comparison=False):
        """Answer decoded JSON and the Link header. A failure names no URL, body or token.

        With comparison, GitHub's 422 not_available answer is (None, ""), as githubapp.CommitOnBranch reads it.
        """
        request = urllib.request.Request(url, headers={"Authorization": "Bearer " + self.token,
                                                       "Accept": "application/vnd.github+json"})
        try:
            with urllib.request.urlopen(request, timeout=60) as response:
                value = json.load(response)
                if comparison and not isinstance(value, dict):
                    raise ValueError("GitHub Job-record snapshot comparison is not a JSON object")
                return value, response.headers.get("Link", "")
        except urllib.error.HTTPError as error:
            with error:
                body = b""
                if comparison and error.code == 422:
                    try:
                        body = error.read(1 << 20)
                    except OSError:
                        body = b""
                if compare_not_available(body):
                    return None, ""
                raise ValueError("GitHub Job-record snapshot read: HTTP " + str(error.code)) from None
        except (OSError, ValueError):
            raise ValueError("GitHub Job-record snapshot read failed or returned unreadable JSON") from None

    def pages(self, path, key):
        url = self.base + "/repos/" + self.repository + path
        seen = set()
        while url:
            if url in seen:
                raise ValueError("GitHub repeated an artifact continuation URL")
            seen.add(url)
            page, links = self.request(url)
            yield from page[key]
            match = re.search(r'<([^>]+)>;\s*rel="next"', links)
            url = match[1] if match else ""
            if url and not url.startswith(self.base + "/repos/" + self.repository + "/"):
                raise ValueError("GitHub artifact continuation leaves the reporting repository")

    def run(self, run_id):
        value, _ = self.request(self.base + "/repos/" + self.repository + "/actions/runs/" + str(run_id))
        return value

    def contains(self, branch, sha):
        """Compare with the fully qualified branch, without fetching the files on compare page one."""
        base = urllib.parse.quote("refs/heads/" + branch, safe="")
        value, _ = self.request(self.base + "/repos/" + self.repository + "/compare/" + base
                                + "..." + urllib.parse.quote(sha, safe="") + "?per_page=1&page=2", comparison=True)
        if value is None:
            return False  # GitHub cannot build this comparison, so containment is not proven.
        if not isinstance(value, dict):
            raise ValueError("GitHub Job-record snapshot comparison is not a JSON object")
        return value.get("status") in ("behind", "identical")


def compare_not_available(body):
    """GitHub's 422 for a comparison it cannot build: an errors item of resource Comparison, code not_available.

    Like githubapp's compareNotAvailable, a body that is not that JSON shape, or names no such item, is not it.
    """
    try:
        answer = json.loads(body) if body else None
    except ValueError:
        return False
    if not isinstance(answer, dict):
        return False
    errors = answer.get("errors", [])
    if not isinstance(errors, list) or not all(isinstance(item, dict) for item in errors):
        return False
    if any(not isinstance(item.get(key, ""), str) for item in errors for key in ("resource", "code")):
        return False
    return any(item.get("resource") == "Comparison" and item.get("code") == "not_available" for item in errors)


def find_snapshot(github, default_branch, current_run):
    candidates = []
    for name in SNAPSHOTS:
        path = "/actions/artifacts?" + urllib.parse.urlencode({"name": name, "per_page": 100})
        candidates.extend(artifact for artifact in github.pages(path, "artifacts") if artifact.get("name") == name)
    runs = {}
    for artifact in sorted(candidates, key=lambda value: value["id"], reverse=True):
        run_id = artifact.get("workflow_run", {}).get("id")
        if not isinstance(run_id, int) or run_id <= 0:
            raise ValueError("GitHub lists a Job-record artifact without its owning run")
        if run_id not in runs:
            runs[run_id] = github.run(run_id)
        run = runs[run_id]
        # head_branch is a short name, which a tag can share. The comparison below decides.
        if (run.get("path") != WORKFLOW or run.get("event") not in ("schedule", "workflow_dispatch")
                or run.get("head_branch") != default_branch):
            continue
        repository = (run.get("repository") or {}).get("full_name", "")
        head_repository = (run.get("head_repository") or {}).get("full_name", "")
        if not repository or not head_repository:
            raise ValueError("GitHub does not identify the repository of a Job-record snapshot's run")
        if repository.lower() != github.repository.lower() or head_repository.lower() != github.repository.lower():
            continue
        if (run.get("id") != run_id or not re.fullmatch(r"[0-9a-f]{40}", run.get("head_sha", ""))
                or artifact["workflow_run"].get("head_sha") != run["head_sha"]):
            raise ValueError("GitHub Job-record artifact is not bound to its authenticated workflow run")
        # Code that the default branch does not hold never produces an authorized snapshot.
        if not github.contains(default_branch, run["head_sha"]):
            continue
        if artifact.get("expired"):
            raise ValueError("the newest authorized Job-record snapshot has expired; no older snapshot was restored")
        publish = SNAPSHOTS[1] if str(run_id) == current_run and artifact["name"] == SNAPSHOTS[0] else SNAPSHOTS[0]
        return artifact, publish
    return None, SNAPSHOTS[0]


def main():
    if sys.argv[1:] == ["acknowledge"]:
        scratch = Path(os.environ["RUNNER_TEMP"])
        count = acknowledge(scratch / "model-deep-reports.json", scratch / "dispatch-results.jsonl", scratch / "model-job-records")
        print("model-job-records: " + str(count) + " newly acknowledged check results")
        return
    if sys.argv[1:]:
        raise ValueError("usage: model_job_records.py [acknowledge]")
    payload = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
    branch = payload["repository"]["default_branch"]
    if not isinstance(branch, str) or not branch:
        raise ValueError("the event does not identify the repository's default branch")
    github = GitHub(os.environ["GITHUB_REPOSITORY"], os.environ.get("GITHUB_TOKEN", ""))
    artifact, publish = find_snapshot(github, branch, os.environ["GITHUB_RUN_ID"])
    with open(os.environ["GITHUB_OUTPUT"], "a") as output:
        output.write("publish-name=" + publish + "\n")
        if artifact:
            output.write("artifact-id=" + str(artifact["id"]) + "\nrun-id=" + str(artifact["workflow_run"]["id"]) + "\n")
        else:
            output.write("artifact-id=\nrun-id=\n")


if __name__ == "__main__":
    try:
        main()
    except (ValueError, KeyError, TypeError, OSError) as error:
        print("model-job-records: " + str(error), file=sys.stderr)
        sys.exit(1)
