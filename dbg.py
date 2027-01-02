p="tests/claude-native-mail.test.ts"; s=open(p).read()
a="    const asked = [...new Set([first, native])].flatMap(asksOf)\n"
assert s.count(a)==1
s=s.replace(a,a+'    if (asked.filter((ask) => ask.includes(TEAM_TOPIC)).length > 2)\n      console.log(`\\nDBG ${JSON.stringify({ start: native.envoy.library.options.start, changes: native.envoy.library.changes, first: first.envoy.library.changes, open: await first.machine.openChanges() }, (_, v) => (typeof v === "bigint" ? String(v) : v))}`)\n')
open(p,"w").write(s)
