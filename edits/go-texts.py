import sys
r = sys.argv[1] + "/packages/envoy/cmd/envoy-follow/follow/"
def sub(path, *subs):
    s = open(path).read()
    for a, c in subs:
        assert s.count(a) == 1, (path, s.count(a), a); s = s.replace(a, c)
    open(path, "w").write(s)
sub(r + "follow.go", ('''// No message waits for Envoy without an end, since a program that stands still is worse than a gap that is not told. One
// that has waited for its list for 30 seconds goes on, and what comes behind it waits no more until the list is right. The
''', '''// The command holds no message back without an end, since a program that stands still is worse than a gap that is not
// told. One that has waited for its list for 30 seconds goes on, and what comes behind it waits no more until the list is
// right. What the library does not hand to the command, as where Envoy's read service is away, still waits. The
'''))
sub(r + "host_test.go", ("func TestHost_TheWholeListEndsTheWaitForTheListAlsoWhileNoMessageWaits(", '''func TestHost_TheWholeListEndsTheWaitForTheList(t *testing.T) {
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

func TestHost_TheWholeListEndsTheWaitForTheListAlsoWhileNoMessageWaits('''))
