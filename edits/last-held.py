import json, re, sys
r, kit = sys.argv[1:3]
p = r + "/packages/envoy/cmd/envoy-follow/follow/host_test.go"; s = open(p).read()
mark = "func TestHost_AnEndThatEnvoyRefusesEndsTheWaitForTheList("
assert s.count(mark) == 1
open(p, "w").write(s.replace(mark, '''func TestHost_AListForTheFirstHeldMessageAloneDoesNotBeginTheWaitAnew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
		l.gives("a", under(9, "notifications.github.acme.app.push", "e-1"))
		l.gives("b", under(12, "notifications.github.acme.app.push", "e-2"))
		time.Sleep(40 * time.Second)
		synctest.Wait()
		wantsBodies(t, "without the list", l.bodies(), "e-1", "e-2")
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(9, pushes)}, func(error) {})
		l.gives("c", under(12, "notifications.github.acme.app.push", "e-3"))
		time.Sleep(5 * time.Second)
		synctest.Wait()
		wantsBodies(t, "5 seconds after a list that is still too old", l.bodies(), "e-1", "e-2", "e-3")
	})
}

''' + mark))
s = open(kit + "/faults15.py").read(); start = s.index("faults = [\n") + 11; end = s.index("\n]\n", start)
name = lambda l: re.match(r'\s*\("([^"]+)"', l).group(1)
lines = [l for l in s[start:end].split("\n") if not l.strip().startswith("(") or name(l) != "keeps-the-first-message-that-it-holds"]
a = "		h.heldFor = mail\n		if h.heldSince.IsZero() {\n			h.heldSince = now\n"
b = "		if h.heldSince.IsZero() {\n			h.heldFor, h.heldSince = mail, now\n"
lines.append("    (" + ", ".join([json.dumps("keeps-the-first-message-that-it-holds"), 'F + "host.go"', json.dumps(a), json.dumps(b), "F"]) + "),")
open(kit + "/faults16.py", "w").write(s[:start] + "\n".join(lines) + s[end:])
assert open(r + "/packages/envoy/cmd/envoy-follow/follow/host.go").read().count(a) == 1
