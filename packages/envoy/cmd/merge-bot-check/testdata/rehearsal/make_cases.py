#!/usr/bin/env python3
"""Writes the recorded cases of `merge-bot-check rehearsal` (c-rehearsal-proof).

Run from this directory: `python3 make_cases.py`. Each case is a whole record, as `--record` writes
one: good.json is a good rehearsal (1), and each other file plants one case of the check's negative
control, or leaves one record unreadable. The record's reads are keyed as the command keys them;
every SHA is made from a name, and every tree from the files it holds, so a tree matches exactly
where the files match.
"""

import copy
import hashlib
import json
import os

REPO = "cybermonklabs/merge-queue-spike"
BOT = "legion-implementer[bot]"
AUTHOR = "sjawhar-agent[bot]"
DAY = "2027-01-02"
SINCE = DAY + "T10:00:00Z"
UNTIL = DAY + "T12:00:00Z"
PLANTED = "fail-on-test-branch"
STANDSTILL = "dispatch: merge bot: landing stands still"
UNTESTED = "dispatch: merge bot: a merge gave an untested tree"


def sha(name):
    return hashlib.sha1(name.encode()).hexdigest()


def uid(name):
    h = sha("staging " + name)
    return "019b7%s-%s-7%s-8%s-%s" % (h[:3], h[3:7], h[7:10], h[10:13], h[13:25])


def at(hms):
    return DAY + "T" + hms + "Z"


def blob(path, variant=""):
    return sha("blob " + path + variant)


def tree(files):
    return sha("tree " + json.dumps(sorted(files.items())))


def head(n, variant=""):
    return sha("head %d%s" % (n, variant))


def ref(n):
    return "rehearsal/r1/feature-%d" % n


def change(n):
    return {"change/%d.txt" % n: blob("change/%d.txt" % n)}


class World:
    def __init__(self):
        self.commits = {}
        self.files = {}

    def commit(self, name, files, parent, message):
        c = sha("commit " + name)
        self.files[c] = dict(files)
        self.commits[c] = {"sha": c, "tree": {"sha": tree(files)}, "parents": [{"sha": parent}] if parent else [], "message": message}
        return c


