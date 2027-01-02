import sys
p = sys.argv[1] + "/packages/envoy/cmd/envoy-follow/follow/host_test.go"; s = open(p).read()
def sub(a, c):
    global s
    assert s.count(a) == 1, (s.count(a), a); s = s.replace(a, c)
sub('''					wantsBodies(t, "with the answer", l.bodies(), "e-1", "e-2", "e-3", "e-4", "e-5")
''', '''					wantsBodies(t, "with the answer", l.bodies(), "e-1", "e-2", "e-3", "e-4", "e-5")
					passes(0, 12, "e-6")
					passes(35*time.Second, 12)
					wantsBodies(t, "after the next wait", l.bodies(), "e-1", "e-2", "e-3", "e-4", "e-5", "e-6")
					if l.said(withoutIt) != 2 {
						t.Errorf("the command does not say again that it goes on without the list: %q", l.lines)
					}
''')
sub('''		wantsBodies(t, "after 48 seconds", l.bodies(), `"kind":"gap"`, "e-1")
''', '''		wantsBodies(t, "after 48 seconds", l.bodies(), `"kind":"gap"`, "e-1")

		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(30, "notifications.team.other"), SignedInElsewhere: true}, func(error) {})
		synctest.Wait()
		wantsBodies(t, "while the topic is not back after another copy", l.bodies(), `"kind":"gap"`, "e-1")
		_, ids := saysOf(l.changes)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(31, pushes), Answered: ids}, func(error) {})
		time.Sleep(time.Minute)
		synctest.Wait()
		wantsBodies(t, "with the topic back", l.bodies(), `"kind":"gap"`, "e-1", `"kind":"gap"`)
''')
open(p, "w").write(s)
