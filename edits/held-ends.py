import json, re, sys
r, kit, fixed = sys.argv[1:4]
d = r + "/packages/envoy/cmd/envoy-follow/follow/"
open(d + "host.go", "w").write(open(fixed).read())
s = open(d + "host_test.go").read(); mark = "func TestHost_AGapThatIsDueComesAlsoWhileTheListKeepsChanging("
assert s.count(mark) == 1
open(d + "host_test.go", "w").write(s.replace(mark, '''func TestHost_TheWholeListEndsTheWaitForTheList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.says(false, true)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.gives("a", under(1, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(20 * time.Second)
		l.host.WholeList(t.Context(), func([]nativeclient.TopicChange, bool, error) {})
		time.Sleep(6 * time.Second)
		synctest.Wait()
		wantsBodies(t, "after the whole list is named", l.bodies(), "e-1")
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes, dropped)}, func(error) {})
		time.Sleep(6 * time.Second)
		l.gives("b", under(7, "notifications.github.acme.app.push", "e-2"))
		time.Sleep(6 * time.Second)
		synctest.Wait()
		wantsBodies(t, "6 seconds into the next wait", l.bodies(), "e-1")
	})
}

func TestHost_ARightListEndsTheWaitForItAlsoWhereNoMessageCame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
		l.gives("a", under(9, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(40 * time.Second)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(9, pushes)}, func(error) {})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(10, pushes, dropped)}, func(error) {})
		l.gives("b", under(10, "notifications.github.acme.app.push", "e-2"))
		time.Sleep(25 * time.Second)
		synctest.Wait()
		wantsBodies(t, "25 seconds into the next wait", l.bodies(), "e-1")
	})
}

''' + mark))
s = open(kit + "/faults14.py").read(); start = s.index("faults = [\n") + 11; end = s.index("\n]\n", start)
name = lambda l: re.match(r'\s*\("([^"]+)"', l).group(1)
drop = {"only-a-new-list-ends-the-wait", "saved-lists-end-no-wait", "a-message-asks-for-no-end-of-the-wait"}
lines = [l for l in s[start:end].split("\n") if not l.strip().startswith("(") or name(l) not in drop]
def add(n, a, b): lines.append("    (" + ", ".join([json.dumps(n), 'F + "host.go"', json.dumps(a), json.dumps(b), "F"]) + "),")
add("saved-lists-end-no-wait", "	h.endsTheWaitWithTheList()\n	h.waitsWithTheGap(didOwe)\n", "	h.waitsWithTheGap(didOwe)\n")
add("a-message-asks-for-no-end-of-the-wait", "	h.endsTheWaitWithTheList()\n	now := h.clock.Now()\n", "	now := h.clock.Now()\n")
open(kit + "/faults15.py", "w").write(s[:start] + "\n".join(lines) + s[end:])
ns = {"F": "cmd/envoy-follow/follow/"}; whole = open(kit + "/faults15.py").read(); a = whole.index("faults = ["); exec(whole[a:whole.index("\n]\n", a) + 3], ns)
print(len(ns["faults"]), [f[0] for f in ns["faults"] if open(r + "/packages/envoy/" + f[1]).read().count(f[2]) != 1])