def render(**v):
    w = World()
    reads = {}
    log = []
    stagings = []
    journal = []
    groups = []
    pulls = {}
    runs = {}

    main0 = w.commit("main0", {"README.md": blob("README.md")}, None, "initial")
    tip = [main0]

    def merge(n, name=None, extra=None):
        parent = tip[0]
        files = dict(w.files[parent])
        files.update(change(n))
        if extra:
            files.update(extra)
        c = w.commit(name or "merge %d" % n, files, parent, "feature %d (#%d)" % (n, n))
        tip[0] = c
        return c

    def staging(name, group, base, members, started, pushes, verdict="passed", ended=None, half_of=None, left=None):
        sid = uid(name)
        parent = base
        files = dict(w.files[base])
        chain = []
        for n, h in members:
            files.update(change(n))
            parent = w.commit("%s chain %d" % (name, n), files, parent, "merge bot staging: %s (#%d)\n" % (h, n))
            chain.append(parent)
        s = {
            "id": sid, "group_id": uid("group " + group), "half_of": uid(half_of) if half_of else None,
            "base_sha": base, "sha": parent, "tree": tree(files), "started_at": at(started),
            "ended_at": at(ended) if ended else None, "verdict": verdict,
            "members": [{"number": n, "head": h, "rank": {"known": False}} for n, h in members],
            "pushes": pushes(sid, parent), "cancels": [], "retried": [], "left": left or [],
        }
        stagings.append(s)
        return s

    def push(run, intended, sent, attempt=None, reruns=None):
        def make(sid, commit):
            p = {"n": 1, "ref": "automation/merge-bot/%s/1" % sid, "reason": "first", "intended_at": at(intended),
                 "sent_at": at(sent), "run": run, "run_url": "https://github.com/%s/actions/runs/%d" % (REPO, run),
                 "retry": [], "base_runs": []}
            if attempt is not None:
                p["attempt"] = attempt
            if reruns is not None:
                p["reruns"] = reruns(commit)
            return [p]
        return make

    def run(run_id, commit, attempts):
        # attempts: list of (started, updated, conclusion)
        rows = []
        for i, (started, updated, conclusion) in enumerate(attempts, 1):
            rows.append({"id": run_id, "run_attempt": i, "head_sha": commit, "head_branch": "automation/merge-bot/x/1",
                         "event": "push", "status": "completed", "conclusion": conclusion,
                         "created_at": at(attempts[0][0]), "run_started_at": at(started), "updated_at": at(updated)})
        runs[run_id] = rows

    def row(rid, s, n, h, commit, intended, posted, confirmed=None, landed=None, action="success_posted",
            refused_kind="", refused_reason="", refused_at=None, failure_at=None, main_before=""):
        journal.append({
            "id": rid, "staging": s["id"], "action": action, "main_before": main_before,
            "layers": [{"number": n, "head": h, "commit": commit, "landed_at": at(landed) if landed else None}],
            "refused_kind": refused_kind, "refused_reason": refused_reason, "intended_at": at(intended),
            "posted_at": at(posted) if posted else None, "confirmed_at": at(confirmed) if confirmed else None,
            "refused_at": at(refused_at) if refused_at else None, "failure_posted_at": at(failure_at) if failure_at else None,
        })

    def pull(n, h=None, base="main", merged=None, commit=None, files=None):
        pulls[n] = {
            "pull": {"number": n, "state": "closed" if merged else "open", "merged": bool(merged),
                     "head": {"sha": h or head(n), "ref": ref(n)}, "base": {"ref": base},
                     "merged_at": at(merged) if merged else None,
                     "merge_commit_sha": commit or sha("test merge %d" % n), "user": {"login": AUTHOR}},
            "files": files if files is not None else [{"filename": f, "status": "added", "sha": b} for f, b in change(n).items()],
        }

    def group(name, base, members, pass_at):
        groups.append({"id": uid("group " + name), "pass_at": at(pass_at), "judgement": len(groups) + 1, "base_sha": base,
                       "members": [{"number": n, "head": h} for n, h in members], "size": 3, "left_out": [],
                       "mode": "land", "waits": None})

    def line(time, severity, message, **fields):
        pod = fields.pop("pod", "dispatch-0")
        payload = {"message": message}
        payload.update(fields)
        log.append({"logName": "projects/theorem-agent-infra/logs/stdout", "timestamp": at(time), "severity": severity,
                    "insertId": sha("log %s %s %d" % (time, message, len(log)))[:16],
                    "resource": {"type": "k8s_container", "labels": {"cluster_name": "dispatch", "namespace_name": "dispatch",
                                                                      "container_name": "envoy-dispatch", "pod_name": pod}},
                    "jsonPayload": payload})

    # Group 1: the whole group, [101, 102, 103]; the bot restarts between #101's merge and #102's.
    g1 = [(101, head(101)), (102, head(102)), (103, head(103))]
    group("g1", main0, g1, "10:01:00")
    s1_left = []
    if v.get("missing_land"):
        s1_left = [{"number": 103, "head": head(103), "reason": "not_ready", "run": 9001, "test": "the pull request is a draft", "told": True,
                    "comment": "https://github.com/%s/pull/103#issuecomment-6103" % REPO}]
    s1 = staging("s1", "g1", main0, [(101, head(101)), (102, head(102)), (103, head(103))], "10:02:00",
                 push(9001, "10:02:05", "10:02:10"), ended="10:08:30", left=s1_left)
    run(9001, s1["sha"], [("10:02:20", "10:06:00", "success")])
    m101 = merge(101)
    row(1, s1, 101, head(101), m101, "10:06:30", "10:06:31", "10:06:35", "10:06:34", main_before=main0)
    pull(101, merged="10:06:34", commit=m101)
    if not v.get("missing_restart"):
        line("10:07:00", "INFO", "dispatch: starting", processor="unknown", pod="dispatch-1")
    before = tip[0]
    m102 = merge(102, extra={"stray.txt": blob("stray.txt")} if v.get("tree_differs") else None)
    row(2, s1, 102, head(102), m102, "10:08:00", "10:08:01", "10:08:05", "10:08:04", main_before=before)
    pull(102, merged="10:08:04", commit=m102)
    if v.get("tree_differs_logged"):
        line("10:08:06", "ERROR", UNTESTED, repo=REPO, staging=s1["id"], group=s1["group_id"], member=102, commit=m102,
             tree=w.commits[m102]["tree"]["sha"], tested=tree(dict(w.files[main0], **change(101), **change(102))))
    if v.get("missing_land"):
        pull(103)
    else:
        before = tip[0]
        m103 = merge(103)
        h103 = head(103, "-moved") if v.get("restart_other_head") else head(103)
        row(3, s1, 103, h103, m103, "10:08:20", "10:08:21", "10:08:25", "10:08:24", main_before=before)
        if v.get("restart_merged_twice"):
            row(31, s1, 103, head(103), m103, "10:09:00", "10:09:01", "10:09:05", "10:08:24", main_before=m103)
        pull(103, h=h103, merged="10:08:24", commit=m103)

    # Group 4: one member whose first merge call GitHub refuses with 405.
    g4 = [(401, head(401))]
    group("g4", tip[0], g4, "10:19:00")
    s4 = staging("s4", "g4", tip[0], g4, "10:20:00", push(9401, "10:20:05", "10:20:10"), ended="10:26:40")
    run(9401, s4["sha"], [("10:20:20", "10:24:00", "success")])
    before = tip[0]
    refusal = 'status 405: {"message":"Pull Request is not mergeable","documentation_url":"https://docs.github.com/rest/pulls/pulls#merge-a-pull-request","status":"405"}'
    if v.get("missing_405"):
        m401 = merge(401)
        row(4, s4, 401, head(401), m401, "10:24:30", "10:24:31", "10:24:35", "10:24:34", main_before=before)
        pull(401, merged="10:24:34", commit=m401)
    else:
        row(4, s4, 401, head(401), "", "10:24:30", "10:25:30", action="failure_posted", refused_kind="github_refused",
            refused_reason=refusal, refused_at="10:25:31", failure_at="10:25:32", main_before=before)
        line("10:25:31", "WARNING", "dispatch: merge bot: GitHub refused a merge call", repo=REPO, staging=s4["id"], number=401, refusals=1, reason=refusal)
        m401 = merge(401)
        second = "10:26:00" if v.get("second_call_too_soon") else "10:26:32"
        if v.get("third_call"):
            row(5, s4, 401, head(401), "", "10:26:31", "10:26:32", action="failure_posted", refused_kind="github_refused",
                refused_reason=refusal, refused_at="10:26:33", failure_at="10:26:34", main_before=before)
            row(6, s4, 401, head(401), m401, "10:27:40", "10:27:41", "10:27:45", "10:27:44", main_before=before)
            pull(401, merged="10:27:44", commit=m401)
        else:
            row(5, s4, 401, head(401), m401, "10:26:31" if second != "10:26:00" else "10:25:59", second, "10:26:36", "10:26:35", main_before=before)
            pull(401, merged="10:26:35", commit=m401)

    # Group 2: the planted member #201 holds fail-on-test-branch; #202 and #203 run again and merge.
    base2 = tip[0]
    g2 = [(201, head(201)), (202, head(202)), (203, head(203))]
    group("g2", base2, g2, "10:39:00")
    planted_files = [{"filename": "change/201.txt", "status": "added", "sha": blob("change/201.txt")}]
    if not v.get("missing_planted"):
        planted_files.append({"filename": PLANTED, "status": "added", "sha": blob(PLANTED)})
    second_started, second_updated, recorded = "10:44:30", "10:48:00", "10:48:10"
    if v.get("second_run_started_after_split"):
        second_started, second_updated, recorded = "10:49:10", "10:52:30", "10:52:40"
    if v.get("second_run_recorded_after_split"):
        recorded = "10:49:30"
    attempts = [("10:40:20", "10:44:00", "failure")]
    if not (v.get("no_second_run") or v.get("second_run_other_commit")):
        attempts.append((second_started, second_updated, "failure"))

    def reruns(commit):
        rows = [{"attempt": 1, "commit": commit, "recorded_at": at("10:44:10")}]
        if len(attempts) > 1:
            rows.append({"attempt": 2, "commit": commit, "recorded_at": at(recorded)})
        return [{"run": 9201, "attempts": rows}]

    s2a = staging("s2a", "g2", base2, g2, "10:40:00", push(9201, "10:40:05", "10:40:10", attempt=len(attempts), reruns=reruns),
                  verdict="splits", ended="10:48:30")
    run(9201, s2a["sha"], attempts)
    split_of = "s2a"
    if v.get("second_run_other_commit"):
        s2r = staging("s2r", "g2", base2, g2, "10:44:30", push(9211, "10:44:35", "10:44:40", attempt=1,
                      reruns=lambda c: [{"run": 9211, "attempts": [{"attempt": 1, "commit": c, "recorded_at": at("10:48:10")}]}]),
                      verdict="splits", ended="10:48:30")
        run(9211, s2r["sha"], [("10:44:50", "10:48:00", "failure")])
        split_of = "s2r"
    left201 = [{"number": 201, "head": head(201), "reason": "failed_alone", "run": 9202,
                "test": "//tests:planted (fail-on-test-branch is present)", "told": True,
                "comment": "https://github.com/%s/pull/201#issuecomment-7001" % REPO}]
    if v.get("planted_no_reason"):
        left201[0].update({"told": False, "comment": ""})
    if v.get("planted_stayed") or v.get("planted_merged"):
        left201 = []
    s2b = staging("s2b", "g2", base2, [(201, head(201))], "10:49:00", push(9202, "10:49:05", "10:49:10"),
                  verdict="passed" if v.get("planted_merged") else ("" if v.get("planted_stayed") else "leaves"),
                  ended=None if v.get("planted_stayed") else "10:57:30", half_of=split_of, left=left201)
    run(9202, s2b["sha"], [("10:49:20", "10:53:00", "success")] if v.get("planted_merged") else
        [("10:49:20", "10:53:00", "failure"), ("10:53:10", "10:57:00", "failure")])
    others = [(203, head(203))] if v.get("others_not_run_again") else [(202, head(202)), (203, head(203))]
    s2c = staging("s2c", "g2", base2, others, "10:57:40", push(9203, "10:57:45", "10:57:50"), ended="11:02:40", half_of=split_of)
    run(9203, s2c["sha"], [("10:57:55", "11:01:40", "success")])
    if v.get("planted_merged"):
        before = tip[0]
        m201 = merge(201)
        row(50, s2b, 201, head(201), m201, "10:53:20", "10:53:21", "10:53:25", "10:53:24", main_before=before)
        pull(201, merged="10:53:24", commit=m201, files=planted_files)
    else:
        pull(201, files=planted_files)
    if v.get("others_not_run_again"):
        pull(202)
    else:
        before = tip[0]
        m202 = merge(202)
        row(7, s2c, 202, head(202), m202, "11:02:00", "11:02:01", "11:02:05", "11:02:04", main_before=before)
        pull(202, merged="11:02:04", commit=m202)
    if v.get("others_not_merged"):
        pull(203)
    else:
        before = tip[0]
        m203 = merge(203)
        row(8, s2c, 203, head(203), m203, "11:02:30", "11:02:31", "11:02:35", "11:02:34", main_before=before)
        pull(203, merged="11:02:34", commit=m203)
    comments = {201: [] if v.get("planted_stayed") or v.get("planted_merged") or v.get("planted_no_reason") else [
        {"id": 7001, "user": {"login": BOT, "type": "Bot"}, "created_at": at("10:57:31"),
         "html_url": "https://github.com/%s/pull/201#issuecomment-7001" % REPO,
         "body": "#201 leaves the merge bot's group: its run failed alone on //tests:planted (fail-on-test-branch is present)."}]}

    # Group 3: #301 is the lower layer of a stack under #302, and GitHub does not answer #301's read;
    # #303 is unrelated and merges from the same staging.
    base3 = tip[0]
    g3 = [(301, head(301)), (302, head(302)), (303, head(303))]
    group("g3", base3, g3, "11:09:00")
    left3 = [
        {"number": 301, "head": head(301), "reason": "not_ready", "run": 9301,
         "test": "no merge for 10 minutes: GitHub does not answer the merge bot's read of #301", "told": True,
         "comment": "https://github.com/%s/pull/301#issuecomment-7301" % REPO},
        {"number": 302, "head": head(302), "reason": "layer_below_left", "run": 9301, "test": "#301", "told": True,
         "comment": "https://github.com/%s/pull/302#issuecomment-7302" % REPO},
    ]
    if v.get("silent_without_upper"):
        left3 = left3[:1]
    if v.get("missing_silent"):
        left3 = []
    s3 = staging("s3", "g3", base3, g3, "11:10:00", push(9301, "11:10:05", "11:10:10"), ended="11:25:00", left=left3)
    run(9301, s3["sha"], [("11:10:20", "11:14:00", "success")])
    leave = "11:34:20" if v.get("silent_stayed") else "11:24:20"
    if not (v.get("silent_no_warn") or v.get("missing_silent")):
        line(leave, "WARNING", STANDSTILL, repo=REPO, staging=s3["id"], group=s3["group_id"],
             reason="#301 leaves: no merge for 10 minutes: GitHub does not answer the merge bot's read of #301",
             member=301, since=at("11:14:20"), waited="10m0s")
    if v.get("silent_others_unanswered"):
        line("11:24:10", "WARNING", STANDSTILL, repo=REPO, staging=s3["id"], group=s3["group_id"],
             reason="GitHub does not answer the merge bot's read of #303", member=303, since=at("11:14:10"), waited="10m0s")
    pull(301)
    pull(302, base=ref(301), files=[{"filename": "change/302.txt", "status": "added", "sha": blob("change/302.txt")}])
    if v.get("missing_silent"):
        before = tip[0]
        m301 = merge(301)
        row(90, s3, 301, head(301), m301, "11:14:30", "11:14:31", "11:14:35", "11:14:34", main_before=before)
        pull(301, merged="11:14:34", commit=m301)
        before = tip[0]
        m302 = merge(302)
        row(91, s3, 302, head(302), m302, "11:14:50", "11:14:51", "11:14:55", "11:14:54", main_before=before)
        pull(302, base=ref(301), merged="11:14:54", commit=m302,
             files=[{"filename": "change/302.txt", "status": "added", "sha": blob("change/302.txt")}])
    if v.get("silent_without_upper"):
        before = tip[0]
        m302 = merge(302)
        row(92, s3, 302, head(302), m302, "11:24:30", "11:24:31", "11:24:35", "11:24:34", main_before=before)
        pull(302, base=ref(301), merged="11:24:34", commit=m302,
             files=[{"filename": "change/302.txt", "status": "added", "sha": blob("change/302.txt")}])
    if v.get("silent_others_not_merged"):
        pull(303)
    elif v.get("silent_others_new_staging"):
        s3b = staging("s3b", "g3", tip[0], [(303, head(303))], "11:25:10", push(9302, "11:25:15", "11:25:20"), ended="11:30:00")
        run(9302, s3b["sha"], [("11:25:30", "11:29:00", "success")])
        before = tip[0]
        m303 = merge(303)
        row(10, s3b, 303, head(303), m303, "11:29:30", "11:29:31", "11:29:35", "11:29:34", main_before=before)
        pull(303, merged="11:29:34", commit=m303)
    else:
        before = tip[0]
        m303 = merge(303)
        t = ("11:34:40", "11:34:41", "11:34:45", "11:34:44") if v.get("silent_stayed") else ("11:24:40", "11:24:41", "11:24:45", "11:24:44")
        row(9, s3, 303, head(303), m303, *t, main_before=before)
        pull(303, merged=t[3], commit=m303)

    # The reads, keyed as the command keys them.
    def put(key, answer=None, error=None):
        reads[key] = {"error": error} if error else {"answer": answer}

    plain = copy.deepcopy(stagings)
    for s in plain:
        for p in s["pushes"]:
            p.pop("attempt", None)
            p.pop("reruns", None)
    put("dispatch groups " + DAY, {"groups": groups})
    put("dispatch staging " + DAY, {"stagings": plain})
    if v.get("no_attempts_record"):
        put("dispatch staging attempts " + DAY, error="Dispatch merge-bot/staging: HTTP 400")
    else:
        put("dispatch staging attempts " + DAY, {"stagings": stagings})
    if v.get("unreadable_journal"):
        put("dispatch journal " + DAY, error="Dispatch merge-bot/journal: HTTP 502")
    else:
        put("dispatch journal " + DAY, {"entries": sorted(journal, key=lambda r: r["id"])})
    for n, p in sorted(pulls.items()):
        put("github pull %d" % n, p["pull"])
        put("github pull %d files" % n, {"source": "/repos/%s/pulls/%d/files" % (REPO, n), "rows": p["files"], "total_count": None, "pages": 1})
    for n, rows in comments.items():
        put("github issue %d comments" % n, {"source": "/repos/%s/issues/%d/comments" % (REPO, n), "rows": rows, "total_count": None, "pages": 1})
    for c, body in w.commits.items():
        if v.get("unreadable_commit") and c == m102:
            put("github commit " + c, error="GitHub GET /repos/%s/git/commits/%s: HTTP 502" % (REPO, c))
        else:
            put("github commit " + c, body)
    for run_id, rows in runs.items():
        put("github run %d" % run_id, rows[-1])
        for r in rows:
            put("github run %d attempt %d" % (run_id, r["run_attempt"]), r)
    # Compares for merges whose parent tree is not the chain's tree before the member.
    for s in stagings:
        chain = chain_of(w, s)
        for j in journal:
            if j["staging"] != s["id"] or not j["layers"][0]["commit"] or j["confirmed_at"] is None:
                continue
            n = j["layers"][0]["number"]
            if n not in chain:
                continue
            c = j["layers"][0]["commit"]
            p = w.commits[c]["parents"][0]["sha"]
            prev = chain[n]["prev"]
            if w.commits[p]["tree"]["sha"] == w.commits[prev]["tree"]["sha"]:
                continue
            put("github compare %s...%s" % (p, c), {"files": diff(w.files[p], w.files[c])})
            put("github compare %s...%s" % (prev, chain[n]["commit"]), {"files": diff(w.files[prev], w.files[chain[n]["commit"]])})
    if v.get("unreadable_log"):
        put("log", error="Cloud Logging entries:list: HTTP 403")
    else:
        put("log", {"entries": sorted(log, key=lambda e: e["timestamp"])})
    policies = [
        {"name": "projects/theorem-agent-infra/alertPolicies/1", "displayName": "Dispatch merge bot: the landing stands still",
         "enabled": True, "severity": "WARNING",
         "conditions": [{"displayName": "the merge bot merged nothing for 10 minutes or more", "conditionMatchedLog": {
             "filter": 'resource.type="k8s_container" AND (textPayload=~"^time=[^ ]+ level=WARN msg=\\"%s\\" " OR (severity="WARNING" AND jsonPayload.message="%s"))' % (STANDSTILL, STANDSTILL)}}]},
        {"name": "projects/theorem-agent-infra/alertPolicies/2", "displayName": "Dispatch merge bot: a merge gave an untested tree",
         "enabled": True, "severity": "ERROR",
         "conditions": [{"displayName": "a merge by the merge bot gave a tree that no test read", "conditionMatchedLog": {
             "filter": 'resource.type="k8s_container" AND (textPayload=~"^time=[^ ]+ level=ERROR msg=\\"%s\\" " OR (severity="ERROR" AND jsonPayload.message="%s"))' % (UNTESTED, UNTESTED)}}]},
    ]
    if v.get("silent_no_page"):
        policies[0]["enabled"] = False
    put("alert policies", {"alertPolicies": policies})
    return {"repo": REPO, "since": SINCE, "until": UNTIL, "reads": dict(sorted(reads.items()))}


