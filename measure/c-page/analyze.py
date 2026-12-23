#!/usr/bin/env python3
"""Read c-page's recorded measurements at the frozen head.

The output keeps v23's original readings beside the later first-save mean rule.
Status-move bounds are per Job: stop at 20 timed non-first saves or 100 timed runs.
Today's status-move request and click gates include every timed run; the new page's
R43 gate includes every run, including warm-ups. Controls and diagnostic variants
remain separate readings and do not replace a failed deciding run.
"""
import collections, json, math, re, statistics, sys

def p(values, q):
    v = sorted(values)
    return v[max(0, math.ceil(q / 100 * len(v)) - 1)] if v else None

runs = collections.defaultdict(list)          # label -> [(side, record, job)]
first = {}                                    # (label, side, run) -> yes/no
pid_of = {}                                   # (label, side, run) -> the backend that ran the save
paid = collections.defaultdict(set)           # (pair label, backend pid) -> mark functions the tenth control slowed on it
groups, rows, failed_req, meta = [], [], collections.Counter(), collections.defaultdict(list)
pair_status = {}
pool_idle = {}                                # log -> harness|production
for path in sys.argv[1:]:
    job = path
    for line in open(path, encoding="utf-8", errors="replace"):
        line = line.rstrip("\n")
        i = line.find("CPF-")
        if i < 0:
            continue
        line = line[i:]
        if line.startswith("CPF-PAIRJSON "):
            label, side, rest = line[len("CPF-PAIRJSON "):].split(" | ", 2)
            try:
                runs[label].append((side, json.loads(rest), job))
            except ValueError:
                pass
        elif line.startswith("CPF-SAVEPID "):
            m = re.match(r"CPF-SAVEPID (\S+) side=(\S+) run=(\d+) .*?pid=(\S+) .*?first=(yes|no)", line)
            if m:
                first[(m.group(1), m.group(2), int(m.group(3)))] = m.group(5)
                pid_of[(m.group(1), m.group(2), int(m.group(3)))] = m.group(4)
        elif line.startswith("CPF-POOL-IDLE "):
            pool_idle[job] = line.split()[1]
        elif line.startswith("CPF-CTL10-PAID "):
            m = re.match(r"CPF-CTL10-PAID (\S+) .*?\[(\d+)\].*zz_ctl10 first call of (\S+)", line)
            if m:
                paid[(m.group(1), m.group(2))].add(m.group(3))
        elif line.startswith("CPF-GROUP "):
            groups.append((job, line))
        elif line.startswith("CPF-ROW "):
            rows.append((job, line))
        elif line.startswith("CPF-FAILED-REQUEST "):
            failed_req[(job, line.split(" | ")[0][len("CPF-FAILED-REQUEST "):])] += 1
        elif line.startswith("CPF-PAIR "):
            m = re.match(r"CPF-PAIR (\S+):(\S+) status=(\d+)", line)
            if m:
                pair_status[(m.group(2), m.group(1))] = int(m.group(3))
            meta[job].append(line)
        elif line.startswith(("CPF-TREE", "CPF-BUILT", "CPF-BASE-OVERLAY", "CPF-CATALOG-DIFF", "CPF-TEMPLATE", "CPF-POSTGRES", "CPF-CPUS", "CPF-PAIR ", "CPF-FAILED ", "CPF-OVER", "CPF-WEB-CONTROL", "CPF-DONE")):
            meta[job].append(line)

