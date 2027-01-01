#!/usr/bin/env python3
"""Writes the recorded cases of `merge-bot-check rehearsal` (c-rehearsal-proof).

Run from this directory: `python3 make_cases.py`. Each case is a whole record, as `--record` writes
one: good.json is a good rehearsal (1), and each other file plants one case of the check's negative
control, leaves one record unreadable, or changes a good rehearsal in a way the check must accept.
The record's reads are keyed as the command keys them; every SHA is made from a name, and every
tree from the files it holds, with their modes, so a tree matches exactly where the files match.

good.json holds no record of a run's attempts: that record is t-second-run's, and no bot code
writes it yet. The check reads that part UNKNOWN, and so does each fact only the fault proxy's log
holds.
"""

import hashlib
import json
import os

REPO = "cybermonklabs/merge-queue-spike"
DAY = "2027-01-02"
DAY_BEFORE = "2027-01-01"
SINCE = DAY + "T10:00:00Z"
UNTIL = DAY + "T12:00:00Z"
PLANTED = "fail-on-test-branch"
STANDSTILL = "dispatch: merge bot: landing stands still"
UNTESTED = "dispatch: merge bot: a merge gave an untested tree"
PROJECT = "theorem-agent-infra"
LOG = {"project": PROJECT, "cluster": "dispatch", "namespace": "dispatch", "container": "envoy-dispatch"}
CHANNEL = "projects/%s/notificationChannels/11" % PROJECT
REASONS = {
    "failed_alone": "its staging held only it, or only its stack's layers, and failed on failed-target evidence that is not complete, which names no other cause",
    "not_ready": "it was not ready when the merge bot read it again",
    "layer_below_left": "the layer it stands on left this staging, and a layer cannot stay in a group without it",
}
FILE = "100644"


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


def issue(n):
    return "RHR-%d" % n


def change(n, mode=FILE):
    path = "change/%d.txt" % n
    return {path: [mode, blob(path)]}


