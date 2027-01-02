p="tests/claude-native-mail.test.ts"; s=open(p).read()
a="    const asked = [...new Set([first, native])]\n"
assert s.count(a)==1
s=s.replace(a,'    const seen = () => JSON.stringify({ changes: native.envoy.library.changes }, (_, v) => (typeof v === "bigint" ? String(v) : v))\n    if (!stays) console.log(`\\nDBG ${Date.now()} ${seen()} open ${JSON.stringify(await first.machine.openChanges())} listed ${await isListedBy(native, TEAM_TOPIC)} ${await isListedBy(second, TEAM_TOPIC)} told ${await first.machine.shown("This session no longer follows ")} ${await first.machine.shown("This session does not follow ")}`)\n'+a)
b='    await native.envoy.library.save({\n      ...listWritten("b"),\n      takenOff: [{ topic: TEAM_TOPIC, reason }],\n'
assert s.count(b)==1
s=s.replace(b,'    console.log(`\\nDBG before ${Date.now()} ${JSON.stringify(native.envoy.library.changes)} open ${JSON.stringify(await first.machine.openChanges())}`)\n'+b)
open(p,"w").write(s)