def route_of(req, page_issue, keep_query=False):
    method, path = req.split(" ", 2)[:2]
    bare, _, query = path.partition("?")
    segs = []
    for seg in bare.split("/"):
        if seg and seg == page_issue:
            segs.append("{issue}")
        elif re.fullmatch(r"[A-Z][A-Z0-9]*-[0-9]+", seg):
            segs.append("{key}")
        elif re.fullmatch(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", seg):
            segs.append("{id}")
        elif seg.isdigit():
            segs.append("{n}")
        else:
            segs.append(seg)
    r = f"{method} {'/'.join(segs)}"
    return r + ("?" + query if keep_query and query else "")

def counts(r):
    c = collections.Counter()
    for req in r.get("requests") or []:
        c[route_of(req, r.get("page_issue"))] += 1
    return c

def act_of(label):
    return label.split("_", 1)[1]

OWN = "GET /api/v1/issues/{issue}"
out = []
def say(s):
    out.append(s)
    print(s)

say("# c-page freeze verdicts")
for job, lines in sorted(meta.items()):
    for l in lines:
        if l.startswith(("CPF-TREE", "CPF-BUILT", "CPF-CPUS", "CPF-POSTGRES", "CPF-FAILED ", "CPF-DONE")):
            say(f"META {job.rsplit('/', 1)[-1]} | {l[:400]}")
for path in sys.argv[1:]:
    say(f"pool idle: {pool_idle.get(path, 'not logged')}" + (f" | {path.rsplit('/', 1)[-1]}" if len(sys.argv) > 2 else ""))

# Main's timed runs of each act at each width, over every Job (the request gate's pool).
def width_act(label):
    return label[0], re.sub(r"^[ci]_", "", label)
pool_main = collections.defaultdict(list)       # (width, act record name) -> main counted runs
pool_warm = collections.defaultdict(list)
for label, rs in runs.items():
    for side, r, job in rs:
        if side != "main":
            continue
        key = (label[0], r.get("page"), r.get("act"))
        if r.get("set") in ("paired", "spread-1", "spread-2"):
            pool_main[key].append(r)
        elif r.get("set") == "warm":
            pool_warm[key].append((job, r))

verdicts = {}
for label in sorted(runs):
    rs = runs[label]
    head = [r for s, r, _ in rs if s == "head"]
    main = [r for s, r, _ in rs if s == "main"]
    if not head:
        say(f"ACT {label} | no head runs")
        continue
    page, act = head[0].get("page"), head[0].get("act")
    width = head[0].get("width")
    sets = collections.defaultdict(list)
    for s, r, _ in rs:
        sets[(s, r.get("set"))].append(r)
    hp, mp = sets[("head", "paired")], sets[("main", "paired")]
    m1, m2 = sets[("main", "spread-1")], sets[("main", "spread-2")]
    lines = [f"ACT {label} | page={page} width={width} act={act} | runs head={len(head)} main={len(main)}"]
    for side in ("head", "main"):
        status = pair_status.get((label, side))
        if status is not None:
            lines.append(f"  Playwright {side}: status={status}; verdict={'pass' if status == 0 else 'fail'}")
            verdicts[(label, f"playwright_{side}")] = "pass" if status == 0 else "fail"
    is_status = act.startswith("Status move")
    # Save.
    kept = lambda side, xs: [x["save_ms"] for x in xs if x.get("save_ms") is not None and first.get((label, side, x.get("run"))) != "yes"]
    if is_status:
        def status_reading(lab):
            """The head's paired runs of lab in run order, each with its first-save flag and backend."""
            ordered = sorted((x for s, x, _ in runs[lab] if s == "head" and x.get("set") == "paired" and x.get("marks")), key=lambda x: x.get("run"))
            return [(x.get("run"), first.get((lab, "head", x.get("run"))), pid_of.get((lab, "head", x.get("run"))), x["marks"]["total_ms"], x["marks"]["self_ms"]) for x in ordered]
        ordered = status_reading(label)
        v23 = ordered[:20]
        mk = [ms for _, _, _, ms, _ in v23]
        calls = sorted({x["marks"]["calls"] for x in hp if x.get("marks")})
        v = "incomplete" if len(mk) < 20 else ("pass" if p(mk, 90) <= 15 else "fail")
        first20 = sorted(hp, key=lambda x: x.get("run"))[:20]
        selfp = p([x["marks"]["self_ms"] for x in first20 if x.get("marks")], 90)
        rec = f" | save recorded: head p90={p([x['save_ms'] for x in first20], 90)} main p90={p([x['save_ms'] for x in sorted(mp, key=lambda x: x.get('run'))[:20]], 90)}" if mp else ""
        lines.append(f"  marks (v23, the first 20 paired runs): total_time p90={p(mk, 90)} (n={len(mk)}, max={max(mk) if mk else None}) self_time p90={selfp} bound=15 calls/save={calls}{rec} verdict={v}")
        # Mark bounds use one Job's timed runs, through its 20th non-first save or
        # its 100th timed run. Reaching 100 short is fail; ending earlier without 20 is short.
        later, firsts, sampled = [], [], []
        for run, f, pid, ms, sms in ordered:
            if len(later) == 20 or len(sampled) == 100:
                break
            sampled.append((run, f, pid, ms, sms))
            if f == "no":
                later.append((run, pid, ms, sms))
            elif f == "yes":
                firsts.append((run, pid, ms, sms))
        lv = [ms for _, _, ms, _ in later]
        lself = [sms for _, _, _, sms in later]
        fv = [ms for _, _, ms, _ in firsts]
        mark_p90 = p(lv, 90)
        self_p90 = p(lself, 90)
        complete = len(later) == 20
        reach = "pass" if complete else ("fail" if len(sampled) == 100 else "short")
        p90_verdict = ("pass" if mark_p90 <= 15 else "fail") if complete else reach
        fmean = statistics.mean(fv) if fv else None
        first_verdict = ("judges nothing (no timed first save)" if fmean is None else ("pass" if fmean <= 15 else "fail")) if complete else reach
        unnamed = [run for run, f, _, _, _ in sampled if f not in ("yes", "no")]
        paired_main = [(x.get("run"), first.get((label, "main", x.get("run"))),
                        pid_of.get((label, "main", x.get("run")))) for x in mp]
        lines.append(f"  marks (v24, per Job): non-first-save p90={mark_p90} self_time p90={self_p90}"
                     f" (n={len(lv)}, range={min(lv) if lv else None}-{max(lv) if lv else None})"
                     f" bound=15 verdict={p90_verdict}; reaches 20 within 100 timed runs:"
                     f" used={len(sampled)} verdict={reach}; first-save mean={None if fmean is None else round(fmean, 4)}"
                     f" (n={len(fv)}) bound=15 verdict={first_verdict}")
        lines.append(f"  status sample (run, backend, total_ms): non-first={[(r, pid, ms) for r, pid, ms, _ in later]}; first={[(r, pid, ms) for r, pid, ms, _ in firsts]}; unnamed={unnamed}")
        lines.append(f"  status backends over every paired run:"
                     f" head runs={len(hp)} first={sum(first.get((label, 'head', x.get('run'))) == 'yes' for x in hp)}"
                     f" distinct={len({pid_of.get((label, 'head', x.get('run'))) for x in hp} - {None})};"
                     f" main runs={len(mp)} first={sum(f == 'yes' for _, f, _ in paired_main)}"
                     f" distinct={len({pid for _, _, pid in paired_main} - {None})}")
        if "ctl10" in label:
            measured = {x.get("run"): x["marks"]["by_function"] for x in hp if x.get("marks")}
            slowed = [(run, pid, ms, {name: stats[1] for name, stats in measured[run].items() if stats[1] >= 100})
                      for run, pid, ms, _ in firsts]
            lines.append(f"  tenth control first saves, functions with >=100 ms total_time in the save's sample:"
                         f" (run, backend, total_ms, functions)={slowed}")
            log_paid = [(run, pid, sorted(paid.get((label, pid), ()))) for run, pid, _, _ in firsts]
            lines.append(f"  tenth control retained first-call LOG evidence: {log_paid}")
        verdicts[(label, "marks")] = v
        verdicts[(label, "marks_v25_p90")] = p90_verdict
        verdicts[(label, "marks_v25_first")] = first_verdict
        verdicts[(label, "marks_v25_reach")] = reach
    elif mp:
        h, m = kept("head", hp), kept("main", mp)
        k1, k2 = kept("main", m1), kept("main", m2)
        if h and m and k1 and k2:
            spread = abs(p(k1, 90) - p(k2, 90))
            bound = p(m, 90) + max(5, spread)
            v = "new-job" if len(h) < 15 or len(m) < 15 else ("noisy" if spread > 15 else ("pass" if p(h, 90) <= bound else "fail"))
        else:
            spread = bound = None
            v = "incomplete"
        fh = [x["save_ms"] for x in head if first.get((label, "head", x.get("run"))) == "yes"]
        fm = [x["save_ms"] for x in main if first.get((label, "main", x.get("run"))) == "yes"]
        mh, mm = (statistics.median(fh) if fh else None), (statistics.median(fm) if fm else None)
        fv = "pass" if mh is None or (mm is not None and mh <= mm + 15) else "fail"
        ah, am = (round(statistics.mean(fh), 2) if fh else None), (round(statistics.mean(fm), 2) if fm else None)
        fv24 = "pass" if ah is None or (am is not None and ah <= am + 15) else "fail"
        unnamed = {s: sum(1 for x in xs if (label, s, x.get("run")) not in first) for s, xs in (("head", head), ("main", main))}
        lines.append(f"  save (runs not a first save on their connection): head p90={p(h, 90)} kept {len(h)} of {len(hp)}; main p90={p(m, 90)} kept {len(m)} of {len(mp)};"
                     f" main against main spread={spread} (spread-1 p90={p(k1, 90)}, spread-2 p90={p(k2, 90)}); bound={bound} verdict={v}")
        lines.append(f"  first saves: head n={len(fh)} median={mh} mean={ah} {sorted(fh)}; main n={len(fm)} median={mm} mean={am} {sorted(fm)};"
                     f" v23 median diff={None if mh is None or mm is None else round(mh - mm, 1)} bound=+15 verdict={fv};"
                     f" v24 mean diff={None if ah is None or am is None else round(ah - am, 2)} bound=+15 verdict={fv24}"
                     f" | runs whose connection the reader did not name: head {unnamed['head']}, main {unnamed['main']}")
        verdicts[(label, "save")] = v
        verdicts[(label, "first")] = fv
        verdicts[(label, "first_v24")] = fv24
    # Today's page: requests and click.
    if page == "today" and mp:
        pool = pool_main[(label[0], page, act)]
        hc, mc = [counts(r) for r in hp], [counts(r) for r in pool]
        dist = lambda xs: "{" + ", ".join(f"{v}x{xs.count(v)}" for v in sorted(set(xs))) + "}"
        failing, shares, dropped, parts, never = [], [], [], [], []
        warm = pool_warm[(label[0], page, act)]
        for k in sorted(set().union(*hc, *mc)):
            hv, mv = [c.get(k, 0) for c in hc], [c.get(k, 0) for c in mc]
            most = max(mv)
            usual = max(set(mv), key=lambda x: (mv.count(x), -x))
            if most == 0:
                never.append(k)
            h_adj = [max(0, v - ((r.get("notices") or 0) if k == OWN else 0)) for r, v in zip(hp, hv)]
            hs = sum(1 for v in h_adj if v > usual) / len(h_adj) * 100
            ms = sum(1 for v in mv if v > usual) / len(mv) * 100
            if hs > ms + 2.0 + 1e-9:
                shares.append(f"{k}: head {hs:.1f}% > main {ms:.1f}% + 2 (usual {usual})")
            if all(v > 0 for v in mv) and all(v == 0 for v in hv):
                dropped.append(k)
            parts.append(f"{k}: head {dist(hv)} main {dist(mv)}")
        maxes = {k: max(c.get(k, 0) for c in mc) for k in set().union(*mc)} if mc else {}
        for r in hp:
            seen = collections.Counter()
            bad_at = None
            reqs = r.get("requests") or []
            for i, req in enumerate(reqs):
                k = route_of(req, r.get("page_issue"))
                seen[k] += 1
                allowed = maxes.get(k, 0) + ((r.get("notices") or 0) if k == OWN else 0)
                if seen[k] > allowed and bad_at is None:
                    bad_at = i
            if bad_at is None:
                continue
            tail = [route_of(x, r.get("page_issue"), True) for x in reqs[bad_at:]]
            chain = None
            for job, w in warm:
                seq = [route_of(x, w.get("page_issue"), True) for x in w.get("requests") or []]
                for j in range(len(seq) - len(tail) + 1):
                    if seq[j:j + len(tail)] == tail:
                        chain = f"main warm-up run {w.get('run')} ({job.rsplit('/', 1)[-1]})"
                        break
                if chain:
                    break
            c = counts(r)
            over = [f"{k} sent {v}, main at most {maxes.get(k, 0)} in its {len(pool)} counted runs" for k, v in sorted(c.items())
                    if v > maxes.get(k, 0) + ((r.get("notices") or 0) if k == OWN else 0)]
            if chain:
                lines.append(f"  requests: run {r.get('run')} is main's own chain from request {bad_at}: {tail} as in {chain}")
            else:
                failing.append(f"run {r.get('run')}: " + "; ".join(over))
        missing = [f"{x.get('server')} run {x.get('run')}" for x in hp + pool if not (isinstance(x.get("request_window"), dict) and x["request_window"].get("found") is True)]
        rv = "no-flush" if missing else ("fail" if failing or shares or dropped else "pass")
        late = collections.Counter()
        for x in hp + pool:
            for q in (x.get("request_window") or {}).get("late_requests") or []:
                late[(x.get("server"), q.split(" +")[0].split("?")[0])] += 1
        lines.append(f"  requests (against main's {len(pool)} timed runs of the act at this width in every Job): {'; '.join(parts)}"
                     f" | routes main sent in none of them: {', '.join(never) or 'none'}"
                     f" | head notices {dist([r.get('notices') or 0 for r in hp])}"
                     f"{' | missing flush: ' + '; '.join(missing[:8]) if missing else ''}"
                     f"{' | failing runs: ' + '; '.join(failing) if failing else ''}"
                     f"{' | share: ' + '; '.join(shares) if shares else ''}{' | dropped: ' + ', '.join(dropped) if dropped else ''}"
                     f" | requests in the window's last 100 ms: {dict(late) or 'none'} verdict={rv}")
        verdicts[(label, "requests")] = rv
        c1, c2 = [x["elapsed_ms"] for x in m1], [x["elapsed_ms"] for x in m2]
        cm, ch = [x["elapsed_ms"] for x in mp], [x["elapsed_ms"] for x in hp]
        if min(len(c1), len(c2), len(cm), len(ch)) >= 20:
            cs = abs(statistics.median(c1) - statistics.median(c2))
            cb = statistics.median(cm) + 25
            cv = "noisy" if cs > 15 else ("pass" if statistics.median(ch) <= cb else "fail")
            lines.append(f"  click: head median={statistics.median(ch):.1f} main median={statistics.median(cm):.1f} bound={cb:.1f} main against main={cs:.1f}"
                         f" | recorded: head p90={p(ch, 90):.1f} main p90={p(cm, 90):.1f}; above 200 ms head {sum(1 for x in ch if x > 200)} of {len(ch)}, main {sum(1 for x in cm + c1 + c2 if x > 200)} of {len(cm + c1 + c2)} verdict={cv}")
            verdicts[(label, "click")] = cv
            verdicts[(label, "click_median")] = statistics.median(ch)
        else:
            lines.append(f"  click: incomplete (main spread-1={len(c1)} spread-2={len(c2)} paired={len(cm)} head paired={len(ch)})")
            verdicts[(label, "click")] = "incomplete"
    if page == "new" and hp:
        def over_limits(x):
            lim = x.get("limits")
            if lim:
                return [f"{k}={v}" for k, v in lim.items() if v is not None and v > 200]
            return [f"click={x['elapsed_ms']}"] if x.get("elapsed_ms") is not None and x["elapsed_ms"] > 200 else []
        # v24 holds each run to R43, warm-ups included (the spec writes their lines too).
        ho = [(x.get("set"), x.get("run"), over_limits(x)) for x in head if over_limits(x)]
        mo = [(x.get("set"), x.get("run"), over_limits(x)) for x in main if over_limits(x)]
        lv = "main-too-slow" if mo else ("fail" if ho else "pass")
        lines.append(f"  R43 (200 ms each, every run, warm-ups included): head runs over: {ho or 'none'} of {len(head)}; main runs over: {mo or 'none'} of {len(main)}"
                     f" | head click p50={p([x['elapsed_ms'] for x in hp], 50)} p90={p([x['elapsed_ms'] for x in hp], 90)} max={max(x['elapsed_ms'] for x in head)} verdict={lv}")
        verdicts[(label, "r43")] = lv
    # How many saves opened a new connection, per side and run set, so the record shows each Job's connection churn.
    for side in ("head", "main"):
        parts = []
        for set_name in ("paired", "spread-1", "spread-2", "warm"):
            ns = [r.get("run") for s, r, _ in rs if s == side and r.get("set") == set_name]
            if not ns:
                continue
            keys = [(label, side, n) for n in ns if (label, side, n) in pid_of]
            part = (f"{set_name}: saves {len(ns)}, first saves {sum(first[k] == 'yes' for k in keys)},"
                    f" distinct backends {len({pid_of[k] for k in keys})}")
            if len(keys) < len(ns):
                part += f" (backend logged for {len(keys)})"
            parts.append(part)
        lines.append(f"  churn {side}: " + "; ".join(parts))
    for l in lines:
        say(l)


say("# groups and rows")
for job, l in groups + rows:
    say(f"{l[:600]}")
say("# failed requests (status 499 or 5xx) in the servers' logs, by Job and pair side")
for (job, k), n in sorted(failed_req.items()):
    say(f"FAILED-REQUEST {job.rsplit('/', 1)[-1]} {k} lines={n}")
json.dump({f"{a}|{b}": v for (a, b), v in verdicts.items()}, sys.stderr)
sys.stderr.write("\n")
