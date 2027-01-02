import json, re, sys
r, out = sys.argv[1:3]
p = r + "/packages/envoy/ARCHITECTURE.md"; s = open(p).read()
a = s.index("  It makes no consumer of its own on the log: a private project's"); b = s.index("  It is a program of its own beside `envoy`, since"); e = s.index("\n", b) + 1
moved = s[a:e]; s = s[:a] + s[e:]
mark = "\n- Of two copies of one program that run `envoy-follow`"
assert s.count(mark) == 1
open(p, "w").write(s.replace(mark, moved + mark))
s = open(out).read(); start = s.index("faults = [\n") + 11; end = s.index("\n]\n", start)
lines = s[start:end].split("\n"); name = lambda l: re.match(r'\s*\("([^"]+)"', l).group(1)
drop = {"without-a-word-another-copys-topic-holds-all", "the-gap-does-not-wait-for-the-commands-changes", "waits-for-the-list-without-an-end", "waits-for-no-list-at-all", "a-new-list-begins-no-new-wait", "the-time-of-a-newer-copy-is-a-wait-for-the-list", "each-message-waits-for-the-list-anew", "waits-for-the-newer-list-without-asking", "goes-on-without-the-list-and-says-nothing"}
lines = [l for l in lines if not l.strip().startswith("(") or name(l) not in drop]
def add(n, f, a, b): lines.append("    (" + ", ".join([json.dumps(n), 'F + "%s"' % f, json.dumps(a), json.dumps(b), "F"]) + "),")
case = "	case min(now.Sub(h.heldSince), now.Sub(h.newer.ranAt())) < goesOnAfter:\n"
add("waits-for-the-list-without-an-end", "host.go", case, "	case true:\n")
add("waits-for-no-list-at-all", "host.go", case, "	case false:\n")
add("the-time-of-a-newer-copy-is-a-wait-for-the-list", "host.go", case, "	case now.Sub(h.heldSince) < goesOnAfter:\n")
add("the-wait-counts-from-the-last-word-before-the-newer-ones-end", "newer.go", "	if isNewer || !n.since.IsZero() {\n", "	if isNewer {\n")
add("each-message-waits-for-the-list-anew", "host.go", "		h.goesOn = true\n", "		h.goesOn, h.heldSince = true, time.Time{}\n")
add("says-at-each-message-that-it-goes-on-without-the-list", "host.go", "		h.goesOn = true\n", "")
add("says-only-once-for-good-that-it-goes-on", "host.go", "		h.goesOn = false\n", "")
add("goes-on-without-the-list-and-says-nothing", "host.go", '		h.say(fmt.Sprintf("the list of topics has not come right', '		_ = (fmt.Sprintf("the list of topics has not come right')
add("a-right-list-ends-no-wait", "host.go", "	if n.List != nil && h.list.lacksFor(native.SessionMailCopy{}) == \"\" {\n", "	if false {\n")
add("a-wrong-list-begins-the-wait-anew", "host.go", "	if n.List != nil && h.list.lacksFor(native.SessionMailCopy{}) == \"\" {\n", "	if n.List != nil {\n")
add("the-gap-does-not-wait-for-the-commands-changes", "host.go", "		h.gapAt = h.clock.Now().Add(askedEvery)\n		if h.gapBy", "		if h.gapBy")
add("each-change-puts-the-gap-off", "host.go", "(!now.Before(h.gapAt) || !h.gapBy.IsZero() && !now.Before(h.gapBy))", "!now.Before(h.gapAt)")
add("the-first-changes-limit-counts-for-a-later-gap", "host.go", "		h.gapAt, h.gapBy = h.clock.Now().Add(askedEvery), time.Time{}\n", "		h.gapAt = h.clock.Now().Add(askedEvery)\n")
add("waits-for-the-newer-list-without-asking", "handover.go", '		mayPost, why := h.mayPost(ctx, i.isOwn), ""\n		if i.held != nil {\n			why = i.held()\n		}\n', '		mayPost, why := true, ""\n		if i.held != nil {\n			why = i.held()\n		}\n		if why == "" {\n			mayPost = h.mayPost(ctx, i.isOwn)\n		}\n')
open(out, "w").write(s[:start] + "\n".join(lines) + s[end:])
