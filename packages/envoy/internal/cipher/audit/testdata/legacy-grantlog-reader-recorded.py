#!/usr/bin/env python3
"""Read the broker's grant log for a closed period, paging to the end, and count the distinct
request ids whose named secret was decided approval, grouped by secret.

usage: k8read.py <since> <until> <limit> <out.json>   (reads the live broker)
       k8read.py --fixture <events.json>              (counts a fixture page, no network)
Exit 0 counted, 3 UNKNOWN (a request.* event with no request_id, a page that did not parse,
a non-200 answer, or paging that did not end)."""
import http.client, json, sys, time, urllib.parse, os

TEST_IDENTITY = "legion-e2e-approval@no-reply.invalid"

def count(events):
    reqs, unknown = {}, []
    for e in events:
        kind = e.get("kind", "")
        rid = e.get("request_id", "")
        if not rid:
            if kind.startswith("request."):
                unknown.append(f"{kind} id={e.get('id')} has no request_id")
            continue
        r = reqs.setdefault(rid, {"approval": set(), "approver": "", "decided_by": "", "kinds": []})
        r["kinds"].append(kind)
        for s in e.get("secrets") or []:
            if s.get("decision") == "approval":
                r["approval"].add(s["name"])
        r["approver"] = e.get("approver", "") or r["approver"]
        r["decided_by"] = e.get("decided_by", "") or r["decided_by"]
    by_secret, test_identity = {}, []
    for rid, r in reqs.items():
        if not r["approval"]:
            continue
        if r["approver"] == TEST_IDENTITY:
            test_identity.append(rid)
            continue
        for name in r["approval"]:
            by_secret[name] = by_secret.get(name, 0) + 1
    approval_requests = sum(1 for r in reqs.values() if r["approval"] and r["approver"] != TEST_IDENTITY)
    return reqs, by_secret, approval_requests, test_identity, unknown

def read(since, until, limit):
    u = urllib.parse.urlparse(os.environ["AGENT_SECRETS_URL"])
    conn = http.client.HTTPSConnection(u.netloc, timeout=60) if u.scheme == "https" else http.client.HTTPConnection(u.netloc, timeout=60)
    after, pages, events, sizes = 0, 0, [], {}
    while True:
        q = urllib.parse.urlencode({"since": since, "until": until, "after": after, "limit": limit})
        tok = open("[REDACTED:env:AGENT_SECRETS_KEY_DIR]-token/token").read().strip()
        for attempt in range(3):
            try:
                conn.request("GET", f"/v1/grant-log?{q}", headers={"Authorization": f"Bearer {tok}"})
                resp = conn.getresponse(); body = resp.read(); break
            except (http.client.HTTPException, OSError):
                conn.close(); time.sleep(1)
        else:
            return None, pages, f"page after {after}: no answer after 3 tries"
        if resp.status != 200:
            return None, pages, f"page after {after}: HTTP {resp.status} {body[:200]!r}"
        page = json.loads(body)
        if "events" not in page or "next_after" not in page:
            return None, pages, f"page after {after}: missing events or next_after"
        pages += 1
        n = len(page["events"]); sizes[n] = sizes.get(n, 0) + 1
        events.extend(page["events"])
        if n < limit:
            return events, pages, sizes
        if page["next_after"] <= after:
            return None, pages, "next_after did not advance"
        after = page["next_after"]

def main():
    if sys.argv[1] == "--fixture":
        events = json.load(open(sys.argv[2]))
        reqs, by_secret, n, ti, unknown = count(events)
        print(json.dumps({"requests": len(reqs), "approval_requests": n, "by_secret": by_secret,
                          "test_identity": ti, "unknown": unknown, "fields": {rid: {"approver": r["approver"], "decided_by": r["decided_by"]} for rid, r in reqs.items()}}))
        sys.exit(3 if unknown else 0)
    since, until, limit, out = sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4]
    started = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    events, pages, sizes = read(since, until, limit)
    ended = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    if events is None:
        print(json.dumps({"UNKNOWN": sizes, "pages": pages, "started": started, "ended": ended})); sys.exit(3)
    reqs, by_secret, n, ti, unknown = count(events)
    json.dump(events, open(out, "w"))
    print(json.dumps({"since": since, "until": until, "limit": limit, "started": started, "ended": ended,
                      "pages": pages, "page_sizes": sizes, "events": len(events),
                      "first": [events[0]["id"], events[0]["at"]] if events else None,
                      "last": [events[-1]["id"], events[-1]["at"]] if events else None,
                      "distinct_requests": len(reqs), "approval_requests": n,
                      "by_secret": dict(sorted(by_secret.items())), "sum_by_secret": sum(by_secret.values()),
                      "test_identity_requests": ti, "unknown": unknown}))
    sys.exit(3 if unknown or not events else 0)

main()
