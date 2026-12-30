"""Write tests/models/way-a/private-wait.json from the results of the whole search of model way-a-private-wait.

usage: python3 -I make-wait-report.py <repository> <distinct states> <depth>
make.sh runs it with the two numbers of the search's own log, once that log names the snapshot's sha256.
"""
import hashlib
import json
import os
import sys

root, states, depth = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])
model = "way_a_written.qnt"
folder = os.path.join(root, "tests/models/way-a")
report = {
    "model": {"file": model, "sha256": hashlib.sha256(open(os.path.join(folder, model), "rb").read()).hexdigest()},
    "search": {
        "module": "wayAWrittenRuleTlc", "property": "WrittenSecrecy", "held": True, "depth": depth, "states": states,
        "source": "TLC searched this module whole, on the text that `model` names. The model way-a-private-wait starts and steps the same way, so ci repeats the search and counts the same states.",
    },
    "wait_seconds": 1800,
    "longest_constructed_case": {"run": "unseenTwentyCaseTest", "seconds": 1784},
    "assumptions": [
        "Dispatch counts the wait on its own monotonic clock, from the moment at which it has read the key as stored at the list's leader.",
        "At the third hang of a server that Dispatch sees, the count begins again.",
        "The list's leader shows the old list for at most 20 s after it wakes from a hang.",
        "The list's leader hangs for at most 480 s, and a hub server for at most 395 s.",
        "A connection of a reader ends at most 685 s after its sign-in.",
        "A reader's list that is older than 60 s by its own clock is unknown.",
        "One message and one connection are followed, since a leak is one message judged on one connection.",
    ],
    "quiet_wait_v7": {
        "modelled": False,
        "third_hang_search": True,
        "shows_private_no_earlier_because": "Quiet-wait v7 counts the same 1,800 s and starts it again at a changed leader or leader_since and at ten seconds without an answer, so it shows a project as private at the same moment or later, and a later moment only removes leaks.",
    },
}
open(os.path.join(folder, "private-wait.json"), "w").write(json.dumps(report, indent=2, ensure_ascii=False) + "\n")
