import sys
r = sys.argv[1]
def sub(path, *subs):
    s = open(path).read()
    for a, c in subs:
        assert s.count(a) == 1, (path, s.count(a), a)
        s = s.replace(a, c)
    open(path, "w").write(s)
sub(r + "/docs/site/src/content/docs/dispatch/follow-from-a-program.md",
 ('''and the old one goes on. The copy that goes on with the topic gets a `gap` after them.
''', '''and the old one goes on. The copy that goes on with the topic gets a `gap` after them.

One case has no `gap`. If Envoy does not take the old copy's change of the list, the old copy goes on without it after up to
about 45 seconds, and says so. A new version that comes back before Envoy takes the change can then miss messages of its
new topic.
'''),
 ("Envoy cannot be reached, or its read service is older than the command. Messages can be missing without a `gap` until it does. Ask whoever runs your deployment |",
  "Envoy cannot be reached, or its read service is older than the command or cannot read which copies run. Until it says so, messages can be missing without a `gap`, and a program at its first start gets none. Ask whoever runs your deployment |"))
sub(r + "/packages/envoy/ARCHITECTURE.md",
 ("Then the command says so and hands on all that comes until the next list: a program that stands still is worse than a gap that is not told.\n",
  "Then the command says so and hands on all that comes until the list is right: a program that stands still is worse than a gap that is not told.\n"
  "  A newer version that comes back before the read service has taken the older one's change can then miss messages of its own topic without a gap, since it finds what it finds after any restart of its own.\n"),
 ("  Of two copies of one program only the one that started last works, as the read service's answers to their heartbeats say.\n",
  "\n- Of two copies of one program that run `envoy-follow` only the one that started last works, as the read service's answers to their heartbeats say.\n"),
 ("  Where the read service gives no word on a newer copy for that long, as a release before 104.0.0 never does, the command says so too and hands on all that comes.\n",
  "  Where the read service gives no word on a newer copy for that long, as a release before 104.0.0 never does and a later one where it cannot read the records of the copies, the command says so too and hands on all that comes.\n"))
sub(r + "/packages/envoy/cmd/envoy-follow/follow/follow.go",
 ('''// that has waited for its list for 30 seconds goes on, and what comes behind it waits no more until the next list. The
// time in which a newer copy runs does not count, or the older one would go on before the newer one's topic is off the
// list. A read service''', '''// that has waited for its list for 30 seconds goes on, and what comes behind it waits no more until the list is right. The
// time in which a newer copy runs does not count, or the older one would go on before the newer one's topic is off the
// list. A read service'''))
