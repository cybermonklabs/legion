import json, re, sys
r, kit = sys.argv[1:3]
d = r + "/packages/envoy/cmd/envoy-follow/follow/"
def sub(path, *subs):
    s = open(path).read()
    for a, c in subs:
        assert s.count(a) == 1, (path, s.count(a), a); s = s.replace(a, c)
    open(path, "w").write(s)
sub(d + "host.go",
 ("	heldSince time.Time\n", "	heldSince time.Time\n	heldFor   native.SessionMailCopy\n"),
 ('''	if why = h.list.lacksFor(mail); why == "" {
		h.heldSince = time.Time{}
	} else if h.heldSince.IsZero() {
		h.heldSince = now
	}
''', '''	if why = h.list.lacksFor(mail); why != "" {
		h.heldFor = mail
		if h.heldSince.IsZero() {
			h.heldSince = now
		}
	}
'''),
 ('	if n.List != nil && h.list.lacksFor(native.SessionMailCopy{}) == "" {\n', '	if h.list.lacksFor(h.heldFor) == "" {\n'))
sub(d + "host_test.go", ('func TestHost_AGapThatIsDueComesAlsoWhileTheListKeepsChanging(', '''func TestHost_AnOlderListDoesNotBeginTheWaitForTheListAnew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.gives("own", under(9, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(25 * time.Second)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
		time.Sleep(15 * time.Second)
		synctest.Wait()
		wantsBodies(t, "after 40 seconds", l.bodies(), "e-1")
	})
}

func TestHost_AMessageUnderAnOlderListDoesNotBeginTheWaitForTheListAnew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
		l.gives("a", under(9, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(40 * time.Second)
		l.gives("b", under(7, "notifications.github.acme.app.push", "e-2"))
		l.gives("c", under(9, "notifications.github.acme.app.push", "e-3"))
		time.Sleep(5 * time.Second)
		synctest.Wait()
		wantsBodies(t, "after 45 seconds", l.bodies(), "e-1", "e-2", "e-3")
	})
}

func TestHost_AnEndThatEnvoyRefusesEndsTheWaitForTheList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes, dropped)}, func(error) {})
		l.gives("a", under(7, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(20 * time.Second)
		l.host.Save(t.Context(), nativeclient.SessionNews{Answered: wantsChanges(t, "before the answer", l.changes, "end "+dropped)}, func(error) {})
		synctest.Wait()
		wantsBodies(t, "once Envoy keeps the topic", l.bodies(), "e-1")
		l.gives("b", under(9, "notifications.github.acme.app.push", "e-2"))
		time.Sleep(25 * time.Second)
		synctest.Wait()
		wantsBodies(t, "25 seconds into the next wait", l.bodies(), "e-1")
	})
}

func TestHost_AGapThatIsDueComesAlsoWhileTheListKeepsChanging('''))
s = open(kit + "/faults13.py").read(); start = s.index("faults = [\n") + 11; end = s.index("\n]\n", start)
name = lambda l: re.match(r'\s*\("([^"]+)"', l).group(1)
new = {"a-right-list-ends-no-wait", "a-wrong-list-begins-the-wait-anew"}
lines = [l for l in s[start:end].split("\n") if not l.strip().startswith("(") or name(l) not in new]
def add(n, a, b): lines.append("    (" + ", ".join([json.dumps(n), 'F + "host.go"', json.dumps(a), json.dumps(b), "F"]) + "),")
case = '	if h.list.lacksFor(h.heldFor) == "" {\n'
add("a-right-list-ends-no-wait", case, '	if false {\n')
add("a-wrong-list-begins-the-wait-anew", case, '	if true {\n')
add("any-known-list-ends-the-wait", case, '	if h.list.lacksFor(native.SessionMailCopy{}) == "" {\n')
add("only-a-new-list-ends-the-wait", case, '	if n.List != nil && h.list.lacksFor(h.heldFor) == "" {\n')
add("forgets-which-message-it-holds", "		h.heldFor = mail\n", "")
add("holds-each-time-from-now", "		if h.heldSince.IsZero() {\n", "		if true {\n")
add("a-message-of-an-older-list-ends-the-wait", '	switch {\n	case why == "":\n	case min(', '	switch {\n	case why == "":\n		h.heldSince = time.Time{}\n	case min(')
open(kit + "/faults14.py", "w").write(s[:start] + "\n".join(lines) + s[end:])
