"""Run check_checkout.check over every dir in a list, in parallel.
Usage: check_all.py LIVE_TIPS DIRS_FILE OUT_JSONL [WORKERS]
"""
import json
import sys
from concurrent.futures import ThreadPoolExecutor

sys.path.insert(0, "/work/infra9347/last-copy-sweep/scripts")
import check_checkout as cc  # noqa: E402

live = [x.strip() for x in open(sys.argv[1]) if x.strip()]
live_neg = "".join(f"^{x}\n" for x in live).encode()
dirs = [x.strip() for x in open(sys.argv[2]) if x.strip()]
workers = int(sys.argv[4]) if len(sys.argv) > 4 else 6


def one(d):
    try:
        return cc.check(d, live_neg)
    except Exception as e:
        return {"path": d, "error": repr(e)}


with ThreadPoolExecutor(max_workers=workers) as ex, open(sys.argv[3], "w") as f:
    for rec in ex.map(one, dirs):
        f.write(json.dumps(rec) + "\n")
        f.flush()
print(f"checked {len(dirs)}")
