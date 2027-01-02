#!/usr/bin/env python3
"""Harvest a Dispatch server's searchable content through its read API. GET only.

usage: harvest.py --out $TMPDIR/<dir> [--workers 16] [--projects KEY,KEY] [--issue-limit N] [--chunk 400]

It writes, into --out:

  projects.json    every project's key and name
  issues.jsonl     every issue: key, title, status, labels, rank, assignee, updated_at, parent
  documents.jsonl  every document with its latest version's markdown and version number
  comments.jsonl   every comment of every issue, and of every project document
  asks.jsonl       every ask of every issue, and of every project document
  messages.jsonl   every message of every issue, replies flattened
  coverage.json    the server's own item counts per kind, for comparison with the fixture's

Nothing here writes: every call is a GET, and a harvest of production is a read of production.
"""

import argparse
import os

from corpus import JsonlWriter, say, write_json, write_jsonl
from dispatch_read import ReadOnlyDispatch, page_of, pmap, program_wrong, read_items, require_under_tmpdir

CHUNK = 400
ISSUE_LIMIT = 250


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", required=True, help="corpus directory, under $TMPDIR")
    parser.add_argument("--workers", type=int, default=16)
    parser.add_argument("--projects", default="", help="comma-separated project keys; default all")
    parser.add_argument("--issue-limit", type=int, default=0, help="harvest at most N issues per project (0: all)")
    parser.add_argument("--chunk", type=int, default=CHUNK,
                        help=f"documents, or issues, whose answers are held at once (default {CHUNK})")
    arguments = parser.parse_args()
    if arguments.chunk < 1:
        parser.error("--chunk must be at least 1")

    out = require_under_tmpdir(arguments.out)
    os.makedirs(out, exist_ok=True)
    dispatch = ReadOnlyDispatch()
    workers, chunk = arguments.workers, arguments.chunk

    projects = read_items(dispatch, "/api/v2/projects")
    wanted = {key for key in arguments.projects.split(",") if key}
    if wanted:
        projects = [project for project in projects if project["key"] in wanted]
    write_json(out, "projects.json", [{"key": p["key"], "name": p["name"]} for p in projects])
    say(f"{len(projects)} projects")




    issues = []
    for project in projects:
        rows = project_issues(dispatch, project["key"])
        if arguments.issue_limit:
            rows = sorted(rows, key=lambda row: row["key"])[: arguments.issue_limit]
        issues.extend(rows)
    write_jsonl(out, "issues.jsonl", (issue_row(issue) for issue in issues))
    say(f"{len(issues)} issues")

    keys = [issue["key"] for issue in issues]
    loaded = set(keys)




    artifacts, seen = [], set()
    project_lists = pmap(
        lambda key: read_items(dispatch, f"/api/v2/projects/{key}/artifacts"),
        [project["key"] for project in projects],
        workers,
    )
    for project, answer in zip(projects, project_lists):
        if isinstance(answer, Exception):
            say(f"  project {project['key']} artifacts unread: {answer!r}")
            continue
        for artifact in answer:
            if artifact["kind"] != "doc" or artifact["latest_version"] is None:
                continue
            if artifact.get("issue_key") and artifact["issue_key"] not in loaded:
                continue
            artifacts.append(artifact)
            seen.add(artifact["id"])
    say(f"{len(artifacts)} documents from the project lists")




    with_primary = [issue["key"] for issue in issues if issue.get("primary_artifact_id")]
    issue_lists = pmap(
        lambda key: read_items(dispatch, f"/api/v2/issues/{key}/artifacts"), with_primary, workers,
        "primary documents", every=1000
    )
    unread_primaries = 0
    for key, answer in zip(with_primary, issue_lists):
        if isinstance(answer, Exception):
            unread_primaries += 1
            continue
        for artifact in answer:
            if (artifact.get("primary") and artifact["kind"] == "doc"
                    and artifact["latest_version"] is not None and artifact["id"] not in seen):
                artifacts.append(artifact)
                seen.add(artifact["id"])
    say(f"{len(artifacts)} documents, {unread_primaries} issues' primary unread")

    def text_of(artifact):
        path = f"/api/v2/artifacts/{artifact['id']}"
        return dispatch.get(f"{path}?include=text"), read_items(dispatch, f"{path}/versions")

    standalone_ids, unread = [], 0
    with JsonlWriter(out, "documents.jsonl") as documents:
        for artifact, answer in chunked(text_of, artifacts, workers, chunk, "document text"):
            if isinstance(answer, Exception):
                unread += 1
                continue
            document = document_row(artifact, *answer)
            documents.writerow(document)
            if document["issue_key"] is None:
                standalone_ids.append(document["artifact_id"])
    say(f"{documents.count} documents with text, {unread} unread")

    def issue_items(key):
        return (
            read_items(dispatch, f"/api/v2/issues/{key}/comments"),
            read_items(dispatch, f"/api/v2/issues/{key}/asks"),
            read_items(dispatch, f"/api/v2/issues/{key}/messages"),
        )

    def document_items(artifact_id):
        return (
            read_items(dispatch, f"/api/v2/artifacts/{artifact_id}/comments"),
            read_items(dispatch, f"/api/v2/artifacts/{artifact_id}/asks"),
        )

    unread_items = unread_documents = 0
    with (JsonlWriter(out, "comments.jsonl") as comments, JsonlWriter(out, "asks.jsonl") as asks,
          JsonlWriter(out, "messages.jsonl") as messages):
        for key, answer in chunked(issue_items, keys, workers, chunk, "issue items"):
            if isinstance(answer, Exception):
                unread_items += 1
                continue
            issue_comments, issue_asks, issue_messages = answer
            comments.writerows(comment_row(comment, key, None) for comment in issue_comments)
            asks.writerows(ask_row(ask, key, None) for ask in issue_asks)
            thread_rows = []
            flatten_threads(issue_messages, key, thread_rows)
            messages.writerows(thread_rows)

        for artifact_id, answer in chunked(document_items, standalone_ids, workers, chunk):
            if isinstance(answer, Exception):
                unread_documents += 1
                continue
            document_comments, document_asks = answer
            comments.writerows(comment_row(comment, None, artifact_id) for comment in document_comments)
            asks.writerows(ask_row(ask, None, artifact_id) for ask in document_asks)
    say(f"{comments.count} comments, {asks.count} asks, {messages.count} messages, {unread_items} issues unread, "
        f"{unread_documents} project documents' comments and asks unread")

    try:
        write_json(out, "coverage.json", counts_only(dispatch.get("/api/v2/search-coverage")))
    except Exception as error:  # noqa: BLE001 - a coverage read is a comparison, never the harvest
        if program_wrong(error):
            raise
        say(f"coverage unread: {error!r}")


