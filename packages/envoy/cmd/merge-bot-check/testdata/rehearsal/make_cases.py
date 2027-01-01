#!/usr/bin/env python3
"""Writes the recorded cases of `merge-bot-check rehearsal` (c-rehearsal-proof).

Run from this directory: `python3 make_cases.py`. Each case is a whole record, as `--record` writes
one: good.json is a good rehearsal (1), and each other file plants one case of the check's negative
control, leaves one record unreadable, or changes a good rehearsal in a way the check must accept.
The record's reads are keyed as the command keys them; every SHA is made from a name, and every
tree from the files it holds, with their modes, so a tree matches exactly where the files match.

good.json holds no record of a run's attempts: that record is t-second-run's, and no bot code
writes it yet. The check reads that part UNKNOWN, and so does each fact only the fault proxy's log
holds, and whether the page reached Slack past the channel's Pub/Sub topic, which only the alert
sink's log holds.

The bot restarts as Dispatch's rolling update of its two pods: each old pod runs the merge window's
passes (the landing runs in one) until it shuts down, and each new pod starts and logs "dispatch:
merge window on" for the repository. The alerts answer holds the time the check read the alerts.
"""

import hashlib
import json
import os
import sys

REPO = "cybermonklabs/merge-queue-spike"
DAY = "2027-01-02"
DAY_BEFORE = "2027-01-01"
SINCE = DAY + "T10:00:00Z"
UNTIL = DAY + "T12:00:00Z"
PLANTED = "fail-on-test-branch"
STANDSTILL = "dispatch: merge bot: landing stands still"
UNTESTED = "dispatch: merge bot: a merge gave an untested tree"
LEAVES = "dispatch: merge bot: a member leaves its landing"
STARTING = "dispatch: starting"
WINDOW_ON = "dispatch: merge window on"
SHUTDOWN = "dispatch: shutting down"
LEASE_RAN = "dispatch duty: leased pass ran"
LEASE_SKIPPED = "dispatch duty: leased pass skipped"
LEASE_CUT = "dispatch duty: leased pass cut short by shutdown; its period is left unserved"
LEASE_TAKE_FAILED = "dispatch duty: take the lease"
REFUSAL = ('status 405: {"message":"Pull Request is not mergeable","documentation_url":'
           '"https://docs.github.com/rest/pulls/pulls#merge-a-pull-request","status":"405"}')
REFUSAL_409 = ('status 409: {"message":"Head branch was modified. Review and try the merge again.","documentation_url":'
               '"https://docs.github.com/rest/pulls/pulls#merge-a-pull-request","status":"409"}')
PROJECT = "theorem-agent-infra"
LOG = {"project": PROJECT, "cluster": "dispatch", "namespace": "dispatch", "container": "envoy-dispatch", "app": "dispatch-worker", "replicas": 2}
CHANNEL = "projects/%s/notificationChannels/11" % PROJECT
REASONS = {
    "failed_alone": "its staging held only it, or only its stack's layers, and failed on failed-target evidence that is not complete, which names no other cause",
    "not_ready": "it was not ready when the merge bot read it again",
    "layer_below_left": "the layer it stands on left this staging, and a layer cannot stay in a group without it",
}
FILE = "100644"


def planted_reason_text(v):
    if v.get("planted_empty_reason"):
        return ""
    if v.get("planted_reason_of_other_departure"):
        return REASONS["not_ready"] + "."
    if v.get("planted_reason_words_unknown"):
        return "it failed its own test on the test branch."
    return None


def sha(name):
    return hashlib.sha1(name.encode()).hexdigest()


def uid(name):
    h = sha("staging " + name)
    return "019b7%s-%s-7%s-8%s-%s" % (h[:3], h[3:7], h[7:10], h[10:13], h[13:25])


def at(hms):
    return DAY + "T" + hms + "Z"