def tree_answer(files):
    """GitHub's recursive tree: each directory and each file, with its mode, type and object."""
    entries = []
    dirs = {}
    for path, (mode, b) in files.items():
        parts = path.split("/")
        for i in range(1, len(parts)):
            d = "/".join(parts[:i])
            dirs.setdefault(d, {})[path] = [mode, b]
        entries.append({"path": path, "mode": mode, "type": "blob", "sha": b, "size": 10, "url": "https://api.github.com/repos/%s/git/blobs/%s" % (REPO, b)})
    for d, held in dirs.items():
        t = tree(held)
        entries.append({"path": d, "mode": "040000", "type": "tree", "sha": t, "url": "https://api.github.com/repos/%s/git/trees/%s" % (REPO, t)})
    entries.sort(key=lambda e: e["path"])
    return {"sha": tree(files), "url": "https://api.github.com/repos/%s/git/trees/%s" % (REPO, tree(files)), "tree": entries, "truncated": False}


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
    groups = {DAY_BEFORE: [], DAY: []}
    pulls = {}
    runs = {}
    jobs = {}
    comments = {}
    until = v.get("until", UNTIL)

    main0 = w.commit("main0", {"README.md": [FILE, blob("README.md")]}, None, "initial")
    tip = [main0]

    def merge(n, name=None, extra=None, files_of=None):
        parent = tip[0]
        files = dict(w.files[parent])
        files.update(files_of or change(n))
        if extra:
            files.update(extra)
        c = w.commit(name or "merge %d" % n, files, parent, "feature %d (#%d)" % (n, n))
        tip[0] = c
        return c

    def staging(name, group, base, members, started, pushes, verdict="passed", ended=None, half_of=None, left=None):
        sid = uid(name)
        parent = base
        files = dict(w.files[base])
        for n, h in members:
            files.update(change(n))
            parent = w.commit("%s chain %d" % (name, n), files, parent, "merge bot staging: %s (#%d)\n" % (h, n))
        s = {
            "id": sid, "group_id": uid("group " + group), "half_of": uid(half_of) if half_of else None,
            "base_sha": base, "sha": parent, "tree": tree(files), "started_at": at(started),
            "ended_at": at(ended) if ended else None, "verdict": verdict,
            "members": [{"number": n, "head": h, "rank": {"known": True, "issue_key": issue(n)}} for n, h in members],
            "pushes": pushes(sid), "cancels": [], "retried": [], "left": left or [],
        }
        stagings.append(s)
        return s

    def push(run, intended, sent):
        def make(sid):
            return [{"n": 1, "ref": "automation/merge-bot/%s/1" % sid, "reason": "first", "intended_at": at(intended),
                     "sent_at": at(sent), "run": run, "run_url": "https://github.com/%s/actions/runs/%d" % (REPO, run),
                     "retry": [], "base_runs": []}]
        return make

    def run(run_id, commit, attempts, head_sha=None):
        # attempts: list of (started, updated, conclusion)
        rows = []
        for i, (started, updated, conclusion) in enumerate(attempts, 1):
            rows.append({"id": run_id, "run_attempt": i, "head_sha": head_sha or commit, "head_branch": "automation/merge-bot/x/1",
                         "event": "push", "status": "completed", "conclusion": conclusion,
                         "created_at": at(attempts[0][0]), "run_started_at": at(started), "updated_at": at(updated)})
        runs[run_id] = rows

    def job(job_id, name, attempt, conclusion):
        return {"id": job_id, "name": name, "run_attempt": attempt, "status": "completed", "conclusion": conclusion}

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
                     "merge_commit_sha": commit or sha("test merge %d" % n), "user": {"login": "sjawhar-agent[bot]"}},
            "files": files if files is not None else [{"filename": f, "status": "added", "sha": b} for f, (_, b) in change(n).items()],
        }

    def group(name, base, members, pass_at, day=DAY):
        groups[day].append({"id": uid("group " + name), "pass_at": at(pass_at), "judgement": len(groups[DAY]) + 1, "base_sha": base,
                            "members": [{"number": n, "head": h, "rank": {"known": True, "issue_key": issue(n)}} for n, h in members],
                            "size": 3, "left_out": [], "mode": "land", "waits": None})

    def line(time, severity, message, container="envoy-dispatch", **fields):
        pod = fields.pop("pod", "dispatch-0")
        payload = {"message": message}
        payload.update(fields)
        log.append({"logName": "projects/%s/logs/stdout" % PROJECT, "timestamp": at(time), "severity": severity,
                    "insertId": sha("log %s %s %d" % (time, message, len(log)))[:16],
                    "resource": {"type": "k8s_container", "labels": {"project_id": PROJECT, "cluster_name": "dispatch", "namespace_name": "dispatch",
                                                                      "container_name": container, "pod_name": pod}},
                    "jsonPayload": payload})

    def comment(n, cid, when, body, author=None):
        comments.setdefault(issue(n), []).append({
            "id": cid, "issue_key": issue(n), "artifact_id": None, "author": author or {"kind": "system", "id": "merge-bot"},
            "body": body, "anchor": None, "reply_to": None, "answers": None, "ask_id": None, "turn": None,
            "resolved": False, "resolved_by": None, "resolved_at": None, "edited_at": None, "deleted_at": None,
            "deleted_by": None, "suggestion": None, "created_at": at(when), "mentions": [], "deliveries": [], "reply_block": None})

    def departure(s_name, n, h, reason, run_id, test, told_at, tell=True):
        """A departure as the bot records it: its row, and its comment on the member's Dispatch issue."""
        cid = "c" + sha("comment %s %d" % (s_name, n))[:12]
        body = "#%d at %.12s left merge bot staging %s on %s.\nReason: %s.\nRun: https://github.com/%s/actions/runs/%d\n%s\n" % (
            n, h, uid(s_name), REPO, REASONS[reason], REPO, run_id, test)
        if tell:
            comment(n, cid, told_at, body)
        return {"number": n, "head": h, "reason": reason, "run": run_id, "test": test, "told": tell,
                "comment": "dispatch://%s/comment/%s" % (issue(n), cid) if tell else ""}

    # Each member's issue holds a person's comment, which is no departure.
    for n in (101, 102, 103, 104, 201, 202, 203, 301, 302, 303, 401):
        comment(n, "c" + sha("note %d" % n)[:12], "09:00:00", "Rehearsal member #%d." % n, author={"kind": "user", "id": "sjawhar"})

    # Group 1: the whole group, [101, 102, 103]; the bot restarts between #101's merge and #102's.
    g1 = [(101, head(101)), (102, head(102)), (103, head(103))]
    group("g1", main0, g1 + ([(104, head(104))] if v.get("land_group_unstaged_member") else []), "10:01:00",
          day=DAY_BEFORE if v.get("group_record_previous_day") else DAY)
    s1_left = []
    if v.get("missing_land"):
        s1_left = [departure("s1", 103, head(103), "not_ready", 9001, "the pull request is a draft", "10:06:50")]
    s1 = staging("s1", "g1", main0, g1, "10:02:00", push(9001, "10:02:05", "10:02:10"), ended="10:08:30", left=s1_left)
    run(9001, s1["sha"], [("10:02:20", "10:06:00", "success")])
    m101 = merge(101)
    row(1, s1, 101, head(101), m101, "10:06:30", "10:06:31", "10:06:35", "10:06:34", main_before=main0)
    if v.get("restart_merged_before_and_after"):
        row(32, s1, 101, head(101), m101, "10:09:00", "10:09:01", "10:09:05", "10:06:34", main_before=m101)
    pull(101, merged="10:06:34", commit=m101)
    if not v.get("missing_restart"):
        line("10:07:00", "INFO", "dispatch: starting", processor="unknown", pod="dispatch-1",
             container="dispatch-migrate" if v.get("restart_other_container") else "envoy-dispatch")
    before = tip[0]
    m102 = merge(102, extra={"stray.txt": [FILE, blob("stray.txt")]} if v.get("tree_differs") else None)
    row(2, s1, 102, head(102), "" if v.get("tree_empty_commit") else m102, "10:08:00", "10:08:01", "10:08:05", "10:08:04", main_before=before)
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
        if v.get("restart_github_not_merged"):
            pull(103, h=h103)
        else:
            pull(103, h=h103, merged="10:08:24", commit=m103)
    pull(104)

    # Group 4: one member whose first merge call GitHub refuses with 405.
    g4 = [(401, head(401))]
    group("g4", tip[0], g4, "10:19:00")
    s4 = staging("s4", "g4", tip[0], g4, "10:20:00", push(9401, "10:20:05", "10:20:10"), ended="10:28:40")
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
        if v.get("third_call"):
            row(5, s4, 401, head(401), "", "10:26:31", "10:26:32", action="failure_posted", refused_kind="github_refused",
                refused_reason=refusal, refused_at="10:26:33", failure_at="10:26:34", main_before=before)
            row(6, s4, 401, head(401), m401, "10:27:40", "10:27:41", "10:27:45", "10:27:44", main_before=before)
            pull(401, merged="10:27:44", commit=m401)
        elif v.get("second_call_too_soon"):
            row(5, s4, 401, head(401), m401, "10:25:59", "10:26:00", "10:26:12", "10:26:10", main_before=before)
            pull(401, merged="10:26:10", commit=m401)
        else:
            row(5, s4, 401, head(401), m401, "10:26:31", "10:26:32", "10:26:36", "10:26:35", main_before=before)
            pull(401, merged="10:26:35", commit=m401)
        if v.get("status_post_not_a_call"):
            # The bot posted its status for a merge, and its guard stopped before the call.
            row(55, s4, 401, head(401), "", "10:27:00", "10:27:01", action="merge", main_before=m401)

    # Group 2: the planted member #201 holds fail-on-test-branch; #202 and #203 run again and merge.
    base2 = tip[0]
    g2 = [(201, head(201)), (202, head(202)), (203, head(203))]
    group("g2", base2, g2, "10:39:00")
    planted_files = [{"filename": "change/201.txt", "status": "added", "sha": blob("change/201.txt")}]
    if v.get("planted_nested_file"):
        planted_files.append({"filename": "tests/" + PLANTED, "status": "added", "sha": blob(PLANTED)})
    elif not v.get("missing_planted"):
        planted_files.append({"filename": PLANTED, "status": "added", "sha": blob(PLANTED)})
    attempts = [("10:40:20", "10:44:00", "success" if v.get("second_run_first_passed") else "failure")]
    if v.get("second_run_started_after_split"):
        attempts.append(("10:49:10", "10:52:30", "failure"))
    elif v.get("second_run_ended_after_split"):
        attempts.append(("10:44:30", "10:49:30", "failure"))
    elif not (v.get("no_second_run") or v.get("second_run_other_commit")):
        attempts.append(("10:44:30", "10:48:00", "failure"))
    if v.get("second_run_third_attempt"):
        attempts.append(("10:48:05", "10:48:25", "failure"))
    s2a = staging("s2a", "g2", base2, g2, "10:40:00", push(9201, "10:40:05", "10:40:10"), verdict="splits", ended="10:48:30")
    run(9201, s2a["sha"], attempts)
    first_test = "success" if v.get("second_run_first_passed") else "failure"
    jobs[(9201, 1)] = [job(92011, "test", 1, first_test), job(92012, "lint", 1, "success")]
    if len(attempts) > 1:
        rerun = [job(92013, "test", 2, "failure")] if not v.get("second_run_job_not_rerun") else [job(92011, "test", 1, first_test)]
        jobs[(9201, 2)] = rerun + [job(92012, "lint", 1, "success")]
    split_of = "s2a"
    if v.get("second_run_other_commit"):
        s2r = staging("s2r", "g2", base2, g2, "10:44:30", push(9211, "10:44:35", "10:44:40"), verdict="splits", ended="10:48:30")
        run(9211, s2r["sha"], [("10:44:50", "10:48:00", "failure")])
        split_of = "s2r"
    left201 = [departure("s2b", 201, head(201), "failed_alone", 9202, "//tests:planted (fail-on-test-branch is present)", "10:57:31",
                         tell=not v.get("planted_no_reason"))]
    if v.get("planted_comment_missing"):
        comments[issue(201)] = [c for c in comments[issue(201)] if c["author"]["kind"] != "system"]
    if v.get("planted_two_comments"):
        comment(201, "c" + sha("comment again 201")[:12], "10:58:00", comments[issue(201)][-1]["body"])
    if v.get("planted_stayed") or v.get("planted_merged"):
        left201 = []
        comments[issue(201)] = [c for c in comments[issue(201)] if c["author"]["kind"] != "system"]
    s2b = staging("s2b", "g2", base2, [(201, head(201))], "10:49:00", push(9202, "10:49:05", "10:49:10"),
                  verdict="passed" if v.get("planted_merged") else ("" if v.get("planted_stayed") else "leaves"),
                  ended=None if v.get("planted_stayed") else "10:57:30", half_of=split_of, left=left201)
    run(9202, s2b["sha"], [("10:49:20", "10:53:00", "success")] if v.get("planted_merged") else
        [("10:49:20", "10:53:00", "failure"), ("10:53:10", "10:57:00", "failure")])
    h202 = head(202, "-moved") if v.get("survivors_changed_head") else head(202)
    others = [(203, head(203))] if v.get("others_not_run_again") else [(202, h202), (203, head(203))]
    s2c = staging("s2c", "g2", base2, others, "10:57:40", push(9203, "10:57:45", "10:57:50"), ended="11:02:40", half_of=split_of)
    run(9203, s2c["sha"], [("10:57:55", "11:01:40", "success")], head_sha=sha("another commit") if v.get("survivors_run_other_commit") else None)
    if v.get("planted_merged"):
        before = tip[0]
        m201 = merge(201)
        row(50, s2b, 201, head(201), m201, "10:53:20", "10:53:21", "10:53:25", "10:53:24", main_before=before)
        pull(201, merged="10:53:24", commit=m201, files=planted_files)
    else:
        pull(201, h=head(201, "-moved") if v.get("planted_head_moved") else None, files=planted_files)
    if v.get("others_not_run_again"):
        pull(202)
    else:
        before = tip[0]
        m202 = merge(202)
        t202 = ("11:01:00", "11:01:01", "11:01:05", "11:01:04") if v.get("survivors_merged_before_pass") else ("11:02:00", "11:02:01", "11:02:05", "11:02:04")
        row(7, s2c, 202, h202, m202, *t202, main_before=before)
        if v.get("survivors_github_not_merged"):
            pull(202, h=h202)
        else:
            pull(202, h=h202, merged=t202[3], commit=m202)
    if v.get("others_not_merged"):
        pull(203)
    else:
        before = tip[0]
        m203 = merge(203)
        row(8, s2c, 203, head(203), m203, "11:02:30", "11:02:31", "11:02:35", "11:02:34", main_before=before)
        pull(203, merged="11:02:34", commit=m203)

    # Group 3: #301 is the lower layer of a stack under #302, and GitHub does not answer #301's read;
    # #303 is unrelated and merges from the same staging.
    base3 = tip[0]
    g3 = [(301, head(301)), (302, head(302)), (303, head(303))]
    group("g3", base3, g3, "11:09:00")
    stayed = v.get("silent_stayed")
    leave, told1, told2, ended3 = ("11:34:20", "11:34:21", "11:34:22", "11:35:00") if stayed else ("11:24:20", "11:24:21", "11:24:22", "11:25:00")
    left3 = [
        departure("s3", 301, head(301), "not_ready", 9301, "no merge for 10 minutes: GitHub does not answer the merge bot's read of #301", told1),
        departure("s3", 302, head(302), "layer_below_left", 9301, "#301", told2),
    ]
    if v.get("silent_without_upper"):
        left3 = left3[:1]
        comments[issue(302)] = [c for c in comments[issue(302)] if c["author"]["kind"] != "system"]
    if v.get("missing_silent"):
        left3 = []
        for n in (301, 302):
            comments[issue(n)] = [c for c in comments[issue(n)] if c["author"]["kind"] != "system"]
    s3 = staging("s3", "g3", base3, g3, "11:10:00", push(9301, "11:10:05", "11:10:10"), ended=ended3, left=left3)
    run(9301, s3["sha"], [("11:10:20", "11:14:00", "success")])
    if not (v.get("silent_no_warn") or v.get("missing_silent")):
        line(leave, "WARNING", STANDSTILL, repo=REPO, staging=s3["id"], group=s3["group_id"],
             reason="#301 leaves: no merge for 10 minutes: GitHub does not answer the merge bot's read of #301",
             member=301, since=at("11:14:20"), waited="20m0s" if stayed else "10m0s")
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
        m303 = merge(303, files_of=change(303, "100755") if v.get("tree_mode_differs") else None)
        if stayed:
            t = ("11:34:40", "11:34:41", "11:34:45", "11:34:44")
        elif v.get("silent_others_merged_before"):
            t = ("11:20:00", "11:20:01", "11:20:05", "11:20:04")
        else:
            t = ("11:24:40", "11:24:41", "11:24:45", "11:24:44")
        row(9, s3, 303, head(303), m303, *t, main_before=before)
        pull(303, merged=t[3], commit=m303)

    # The reads, keyed as the command keys them.
    def put(key, answer=None, error=None):
        reads[key] = {"error": error} if error else {"answer": answer}

    def listed(path, rows, key=None):
        page = {"source": path, "rows": rows, "total_count": len(rows) if key else None, "pages": 1}
        if key:
            page["key"] = key
        return page

    put("dispatch groups " + DAY_BEFORE, {"groups": groups[DAY_BEFORE]})
    put("dispatch groups " + DAY, {"groups": groups[DAY]})
    put("dispatch staging " + DAY, {"stagings": stagings})
    if v.get("unreadable_journal"):
        put("dispatch journal " + DAY, error="Dispatch merge-bot/journal: HTTP 502")
    else:
        put("dispatch journal " + DAY, {"entries": sorted(journal, key=lambda r: r["id"])})
    for key, rows in sorted(comments.items()):
        put("dispatch comments " + key, {"items": rows, "total": len(rows), "limit": 200, "offset": 0})
    put("github repo", {"full_name": REPO, "default_branch": "main"})
    for n, p in sorted(pulls.items()):
        if v.get("silent_unreadable_upper") and n == 302:
            put("github pull %d" % n, error="GitHub GET /repos/%s/pulls/%d: HTTP 502" % (REPO, n))
        else:
            put("github pull %d" % n, p["pull"])
        put("github pull %d files" % n, listed("/repos/%s/pulls/%d/files" % (REPO, n), p["files"]))
    for c, body in w.commits.items():
        if v.get("unreadable_commit") and c == m102:
            put("github commit " + c, error="GitHub GET /repos/%s/git/commits/%s: HTTP 502" % (REPO, c))
        else:
            put("github commit " + c, body)
    for run_id, rows in runs.items():
        put("github run %d" % run_id, rows[-1])
        for r in rows:
            put("github run %d attempt %d" % (run_id, r["run_attempt"]), r)
    for (run_id, attempt), rows in jobs.items():
        put("github run %d attempt %d jobs" % (run_id, attempt), listed("/repos/%s/actions/runs/%d/attempts/%d/jobs" % (REPO, run_id, attempt), rows, key="jobs"))
    # Each merge commit against the default branch, and the trees of merges whose parent is not the
    # tree the staging tested under the member.
    order = [c for c in w.commits if w.commits[c]["message"].startswith("feature ")]
    final = tip[0]
    for s in stagings:
        chain = chain_of(w, s)
        for j in journal:
            c = j["layers"][0]["commit"]
            if j["staging"] != s["id"] or not c or j["confirmed_at"] is None or j["confirmed_at"] > at(until[11:19]):
                continue
            if c == final:
                status, ahead = "identical", 0
            elif v.get("tree_merge_not_on_main") and c == m102:
                status, ahead = "diverged", 1
            else:
                status, ahead = "ahead", order.index(final) - order.index(c)
            put("github compare %s...main" % c, {"status": status, "ahead_by": ahead, "behind_by": 1 if status == "diverged" else 0})
            n = j["layers"][0]["number"]
            p = w.commits[c]["parents"][0]["sha"]
            prev = chain[n]["prev"]
            if w.commits[p]["tree"]["sha"] == w.commits[prev]["tree"]["sha"]:
                continue
            for t in (p, prev, chain[n]["commit"], c):
                put("github tree " + w.commits[t]["tree"]["sha"], tree_answer(w.files[t]))
    if v.get("unreadable_log"):
        put("log", error="Cloud Logging entries:list: HTTP 403")
    elif v.get("log_entries_null"):
        put("log", {"entries": None})
    else:
        entries = sorted(log, key=lambda e: e["timestamp"])
        if v.get("log_entry_unparseable"):
            entries.insert(1, {"logName": "projects/%s/logs/stdout" % PROJECT, "timestamp": at("10:07:01"), "insertId": "unparseable",
                               "resource": entries[0]["resource"], "textPayload": "dispatch: starting"})
        put("log", {"entries": entries})
    policies = [
        {"name": "projects/%s/alertPolicies/1" % PROJECT, "displayName": "Dispatch merge bot: the landing stands still",
         "enabled": True, "severity": "WARNING", "notificationChannels": [CHANNEL],
         "conditions": [{"displayName": "the merge bot merged nothing for 10 minutes or more", "conditionMatchedLog": {
             "filter": 'resource.type="k8s_container" AND (textPayload=~"^time=[^ ]+ level=WARN msg=\\"%s\\" " OR (severity="WARNING" AND jsonPayload.message="%s"))' % (STANDSTILL, STANDSTILL)}}]},
        {"name": "projects/%s/alertPolicies/2" % PROJECT, "displayName": "Dispatch merge bot: a merge gave an untested tree",
         "enabled": True, "severity": "ERROR", "notificationChannels": [CHANNEL],
         "conditions": [{"displayName": "a merge by the merge bot gave a tree that no test read", "conditionMatchedLog": {
             "filter": 'resource.type="k8s_container" AND (textPayload=~"^time=[^ ]+ level=ERROR msg=\\"%s\\" " OR (severity="ERROR" AND jsonPayload.message="%s"))' % (UNTESTED, UNTESTED)}}]},
    ]
    if v.get("silent_no_page"):
        policies[0]["enabled"] = False
    if v.get("silent_page_no_channel"):
        policies[0]["notificationChannels"] = []
    put("alert policies", {"alertPolicies": policies})
    put("alert channels", {"notificationChannels": [{"name": CHANNEL, "type": "slack", "displayName": "merge bot pages",
                                                      "enabled": not v.get("silent_page_channel_disabled")}]})
    return {"repo": REPO, "since": SINCE, "until": until, "log": LOG, "reads": dict(sorted(reads.items()))}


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