def project_issues(dispatch, project):
    """Every issue of a project, as its list stood at the first page.

    An issue that changes status or rank moves in the list, so pages by offset could miss it or
    repeat it. With continuation=true the server keeps the list's keys and links each page to the next.
    """
    page, target = dispatch.get_page(f"/api/v2/issues?project={project}&limit={ISSUE_LIMIT}&continuation=true")
    rows, total = page_of(page, "/api/v2/issues")
    while target is not None:
        page, target = dispatch.get_page(target)
        rows.extend(page_of(page, "/api/v2/issues")[0])
    if len(rows) != total:
        raise RuntimeError(f"project {project} lists {total} issues, and its pages held {len(rows)}")
    return rows


def chunked(function, items, workers, chunk, label=None):
    """Each item beside its answer, as pmap answers them, a chunk of items at a time.

    What a caller holds is one chunk's answers, where pmap over every item holds every answer until
    the last one comes. label, when given, says the running total after each chunk.
    """
    for start in range(0, len(items), chunk):
        part = items[start:start + chunk]
        yield from zip(part, pmap(function, part, workers))
        if label:
            say(f"  {label}: {start + len(part)}/{len(items)}")


def issue_row(issue):
    key = issue["key"]
    project, number = key.rsplit("-", 1)
    return {
        "key": key,
        "project": project,
        "number": int(number),
        "title": issue["title"],
        "status": issue["status"],
        "labels": issue.get("labels") or [],
        "rank": issue.get("rank") or "U",
        "assignee": issue.get("assignee"),
        "parent": issue.get("parent"),
        "updated_at": issue["updated_at"],
        "primary_artifact_id": issue.get("primary_artifact_id"),
    }


def document_row(artifact, text, versions):
    """One document row: the version that holds the text, with that version's own metadata. A text
    that no version holds yet names none, and the row then takes the latest version's."""
    number = text["version"] or artifact["latest_version"]
    version = next((version for version in versions if version["number"] == number), None)
    if version is None:
        raise RuntimeError(f"document {artifact['id']} is at version {number}, which its version list does not hold")
    return {
        "artifact_id": artifact["id"],
        "issue_key": artifact.get("issue_key"),
        "project": artifact["project"],
        "slug": artifact["slug"],
        "name": artifact["name"],
        "primary": bool(artifact.get("primary")),
        "created_at": artifact["created_at"],
        "version": number,
        "version_created_at": version.get("created_at") or artifact["created_at"],
        "version_named": bool(version.get("named")),
        "version_summary": version.get("summary"),
        "markdown": text["markdown"],
    }


def comment_row(comment, issue_key, artifact_id):
    return {
        "id": comment["id"],
        "issue_key": issue_key,
        "artifact_id": artifact_id,
        "body": comment["body"],
        "created_at": comment["created_at"],
        "resolved": bool(comment.get("resolved")),
        "reply_to": comment.get("reply_to"),
        "ask_id": comment.get("ask_id"),
    }


def ask_row(ask, issue_key, artifact_id):
    return {
        "id": ask["id"],
        "issue_key": issue_key,
        "artifact_id": artifact_id,
        "question": ask["question"],
        "options": ask.get("options") or [],
        "answer": ask.get("answer"),
        "state": ask.get("state") or "open",
        "created_at": ask["created_at"],
    }


def flatten_threads(threads, issue_key, into):
    """Every message of an issue's threads, each root before the replies of its thread."""
    for root in threads:
        for message in (root, *root["replies"]):
            into.append(
                {
                    "id": message["id"],
                    "issue_key": issue_key,
                    "body": message["body"],
                    "created_at": message["created_at"],
                    "in_reply_to": message.get("in_reply_to"),
                    "target": message.get("target"),
                }
            )


def counts_only(coverage):
    """The item counts of a coverage answer and nothing else: its identity names a model service
    host, and this repository is public."""
    return {
        "total_items": coverage["total"]["items"],
        "kinds": {kind: row["items"] for kind, row in coverage["kinds"].items()},
    }


if __name__ == "__main__":
    main()