def seconds_before(hms, n):
    h, m, sec = (int(x) for x in hms.split(":"))
    t = h * 3600 + m * 60 + sec - n
    return "%02d:%02d:%02d" % (t // 3600, t // 60 % 60, t % 60)


def seconds_after(hms, n):
    return seconds_before(hms, -n)


def blob(path, variant=""):
    return sha("blob " + path + variant)


def apply(files, changes):
    """Sets each changed path, and removes each path a change sets to None."""
    out = dict(files)
    for path, entry in changes.items():
        if entry is None:
            out.pop(path, None)
        else:
            out[path] = entry
    return out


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
    """GitHub's recursive tree, as the command keeps it: each directory and each file, with its mode,
    type and object."""
    entries = []
    dirs = {}
    for path, (mode, b) in files.items():
        parts = path.split("/")
        for i in range(1, len(parts)):
            d = "/".join(parts[:i])
            dirs.setdefault(d, {})[path] = [mode, b]
        entries.append({"path": path, "mode": mode, "type": "blob", "sha": b})
    for d, held in dirs.items():
        entries.append({"path": d, "mode": "040000", "type": "tree", "sha": tree(held)})
    entries.sort(key=lambda e: e["path"])
    return {"sha": tree(files), "tree": entries, "truncated": False}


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
    pull_comments = {}
    pull_events = {}
    head_files = {}
    since = v.get("since", SINCE)
    until = v.get("until", UNTIL)
    refusal = REFUSAL
    shift = 120 if v.get("restart_after_staging_ended") else 0

    def rt(hms):
        return seconds_after(hms, shift)
    old_pods = ("dispatch-0", "dispatch-2")
    new_pods = old_pods if v.get("restart_container_restarted") else ("dispatch-1", "dispatch-3")
    if v.get("restart_container_restarted"):
        new_starts = (rt("10:07:00"), rt("10:08:10") if v.get("restart_second_pod_late") else rt("10:07:25"))
    else:
        new_starts = (rt("10:06:32"), rt("10:08:50") if v.get("restart_second_new_pod_after_end") else rt("10:06:58"))
    restart_at = new_starts[0]
    stalled = v.get("restart_start_not_completed")
    later_pod = old_pods[0] if v.get("missing_restart") or stalled else new_pods[0]

    main0 = w.commit("main0", {"README.md": [FILE, blob("README.md")]}, None, "initial")
    tip = [main0]
    off_main = []
    extra_of = {}

    def member_files(n):
        files = change(n)
        files.update(extra_of.get(n, {}))
        return files

    def merge(n, name=None, extra=None, files_of=None):
        parent = tip[0]
        files = apply(w.files[parent], files_of or member_files(n))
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
            files = apply(files, member_files(n))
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
        rows = []
        for i, (started, updated, conclusion) in enumerate(attempts, 1):
            rows.append({"id": run_id, "run_attempt": i, "head_sha": head_sha or commit, "head_branch": "automation/merge-bot/x/1",
                         "event": "push", "status": "completed", "conclusion": conclusion,
                         "created_at": at(attempts[0][0]), "run_started_at": at(started), "updated_at": at(updated)})
            jobs[(run_id, i)] = [job(run_id * 10 + i, "test", i, conclusion, seconds_after(started, 5), seconds_before(updated, 10))]
        runs[run_id] = rows

    def job(job_id, name, attempt, conclusion, started, completed):
        return {"id": job_id, "name": name, "run_attempt": attempt, "status": "completed", "conclusion": conclusion,
                "started_at": at(started), "completed_at": at(completed) if completed else None}

    def row(rid, s, n, h, commit, intended, posted, confirmed=None, landed=None, action="success_posted",
            refused_kind="", refused_reason="", refused_at=None, failure_at=None, main_before="", layers=None):
        if v.get("no_commit_named") and action in ("success_posted", "found_done"):
            commit = ""
        if v.get("land_found_done") and rid in (1, 2, 3):
            action, posted = "found_done", None
        journal.append({
            "id": rid, "staging": s["id"], "action": action, "main_before": main_before,
            "layers": [{"number": ln, "head": lh, "commit": lc, "landed_at": at(ll) if ll else None}
                       for ln, lh, lc, ll in (layers or [(n, h, commit, landed)])],
            "refused_kind": refused_kind, "refused_reason": refused_reason, "intended_at": at(intended),
            "posted_at": at(posted) if posted else None, "confirmed_at": at(confirmed) if confirmed else None,
            "refused_at": at(refused_at) if refused_at else None, "failure_posted_at": at(failure_at) if failure_at else None,
        })

    def pull(n, h=None, base="main", merged=None, commit=None, no_commit=False):
        pulls[n] = {"number": n, "state": "closed" if merged else "open", "merged": bool(merged),
                    "head": {"sha": h or head(n), "ref": ref(n)}, "base": {"ref": base},
                    "merged_at": at(merged) if merged else None,
                    "merge_commit_sha": None if no_commit else commit or sha("test merge %d" % n), "user": {"login": "sjawhar-agent[bot]"}}

    def group(name, base, members, pass_at, day=DAY):
        groups[day].append({"id": uid("group " + name), "pass_at": day + "T" + pass_at + "Z", "judgement": len(groups[day]) + 1, "base_sha": base,
                            "members": [{"number": n, "head": h, "rank": {"known": True, "issue_key": issue(n)}} for n, h in members],
                            "size": 3, "left_out": [], "mode": "land", "waits": None})

    def line(time, severity, message, container="envoy-dispatch", app="dispatch-worker", **fields):
        pod = fields.pop("pod", later_pod if time >= restart_at else old_pods[0])
        payload = {"message": message}
        payload.update(fields)
        entry = {"logName": "projects/%s/logs/stdout" % PROJECT, "timestamp": at(time), "severity": severity,
                 "insertId": sha("log %s %s %d" % (time, message, len(log)))[:16],
                 "resource": {"type": "k8s_container", "labels": {"project_id": PROJECT, "cluster_name": "dispatch", "namespace_name": "dispatch",
                                                                   "container_name": container, "pod_name": pod}},
                 "jsonPayload": payload}
        if app:
            entry["labels"] = {"k8s-pod/app": app}
        log.append(entry)

    def comment(n, cid, when, body, author=None):
        comments.setdefault(issue(n), []).append({
            "id": cid, "issue_key": issue(n), "artifact_id": None, "author": author or {"kind": "system", "id": "merge-bot"},
            "body": body, "anchor": None, "reply_to": None, "answers": None, "ask_id": None, "turn": None,
            "resolved": False, "resolved_by": None, "resolved_at": None, "edited_at": None, "deleted_at": None,
            "deleted_by": None, "suggestion": None, "created_at": at(when), "mentions": [], "deliveries": [], "reply_block": None})

    told_body = [""]

    def departure(s_name, n, h, reason, run_id, test, told_at, tell=True, reason_text=None, told_staging=None, on=None):
        """A departure as the bot records it: its row, and its comment on the member's Dispatch issue."""
        cid = "c" + sha("comment %s %d" % (s_name, n))[:12]
        words = REASONS[reason] + "." if reason_text is None else reason_text
        body = "#%d at %.12s left merge bot staging %s on %s.\nReason: %s\nRun: https://github.com/%s/actions/runs/%d\n%s\n" % (
            n, h, uid(told_staging or s_name), REPO, words, REPO, run_id, test)
        told_body[0] = body
        if tell:
            comment(on or n, cid, told_at, body)
        return {"number": n, "head": h, "reason": reason, "run": run_id, "test": test, "told": tell,
                "comment": "dispatch://%s/comment/%s" % (issue(on or n), cid) if tell else ""}

    for n in (101, 102, 103, 104, 201, 202, 203, 301, 302, 303, 401):
        comment(n, "c" + sha("note %d" % n)[:12], "09:00:00", "Rehearsal member #%d." % n, author={"kind": "user", "id": "sjawhar"})

    g1 = [(101, head(101)), (102, head(102)), (103, head(103))]
    previous_day = v.get("group_record_previous_day")
    group("g1", main0, g1 + ([(104, head(104))] if v.get("land_group_unstaged_member") else []), "23:59:00" if previous_day else "10:01:00",
          day=DAY_BEFORE if previous_day else DAY)
    s1_left = []
    if v.get("missing_land"):
        s1_left = [departure("s1", 103, head(103), "not_ready", 9001, "the pull request is a draft", "10:06:50")]
    s1 = staging("s1", "g1", main0, g1, "10:02:00", push(9001, "10:02:05", "10:02:10"),
                 ended=None if v.get("restart_refusal_after_window") or v.get("restart_call_posted_after_window") or v.get("restart_call_answered_after_window") else "10:08:30", left=s1_left)
    run(9001, s1["sha"], [("10:02:20", "10:07:00" if v.get("land_run_passed_after_merge") else "10:06:00", "success")], head_sha=w.commits[s1["sha"]]["parents"][0]["sha"] if v.get("land_run_other_commit") else None)
    m101 = merge(101)
    merged101 = ("10:07:21", "10:07:20") if v.get("restart_merge_in_restart_second") else ("10:06:35", "10:06:34")
    row(1, s1, 101, head(101), m101, "10:06:30", "10:06:31", *merged101, main_before=main0)
    if v.get("restart_merged_before_and_after"):
        row(32, s1, 101, head(101), m101, "10:08:26", "10:08:27", "10:08:29", "10:06:34", action="found_done", main_before=m101)
    pull(101, merged=merged101[1], commit=m101)

    def lease(time, pod, message=LEASE_RAN):
        if v.get("restart_replica_lease_errors") and pod == old_pods[1]:
            line(time, "ERROR", LEASE_TAKE_FAILED, pod=pod, lease="merge-window", error="failed to connect to the database: connection refused")
            return
        line(time, "INFO", message, pod=pod, lease="merge-window")
    lease("10:05:00", old_pods[0])
    if not v.get("restart_old_pod_shutdown_only"):
        lease("10:05:30", old_pods[1], LEASE_SKIPPED)
    lease("10:06:40", old_pods[0])
    if not (v.get("restart_old_pod_silent") or v.get("restart_old_pod_shutdown_only")):
        lease("10:06:45", old_pods[1], LEASE_SKIPPED)
    if v.get("missing_restart"):
        for pod in old_pods:
            lease("10:08:40", pod)
            lease("11:50:00", pod)
    else:
        if stalled:
            for pod in old_pods:
                lease("10:08:40", pod)
                lease("11:50:00", pod)
        else:
            if not (v.get("restart_container_restarted") or v.get("restart_first_old_pod_no_stop")):
                line(rt("10:06:55"), "INFO", SHUTDOWN, pod=old_pods[0])
            if not v.get("restart_first_old_pod_no_stop"):
                lease(rt("10:06:56"), old_pods[0], LEASE_CUT)
            if v.get("restart_replica_ran_on") or v.get("restart_replica_lease_errors"):
                lease("10:08:40", old_pods[1])
                lease("11:50:00", old_pods[1])
            elif not (v.get("restart_old_pod_silent") or v.get("restart_old_pod_no_stop") or v.get("restart_container_restarted")):
                stop2 = "10:08:02" if v.get("restart_old_pod_late_stop") else ("10:07:45" if v.get("restart_old_pod_stop_in_budget") else rt("10:07:20"))
                line(stop2, "INFO", SHUTDOWN, pod=old_pods[1])
        for i, (pod, start) in enumerate(zip(new_pods, new_starts)):
            if stalled and i > 0:
                break
            line("10:06:29" if v.get("restart_new_pod_started_before_landing") and i == 0 else start, "INFO", STARTING, processor="unknown", pod=pod,
                 container="dispatch-migrate" if v.get("restart_other_container") and i == 0 else "envoy-dispatch")
            if not stalled:
                on = "cybermonklabs/other-repository" if v.get("restart_window_on_other_repo") else REPO
                line(seconds_after(start, 21), "INFO", WINDOW_ON, repositories=[on], merge_bot_modes={on: "land"}, pod=pod)
                lease(seconds_after(start, 50), pod)
                lease("11:50:00", pod)
        if not v.get("restart_pass_late"):
            lease("10:08:05", old_pods[0] if shift or stalled else new_pods[0])
            lease("10:08:25", old_pods[0] if shift or stalled else new_pods[0])
    if v.get("restart_old_pod_crashed"):
        line("10:07:00", "INFO", STARTING, processor="unknown", pod=old_pods[1])
        line("10:07:21", "INFO", WINDOW_ON, repositories=[REPO], merge_bot_modes={REPO: "land"}, pod=old_pods[1])
    if v.get("restart_api_pods"):
        api = None if v.get("restart_api_pods_unlabeled") else "dispatch"
        line("10:05:00", "INFO", STARTING, processor="unknown", pod="dispatch-api-0", app=api)
        line("10:06:40", "INFO", STARTING, processor="unknown", pod="dispatch-api-2", app=api)
        line("10:07:00", "INFO", SHUTDOWN, pod="dispatch-api-1", app=api)
        line("10:08:40", "INFO", STARTING, processor="unknown", pod="dispatch-api-3", app=api)
        line("10:09:00", "INFO", SHUTDOWN, pod="dispatch-api-0", app=api)
    before = tip[0]
    m102 = merge(102, extra={"stray.txt": [FILE, blob("stray.txt")]} if v.get("tree_differs") else None)
    if v.get("restart_found_done"):
        row(2, s1, 102, head(102), m102, "10:08:06", None, "10:08:07", "10:08:04", action="found_done", main_before=before)
    else:
        row(2, s1, 102, head(102), "" if v.get("tree_empty_commit") else m102, "10:08:00", "10:08:01", "10:08:05", "10:08:04", main_before=before)
    pull(102, merged="10:08:04", commit=m102)
    if v.get("tree_merge_not_on_main"):
        tip[0] = before
    if v.get("tree_differs_logged"):
        line("10:08:06", "ERROR", UNTESTED, repo=REPO, staging=s1["id"], group=s1["group_id"], member=102, commit=m102,
             tree=w.commits[m102]["tree"]["sha"], tested=tree(dict(w.files[main0], **change(101), **change(102))))
    if v.get("restart_merged_twice"):
        before = tip[0]
        m101b = merge(101, name="merge 101 again")
        row(33, s1, 101, head(101), m101b, "10:08:06", "10:08:07", "10:08:11", "10:08:10", main_before=before)
    if v.get("missing_land"):
        pull(103)
    else:
        before = tip[0]
        m103 = merge(103)
        h103 = head(103, "-moved") if v.get("restart_other_head") else head(103)
        row(3, s1, 103, h103, m103, "10:08:20", "10:08:21", "10:08:25", None if v.get("restart_receipt_untimed") else "10:08:24", main_before=before)
        if v.get("restart_called_after_merge"):
            row(31, s1, 103, head(103), "", "10:08:26", "10:08:27", action="failure_posted", refused_kind="github_refused",
                refused_reason=REFUSAL_409, refused_at="10:08:28", failure_at="10:08:29", main_before=m103)
        elif v.get("restart_call_in_merge_second"):
            row(31, s1, 103, head(103), "", "10:08:24.050", "10:08:24.100", action="failure_posted", refused_kind="github_refused",
                refused_reason=REFUSAL_409, refused_at="10:08:28", failure_at="10:08:29", main_before=m103)
        elif v.get("restart_call_unanswered_before_merge"):
            row(31, s1, 103, head(103), "", "10:08:22", "10:08:23", main_before=before)
        elif v.get("restart_call_intent_before_merge") or v.get("restart_call_straddles_merge"):
            straddle = v.get("restart_call_straddles_merge")
            row(31, s1, 103, head(103), "", "10:08:22" if straddle else "10:08:23", "10:08:23" if straddle else "10:08:27", action="failure_posted",
                refused_kind="github_refused", refused_reason=REFUSAL_409, refused_at="10:08:28", failure_at="10:08:29", main_before=before)
        if v.get("restart_refusal_after_window") or v.get("restart_call_posted_after_window"):
            row(34, s1, 103, head(103), "", "11:59:59" if v.get("restart_call_posted_after_window") else "12:05:00", "12:05:01", action="failure_posted", refused_kind="github_refused",
                refused_reason=REFUSAL_409, refused_at="12:05:02", failure_at="12:05:03", main_before=m103)
        if v.get("restart_call_answered_after_window"):
            row(34, s1, 103, head(103), "", "11:59:58", "11:59:59", action="failure_posted", refused_kind="github_refused",
                refused_reason=REFUSAL_409, refused_at=None if v.get("restart_call_refusal_untimed") else "12:00:01",
                failure_at=None if v.get("restart_call_refusal_untimed") else "12:00:02", main_before=m103)
        if v.get("restart_github_not_merged"):
            pull(103, h=h103)
        else:
            pull(103, h=h103, merged="10:08:24", commit=m103)
    pull(104)
    if v.get("staging_unlisted"):
        row(60, {"id": uid("s6")}, 104, head(104), "", "11:40:00", None, action="failure_posted", failure_at="11:40:05")
    if v.get("staging_unlisted_failure_posted"):
        row(62, {"id": uid("s8")}, 104, head(104), "", "09:30:00", None, action="failure_posted", failure_at="10:00:20")
    if v.get("staging_unlisted_landed"):
        row(61, {"id": uid("s7")}, 104, head(104), "", "09:30:00", "09:30:01", landed="10:00:30", action="failure_posted", failure_at="09:30:10")

    g4 = [(401, head(401))]
    group("g4", tip[0], g4, "10:19:00")
    s4 = staging("s4", "g4", tip[0], g4, "10:20:00", push(9401, "10:20:05", "10:20:10"),
                 ended=None if v.get("merge405_later_call_after_window") or v.get("merge405_call_posted_after_window") or v.get("merge405_call_answered_after_window") else "10:28:40")
    if v.get("staging_started_day_before"):
        s4["started_at"] = DAY_BEFORE + "T23:59:00Z"
    run(9401, s4["sha"], [("10:20:20", "10:24:00", "success")])
    before = tip[0]
    if v.get("missing_405"):
        m401 = merge(401)
        row(4, s4, 401, head(401), m401, "10:24:30", "10:24:31", "10:24:35", "10:24:34", main_before=before)
        pull(401, merged="10:24:34", commit=m401)
    else:
        row(4, s4, 401, head(401), "", "10:24:30", "10:25:30", action="failure_posted", refused_kind="github_refused",
            refused_reason=refusal, refused_at=None if v.get("no_refusal_time") else "10:25:31", failure_at="10:25:32", main_before=before)
        line("10:25:31", "WARNING", "dispatch: merge bot: GitHub refused a merge call", repo=REPO, staging=s4["id"], number=401, refusals=1, reason=refusal)
        m401 = merge(401, extra={"stray.txt": [FILE, blob("stray.txt")]} if v.get("merged_outside_stray") else None)
        if v.get("third_call"):
            row(5, s4, 401, head(401), "", "10:26:31", "10:26:32", action="failure_posted", refused_kind="github_refused",
                refused_reason=refusal, refused_at="10:26:33", failure_at="10:26:34", main_before=before)
            row(6, s4, 401, head(401), m401, "10:27:40", "10:27:41", "10:27:45", "10:27:44", main_before=before)
            pull(401, merged="10:27:44", commit=m401)
        elif v.get("second_call_too_soon"):
            row(5, s4, 401, head(401), m401, "10:25:59", "10:26:00", "10:26:12", "10:26:10", main_before=before)
            pull(401, merged="10:26:10", commit=m401)
        elif v.get("second_call_intent_only"):
            row(5, s4, 401, head(401), "", "10:26:31", None, action="failure_posted", failure_at="10:26:40", main_before=before)
            pull(401)
        elif v.get("second_call_unknown_send"):
            row(5, s4, 401, head(401), "", "10:26:31", "10:26:32", action="failure_posted", failure_at="10:27:00", main_before=before)
            row(6, s4, 401, head(401), m401, "10:28:00", "10:28:01", "10:28:05", "10:28:04", main_before=before)
            pull(401, merged="10:28:04", commit=m401)
        elif v.get("second_call_merged_outside_posted"):
            row(5, s4, 401, head(401), m401, "10:26:31", "10:26:32", landed="10:26:35", action="failure_posted",
                refused_kind="merged_outside_landing", refused_reason="unconfirmed merge: the commit has no Train-Run trailer",
                refused_at="10:26:36", failure_at="10:26:37", main_before=before)
            pull(401, merged="10:26:35", commit=m401)
        else:
            found = v.get("second_call_found_done")
            row(5, s4, 401, head(401), m401, "10:26:31", "10:26:32", "10:26:36", "10:26:35", main_before=before,
                action="found_done" if found else "success_posted")
            pull(401, merged="10:26:35", commit=m401)
            if v.get("merge405_later_refusal_untimed"):
                row(6, s4, 401, head(401), "", "10:27:00", "10:27:01", action="failure_posted", refused_kind="github_refused",
                    refused_reason=refusal, failure_at="10:27:03", main_before=m401)
            if v.get("merge405_later_call_after_window") or v.get("merge405_call_posted_after_window"):
                row(11, s4, 401, head(401), "", "11:59:59" if v.get("merge405_call_posted_after_window") else "12:05:00", "12:05:01", action="failure_posted", refused_kind="github_refused",
                    refused_reason=refusal, refused_at="12:05:02", failure_at="12:05:03", main_before=m401)
            if v.get("merge405_call_answered_after_window"):
                row(11, s4, 401, head(401), "", "11:59:58", "11:59:59", action="failure_posted", refused_kind="github_refused",
                    refused_reason=refusal, refused_at=None if v.get("merge405_call_refusal_untimed") else "12:00:01", failure_at="12:00:02", main_before=m401)

    base2 = tip[0]
    g2 = [(201, head(201)), (202, head(202)), (203, head(203))]
    group("g2", base2, g2, "10:39:00")
    if v.get("planted_left_earlier_staging"):
        old = head(201, "-old")
        group("g2old", tip[0], [(201, old)], "10:29:00")
        s0 = staging("s2old", "g2old", tip[0], [(201, old)], "10:30:00", push(9200, "10:30:05", "10:30:10"), verdict="",
                     ended="10:31:00", left=[departure("s2old", 201, old, "not_ready", 9200, "the pull request is a draft", "10:31:01")])
        run(9200, s0["sha"], [("10:30:20", "10:30:50", "cancelled")])
    if v.get("planted_nested_file"):
        extra_of[201] = {"tests/" + PLANTED: [FILE, blob(PLANTED)]}
    elif not v.get("missing_planted"):
        extra_of[201] = {PLANTED: [FILE, blob(PLANTED)]}
    attempts = [("10:40:20", "10:44:00", "success" if v.get("second_run_first_passed") else "failure")]
    if v.get("second_run_started_after_split"):
        attempts.append(("10:49:10", "10:52:30", "failure"))
    elif v.get("second_run_ended_after_split"):
        attempts.append(("10:44:30", "10:49:30", "failure"))
    elif v.get("second_run_ended_before_child"):
        attempts.append(("10:44:30", "10:48:45", "failure"))
    elif v.get("second_run_updated_after_split"):
        attempts.append(("10:44:30", "10:49:30", "failure"))
    elif not (v.get("no_second_run") or v.get("second_run_other_commit")):
        attempts.append(("10:44:30", "10:48:00", "failure"))
    if v.get("second_run_third_attempt"):
        attempts.append(("10:48:05", "10:48:25", "failure"))
    if v.get("second_run_third_attempt_after_window"):
        attempts.append(("12:30:00", "12:34:00", "success"))
    if v.get("second_run_third_attempt_same_second"):
        attempts.append(("10:48:30", "10:48:50", "failure"))
    s2a = staging("s2a", "g2", base2, g2, "10:40:00", push(9201, "10:40:05", "10:40:10"), verdict="splits", ended="10:44:20" if v.get("second_run_other_commit") else "10:48:30")
    run(9201, s2a["sha"], attempts)
    first_test = "success" if v.get("second_run_first_passed") else "failure"
    jobs[(9201, 1)] = [job(92011, "test", 1, first_test, "10:40:30", "10:43:50"), job(92012, "lint", 1, "success", "10:40:30", "10:41:30")]
    if v.get("second_run_job_names_repeat"):
        jobs[(9201, 1)].append(job(92014, "test", 1, "failure", "10:40:30", "10:43:55"))
    if len(attempts) > 1:
        started, updated = attempts[1][0], attempts[1][1]
        ended = "10:48:10" if v.get("second_run_updated_after_split") else seconds_before(updated, 10)
        conclusion = "skipped" if v.get("second_run_job_skipped") else (None if v.get("second_run_rerun_no_conclusion") else "failure")
        rerun = [job(92013, "test", 2, conclusion, seconds_after(started, 5), ended)]
        if v.get("second_run_job_not_rerun"):
            rerun = [job(92011, "test", 1, first_test, "10:40:30", "10:43:50")]
        jobs[(9201, 2)] = rerun + [job(92012, "lint", 1, "success", "10:40:30", "10:41:30")]
        if v.get("second_run_rerun_names_repeat"):
            jobs[(9201, 2)].append(job(92015, "test", 2, "success", seconds_after(started, 5), ended))
    split_of = "s2a"
    if v.get("second_run_other_commit"):
        s2r = staging("s2r", "g2", base2, g2, "10:44:30", push(9211, "10:44:35", "10:44:40"), verdict="splits", ended="10:48:30")
        run(9211, s2r["sha"], [("10:44:50", "10:48:00", "failure")])
        split_of = "s2r"
    h201_left = head(201, "-other") if v.get("planted_other_head") else head(201)
    on_pull = v.get("planted_reason_on_pull") or v.get("planted_reason_on_pull_and_issue")
    told_late = v.get("planted_told_after_window")
    left201 = [departure("s2b", 201, h201_left, "failed_alone", 9202, "//tests:planted (fail-on-test-branch is present)", "12:05:01" if told_late else "10:57:31",
                         tell=not (v.get("planted_no_reason") or v.get("planted_reason_on_pull")),
                         reason_text=planted_reason_text(v), on=202 if v.get("planted_comment_other_issue") else None)]
    if v.get("planted_pull_header_late"):
        pull_comments[201] = [{"id": 7001202, "user": {"login": "someone", "type": "User"}, "body": told_body[0].split("\n")[0] + "\n",
                               "created_at": at("12:05:00"), "updated_at": at("12:05:00"), "author_association": "NONE"}]
    if v.get("planted_link_dangling"):
        left201[0]["comment"] = "dispatch://%s/comment/c000000000000" % issue(201)
    if on_pull:
        pull_comments[201] = [{"id": 7001201, "user": {"login": "merge-bot[bot]", "type": "Bot"}, "body": told_body[0],
                               "created_at": at("10:57:32"), "updated_at": at("10:57:32"), "author_association": "NONE"}]
    if v.get("planted_pull_comments_repeat"):
        pull_comments[201] = [{"id": 7001201, "user": {"login": "sjawhar", "type": "User"}, "body": "A note on #201.\n",
                               "created_at": at("10:30:00"), "updated_at": at("10:30:00"), "author_association": "OWNER"}] * 2
    if v.get("planted_comment_missing"):
        comments[issue(201)] = [c for c in comments[issue(201)] if c["author"]["kind"] != "system"]
    if v.get("planted_two_comments"):
        comment(201, "c" + sha("comment again 201")[:12], "10:58:00", comments[issue(201)][-1]["body"])
    if v.get("planted_stayed") or v.get("planted_merged"):
        left201 = []
        comments[issue(201)] = [c for c in comments[issue(201)] if c["author"]["kind"] != "system"]
    s2b = staging("s2b", "g2", base2, [(201, head(201))], "10:49:00", push(9202, "10:49:05", "10:49:10"),
                  verdict="passed" if v.get("planted_merged") else ("" if v.get("planted_stayed") else "leaves"),
                  ended=None if v.get("planted_stayed") else ("12:05:00" if told_late else "10:57:30"), half_of=split_of, left=left201)
    run(9202, s2b["sha"], [("10:49:20", "10:53:00", "success")] if v.get("planted_merged") else
        [("10:49:20", "10:53:00", "failure"), ("10:53:10", "10:57:00", "failure")])
    h202 = head(202, "-moved") if v.get("survivors_changed_head") else head(202)
    others = [(203, head(203))] if v.get("others_not_run_again") else [(202, h202), (203, head(203))]
    rerun_early = v.get("others_rerun_before_split")
    s2c = staging("s2c", "g2", base2, others, "10:45:00" if rerun_early else "10:57:40",
                  push(9203, "10:45:05" if rerun_early else "10:57:45", "10:45:10" if rerun_early else "10:57:50"), ended="11:02:40", half_of=split_of)
    attempts203 = [("10:45:20", "10:47:40", "success") if rerun_early else
                   ("10:57:55", "11:03:00" if v.get("survivors_run_updated_after_merge") else "11:01:40", "success")]
    if v.get("survivors_rerun_after_merge"):
        attempts203.append(("11:10:00", "11:14:00", "success"))
    elif v.get("survivors_rerun_same_second"):
        attempts203.append(("11:02:34", "11:06:00", "success"))
    run(9203, s2c["sha"], attempts203, head_sha=sha("another commit") if v.get("survivors_run_other_commit") else None)
    if v.get("survivors_run_updated_after_merge"):
        jobs[(9203, 1)] = [job(92031, "test", 1, "success", "10:58:00", "11:01:30")]
    if v.get("survivors_pass_time_unknown"):
        jobs[(9203, 1)] = [job(92031, "test", 1, "success", "10:58:00", None)]
    if v.get("survivors_jobs_repeat"):
        jobs[(9203, 1)] = jobs[(9203, 1)] * 2
    if v.get("survivors_job_other_attempt"):
        jobs[(9203, 1)] = [dict(jobs[(9203, 1)][0], run_attempt=2)]
    if v.get("planted_merged"):
        before = tip[0]
        m201 = merge(201)
        row(50, s2b, 201, head(201), m201, "10:53:20", "10:53:21", "10:53:25", "10:53:24", main_before=before)
        pull(201, merged="10:53:24", commit=m201)
    else:
        late, early, edge = v.get("planted_merged_after_window"), v.get("planted_merged_before_window"), v.get("planted_merged_in_until_second")
        pull(201, h=head(201, "-moved") if v.get("planted_head_moved") else None,
             merged="12:30:00" if late else ("12:00:00" if edge else ("09:50:00" if early else None)), commit=sha("late merge 201") if late or early or edge else None)
    stack_row = v.get("stack_row_upper_untimed")
    if v.get("others_not_run_again"):
        pull(202)
    else:
        before = tip[0]
        failed_row = v.get("failure_row_merged_layer")
        m202 = merge(202, extra={"stray.txt": [FILE, blob("stray.txt")]} if failed_row or stack_row else None)
        t202 = ("11:01:00", "11:01:01", "11:01:05", "11:01:04") if v.get("survivors_merged_before_pass") else ("11:02:00", "11:02:01", "11:02:05", "11:02:04")
        if failed_row:
            row(7, s2c, 202, h202, m202, t202[0], t202[1], None, t202[3], action="failure_posted", failure_at="11:02:10", main_before=before)
        elif v.get("failure_row_untimed_layer"):
            row(7, s2c, 202, h202, m202, t202[0], t202[1], action="failure_posted", failure_at="11:02:10", main_before=before)
        elif not stack_row:
            if v.get("planted_survivor_found_done"):
                row(7, s2c, 202, h202, m202, "11:02:06", None, "11:02:07", t202[3], action="found_done", main_before=before)
            else:
                row(7, s2c, 202, h202, m202, *t202, main_before=before)
        if v.get("survivors_github_not_merged"):
            pull(202, h=h202)
        elif v.get("survivors_github_other_head"):
            pull(202, h=head(202, "-github"), merged=t202[3], commit=m202)
        elif v.get("survivors_github_merged_no_commit"):
            pull(202, h=h202, merged=t202[3], no_commit=True)
        else:
            pull(202, h=h202, merged=t202[3], commit=m202)
    if v.get("others_not_merged"):
        pull(203)
    else:
        before203 = tip[0]
        m203 = merge(203)
        if stack_row:
            row(7, s2c, 202, h202, m202, *t202, main_before=before,
                layers=[(202, h202, m202, t202[3]), (203, head(203), m203, None)])
        else:
            row(8, s2c, 203, head(203), m203, "11:02:30", "11:02:31", "11:02:35", "11:02:34", main_before=before203)
        pull(203, merged="11:02:34", commit=m203)

    if v.get("tree_directory_renamed"):
        tip[0] = w.commit("add old", apply(w.files[tip[0]], {"old/a.txt": [FILE, blob("old/a.txt")]}), tip[0], "add old/a.txt")
        extra_of[303] = {"old/c.txt": [FILE, blob("old/c.txt")]}
    base3 = tip[0]
    g3 = [(301, head(301)), (302, head(302)), (303, head(303))]
    if v.get("tree_both_changed"):
        extra_of[301] = {"README.md": [FILE, blob("README.md", "-301")]}
        extra_of[303] = {"README.md": [FILE, blob("README.md", "-303")]}
    if v.get("tree_rename_both_sides"):
        extra_of[303] = {"README.md": None, "B.md": [FILE, blob("README.md")]}
    if v.get("tree_file_directory_collision"):
        extra_of[303] = {"docs/x.txt": [FILE, blob("docs/x.txt")]}
    group("g3", base3, g3, "11:09:00")
    stayed = v.get("silent_stayed")
    leave, told1, told2, ended3 = ("11:34:20", "11:34:21", "11:34:22", "11:35:00") if stayed else ("11:24:20", "11:24:21", "11:24:22", "11:25:00")
    left_at = leave
    if v.get("silent_others_merged_before_departure"):
        left_at, told1, told2 = "11:24:50", "11:24:51", "11:24:52"
    elif v.get("silent_others_merged_during_departure"):
        left_at, told1, told2 = "11:24:40", "11:24:50", "11:24:51"
    upper_alone = v.get("silent_upper_left_alone")
    left3 = [
        departure("s3", 301, head(301), "not_ready", 9301, "no merge for 10 minutes: GitHub does not answer the merge bot's read of #301", told1),
        departure("s3", 302, head(302), "not_ready", 9301, "the pull request is a draft", told2) if upper_alone else
        departure("s3", 302, head(302), "layer_below_left", 9301, "#301", told2),
    ]
    if v.get("silent_without_upper"):
        left3 = left3[:1]
        comments[issue(302)] = [c for c in comments[issue(302)] if c["author"]["kind"] != "system"]
    if v.get("missing_silent"):
        left3 = []
        for n in (301, 302):
            comments[issue(n)] = [c for c in comments[issue(n)] if c["author"]["kind"] != "system"]
    if v.get("silent_departure_link_unrelated"):
        cid = "c" + sha("unrelated 301")[:12]
        comment(301, cid, "11:24:42", "A note on #301.", author={"kind": "user", "id": "sjawhar"})
        left3[0]["comment"] = "dispatch://%s/comment/%s" % (issue(301), cid)
    s3 = staging("s3", "g3", base3, g3, "11:10:00", push(9301, "11:10:05", "11:10:10"), ended=ended3, left=left3)
    run(9301, s3["sha"], [("11:10:20", "11:11:20" if v.get("silent_warn_waited_past_slack") else "11:14:00", "success")] +
        ([("11:14:19", "11:14:40", "failure"), ("11:14:50", "11:18:00", "success")] if v.get("silent_since_fraction") else []) +
        ([("11:30:00", "11:34:00", "failure")] if v.get("silent_rerun_failed_after_warn") else []))
    if not (v.get("silent_no_warn") or v.get("missing_silent")):
        if v.get("silent_warn_waited_past_slack"):
            warn_since, waited = "11:11:30", "12m50s"
        elif v.get("silent_warn_before_pass"):
            warn_since, waited = "11:13:00", "11m20s"
        elif v.get("silent_since_fraction"):
            warn_since, waited = "11:14:19.500", "10m1s"
        else:
            warn_since, waited = "11:14:20", "20m0s" if stayed else "10m0s"
        line(leave, "WARNING", STANDSTILL, repo=REPO, staging=s3["id"], group=s3["group_id"],
             reason="#301 leaves: no merge for 10 minutes: GitHub does not answer the merge bot's read of #301",
             member=301, since=at(warn_since), waited=waited)
    for d in left3:
        if d["reason"] != "layer_below_left":
            line(left_at, "WARNING", LEAVES, repo=REPO, staging=s3["id"], number=d["number"], head=d["head"], departure=d["reason"], reason=d["test"])
    if v.get("silent_others_unanswered"):
        line("11:24:10", "WARNING", STANDSTILL, repo=REPO, staging=s3["id"], group=s3["group_id"],
             reason="GitHub does not answer the merge bot's read of #303", member=303, since=at("11:14:10"), waited="10m0s")
    if v.get("silent_page_other_line"):
        line("11:24:30", "WARNING", STANDSTILL, repo=REPO, staging=s3["id"], group=s3["group_id"],
             reason="a step of the landing fails each time, with an error that the merge bot's log holds", member=0,
             since=at("11:14:00"), waited="10m30s")
    if v.get("silent_page_late_other_line"):
        line("11:24:45", "WARNING", STANDSTILL, repo=REPO, staging=s3["id"], group=s3["group_id"],
             reason="a step of the landing fails each time, with an error that the merge bot's log holds", member=0,
             since=at("11:14:00"), waited="10m45s")
    if v.get("silent_member_merged"):
        before = tip[0]
        m301 = merge(301)
        row(93, s3, 301, head(301), m301, "11:20:00", "11:20:01", "11:20:05", "11:20:04", main_before=before)
        pull(301, merged="11:20:04", commit=m301)
    else:
        pull(301)
    retargeted = v.get("silent_upper_base_retargeted")
    pull(302, h=head(302, "-moved") if v.get("silent_upper_head_moved") else None, base="main" if retargeted else ref(301))
    if retargeted:
        pull_events[302] = [{"id": 8001302, "event": "base_ref_changed", "actor": {"login": "sjawhar", "type": "User"},
                             "commit_id": None, "created_at": at("11:30:00")}]
    if v.get("missing_silent"):
        before = tip[0]
        m301 = merge(301)
        row(90, s3, 301, head(301), m301, "11:14:30", "11:14:31", "11:14:35", "11:14:34", main_before=before)
        pull(301, merged="11:14:34", commit=m301)
        before = tip[0]
        m302 = merge(302)
        row(91, s3, 302, head(302), m302, "11:14:50", "11:14:51", "11:14:55", "11:14:54", main_before=before)
        pull(302, base=ref(301), merged="11:14:54", commit=m302)
    if v.get("silent_without_upper"):
        before = tip[0]
        m302 = merge(302)
        row(92, s3, 302, head(302), m302, "11:24:30", "11:24:31", "11:24:35", "11:24:34", main_before=before)
        pull(302, base=ref(301), merged="11:24:34", commit=m302)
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
        if v.get("tree_rename_both_sides"):
            moved = apply(w.files[tip[0]], {"README.md": None, "A.md": [FILE, blob("README.md")]})
            tip[0] = w.commit("rename README", moved, tip[0], "move README.md to A.md")
        collision = v.get("tree_file_directory_collision")
        if collision:
            tip[0] = w.commit("add docs", apply(w.files[tip[0]], {"docs": [FILE, blob("docs")]}), tip[0], "add docs")
        if v.get("tree_directory_renamed"):
            tip[0] = w.commit("move old", apply(w.files[tip[0]], {"old/a.txt": None, "new/a.txt": [FILE, blob("old/a.txt")]}), tip[0], "move old/ to new/")
        before = tip[0]
        files303 = change(303, "100755") if v.get("tree_mode_differs") else None
        if collision:
            files303 = dict(member_files(303), docs=None)
        if v.get("tree_member_adds_left_file"):
            files303 = dict(member_files(303), **change(301))
        if v.get("tree_member_adds_left_file_changed"):
            files303 = dict(member_files(303), **{"change/301.txt": [FILE, blob("change/301.txt, other text")]})
        m303 = merge(303, files_of=files303)
        if v.get("merge_303_off_main"):
            off_main.append(m303)
            tip[0] = before
        if stayed:
            t = ("11:34:40", "11:34:41", "11:34:45", "11:34:44")
        elif v.get("silent_others_merged_before"):
            t = ("11:20:00", "11:20:01", "11:20:05", "11:20:04")
        elif v.get("merge_303_second_before_until"):
            t = ("11:24:40", "11:24:41", "11:24:45", "11:24:43")
        else:
            t = ("11:24:40", "11:24:41", "11:24:45", "11:24:44")
        if v.get("silent_survivor_found_done"):
            row(9, s3, 303, head(303), m303, "11:24:46", None, "11:24:47", t[3], action="found_done", main_before=before)
        else:
            row(9, s3, 303, head(303), m303, *t, main_before=before)
        pull(303, merged=t[3], commit=m303)

    def put(key, answer=None, error=None):
        reads[key] = {"error": error} if error else {"answer": answer}

    def listed(path, rows, key=None):
        page = {"source": path, "rows": rows, "total_count": len(rows) if key else None, "pages": 1}
        if key:
            page["key"] = key
        return page

    put("dispatch groups " + DAY_BEFORE, {"groups": groups[DAY_BEFORE]})
    put("dispatch groups " + DAY, {"groups": groups[DAY]})
    hidden = set()
    if v.get("staging_s1_unlisted"):
        hidden.add(s1["id"])
    if v.get("split_unlisted"):
        hidden.update(s["id"] for s in stagings if s["half_of"] == s2a["id"])
    listed_stagings = [s for s in stagings if s["id"] not in hidden]
    for day in (DAY_BEFORE, DAY):
        if day == DAY and v.get("staging_day_unreadable"):
            put("dispatch staging " + day, error="Dispatch merge-bot/staging: HTTP 502")
            continue
        started = [s for s in listed_stagings if s["started_at"][:10] == day]
        if day == DAY_BEFORE and v.get("staging_start_days_differ"):
            started = started + [dict(s1, started_at=DAY_BEFORE + "T23:59:59Z")]
        put("dispatch staging " + day, {"stagings": started})
    ended_list = sorted((s for s in listed_stagings if s["ended_at"] and s["ended_at"][:10] == DAY), key=lambda s: s["ended_at"])
    if v.get("staging_copies_differ"):
        ended_list = [dict(s, started_at=at("10:20:01")) if s["id"] == s4["id"] else s for s in ended_list]
    put("dispatch staging-ended " + DAY, {"stagings": ended_list})
    if v.get("unreadable_journal"):
        put("dispatch journal " + DAY, error="Dispatch merge-bot/journal: HTTP 502")
    else:
        put("dispatch journal " + DAY, {"entries": sorted(journal, key=lambda r: r["id"])})
    next_day = until[:10]
    if next_day > DAY:
        if v.get("journal_row_disputed"):
            for route, key in (("groups", "groups"), ("staging", "stagings"), ("staging-ended", "stagings")):
                put("dispatch %s %s" % (route, next_day), {key: []})
            disputed = [dict(r, action="failure_posted", refused_kind="github_refused", refused_reason=REFUSAL_409, refused_at=at("10:08:09"),
                             confirmed_at=None, layers=[dict(l, commit="", landed_at=None) for l in r["layers"]]) for r in journal if r["id"] == 33]
            put("dispatch journal " + next_day, {"entries": disputed})
        elif v.get("next_day_other_row_disputed"):
            for route, key in (("groups", "groups"), ("staging", "stagings"), ("staging-ended", "stagings")):
                put("dispatch %s %s" % (route, next_day), {key: []})
            disputed = [dict(r, action="failure_posted", refused_kind="github_refused", refused_reason=REFUSAL_409, refused_at=at("10:26:40"),
                             confirmed_at=None, layers=[dict(l, commit="", landed_at=None) for l in r["layers"]]) for r in journal if r["id"] == 5]
            put("dispatch journal " + next_day, {"entries": disputed})
        elif v.get("next_day_journal_only_unread"):
            for route, key in (("groups", "groups"), ("staging", "stagings"), ("staging-ended", "stagings")):
                put("dispatch %s %s" % (route, next_day), {key: []})
            put("dispatch journal " + next_day, error="Dispatch merge-bot/journal: HTTP 502")
        else:
            for route, name in (("groups", "groups"), ("staging", "staging"), ("staging-ended", "staging"), ("journal", "journal")):
                put("dispatch %s %s" % (route, next_day), error="Dispatch merge-bot/%s: HTTP 502" % name)
    for key, rows in sorted(comments.items()):
        if v.get("planted_comment_pages_repeat") and key == issue(201):
            rows = rows + rows[-1:]
        put("dispatch comments " + key, {"items": rows, "total": len(rows), "limit": 200, "offset": 0})
    put("github repo", {"full_name": REPO, "default_branch": "main"})
    for n, p in sorted(pulls.items()):
        if v.get("silent_unreadable_upper") and n == 302:
            put("github pull %d" % n, error="GitHub GET /repos/%s/pulls/%d: HTTP 502" % (REPO, n))
        else:
            put("github pull %d" % n, p)
        put("github issue %d events" % n, listed("/repos/%s/issues/%d/events" % (REPO, n), pull_events.get(n, [])))
        put("github issue %d comments" % n, listed("/repos/%s/issues/%d/comments" % (REPO, n), pull_comments.get(n, [])))
    unread_commits = set()
    if v.get("unreadable_commit"):
        unread_commits.add(m102)
    if v.get("tree_chain_unread"):
        unread_commits.add(chain_of(w, s1)[102]["commit"])
    if v.get("planted_first_unread"):
        unread_commits.add(chain_of(w, s2a)[201]["commit"])
    for c, body in w.commits.items():
        if c in unread_commits:
            put("github commit " + c, error="GitHub GET /repos/%s/git/commits/%s: HTTP 502" % (REPO, c))
        else:
            put("github commit " + c, body)
    for h, files in head_files.items():
        put("github commit " + h, {"sha": h, "tree": {"sha": tree(files)}, "parents": [{"sha": main0}], "message": "a change of the rehearsal"})
        put("github tree " + tree(files), tree_answer(files))
    for s in stagings:
        put("github tree " + w.commits[s["base_sha"]]["tree"]["sha"], tree_answer(w.files[s["base_sha"]]))
        for link in chain_of(w, s).values():
            put("github tree " + w.commits[link["commit"]]["tree"]["sha"], tree_answer(w.files[link["commit"]]))
    for run_id, rows in runs.items():
        put("github run %d" % run_id, rows[-1])
        for r in rows:
            put("github run %d attempt %d" % (run_id, r["run_attempt"]), r)
    for (run_id, attempt), rows in jobs.items():
        if v.get("second_run_jobs_unreadable") and (run_id, attempt) == (9201, 2):
            put("github run %d attempt %d jobs" % (run_id, attempt), error="GitHub GET /repos/%s/actions/runs/%d/attempts/%d/jobs: HTTP 502" % (REPO, run_id, attempt))
            continue
        put("github run %d attempt %d jobs" % (run_id, attempt), listed("/repos/%s/actions/runs/%d/attempts/%d/jobs" % (REPO, run_id, attempt), rows, key="jobs"))
    order = [c for c in w.commits if w.commits[c]["message"].startswith("feature ")]
    final = tip[0]
    for s in stagings:
        chain = chain_of(w, s)
        for j in journal:
            if j["staging"] != s["id"]:
                continue
            for layer in j["layers"]:
                c, landed = layer["commit"], layer["landed_at"]
                if not c or landed is None or landed > until:
                    continue
                if c == final:
                    status, ahead = "identical", 0
                elif (v.get("tree_merge_not_on_main") and c == m102) or c in off_main:
                    status, ahead = ("behind", 0) if final == w.commits[c]["parents"][0]["sha"] else ("diverged", 1)
                else:
                    status, ahead = "ahead", order.index(final) - order.index(c)
                put("github compare %s...main" % c, {"status": status, "ahead_by": ahead, "behind_by": 1 if status in ("diverged", "behind") else 0})
                n = layer["number"]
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
        if v.get("restart_replica_unseen"):
            entries = [e for e in entries if e["resource"]["labels"]["pod_name"] != old_pods[1]]
        if v.get("log_foreign_container_copy"):
            i = next(i for i, e in enumerate(entries) if e.get("jsonPayload", {}).get("message") == STANDSTILL and e.get("jsonPayload", {}).get("member") == 301)
            copy = json.loads(json.dumps(entries[i]))
            copy["insertId"] = sha("foreign copy")[:16]
            copy["resource"]["labels"].update(container_name="envoy-other", pod_name="other-0")
            entries.insert(i, copy)
        if v.get("log_entry_no_type"):
            i = next(i for i, e in enumerate(entries) if e.get("jsonPayload", {}).get("message") == STANDSTILL and e.get("jsonPayload", {}).get("member") == 301)
            entries[i] = json.loads(json.dumps(entries[i]))
            del entries[i]["resource"]["type"]
        if v.get("log_entry_no_type_other_container"):
            foreign = json.loads(json.dumps(entries[0]))
            foreign["insertId"] = sha("foreign no type")[:16]
            foreign["resource"]["labels"].update(container_name="envoy-other", pod_name="other-0")
            del foreign["resource"]["type"]
            entries.insert(1, foreign)
        if v.get("log_entry_unparseable"):
            resource = entries[0]["resource"]
            if v.get("log_entry_other_container"):
                resource = dict(resource, labels=dict(resource["labels"], container_name="envoy-other", pod_name="other-0"))
            entries.insert(1, {"logName": "projects/%s/logs/stdout" % PROJECT, "timestamp": at("10:07:01"), "insertId": "unparseable",
                               "resource": resource, "textPayload": "dispatch: starting"})
        put("log", {"entries": entries})

    def policy_filter(level, text_level, message, container="envoy-dispatch"):
        return ('resource.type="k8s_container" AND resource.labels.project_id="%s" AND resource.labels.cluster_name="dispatch" AND '
                'resource.labels.namespace_name="dispatch" AND resource.labels.container_name="%s" AND '
                '(textPayload=~"^time=[^ ]+ level=%s msg=\\"%s\\" " OR (severity="%s" AND jsonPayload.message="%s"))') % (
            PROJECT, container, text_level, message, level, message)

    def extractors(key):
        return {key + "_text": 'REGEXP_EXTRACT(textPayload, " %s=([^ ]+)(?: |$)")' % key, key + "_json": "EXTRACT(jsonPayload.%s)" % key}
    policies = [
        {"name": "projects/%s/alertPolicies/1" % PROJECT, "displayName": "Dispatch merge bot: the landing stands still",
         "enabled": not v.get("silent_no_page"), "severity": "WARNING", "notificationChannels": [CHANNEL],
         "conditions": [{"displayName": "the merge bot merged nothing for 10 minutes or more", "conditionMatchedLog": {
             "filter": policy_filter("WARNING", "WARN", STANDSTILL, "different" if v.get("silent_page_filter_excludes_bot") else "envoy-dispatch") + (
                 ' AND NOT jsonPayload.member="301"' if v.get("silent_page_filter_extra_clause") else ""),
             "labelExtractors": extractors("repo")}}]},
        {"name": "projects/%s/alertPolicies/2" % PROJECT, "displayName": "Dispatch merge bot: a merge gave an untested tree",
         "enabled": True, "severity": "ERROR", "notificationChannels": [CHANNEL],
         "conditions": [{"displayName": "a merge by the merge bot gave a tree that no test read", "conditionMatchedLog": {
             "filter": policy_filter("ERROR", "ERROR", UNTESTED), "labelExtractors": extractors("commit")}}]},
    ]
    if v.get("silent_page_policy_changed"):
        policies.append(
            {"name": "projects/%s/alertPolicies/3" % PROJECT, "displayName": "Dispatch merge bot: GitHub refused a merge call",
             "enabled": True, "severity": "WARNING", "notificationChannels": [CHANNEL],
             "conditions": [{"displayName": "GitHub refused a merge call", "conditionMatchedLog": {
                 "filter": policy_filter("WARNING", "WARN", "dispatch: merge bot: GitHub refused a merge call"), "labelExtractors": extractors("repo")}}]})
    put("alert policies", {"alertPolicies": policies})

    def alert(aid, policy, opened, labels, container="envoy-dispatch", closed="11:59:50", pod=later_pod, drop=(), typed=True):
        resource = {"project_id": PROJECT, "cluster_name": "dispatch", "namespace_name": "dispatch", "container_name": container}
        for label in drop:
            del resource[label]
        if pod:
            resource["pod_name"] = pod
        out = {"name": "projects/%s/alerts/%s" % (PROJECT, aid), "state": "CLOSED" if closed else "OPEN", "openTime": at(opened)}
        if closed:
            out["closeTime"] = at(closed)
        out["resource"] = {"type": "k8s_container", "labels": resource} if typed else {"labels": resource}
        out["log"] = {"extractedLabels": labels}
        out["policy"] = {"name": policy["name"], "displayName": policy["displayName"], "severity": policy["severity"]}
        return out
    alerts = []
    if v.get("tree_differs_logged"):
        alerts.append(alert("0.untested102", policies[1], "10:08:40", {"commit_json": m102}))
    warned = not (v.get("silent_no_warn") or v.get("missing_silent"))
    if warned and not (v.get("silent_no_page") or v.get("silent_page_no_alert") or v.get("silent_page_read_too_soon") or v.get("silent_page_read_before_late")):
        opened = "11:15:00" if v.get("silent_page_alert_before_warn") else ("11:34:50" if stayed else "11:24:50")
        if v.get("silent_page_alert_too_late"):
            opened = "11:34:30"
        if v.get("silent_page_alert_late"):
            opened = "11:29:30"
        pod = new_pods[1] if v.get("silent_page_other_pod") else (None if v.get("silent_page_alert_no_pod") else later_pod)
        alerts.append(alert("0.standstill301", policies[2] if v.get("silent_page_policy_changed") else policies[0], opened,
                            {"repo_json": "" if v.get("silent_page_repo_label_empty") else REPO},
                            container="other" if v.get("silent_page_other_container") else "envoy-dispatch", pod=pod,
                            drop=("namespace_name",) if v.get("silent_page_alert_no_namespace") else (), typed=not v.get("silent_page_alert_no_type")))
    if v.get("silent_page_alert_after_read"):
        alerts.append(alert("0.standstill301late", policies[0], "13:01:00", {"repo_json": REPO}, closed=None))
    read_at = "11:26:00" if v.get("silent_page_read_too_soon") else ("11:31:00" if v.get("silent_page_read_before_late") else "13:00:00")
    put("alerts", {"alerts": alerts, "read_at": at(read_at)})
    events = []
    if v.get("silent_page_delivery_failed"):
        events.append({"logName": "projects/%s/logs/monitoring.googleapis.com%%2Fnotification_channel_events" % PROJECT,
                       "timestamp": at("11:24:51"), "severity": "ERROR", "insertId": "delivery301",
                       "resource": {"type": "stackdriver_notification_channel", "labels": {"channel_id": "11", "project_id": "805240912354"}},
                       "jsonPayload": {"incident_id": "0.standstill301", "summary": "Notification delivery throttled."}})
    put("notification events", {"entries": events})
    log_source = {k: x for k, x in LOG.items() if k != "replicas"} if v.get("log_no_replicas") else LOG
    return {"repo": v.get("repo", REPO), "since": since, "until": until, "log": log_source, "reads": dict(sorted(reads.items()))}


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
    "good": ({}, "A good rehearsal (1): every step, as the bot's journal, Dispatch, GitHub, the bot's log and Cloud Monitoring record it; the bot restarts as a rolling update of its two pods. It reads UNKNOWN only where the record is t-second-run's, the fault proxy's log's or the alert sink's log's."),
    "group-record-previous-day": ({"group_record_previous_day": True}, "As good, and group 1 passed at 23:59 on the day before the window, so Dispatch serves its record on that day."),
    "planted-left-earlier-staging": ({"planted_left_earlier_staging": True}, "As good, and #201 was staged at an older head in an earlier group and left it with a comment, before it pushed its planted head."),
    "second-run-updated-after-split": ({"second_run_updated_after_split": True}, "As good, and GitHub updated attempt 2 of the failed run after the split, though its rerun job ended before it."),
    "planted-merged-after-window": ({"planted_merged_after_window": True}, "As good, and GitHub merged #201 after the window."),
    "restart-merged-before-and-after": ({"restart_merged_before_and_after": True}, "As good, and after the restart the bot finds #101's merge, made before the restart, done: one merge, confirmed twice."),
    "planted-head-moved": ({"planted_head_moved": True}, "As good, and #201's pull request moved to a new head after its staging: the planted file is read from the staging's commits."),
    "staging-started-before-window": ({"since": DAY + "T10:03:00Z"}, "As good, and the window starts after group 1's staging started: the staging lands in the window."),
    "survivors-run-updated-after-merge": ({"survivors_run_updated_after_merge": True}, "GitHub last updated #202's passing run after the merge, and its job ended before it: whether GitHub showed the run as passed when #202 merged is unknown."),
    "merge405-call-answered-after-window": ({"merge405_call_answered_after_window": True}, "As merge405-later-call-after-window, and the bot posted that call's status at 11:59:59, in the window, and GitHub refused it at 12:00:01, after it: whether the call came in the window is unknown."),
    "restart-call-answered-after-window": ({"restart_call_answered_after_window": True}, "As good, and #103's staging has not ended: the bot posted a later call's status at 11:59:59, after #103 merged and in the window, and GitHub refused it at 12:00:01, after the window: whether the call came in the window is unknown."),
    "planted-merged-in-until-second": ({"planted_merged_in_until_second": True}, "As good, and GitHub merged #201 at 12:00:00, in the second where the window ends: GitHub gives whole seconds, so whether #201 merged in the window is unknown."),
    "staging-started-day-before": ({"staging_started_day_before": True}, "As good, and #401's staging started at 23:59 the day before the window's first day: the journal of that day is not read, so its receipts and calls are unknown."),
    "planted-reason-of-other-departure": ({"planted_reason_of_other_departure": True}, "As good, and #201's departure comment, by the bot, gives the bot's words for not_ready, though #201 left for failed_alone."),
    "planted-reason-words-unknown": ({"planted_reason_words_unknown": True}, "As good, and #201's departure comment, by the bot, gives words the bot writes for no reason: whether it tells #201's reason is unknown."),
    "restart-other-head-next-day-row-disputed": ({"restart_other_head": True, "until": "2027-01-03T01:00:00Z", "next_day_other_row_disputed": True}, "As restart-other-head, and the window runs into the next day, whose journal gives #401's row 5 differently: the dispute is in #401's staging, so #103's merge at another head still FAILs."),
    "restart-replica-lease-errors": ({"restart_replica_lease_errors": True}, "One old pod shuts down, and the other runs on through the landing and after it, and each of its tries to take the merge window's lease fails and logs an ERROR line: the bot did not restart."),
    "merge405-call-refusal-untimed": ({"merge405_call_answered_after_window": True, "merge405_call_refusal_untimed": True}, "As merge405-call-answered-after-window, and the row names no refusal time: the failure post at 12:00:02, after the window, comes after the refusal, so whether the call came in the window is unknown."),
    "restart-call-refusal-untimed": ({"restart_call_answered_after_window": True, "restart_call_refusal_untimed": True}, "As restart-call-answered-after-window, and the row names neither a refusal time nor a failure post time: whether the call came in the window is unknown."),
    "silent-survivor-found-done": ({"silent_survivor_found_done": True}, "As good, and #303's only journal row is found_done, intended at 11:24:46 with no status post: the bot found #303 merged at 11:24:44, and the journal holds no call that merged it, so whether the bot merged #303 is unknown."),
    "planted-survivor-found-done": ({"planted_survivor_found_done": True}, "As good, and #202's only journal row in the staging where it ran again is found_done, intended at 11:02:06 with no status post: the bot found #202 merged at 11:02:04, and the journal holds no call that merged it, so whether the bot merged #202 is unknown."),
    "repo-mixed-case": ({"repo": "CyberMonkLabs/merge-queue-spike"}, "As good, and the record names the repository as CyberMonkLabs/merge-queue-spike: GitHub and Dispatch read repository names without case, and the bot writes them in lower case."),
    "silent-page-late-alert-other-line": ({"silent_page_alert_late": True, "silent_page_late_other_line": True}, "As silent-page-alert-late, and the bot logs another stand-still WARN line from the same pod for the repository at 11:24:45, while staging s3 is in flight, 4 minutes 45 seconds before the alert opens: the alert can be the page of either line, so whether it is the page of #301's line is unknown."),
    "log-foreign-container-copy": ({"log_foreign_container_copy": True}, "As good, and the log record also holds a copy of #301's WARN line at the same time from pod other-0 of container envoy-other: the live read asks only for the bot's container, so a replay reads the record as good."),
    "restart-replica-unseen": ({"restart_replica_unseen": True}, "As good, and the bot's log holds no line of the old pod dispatch-2: two new pods start during the landing, and the log shows one pod that ran when it began, so a pod that ran the landing may be missing from the log."),
    "restart-replica-unseen-late-start": ({"restart_replica_unseen": True, "restart_second_new_pod_after_end": True}, "As restart-replica-unseen, and the second new pod, dispatch-3, starts at 10:08:50, after the staging ended at 10:08:30: a rollout can start its last pod after the landing, so the pods that start up to the window's end count."),
    "restart-new-pod-started-before-landing": ({"restart_new_pod_started_before_landing": True}, "As good, and the new pod dispatch-1 starts at 10:06:29, one second before the landing begins, and logs the merge window on at 10:06:53, after it began: a process runs the merge window only after that line, so dispatch-1 did not run the landing when it began, and the bot restarted."),
    "log-entry-no-resource-type": ({"log_entry_no_type": True}, "As good, and #301's WARN line names no resource type: whether the line is the bot's is unknown, so the log is unread."),
    "log-entry-unparseable-other-container": ({"log_entry_unparseable": True, "log_entry_other_container": True}, "As log-entry-unparseable, and the entry is from container envoy-other: the live read asks only for the bot's container, so a replay skips the entry and reads the record as good."),
    "tree-member-adds-left-file": ({"tree_member_adds_left_file": True}, "As good, and #303's own head also adds change/301.txt as #301 does: the bot merges #303's head onto main after #301 left, so the merge adds the file as the staging tested it, and whether #303's own change holds it is unknown without #303's head."),
    "tree-member-adds-left-file-changed": ({"tree_member_adds_left_file_changed": True}, "As tree-member-adds-left-file, and the merge's change/301.txt differs from the file the staging tested: the merge gives a file that no test read."),
    "land-run-other-commit": ({"land_run_other_commit": True}, "As good, and run 9001 of group 1's staging ran at the commit below the staging's commit, which lacks #103: the group merged after a run that did not test its staging commit."),
    "silent-page-alert-after-read": ({"silent_page_no_alert": True, "silent_page_alert_after_read": True}, "As silent-page-no-alert, and the record of the alerts also holds an alert that opened at 13:01:00, after the read at 13:00:00: the live read asks only for alerts up to the read, so a replay finds no page for the line."),
    "land-run-passed-after-merge": ({"land_run_passed_after_merge": True}, "As good, and run 9001 of group 1's staging, at the staging's commit, passes only when its job ends at 10:06:50, after #101 merged at 10:06:34: the group merged before its run passed."),
    "planted-comment-other-issue": ({"planted_comment_other_issue": True}, "As good, and the bot's departure comment of #201, and the link to it, are on #202's Dispatch issue: #201's issue and its pull request do not tell its departure."),
    "restart-container-restarted-replica-unseen": ({"restart_container_restarted": True, "restart_replica_unseen": True}, "As restart-container-restarted, and the bot's log holds no line of dispatch-2: the log shows one of the bot's two worker pods, which restarts in place, so the other pod may have run the landing on."),
    "restart-replicas-unrecorded": ({"log_no_replicas": True}, "As good, and the record holds no count of the bot's worker pods: whether the log shows each pod that ran the landing is unknown."),
    "log-entry-no-type-other-container": ({"log_entry_no_type_other_container": True}, "As good, and the log record also holds an entry of container envoy-other that names no resource type: the live read asks only for the bot's container, so a replay skips the entry and reads the record as good."),
    "merge405-call-posted-after-window": ({"merge405_call_posted_after_window": True}, "As merge405-later-call-after-window, and the bot's intent of that call is at 11:59:59, in the window: its status post, and so its call, comes after the window."),
    "merge405-later-call-after-window": ({"merge405_later_call_after_window": True}, "As good, and #401's staging has not ended: a refused call comes after the window."),
    "planted-reason-on-pull": ({"planted_reason_on_pull": True}, "#201's departure is told only in a GitHub App's comment on its pull request: no merge bot code writes one, so whether the bot told it is unknown."),
    "restart-container-restarted": ({"restart_container_restarted": True}, "As good, and the bot restarts as a restart of each pod's container: the new processes keep the old pods' names."),
    "restart-refusal-after-window": ({"restart_refusal_after_window": True}, "As good, and group 1's staging has not ended: a call for #103 that GitHub refused comes after the window."),
    "silent-rerun-failed-after-warn": ({"silent_rerun_failed_after_warn": True}, "As good, and someone ran group 3's passed run again after the WARN line, and it failed: the landing waited on the attempt that passed."),
    "survivors-rerun-after-merge": ({"survivors_rerun_after_merge": True}, "As good, and #202's passed run ran again after the merges: the attempt that passed before the merge governs it."),
    "tree-differs": ({"tree_differs": True}, "#102's merge holds stray.txt, which its staging did not test, and the bot logged no ERROR line."),
    "tree-differs-logged": ({"tree_differs": True, "tree_differs_logged": True}, "#102's merge holds stray.txt; the bot logged ERROR and Cloud Monitoring opened its alert, but the tree still differs."),
    "tree-mode-differs": ({"tree_mode_differs": True}, "#303's merge, on a main the staging did not test, gives change/303.txt mode 100755, where the staging tested 100644."),
    "tree-merge-not-on-main": ({"tree_merge_not_on_main": True}, "#102's merge commit is not on the default branch: main goes on from #101's merge, and GitHub compares #102's merge with main as diverged."),
    "tree-empty-commit": ({"tree_empty_commit": True}, "The journal's receipt of #102 names no merge commit."),
    "tree-no-commit-named": ({"no_commit_named": True}, "No receipt in the journal names its merge commit, so no merge can be compared."),
    "tree-both-changed": ({"tree_both_changed": True}, "#301 and #303 both change README.md, and main moves under #303 without #301: the merge's README.md needs a three-way merge."),
    "tree-both-changed-not-on-main": ({"tree_both_changed": True, "merge_303_off_main": True}, "As tree-both-changed, and #303's merge commit is not on the default branch."),
    "tree-file-directory-collision": ({"tree_file_directory_collision": True}, "Main adds the file docs and #303 adds docs/x.txt: git reads a file/directory conflict, and the merge keeps #303's."),
    "tree-directory-renamed": ({"tree_directory_renamed": True}, "#303 adds old/c.txt, and main moves old/ to new/ before #303 merges: git may move #303's file with the directory."),
    "tree-merge-not-on-main-staging-unlisted": ({"tree_merge_not_on_main": True, "staging_s1_unlisted": True}, "As tree-merge-not-on-main, and Dispatch's staging routes do not list group 1's staging: #102's merge is still judged not on main."),
    "tree-differs-stagings-unreadable": ({"tree_differs": True, "staging_day_unreadable": True}, "As tree-differs, and Dispatch's staging route by start day answers 502 for the rehearsal's day: the list by end day still holds group 1's staging, so #102's tree is still judged."),
    "tree-differs-next-day-unread": ({"tree_differs": True, "until": "2027-01-03T01:00:00Z"}, "As tree-differs, and the window runs into the next day, for which Dispatch's journal, staging and group routes answer 502: #102's tree is still judged from the rehearsal day's rows."),
    "tree-differs-staging-copies-differ": ({"tree_differs": True, "staging_copies_differ": True}, "As tree-differs, and Dispatch's list of stagings by end day gives the 405 staging another start time than its list by start day: that staging alone is unknown, and #102's tree is still judged."),
    "tree-merge-not-on-main-stagings-unreadable": ({"tree_merge_not_on_main": True, "staging_day_unreadable": True}, "As tree-merge-not-on-main, and Dispatch's staging route for the rehearsal's day answers 502: #102's merge is still judged not on main."),
    "tree-chain-unread-not-on-main": ({"tree_merge_not_on_main": True, "tree_chain_unread": True}, "As tree-merge-not-on-main, and a commit of group 1's chain is unreadable: the merge's tree is unknown, and it is still not on main."),
    "tree-merged-outside-landing": ({"second_call_merged_outside_posted": True, "merged_outside_stray": True}, "The merge the bot refused as outside its landing holds stray.txt: it is no merge of the bot's, so the tree step does not judge it."),
    "tree-failure-row-merged-layer": ({"failure_row_merged_layer": True}, "#202's journal row failed, and still records that GitHub merged its layer, whose tree holds stray.txt."),
    "tree-failure-row-untimed-layer": ({"failure_row_untimed_layer": True}, "#202's journal row failed, and names the commit GitHub made of its layer with no merge time."),
    "tree-stack-row-upper-untimed": ({"stack_row_upper_untimed": True}, "One confirmed row records #202's merge, whose tree holds stray.txt, and #203's commit with no merge time."),
    "tree-rename-both-sides": ({"tree_rename_both_sides": True}, "Main moves README.md to A.md, and #303 moves it to B.md: git reads two renames that conflict."),
    "tree-merge-confirmed-after-window": ({"until": DAY + "T11:24:44Z", "tree_mode_differs": True, "merge_303_second_before_until": True}, "#303 merges in the last whole second before the window ends, with the wrong mode, and the bot confirms it after the window."),
    "tree-merge-in-until-second": ({"until": DAY + "T11:24:44Z", "tree_mode_differs": True}, "#303 merges at 11:24:44, a time GitHub gives in whole seconds, and the window ends at the start of that second: whether #303 merged in the window is unknown."),
    "tree-differs-staging-start-days-differ": ({"tree_differs": True, "staging_start_days_differ": True}, "As tree-differs, and Dispatch's lists of stagings by start day give #102's staging twice, with two start times, while its list by end day gives it once: that staging is unread, so its chain judges no tree."),
    "planted-stayed": ({"planted_stayed": True}, "The planted member #201 never leaves and never merges."),
    "planted-stayed-staging-unlisted": ({"planted_stayed": True, "staging_unlisted": True}, "#201 never leaves and never merges in the stagings the routes list, and the journal names a staging they do not list."),
    "planted-told-after-window": ({"planted_told_after_window": True}, "#201's staging ends, and the bot's comment tells its departure, after the window: whether it left in the window is unknown."),
    "planted-first-unread": ({"planted_first_unread": True}, "The commit of #201's first staging's chain is unreadable, and a later staging at the same head adds fail-on-test-branch: which staging first planted it is unknown."),
    "planted-two-comments-and-pull": ({"planted_reason_on_pull_and_issue": True, "planted_two_comments": True}, "The bot tells #201's departure in two comments on its Dispatch issue, and a comment on its pull request tells it too."),
    "planted-merged": ({"planted_merged": True}, "The planted member #201 merges."),
    "planted-no-reason-pull-header-late": ({"planted_no_reason": True, "planted_pull_header_late": True}, "As planted-no-reason, and after the window someone writes a comment on #201's pull request with the departure's first line and no reason."),
    "planted-two-comments-dangling-link": ({"planted_reason_on_pull_and_issue": True, "planted_two_comments": True, "planted_link_dangling": True}, "As planted-two-comments-and-pull, and the departure names a comment that #201's Dispatch issue does not hold."),
    "planted-no-reason": ({"planted_no_reason": True}, "The planted member #201 leaves, and no comment tells its reason."),
    "planted-empty-reason": ({"planted_empty_reason": True}, "#201's departure comment has a Reason line with no words."),
    "planted-other-head": ({"planted_other_head": True}, "#201's departure and its comment name a head that is not its staged head."),
    "planted-comment-missing": ({"planted_comment_missing": True}, "#201's departure names a Dispatch comment that its issue does not hold."),
    "planted-comment-missing-reason-on-pull": ({"planted_comment_missing": True, "planted_reason_on_pull_and_issue": True}, "#201's departure names a Dispatch comment its issue does not hold, and a GitHub App's comment on its pull request tells it."),
    "planted-two-comments": ({"planted_two_comments": True}, "#201's issue holds two departure comments for it."),
    "planted-reason-on-pull-and-issue": ({"planted_reason_on_pull_and_issue": True}, "#201's departure is told on its Dispatch issue and again in a GitHub App's comment on its pull request: whether that is the bot's second comment is unknown."),
    "planted-pull-comments-repeat": ({"planted_pull_comments_repeat": True}, "As good, and the record of #201's pull request comments holds a person's note twice, with one id."),
    "planted-merged-before-window": ({"planted_merged_before_window": True}, "GitHub merged #201 before the window."),
    "planted-comment-pages-repeat": ({"planted_comment_pages_repeat": True}, "The record of #201's Dispatch comments holds its departure comment twice, with one id."),
    "planted-nested-file": ({"planted_nested_file": True}, "#201 adds tests/fail-on-test-branch, not the file at the repository root."),
    "others-not-run-again": ({"others_not_run_again": True}, "#202 is not in any later staging of the planted group."),
    "others-not-merged": ({"others_not_merged": True}, "#203 runs again and passes, and does not merge."),
    "others-rerun-before-split": ({"others_rerun_before_split": True}, "#202 and #203 run again in a staging that started before #201's group failed."),
    "survivors-changed-head": ({"survivors_changed_head": True}, "#202 runs again at a new head, not the head of the failed staging."),
    "survivors-merged-before-pass": ({"survivors_merged_before_pass": True}, "GitHub merged #202 before the job of its new staging's run ended."),
    "survivors-pass-time-unknown": ({"survivors_pass_time_unknown": True}, "The job of #202's passing run names no completion time."),
    "survivors-run-other-commit": ({"survivors_run_other_commit": True}, "The run that passed for the new staging ran at another commit."),
    "survivors-github-not-merged": ({"survivors_github_not_merged": True}, "The journal has a receipt of #202, and GitHub says #202 is not merged."),
    "survivors-github-other-head": ({"survivors_github_other_head": True}, "GitHub merged #202 at a head other than its staged head."),
    "survivors-github-merged-no-commit": ({"survivors_github_merged_no_commit": True}, "GitHub says #202 is merged and names no merge commit."),
    "survivors-rerun-same-second": ({"survivors_rerun_same_second": True}, "Someone ran the survivors' passed run again in the second GitHub merged #203: which attempt governs the merge is unknown."),
    "survivors-jobs-repeat": ({"survivors_jobs_repeat": True}, "The jobs list of the survivors' passed attempt holds its job twice."),
    "survivors-job-other-attempt": ({"survivors_job_other_attempt": True}, "The jobs list of the survivors' attempt 1 holds a job of attempt 2."),
    "second-run-split-unlisted": ({"split_unlisted": True}, "Dispatch's staging routes do not list the two halves of the planted group's staging, which the journal names: whether the group split is unknown."),
    "second-run-split-unlisted-started-after": ({"split_unlisted": True, "second_run_started_after_split": True}, "As second-run-split-unlisted, and attempt 2 starts at 10:49:10, after the planted group's staging ended at 10:48:30: the group split no later than the staging's end, so the second run came after the split."),
    "second-run-split-unlisted-no-rerun": ({"split_unlisted": True, "no_second_run": True}, "As second-run-split-unlisted, and the failed run has one attempt: no second run."),
    "second-run-third-attempt-after-window": ({"second_run_third_attempt_after_window": True}, "As good, and someone runs the failed run a third time at 12:30, after the window."),
    "second-run-started-after-split-jobs-unreadable": ({"second_run_started_after_split": True, "second_run_jobs_unreadable": True}, "As second-run-started-after-split, and GitHub answers 502 for attempt 2's jobs: the attempt's start after the split still fails."),
    "second-run-third-attempt-same-second": ({"second_run_third_attempt_same_second": True}, "The failed run runs a third time at 10:48:30, the second the group splits in: GitHub gives whole seconds, so whether it ran before the split is unknown."),
    "no-second-run": ({"no_second_run": True}, "The planted group's failed run has no second attempt."),
    "second-run-other-commit": ({"second_run_other_commit": True}, "The first staging of the planted group ends when its run fails, and the bot stages the group again at another staging commit: it does not run the failed job again at the same one."),
    "second-run-started-after-split": ({"second_run_started_after_split": True}, "Attempt 2 started after the group split."),
    "second-run-ended-after-split": ({"second_run_ended_after_split": True}, "Attempt 2 started before the group split and ended after it."),
    "second-run-ended-before-child": ({"second_run_ended_before_child": True}, "Attempt 2 ended after the group split and before its first half started."),
    "second-run-third-attempt": ({"second_run_third_attempt": True}, "The failed run has a third attempt."),
    "second-run-first-passed": ({"second_run_first_passed": True}, "Attempt 1 of the planted group's run passed."),
    "second-run-job-not-rerun": ({"second_run_job_not_rerun": True}, "Attempt 2 did not run the failed job again."),
    "second-run-job-skipped": ({"second_run_job_skipped": True}, "Attempt 2 lists the failed job, and GitHub skipped it."),
    "second-run-job-names-repeat": ({"second_run_job_names_repeat": True}, "Attempt 1 has two failed jobs named test, and attempt 2 reran one job of that name."),
    "second-run-rerun-names-repeat": ({"second_run_rerun_names_repeat": True}, "Attempt 2 of the failed run lists two jobs named test, one failed and one passed: which is the rerun is unknown."),
    "second-run-rerun-no-conclusion": ({"second_run_rerun_no_conclusion": True}, "Attempt 2 lists the failed job as completed, with no conclusion."),
    "merge405-no-refusal-time": ({"no_refusal_time": True}, "The journal's only 405 row names no refusal time."),
    "merge405-refusal-before-window": ({"since": DAY + "T10:26:00Z"}, "The window starts after the 405: the rehearsal's window holds no 405. The same window starts after group 1 merged, so land fails too, and the restart reads UNKNOWN for the new pods, whose starts are before the window."),
    "second-call-intent-only": ({"second_call_intent_only": True}, "After the 405, the bot intends a merge and revokes it before its status post, so it makes no second call."),
    "second-call-too-soon": ({"second_call_too_soon": True}, "The second merge call of #401 is intended and merged less than 1 minute after the 405."),
    "second-call-found-done": ({"second_call_found_done": True}, "After the 405, the bot found #401 merged: the journal does not show that its own call merged it."),
    "second-call-unknown-send": ({"second_call_unknown_send": True}, "After the 405, a post that the bot revoked with no answer, then the merge: the journal cannot tell whether that post sent a call."),
    "second-call-merged-outside-posted": ({"second_call_merged_outside_posted": True}, "After the 405, the bot posted, and refused the merge GitHub returned as outside its landing: the journal cannot tell that a call was sent."),
    "merge405-later-refusal-untimed": ({"merge405_later_refusal_untimed": True}, "After #401 merged, a refused call whose row names no refusal time."),
    "third-call": ({"third_call": True}, "GitHub refuses #401's second call too, and the bot calls a third time."),
    "merge405-third-call-next-day-journal-unread": ({"third_call": True, "until": "2027-01-03T01:00:00Z", "next_day_journal_only_unread": True}, "As third-call, and the window runs into the next day, whose journal answers 502 while its group and staging lists are empty: the 405 staging ended on the first day, so the third call is still proved."),
    "silent-stayed": ({"silent_stayed": True}, "#301 leaves 20 minutes after its landing could first wait for it: whether GitHub left it unanswered that long is on a clock the bot does not log."),
    "silent-warn-waited-past-slack": ({"silent_warn_waited_past_slack": True}, "Group 3's run passes at 11:11:10, and the WARN line says the landing waited 12m50s, from 11:11:30, when #301 left: past the 10-minute limit and the bot's 2 minutes of cadence, so whether GitHub left #301 unanswered that long is unknown."),
    "silent-warn-before-pass": ({"silent_warn_before_pass": True}, "The WARN line says the landing waited for #301 from 11:13:00, and run 9301's job ends at 11:13:50: the bot lands a staging only after its run passed, so the landing could not wait then."),
    "silent-without-upper": ({"silent_without_upper": True}, "#301 leaves, and #302, the layer above it, stays and merges."),
    "silent-upper-left-alone": ({"silent_upper_left_alone": True}, "#302, the layer above #301, leaves for a reason of its own, not with #301."),
    "silent-upper-head-moved": ({"silent_upper_head_moved": True}, "#302's pull request is at a head other than its staged head, so its base is not the staged stack's."),
    "silent-upper-base-retargeted": ({"silent_upper_base_retargeted": True}, "#302's base was moved to main after the staging started, so its base now is not the staged stack's."),
    "silent-member-merged": ({"silent_member_merged": True}, "#301 merges from its staging, and its departure is recorded too."),
    "silent-no-warn": ({"silent_no_warn": True}, "#301 leaves, and the bot's log holds no WARN line for it."),
    "silent-no-page": ({"silent_no_page": True}, "#301 leaves with its WARN line, and the alert policy for that line is disabled, so no alert opens."),
    "silent-page-no-alert": ({"silent_page_no_alert": True}, "#301 leaves with its WARN line, and Cloud Monitoring opens no alert for it."),
    "silent-page-alert-before-warn": ({"silent_page_alert_before_warn": True}, "The only stand-still alert of the repository opened before #301's WARN line and was open at it: Cloud Monitoring may send an additional notification of it for the line, which the check cannot read."),
    "silent-page-other-container": ({"silent_page_other_container": True}, "The only stand-still alert came from a line of another container."),
    "silent-page-filter-excludes-bot": ({"silent_page_filter_excludes_bot": True}, "The alert opens for the WARN line, and the policy's filter now keeps only another container: whether the alert was the line's is unknown."),
    "silent-page-delivery-failed": ({"silent_page_delivery_failed": True}, "The stand-still alert opens, and Cloud Monitoring logs that its notification failed: whether a retry reached Slack is in the alert sink's log."),
    "silent-page-filter-extra-clause": ({"silent_page_filter_extra_clause": True}, "The policy's filter adds a clause to the production filter: whether the alert was the line's is unknown."),
    "silent-page-other-pod": ({"silent_page_other_pod": True}, "The only stand-still alert came from a line of another pod."),
    "silent-page-other-line": ({"silent_page_other_line": True}, "Another stand-still line of the repository, from the same pod, comes before the alert opens: which line opened it is unknown."),
    "silent-page-read-too-soon": ({"silent_page_read_too_soon": True}, "The check read the alerts before 5 minutes passed after the WARN line, and none had opened."),
    "silent-page-alert-no-namespace": ({"silent_page_alert_no_namespace": True}, "The stand-still alert names no namespace: whether it came from the bot's container is unknown."),
    "silent-page-policy-changed": ({"silent_page_policy_changed": True}, "The stand-still alert is of a policy whose condition is now of another line: whether it was the page of #301's WARN line is unknown."),
    "silent-page-alert-too-late": ({"silent_page_alert_too_late": True}, "Cloud Monitoring opens the stand-still alert 10 minutes and 10 seconds after the WARN line, from its pod and for its repository: the check text gives a page no time limit, so whether the alert is the line's late page is unknown."),
    "silent-page-read-before-late": ({"silent_page_read_before_late": True}, "No stand-still alert opened, and the check read the alerts 6 minutes and 40 seconds after the WARN line, before a late page could still open."),
    "silent-since-fraction": ({"silent_since_fraction": True}, "The WARN line's since is 11:14:19.500 (the bot gives the wait rounded to the second, 10m1s), and a failed attempt of group 3's run started at 11:14:19, which GitHub gives to the second: which attempt governs the wait is unknown."),
    "silent-page-repo-label-empty": ({"silent_page_repo_label_empty": True}, "The stand-still alert's extracted repository label is empty: whether it was the page of the line's repository is unknown."),
    "silent-page-policy-changed-late": ({"silent_page_policy_changed": True, "silent_page_alert_late": True}, "As silent-page-policy-changed, and the alert opens 5 minutes and 10 seconds after the WARN line."),
    "silent-page-no-policy-read-before-late": ({"silent_page_filter_excludes_bot": True, "silent_page_read_before_late": True}, "No policy's condition matches the WARN line now, no alert opened, and the check read the alerts before a late page could still open."),
    "silent-page-alert-no-type": ({"silent_page_alert_no_type": True}, "The stand-still alert names no resource type: whether it came from the bot's container is unknown."),
    "silent-page-policy-changed-late-no-type": ({"silent_page_policy_changed": True, "silent_page_alert_late": True, "silent_page_alert_no_type": True}, "As silent-page-policy-changed-late, and the alert names no resource type."),
    "silent-page-policy-changed-open-at-warn": ({"silent_page_policy_changed": True, "silent_page_alert_before_warn": True}, "The only stand-still alert of the repository is of a policy whose condition is now of another line, and it opened before #301's WARN line and was open at it."),
    "silent-page-alert-no-pod": ({"silent_page_alert_no_pod": True}, "The stand-still alert names no pod: whether the WARN line's pod opened it is unknown."),
    "silent-page-alert-late": ({"silent_page_alert_late": True}, "Cloud Monitoring opens the stand-still alert 5 minutes and 10 seconds after the WARN line: whether it is the line's page is unknown."),
    "silent-page-after-until": ({"until": DAY + "T11:24:48Z"}, "The window ends 28 seconds after the WARN line, after #303's merge, and the alert opens after it: the bot's lines after the window, which could have opened it, are unread."),
    "silent-others-not-merged": ({"silent_others_not_merged": True}, "#303 does not merge after #301 leaves."),
    "silent-others-new-staging": ({"silent_others_new_staging": True}, "#303 merges only from a new staging."),
    "silent-others-unanswered": ({"silent_others_unanswered": True}, "The bot's log says that GitHub did not answer #303's read either, over a wait that overlaps #301's: the bot logs the landing's wait, not each member's silence, so whether GitHub left both unanswered at once is unknown. The landing logs both WARN lines from the same pod 10 seconds apart, so which of them opened the alert is unknown too: the bot cannot log the two waits of one landing farther apart."),
    "silent-others-merged-before": ({"silent_others_merged_before": True}, "#303 merges before #301 leaves."),
    "silent-others-merged-before-departure": ({"silent_others_merged_before_departure": True}, "#303 merges after the WARN line and before #301 leaves, 30 seconds after the line."),
    "silent-others-merged-during-departure-unrelated-link": ({"silent_others_merged_during_departure": True, "silent_departure_link_unrelated": True}, "As silent-others-merged-during-departure, and #301's departure links a comment on its issue that someone else wrote at 11:24:42: that comment does not bound the departure."),
    "silent-others-merged-during-departure": ({"silent_others_merged_during_departure": True}, "#303 merges after the bot logs that #301 leaves and before the comments that tell it: whether the departure was written before the merge is unknown."),
    "silent-unreadable-upper": ({"silent_unreadable_upper": True}, "GitHub answers 502 for #302, the layer above #301."),
    "restart-called-after-merge": ({"restart_called_after_merge": True}, "After the restart, the bot calls GitHub again for #103, which merged before the call."),
    "restart-merged-twice": ({"restart_merged_twice": True}, "After the restart, the bot merges #101 again, with a second merge commit."),
    "restart-merged-twice-next-day-unread": ({"restart_merged_twice": True, "until": "2027-01-03T01:00:00Z"}, "As restart-merged-twice, and the window runs into the next day, for which Dispatch's journal, staging and group routes answer 502: the rehearsal day's rows still show #101 merged twice."),
    "restart-merged-twice-row-disputed": ({"restart_merged_twice": True, "until": "2027-01-03T01:00:00Z", "journal_row_disputed": True}, "As restart-merged-twice, and the window runs into the next day, whose journal gives row 33 as a refused call with no merge: the two days disagree on row 33, so whether #101 merged twice is unknown."),
    "restart-found-done": ({"restart_found_done": True}, "#102's only journal row is found_done at 10:08:06: the bot found #102 merged at 10:08:04, and the journal holds no call that merged it, so whether the bot merged #102 after the restart is unknown."),
    "restart-call-posted-in-merge-second": ({"restart_call_in_merge_second": True}, "Journal row 31 posts its status for #103 at 10:08:24.100, and GitHub gives #103's merge time as 10:08:24, a whole second: whether the call came after the merge is unknown."),
    "restart-call-unanswered-before-merge": ({"restart_call_unanswered_before_merge": True}, "Journal row 31 posts its status for #103 at 10:08:23, before #103 merges at 10:08:24, and GitHub never answers the row: the call can have gone after the merge, so whether it did is unknown."),
    "restart-old-pods-no-stop": ({"restart_old_pod_no_stop": True, "restart_first_old_pod_no_stop": True}, "Neither old pod logs a line that it stopped, and neither logs after the staging ended: whether the bot restarted is unknown."),
    "restart-old-worker-shutdown-only": ({"restart_old_pod_shutdown_only": True, "restart_old_pod_late_stop": True}, "The old worker pod dispatch-2 logs no pass, only its shutdown at 10:08:02, during the landing: it carries the worker label, so it is the bot's, and whether it ran the landing is unknown."),
    "restart-api-pods-unlabeled": ({"restart_api_pods": True, "restart_api_pods_unlabeled": True}, "As restart-api-pods-rolled, and the API pods' lines carry no pod label app: they can be the bot's, and dispatch-api-1 logs only its stop during the landing, so whether it ran the landing is unknown."),
    "restart-other-head": ({"restart_other_head": True}, "After the restart, #103 merges at a head other than its tested head."),
    "restart-other-head-next-day-journal-unread": ({"restart_other_head": True, "until": "2027-01-03T01:00:00Z", "next_day_journal_only_unread": True}, "As restart-other-head, and the window runs into the next day, whose journal answers 502 while its group and staging lists are empty: the restarted staging ended on the first day, so the merge at another head is still proved."),
    "restart-merge-in-restart-second": ({"restart_merge_in_restart_second": True}, "GitHub merges #101 at 10:07:20, a time it gives in whole seconds, and the old pod dispatch-2 logs its last line at 10:07:20: whether #101 remained at the restart is unknown."),
    "land-found-done": ({"land_found_done": True}, "Each journal row of group 1 is found_done: the bot found each merge done, and the journal holds no call that made it, so whether the bot merged the group is unknown."),
    "restart-other-container": ({"restart_other_container": True}, "The first new pod's dispatch: starting line is from another container than the bot's, so the bot's lines show no start of that pod, and its first line comes after the landing began: whether its process ran when the landing began is unknown."),
    "restart-start-not-completed": ({"restart_start_not_completed": True}, "The first new pod logs dispatch: starting and never starts the merge bot or the merge window, so the rollout stalls (one surge pod, no unavailable pod): the old pods do not stop and run the landing to its end."),
    "restart-window-on-other-repo": ({"restart_window_on_other_repo": True}, "The new pods start and start the merge window only for another repository."),
    "restart-replica-ran-on": ({"restart_replica_ran_on": True}, "One old pod shuts down and the other runs the merge window's passes on through the landing: the bot did not restart."),
    "restart-old-pod-silent": ({"restart_old_pod_silent": True}, "One old pod logs its last line before the landing began and no line that it stopped: whether it ran the landing is unknown."),
    "restart-old-pod-no-stop": ({"restart_old_pod_no_stop": True}, "One old pod logs a pass after the landing began and no line that it stopped: whether the bot restarted is unknown."),
    "restart-receipt-untimed": ({"restart_receipt_untimed": True}, "As good, and the journal's receipt of #103 names its merge commit and no merge time: whether #103 merged after the restart is unknown."),
    "restart-call-posted-after-window": ({"restart_call_posted_after_window": True}, "As restart-refusal-after-window, and the bot's intent of that call is at 11:59:59, in the window: its status post, and so its call, comes after the window."),
    "restart-intent-before-stop": ({"restart_old_pod_late_stop": True}, "The old pod dispatch-2 shuts down at 10:08:02, after the journal's intent of #102's merge at 10:08:00 and before the merge: whether an old or a new process made it is unknown."),
    "restart-merged-twice-pass-unlogged": ({"restart_merged_twice": True, "restart_pass_late": True}, "As restart-merged-twice, and the log read lacks the new pod's merge-window passes in the minute after #102's merge: #101's two merges in the journal still fail."),
    "restart-intent-in-unit-budget": ({"restart_old_pod_stop_in_budget": True}, "The old pod dispatch-2 shuts down at 10:07:45, and #102's merge is intended at 10:08:00, less than 30 seconds later: a merge unit dispatch-2 began before it shut down could still write the journal then."),
    "restart-merged-twice-intent-before-stop": ({"restart_merged_twice": True, "restart_old_pod_late_stop": True}, "As restart-merged-twice, and the old pod dispatch-2 shuts down only at 10:08:02, after #102's merge was intended: #101's two merges still fail."),
    "restart-api-pods-rolled": ({"restart_api_pods": True}, "As good, and the API pods, which share the bot's container, carry the pod label app=dispatch and never run the merge window, roll too: one started at 10:05 and stops at 10:09, after the staging ended; another logs only its stop, during the landing."),
    "restart-call-intent-before-merge": ({"restart_call_intent_before_merge": True}, "#103 merges at 10:08:24, and journal row 31 intended a call for #103 at 10:08:23 but posted its status only at 10:08:27, and GitHub refused the call at 10:08:28: the call came after the merge."),
    "restart-call-straddles-merge": ({"restart_call_straddles_merge": True}, "Journal row 31 posted its status for #103 at 10:08:23, #103 merges at 10:08:24, and GitHub refused the row's call at 10:08:28: whether the call came before or after the merge is unknown."),
    "restart-merged-twice-old-pod-no-stop": ({"restart_merged_twice": True, "restart_old_pod_no_stop": True}, "As restart-merged-twice, and the old pod dispatch-2 logs no line that it stopped: whether the bot restarted is unknown, and #101's two merges still fail."),
    "restart-merge-before-pod-restart": ({"restart_container_restarted": True, "restart_second_pod_late": True}, "Each pod's container restarts, and the second pod's new process starts only at 10:08:10: #102 merges at 10:08:04, before it, when the second pod's old process may still run."),
    "restart-after-staging-ended": ({"restart_after_staging_ended": True}, "The bot restarts after the staging of group 1 ended, so no landing was on."),
    "restart-github-not-merged": ({"restart_github_not_merged": True}, "The journal has a receipt of #103 after the restart, and GitHub says #103 is not merged."),
    "land-group-unstaged-member": ({"land_group_unstaged_member": True}, "Group 1 holds #104, which its staging never held: the staging merged part of the group."),
    "window-ends-before-merge": ({"until": DAY + "T11:24:30Z"}, "The window ends after #301 leaves and before #303 merges."),
    "missing-land": ({"missing_land": True}, "#103 leaves group 1, so no group merges whole."),
    "missing-planted": ({"missing_planted": True}, "No member holds fail-on-test-branch."),
    "missing-405": ({"missing_405": True}, "GitHub merges #401 at its first call: no 405."),
    "missing-silent": ({"missing_silent": True}, "Every member of group 3 merges: no member's fact goes unanswered."),
    "missing-restart": ({"missing_restart": True}, "The bot's log holds no restart."),
    "missing-restart-old-pod-crashed": ({"missing_restart": True, "restart_old_pod_silent": True, "restart_old_pod_crashed": True}, "The bot's log holds no shutdown line: the old pod dispatch-0 runs its passes until 11:50, after the staging ended at 10:08:30, and the old pod dispatch-2's container starts again at 10:07:00: dispatch-0 ran past the staging's end, so the bot did not restart during the landing."),
    "missing-restart-staging-unlisted": ({"missing_restart": True, "staging_unlisted": True}, "The bot's log holds no restart, and the journal names a staging that Dispatch's staging routes do not list in the window."),
    "missing-restart-staging-unlisted-failure-posted": ({"missing_restart": True, "staging_unlisted_failure_posted": True}, "The bot's log holds no restart, and a journal row intended before the window whose only time in the window is its failure post names a staging that Dispatch's staging routes do not list."),
    "missing-restart-staging-unlisted-landed": ({"missing_restart": True, "staging_unlisted_landed": True}, "The bot's log holds no restart, and a journal row whose only time in the window is its layer's merge names a staging that Dispatch's staging routes do not list."),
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
        if key in record:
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
    strays = sorted(name for name in os.listdir(here) if name.endswith(".json") and name[:-5] not in CASES)
    if strays:
        sys.exit("make_cases.py writes only its CASES, and this directory also holds: " + ", ".join(strays))
    for name, (variant, note) in CASES.items():
        record = render(**variant)
        record = {"note": note, **record}
        with open(os.path.join(here, name + ".json"), "w") as f:
            f.write(dump(record))


if __name__ == "__main__":
    main()
