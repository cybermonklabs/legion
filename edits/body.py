import sys
k = sys.argv[1]
def sub(path, *subs):
    s = open(path).read()
    for a, c in subs:
        assert s.count(a) == 1, (path, s.count(a), a)
        s = s.replace(a, c)
    open(path, "w").write(s)
sub(k + "/gap-body.md",
 ("After 15 seconds of such a wait the command says `no message is handed on:` with the reason, and it goes on by itself as soon as the list is right.",
  "After 15 seconds of such a wait the command says `no message is handed on:` with the reason, and it goes on by itself as soon as the list is right."),
 ("- **Without a word on a newer copy the command goes on.** A read service before release 104.0.0 never says whether a newer copy runs. After 30 seconds the command says so and hands on all that comes, also beside a topic of another copy, so a program that runs alone never stands still for good. Until a word comes it changes no topic, as before this change.",
  "- **A program that runs alone never stands still for want of an answer.** Each wait of a message for Envoy's read service ends after 30 seconds, which can become about 45 until the command looks again: the wait for the list, for a word on a newer copy, and for a `gap` that is due. The command then says that messages can be missing without a `gap`, and hands on all that comes. Until it has a word on newer copies it changes no topic, as before this change. A read service before release 104.0.0 never gives that word."),
 ("**Cost:** a program gets one `gap` more,", "**Limit:** where Envoy does not take an older copy's change of the list, that copy goes on without it. A newer version that comes back before Envoy takes the change can then miss messages of its new topic without a `gap`. The guide says so.\n\n**Cost:** a program gets one `gap` more,"))
sub(k + "/fill-gap-body.py",
 ('''

After `{cases_ran[:12]}` the command changed in one way: without a word on a newer copy it now hands on messages beside another copy's topic too. The faults on those lines are among the ones above."""''', '"""'))
