import sys
r, kit = sys.argv[1:3]
def sub(path, *subs):
    s = open(path).read()
    for a, c in subs:
        assert s.count(a) == 1, (path, s.count(a), a); s = s.replace(a, c)
    open(path, "w").write(s)
sub(r + "/docs/site/src/content/docs/dispatch/follow-from-a-program.md",
 ('''After a rollback one case has no `gap`. If Envoy does not take the old copy's change of the list, the old copy goes on
without it after up to about 45 seconds, and says so. A new version that comes back before Envoy takes the change can then
miss messages of its new topic.
''', '''One case has no `gap`. If Envoy does not take a copy's change of the list, the copy goes on without it after up to about
45 seconds and says so. Until Envoy takes the change, the copy also takes the messages of topics that only the other
version follows. When that version runs again, it can miss them.
'''),
 ('''| `the program has not taken …` | The program answers that message with something else than a 2xx status, or does not answer |
''', '''| `the program has not taken …` | The program answers that message with something else than a 2xx status, or does not answer |

While Envoy's read service is away, messages can stop until it is back. None is lost.
'''))
sub(r + "/packages/envoy/ARCHITECTURE.md",
 ("  A newer version that comes back before the read service has taken the older one's change can then miss messages of its own topic without a gap, since it finds what it finds after any restart of its own.\n",
  "  Until the read service has taken the command's change of the list, the command also takes the messages of topics that only another version follows, and that version can miss them without a gap when it runs again, since it finds what it finds after any restart of its own.\n"
  "  While the read service is away, messages can stop all the same, and none is lost: the library holds 16 messages that the program has not answered, and reads what comes beyond them from the read service once it is back.\n"))
sub(kit + "/gap-body.md",
 ("**A program that runs alone never stands still for want of an answer.** Each wait of a message for Envoy's read service ends after 30 seconds,",
  "**The command holds back no message for want of an answer for longer than a short time.** Each such wait for Envoy's read service ends after 30 seconds,"),
 ("and hands on all that comes. Until it has a word", "and hands on all that the library gives it. Until it has a word"),
 ("**Limit:** where Envoy does not take an older copy's change of the list, that copy goes on without it. A newer version that comes back before Envoy takes the change can then miss messages of its new topic without a `gap`. The guide says so.",
  "**Two limits, which the guide names:** where Envoy does not take a copy's change of the list, that copy goes on without it. Until Envoy takes the change, it also takes the messages of topics that only the other version follows, and that version can miss them without a `gap` when it runs again. And while Envoy's read service is away, messages can stop until it is back, as before this change. None of these is lost."))
