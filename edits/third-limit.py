import glob, sys
r, kit = sys.argv[1:3]
def sub(path, *subs):
    s = open(path).read()
    for a, c in subs:
        assert s.count(a) == 1, (path, s.count(a), a); s = s.replace(a, c)
    open(path, "w").write(s)
d = r + "/packages/envoy/cmd/envoy-follow/follow/"
sub(d + "host_test.go", ('strings.Contains(strings.Join(got[tried:], ""), "e-1") {', '''strings.Contains(strings.Join(got[tried:], ""), `"event_id":"e-1"`) {'''))
sub(d + "newer_test.go", ('''	for at := range min(len(got), len(want)) {
		isRight = isRight && strings.Contains(got[at], want[at])
	}
''', '''	for at := range min(len(got), len(want)) {
		part := want[at]
		if strings.HasPrefix(part, "e-") {
			part = `"event_id":"` + part + `"`
		}
		isRight = isRight && strings.Contains(got[at], part)
	}
'''))
sub(r + "/docs/site/src/content/docs/dispatch/follow-from-a-program.md",
 ('''One case has no `gap`. If Envoy does not take a copy's change of the list, the copy goes on without it after up to about
45 seconds and says so. Until Envoy takes the change, the copy also takes the messages of topics that only the other
version follows. When that version runs again, it can miss them.
''', '''Two cases have no `gap`. In both, a copy gets no answer to its change of the list, goes on without it after up to about a
minute and a half, and says so.

- Envoy has not taken the change: until it does, the copy also takes the messages of topics that only the other version
  follows. When that version runs again, it can miss them.
- Envoy has taken the change, and the copy ends before the answer comes: the next start does not tell the program that
  earlier messages of a new topic may be missing.
'''),
 ("The command goes on by itself once the list is right, and without that after up to about 45 seconds |", "The command goes on by itself once the list is right, and without that after up to about a minute and a half |"))
sub(r + "/packages/envoy/ARCHITECTURE.md",
 ("  A gap that Envoy brings or a message of another topic waits for an answer, for up to about 45 seconds too, and holds up what stands behind it.\n",
  "  A gap that Envoy brings or a message of another topic waits for an answer, for up to about 45 seconds too, and holds up what stands behind it.\n"
  "  Such a wait can begin only after one for the list has ended, so without an answer messages can stand still for up to about a minute and a half.\n"))
[c] = glob.glob(r + "/packages/envoy/.changes/unreleased/INFRA-9590-envoy-follow-gap-for-a-topic-*.yaml")
sub(c, ("After up to about 45 seconds it goes on without the list and says so,", "After up to about a minute and a half it goes on without the list and says so,"))
s = open(kit + "/gap-body.md").read()
a = s.index("**Two limits, which the guide names:**"); b = s.index("\n\n", a)
s = s[:a] + '''**Limits, which the guide names:**

- Envoy does not take a copy's change of the list: that copy goes on without it, and until Envoy takes the change it also takes the messages of topics that only the other version follows. When that version runs again, it can miss them without a `gap`.
- Envoy takes the change, but its answer gets lost, and the copy ends before it comes: the next start does not tell the program that earlier messages of a new topic may be missing.
- While Envoy's read service is away, messages can stop until it is back. None of these is lost.''' + s[b:]
x = "Each such wait for Envoy's read service ends after 30 seconds, which can become about 45 until the command looks again:"
assert s.count(x) == 1
s = s.replace(x, "Each such wait for Envoy's read service ends after 30 seconds, which can become about 45 until the command looks again. Two can follow each other, so up to about a minute and a half. They are")
open(kit + "/gap-body.md", "w").write(s)
