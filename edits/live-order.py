import sys
p = sys.argv[1]
s = open(p).read()
a = s.index("func TestFollow_AGapThatIsNotTakenComesAgain(")
b = s.index("func TestFollow_ATopicThatEnvoyPutsOffStopsNothing(")
part = s[a:b]
start = part.index("\tnewer.isKilled(t)\n")
end = part.rindex("}\n")
part = part[:start] + '''\tnewer.stops(t)
	first.awaits(t, "own-1, which stands behind more-1", func() bool { return slices.Contains(first.taken("message"), "e-own-1") })
	if got := e.listOf(t, program); !slices.Equal(got, []string{ownTopic}) {
		t.Errorf("the list is %q once the older copy goes on, want its own", got)
	}

	refused := second.gaps()
	if slices.ContainsFunc(refused, func(p post) bool { return p.EventID != refused[0].EventID }) {
		t.Errorf("a program that refuses gets %v, want one gap again and again", refused)
	}
	newer = e.startsFollowing(t, second, ownTopic, oneMore)
	second.awaits(t, "the gap for more-1, which it refuses too", func() bool {
		return slices.ContainsFunc(second.gaps(), func(p post) bool { return p.EventID != refused[0].EventID })
	})
	newer.isKilled(t)
	if got := e.listOf(t, program); !slices.Contains(got, oneMore) {
		t.Errorf("the list is %q after the hard kill, want the newer one's topic still on it", got)
	}
	second.set(nil, nil)
	e.startsFollowing(t, second, ownTopic, oneMore)
	second.awaits(t, "the gap again, with its topic still on the list", func() bool { return len(second.taken("gap")) > 0 })
	if len(second.of("e-more-1")) != 0 {
		t.Error("a message of the topic comes before the gap that the program has not taken")
	}
	e.comments(t, "BETA", "more-2")
	second.awaits(t, "more-2", func() bool { return slices.Contains(second.taken("message"), "e-more-2") })
''' + part[end:]
s = s[:a] + part + s[b:]
send = '\te.sends(t, "github", "notifications.github.acme.app.push", "push-1", "{}")\n'
b = s.index("func TestFollow_ATopicThatEnvoyPutsOffStopsNothing(")
tail = s[b:]
assert tail.count(send) == 1 and tail.count("\tnewer.stops(t)\n") == 1
tail = tail.replace(send, "").replace("\tnewer.stops(t)\n", "\tnewer.stops(t)\n" + send)
open(p, "w").write(s[:b] + tail)