def chain_of(w, s):
    out = {}
    c = s["sha"]
    walked = []
    while c != s["base_sha"]:
        walked.append(c)
        c = w.commits[c]["parents"][0]["sha"]
    walked.reverse()
    prev = s["base_sha"]
    for m, c in zip(s["members"], walked):
        out[m["number"]] = {"commit": c, "prev": prev}
        prev = c
    return out


def diff(a, b):
    files = []
    for path in sorted(set(a) | set(b)):
        if path not in a:
            files.append({"filename": path, "status": "added", "sha": b[path]})
        elif path not in b:
            files.append({"filename": path, "status": "removed", "sha": a[path]})
        elif a[path] != b[path]:
            files.append({"filename": path, "status": "modified", "sha": b[path]})
    return files


CASES = {
    "good": ({}, "A good rehearsal (1): every step, as the bot's journal, GitHub and the bot's log record it."),
    "tree-differs": ({"tree_differs": True}, "#102's merge holds stray.txt, which its staging did not test, and the bot logged no ERROR line."),
    "tree-differs-logged": ({"tree_differs": True, "tree_differs_logged": True}, "#102's merge holds stray.txt; the bot logged ERROR and the policy pages, but the tree still differs."),
    "planted-stayed": ({"planted_stayed": True}, "The planted member #201 never leaves and never merges."),
    "planted-merged": ({"planted_merged": True}, "The planted member #201 merges."),
    "planted-no-reason": ({"planted_no_reason": True}, "The planted member #201 leaves, and no comment tells its reason."),
    "others-not-run-again": ({"others_not_run_again": True}, "#202 is not in any later staging of the planted group."),
    "others-not-merged": ({"others_not_merged": True}, "#203 runs again and passes, and does not merge."),
    "no-second-run": ({"no_second_run": True}, "The planted group's failed run has no second attempt."),
    "second-run-other-commit": ({"second_run_other_commit": True}, "The bot runs the planted group again at another staging commit, not the failed job at the same one."),
    "second-run-recorded-after-split": ({"second_run_recorded_after_split": True}, "GitHub ran attempt 2 before the split, and the bot recorded it after the split."),
    "second-run-started-after-split": ({"second_run_started_after_split": True}, "Attempt 2 started after the group split."),
    "second-call-too-soon": ({"second_call_too_soon": True}, "The second merge call of #401 comes 29 seconds after the 405."),
    "third-call": ({"third_call": True}, "GitHub refuses #401's second call too, and the bot calls a third time."),
    "silent-stayed": ({"silent_stayed": True}, "#301 leaves 20 minutes after its landing could first wait for it."),
    "silent-without-upper": ({"silent_without_upper": True}, "#301 leaves, and #302, the layer above it, stays and merges."),
    "silent-no-warn": ({"silent_no_warn": True}, "#301 leaves, and the bot's log holds no WARN line for it."),
    "silent-no-page": ({"silent_no_page": True}, "#301 leaves with its WARN line, and no enabled alert policy pages that line."),
    "silent-others-not-merged": ({"silent_others_not_merged": True}, "#303 does not merge after #301 leaves."),
    "silent-others-new-staging": ({"silent_others_new_staging": True}, "#303 merges only from a new staging."),
    "silent-others-unanswered": ({"silent_others_unanswered": True}, "The bot's log shows that GitHub did not answer #303's read either."),
    "restart-merged-twice": ({"restart_merged_twice": True}, "After the restart, the journal holds two merges of #103."),
    "restart-other-head": ({"restart_other_head": True}, "After the restart, #103 merges at a head other than its tested head."),
    "missing-land": ({"missing_land": True}, "#103 leaves group 1, so no group merges whole."),
    "missing-planted": ({"missing_planted": True}, "No member holds fail-on-test-branch."),
    "missing-405": ({"missing_405": True}, "GitHub merges #401 at its first call: no 405."),
    "missing-silent": ({"missing_silent": True}, "Every member of group 3 merges: no member's fact goes unanswered."),
    "missing-restart": ({"missing_restart": True}, "The bot's log holds no restart."),
    "unreadable-journal": ({"unreadable_journal": True}, "Dispatch's journal answers 502."),
    "unreadable-log": ({"unreadable_log": True}, "Cloud Logging refuses the log read."),
    "unreadable-commit": ({"unreadable_commit": True}, "GitHub answers 502 for #102's merge commit."),
    "no-attempts-record": ({"no_attempts_record": True}, "Dispatch refuses attempts=true, as a Dispatch without t-second-run does."),
}


def dump(record):
    """One line for each field and for each read, so a case's diff from good.json names its reads."""
    lines = ["{"]
    for key in ("note", "repo", "since", "until"):
        lines.append("  %s: %s," % (json.dumps(key), json.dumps(record[key])))
    lines.append('  "reads": {')
    reads = list(record["reads"].items())
    for i, (key, read) in enumerate(reads):
        lines.append("    %s: %s%s" % (json.dumps(key), json.dumps(read, separators=(",", ":")), "," if i < len(reads) - 1 else ""))
    lines.append("  }")
    lines.append("}")
    return "\n".join(lines) + "\n"


def main():
    here = os.path.dirname(os.path.abspath(__file__))
    for name, (variant, note) in CASES.items():
        record = render(**variant)
        record = {"note": note, **record}
        with open(os.path.join(here, name + ".json"), "w") as f:
            f.write(dump(record))


if __name__ == "__main__":
    main()
