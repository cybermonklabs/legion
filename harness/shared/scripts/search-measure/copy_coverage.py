"""Wait for one Dispatch build's search coverage before it answers a set."""

import json
import time
from contextlib import closing
from http.client import HTTPConnection, RemoteDisconnected
from urllib.parse import urlsplit

COUNT_SECONDS = 1
RETRY_SECONDS = 30
RETRY_CODES = frozenset({"SEARCH_COVERAGE_NOT_FILLED", "SEARCH_COVERAGE_FOLD_BEHIND",
                         "SEARCH_COVERAGE_TIMEOUT"})
COUNT_FIELDS = ("items", "current", "lacking", "failed", "oldest_lacking_seconds")
KINDS = ("issue", "document_block", "comment_block", "message_block", "ask_part")
# "filled" is the first count of a build that fills the counts once, "recounted" every other one.
COUNTED_LINES = (b"coverage counts filled", b"coverage counts recounted")


class CoverageError(RuntimeError):
    """A coverage failure whose reason is safe to frame."""


def _counts(body):
    if not isinstance(body, dict):
        return {}
    return {key: body[key] for key in COUNT_FIELDS
            if type(body.get(key)) is int and body[key] >= 0}


def read_coverage(url, bearer, timeout):
    target = urlsplit(url)
    try:
        with closing(HTTPConnection(target.hostname, target.port, timeout=timeout)) as connection:
            connection.request("GET", "/api/v1/search/coverage", headers={"Authorization": "Bearer " + bearer})
            with connection.getresponse() as answer:
                status = answer.status
                try:
                    body = json.loads(answer.read(65_536)) if status in (200, 503) else {}
                except (ValueError, RecursionError):
                    body = {}
    except (ConnectionRefusedError, RemoteDisconnected, ConnectionResetError, TimeoutError) as error:

        return {"status": None, "error": type(error).__name__}
    if not isinstance(body, dict):
        body = {}
    if status == 200:
        kinds = body.get("kinds")
        return {"status": status, "identity": body.get("identity") if isinstance(body.get("identity"), str) else None,
                "total": _counts(body.get("total")),
                "kinds": {kind: _counts(kinds[kind]) for kind in KINDS if kind in kinds}
                if isinstance(kinds, dict) else {}}
    code = body.get("code")
    return {"status": status, "code": code if isinstance(code, str) and code in RETRY_CODES else None}


def counts_ended(log):
    """Whether the server that writes log has counted every item since it started."""
    with log.open("rb") as stream:
        return any(line in row for row in stream for line in COUNTED_LINES)


def wait_for_coverage(read, identity, poll, emit, deadline, *, counted, clock=time):
    """Frame every read; return only on current coverage while the process is alive.

    When counted is given, it reads nothing until counted() is true. A copy's rows are loaded with
    triggers off, so until a build with the counts loop finishes its first count the report holds
    too few items and can look current. Builds from before the counts loop pass counted=None.
    """
    def remaining():
        status = poll()
        if status is not None:
            raise CoverageError(f"Build exited during the coverage wait (status {status})")
        left = deadline - clock.monotonic()
        if left <= 0:
            raise CoverageError("Run deadline spent during the coverage wait")
        return left

    if counted is not None:
        while not counted():
            clock.sleep(min(COUNT_SECONDS, remaining()))
    while True:
        answer = read(min(15, remaining()))
        emit(answer)
        left = remaining()
        status = answer["status"]
        if status not in (None, 200, 503):
            raise CoverageError(f"Coverage answered HTTP {status}")
        if status == 200 and answer.get("identity") == identity:
            total = answer.get("total", {})
            if total.get("lacking") == 0:
                failed = total.get("failed", 0)
                if failed > 0:
                    raise CoverageError(f"Coverage has {failed} failed items and none lacking")
                if "items" in total and total.get("current") == total["items"]:
                    return answer
        clock.sleep(min(RETRY_SECONDS, left))
