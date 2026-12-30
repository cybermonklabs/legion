"""The walkthrough's cut: which footage plays, in what order, and the narration laid over it.

Each clip is a window of one raw file, cut hard: no speed change, no held frame. Its start, its
end and each narration part's start are a mark the recorder set in that file
(walkthrough.record.ts's `mark(...)`, recorded in raw/sections.json) plus an offset in seconds, so
a new take re-times the cut itself. `start` and `end` are every file's first and last instants,
except that a cast's `end` stops short of the detached client's farewell, its last event, by
build.py's FAREWELL_GUARD. build.py fails when a cast's clip ends after its `end`, or a part runs
past its clip's end, into the next part, or starts before its clip. The narration was written
after the cut, to each clip's measured length, and says only what the clip shows.

The video opens on its payoff, the command that received the key, then shows how it got there in
order: the machine's login, its approval, the session, the request, its approval, the command
running, and the live grant.
"""

from __future__ import annotations

import json
from pathlib import Path
from typing import NamedTuple


class At(NamedTuple):
    """A moment in a clip's source: the time of `mark` plus `offset` seconds."""

    mark: str
    offset: float = 0.0


class Clip(NamedTuple):
    id: str
    source: str
    start: At
    end: At
    narration: tuple[tuple[str, At], ...] = ()


NARRATION: dict[str, str] = json.loads((Path(__file__).parent / "narration.json").read_text())

CLIPS: list[Clip] = [
    Clip("open", "t4-ran.cast", At("key", 0.05), At("key", 4.35), (("open", At("key", 0.1)),)),
    Clip("login", "t1-login.cast", At("start", 0.05), At("end"), (("login", At("typing", -0.4)),)),
    Clip("machine", "b1-machine.webm", At("page", 0.2), At("result", 1.4),
         (("machine-code", At("typing", -1.2)), ("machine-approve", At("record", 0.6)))),
    Clip("session", "t2-session.cast", At("status-typing", -0.3), At("self", 4.6),
         (("session-issued", At("status-typing", -0.2)), ("session-register", At("register-typing", -0.1)),
          ("session-self", At("self-typing", -0.3)))),
    Clip("request", "t3-request.cast", At("typing", -0.4), At("end"),
         (("request-ask", At("typing", -0.2)), ("request-wait", At("waiting", 0.3)))),
    Clip("approve", "b2-approve.webm", At("inbox"), At("result", 1.0),
         (("approve-inbox", At("inbox", 0.0)), ("approve-signin", At("record", -2.9)),
          ("approve-record", At("record", 1.75)), ("approve-click", At("approve", -1.1)))),
    Clip("ran", "t4-ran.cast", At("key", -1.5), At("key", 2.7), (("ran-runs", At("key", -1.3)),)),
    Clip("ran-status", "t4-ran.cast", At("status-typing", -0.2), At("status-word", -0.04)),
    Clip("ran-result", "t4-ran.cast", At("status-typed", -0.3), At("decided", 3.2),
         (("ran-status", At("decided", -0.1)),)),
    Clip("grants", "b3-grants.webm", At("settings", -0.8), At("result", 1.4),
         (("grants-list", At("row", 0.0)), ("grants-revoke", At("revoke", 1.7)))),
]