CASES = {
    "good": ({}, "A good rehearsal (1): every step, as the bot's journal, Dispatch, GitHub and the bot's log record it. It reads UNKNOWN only where the record is t-second-run's or the fault proxy's log's."),
    "status-post-not-a-call": ({"status_post_not_a_call": True}, "As good, and a status post after #401's merge that the bot's guard stopped before a call: it is no merge call."),
    "group-record-previous-day": ({"group_record_previous_day": True}, "As good, and group 1's record is on the day before the window, when it was selected."),
    "tree-differs": ({"tree_differs": True}, "#102's merge holds stray.txt, which its staging did not test, and the bot logged no ERROR line."),
    "tree-differs-logged": ({"tree_differs": True, "tree_differs_logged": True}, "#102's merge holds stray.txt; the bot logged ERROR and the policy pages, but the tree still differs."),
    "tree-mode-differs": ({"tree_mode_differs": True}, "#303's merge, on a main the staging did not test, gives change/303.txt mode 100755, where the staging tested 100644."),
    "tree-merge-not-on-main": ({"tree_merge_not_on_main": True}, "#102's merge commit is not on the default branch: GitHub compares it with main as diverged."),
    "tree-empty-commit": ({"tree_empty_commit": True}, "The journal's receipt of #102 names no merge commit."),
    "planted-stayed": ({"planted_stayed": True}, "The planted member #201 never leaves and never merges."),
    "planted-merged": ({"planted_merged": True}, "The planted member #201 merges."),
    "planted-no-reason": ({"planted_no_reason": True}, "The planted member #201 leaves, and no comment tells its reason."),
    "planted-comment-missing": ({"planted_comment_missing": True}, "#201's departure names a Dispatch comment that its issue does not hold."),
    "planted-two-comments": ({"planted_two_comments": True}, "#201's issue holds two departure comments for it."),
    "planted-nested-file": ({"planted_nested_file": True}, "#201 adds tests/fail-on-test-branch, not the file at the repository root."),
    "planted-head-moved": ({"planted_head_moved": True}, "#201's pull request moved to a new head after its staging, so its file list is not the staged one."),
    "others-not-run-again": ({"others_not_run_again": True}, "#202 is not in any later staging of the planted group."),
    "others-not-merged": ({"others_not_merged": True}, "#203 runs again and passes, and does not merge."),
    "survivors-changed-head": ({"survivors_changed_head": True}, "#202 runs again at a new head, not the head of the failed staging."),
    "survivors-merged-before-pass": ({"survivors_merged_before_pass": True}, "GitHub merged #202 before its new staging's run passed."),
    "survivors-run-other-commit": ({"survivors_run_other_commit": True}, "The run that passed for the new staging ran at another commit."),
    "survivors-github-not-merged": ({"survivors_github_not_merged": True}, "The journal has a receipt of #202, and GitHub says #202 is not merged."),
    "no-second-run": ({"no_second_run": True}, "The planted group's failed run has no second attempt."),
    "second-run-other-commit": ({"second_run_other_commit": True}, "The bot runs the planted group again at another staging commit, not the failed job at the same one."),
    "second-run-started-after-split": ({"second_run_started_after_split": True}, "Attempt 2 started after the group split."),
    "second-run-ended-after-split": ({"second_run_ended_after_split": True}, "Attempt 2 started before the group split and ended after it."),
    "second-run-third-attempt": ({"second_run_third_attempt": True}, "The failed run has a third attempt."),
    "second-run-first-passed": ({"second_run_first_passed": True}, "Attempt 1 of the planted group's run passed."),
    "second-run-job-not-rerun": ({"second_run_job_not_rerun": True}, "Attempt 2 did not run the failed job again."),
    "second-call-too-soon": ({"second_call_too_soon": True}, "The second merge call of #401 is intended and merged less than 1 minute after the 405."),
    "third-call": ({"third_call": True}, "GitHub refuses #401's second call too, and the bot calls a third time."),
    "silent-stayed": ({"silent_stayed": True}, "#301 leaves 20 minutes after its landing could first wait for it."),
    "silent-without-upper": ({"silent_without_upper": True}, "#301 leaves, and #302, the layer above it, stays and merges."),
    "silent-no-warn": ({"silent_no_warn": True}, "#301 leaves, and the bot's log holds no WARN line for it."),
    "silent-no-page": ({"silent_no_page": True}, "#301 leaves with its WARN line, and the alert policy for that line is disabled."),
    "silent-page-no-channel": ({"silent_page_no_channel": True}, "#301 leaves with its WARN line, and the alert policy for that line has no notification channel."),
    "silent-page-channel-disabled": ({"silent_page_channel_disabled": True}, "#301 leaves with its WARN line, and the policy's notification channel is disabled."),
    "silent-others-not-merged": ({"silent_others_not_merged": True}, "#303 does not merge after #301 leaves."),
    "silent-others-new-staging": ({"silent_others_new_staging": True}, "#303 merges only from a new staging."),
    "silent-others-unanswered": ({"silent_others_unanswered": True}, "The bot's log shows that GitHub did not answer #303's read either."),
    "silent-others-merged-before": ({"silent_others_merged_before": True}, "#303 merges before #301 leaves."),
    "silent-unreadable-upper": ({"silent_unreadable_upper": True}, "GitHub answers 502 for #302, the layer above #301."),
    "restart-merged-twice": ({"restart_merged_twice": True}, "After the restart, the journal holds two merges of #103."),
    "restart-other-head": ({"restart_other_head": True}, "After the restart, #103 merges at a head other than its tested head."),
    "restart-other-container": ({"restart_other_container": True}, "The only dispatch: starting line is from another container than the bot's."),
    "restart-merged-before-and-after": ({"restart_merged_before_and_after": True}, "#101 has a receipt before the restart and another after it."),
    "restart-github-not-merged": ({"restart_github_not_merged": True}, "The journal has a receipt of #103 after the restart, and GitHub says #103 is not merged."),
    "land-group-unstaged-member": ({"land_group_unstaged_member": True}, "Group 1 holds #104, which its staging never held: the staging merged part of the group."),
    "window-ends-before-merge": ({"until": DAY + "T11:24:30Z"}, "The window ends after #301 leaves and before #303 merges."),
    "missing-land": ({"missing_land": True}, "#103 leaves group 1, so no group merges whole."),
    "missing-planted": ({"missing_planted": True}, "No member holds fail-on-test-branch."),
    "missing-405": ({"missing_405": True}, "GitHub merges #401 at its first call: no 405."),
    "missing-silent": ({"missing_silent": True}, "Every member of group 3 merges: no member's fact goes unanswered."),
    "missing-restart": ({"missing_restart": True}, "The bot's log holds no restart."),
    "unreadable-journal": ({"unreadable_journal": True}, "Dispatch's journal answers 502."),
    "unreadable-log": ({"unreadable_log": True}, "Cloud Logging refuses the log read."),
    "unreadable-commit": ({"unreadable_commit": True}, "GitHub answers 502 for #102's merge commit."),
    "log-entries-null": ({"log_entries_null": True}, "The log read holds null, not a list of entries."),
    "log-entry-unparseable": ({"log_entry_unparseable": True}, "The log holds an entry that is neither the bot's JSON line nor slog's text line."),
}


def dump(record):
    """One line for each field and for each read, so a case's diff from good.json names its reads."""
    lines = ["{"]
    for key in ("note", "repo", "since", "until", "log"):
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
    for name in os.listdir(here):
        if name.endswith(".json"):
            os.remove(os.path.join(here, name))
    for name, (variant, note) in CASES.items():
        record = render(**variant)
        record = {"note": note, **record}
        with open(os.path.join(here, name + ".json"), "w") as f:
            f.write(dump(record))


if __name__ == "__main__":
    main()
