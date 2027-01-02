import json, re, sys
r, kit, fixed = sys.argv[1:4]
d = r + "/packages/envoy/cmd/envoy-follow/follow/"
open(d + "host.go", "w").write(open(fixed).read())
p = d + "host_test.go"; s = open(p).read()
a = s.index("func TestHost_TheWholeListEndsTheWaitForTheList("); b = s.index("func TestHost_ARightListEndsTheWaitForItAlsoWhereNoMessageCame(")
open(p, "w").write(s[:a] + '''func TestHost_TheWholeListEndsTheWaitForTheListAlsoWhileNoMessageWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.says(false, true)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.gives("a", under(1, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(time.Minute)
		synctest.Wait()
		wantsBodies(t, "without the list", l.bodies(), "e-1")
		l.host.WholeList(t.Context(), func([]nativeclient.TopicChange, bool, error) {})
		time.Sleep(10 * time.Second)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes, dropped)}, func(error) {})
		time.Sleep(10 * time.Second)
		l.gives("b", under(7, "notifications.github.acme.app.push", "e-2"))
		time.Sleep(20 * time.Second)
		synctest.Wait()
		wantsBodies(t, "20 seconds into the next wait", l.bodies(), "e-1")
	})
}

''' + s[b:])
p = d + "newer_test.go"; s = open(p).read()
old = '''				wantsBodies(t, "with a word again", l.bodies(), row.want...)
'''
assert s.count(old) == 1
open(p, "w").write(s.replace(old, old + '''
				l.says(false, false)
				l.gives("three", under(7, dropped, "e-3"))
				time.Sleep(20 * time.Second)
				synctest.Wait()
				wantsBodies(t, "20 seconds after the word has gone again", l.bodies(), row.want...)
				time.Sleep(25 * time.Second)
				synctest.Wait()
				wantsBodies(t, "45 seconds after it", l.bodies(), append(row.want, "e-3")...)
				if l.said(lack) != 2 {
					t.Errorf("the command does not say again what it lacks: %q", l.lines)
				}
'''))
s = open(kit + "/faults15.py").read(); start = s.index("faults = [\n") + 11; end = s.index("\n]\n", start)
name = lambda l: re.match(r'\s*\("([^"]+)"', l).group(1)
drop = {"a-message-asks-for-no-end-of-the-wait", "the-whole-list-ends-no-wait", "only-a-new-list-ends-the-wait"}
lines = [l for l in s[start:end].split("\n") if not l.strip().startswith("(") or name(l) not in drop]
def add(n, a, b): lines.append("    (" + ", ".join([json.dumps(n), 'F + "host.go"', json.dumps(a), json.dumps(b), "F"]) + "),")
add("the-whole-list-ends-no-wait", "		h.endsTheWaitWithTheList()\n	} else {\n", "	} else {\n")
add("only-a-new-list-ends-the-wait", "	h.endsTheWaitWithTheList()\n	h.waitsWithTheGap(didOwe)\n", "	if n.List != nil {\n		h.endsTheWaitWithTheList()\n	}\n	h.waitsWithTheGap(didOwe)\n")
open(kit + "/faults15.py", "w").write(s[:start] + "\n".join(lines) + s[end:])
ns = {"F": "cmd/envoy-follow/follow/"}; whole = open(kit + "/faults15.py").read(); a = whole.index("faults = ["); exec(whole[a:whole.index("\n]\n", a) + 3], ns)
print(len(ns["faults"]), [f[0] for f in ns["faults"] if open(r + "/packages/envoy/" + f[1]).read().count(f[2]) != 1])
