import sys
def sub(f,a,b):
    s=open(f).read()
    if s.count(a)!=1: sys.exit(f"{s.count(a)} places in {f}")
    open(f,"w").write(s.replace(a,b))
n=sys.argv[1]
if n=="slow": sub("packages/claude-envoy/src/codex/codex-delivery.ts","    await putInbox(directory, { ...item, content: fitStatusLine(item.content) })\n","    if (item.githubWithheld === true) await new Promise((done) => setTimeout(done, 1_500))\n    await putInbox(directory, { ...item, content: fitStatusLine(item.content) })\n")
elif n=="again": sub("packages/envoy-client/src/inbound-outage.ts","      if (!retryDisplay || current.kind !== kind) return;\n","      if (current.kind !== kind) return;\n")
elif n=="never": sub("packages/claude-envoy/src/codex/codex-delivery.ts","    await putInbox(directory, { ...item, content: fitStatusLine(item.content) })\n","    if (item.githubWithheld !== true) await putInbox(directory, { ...item, content: fitStatusLine(item.content) })\n")
elif n=="twice": sub("packages/claude-envoy/src/codex/codex-delivery.ts","    await putInbox(directory, { ...item, content: fitStatusLine(item.content) })\n","    for (const _ of item.githubWithheld === true ? [1, 2] : [1]) await putInbox(directory, { ...item, content: fitStatusLine(item.content) })\n")
elif n=="each": sub("packages/claude-envoy/src/envoy-channel-server.ts","        display.catch((noticeError: unknown) => {\n          telling.rearm()\n","        telling.rearm()\n        display.catch((noticeError: unknown) => {\n          telling.rearm()\n")
else: sys.exit("no control "+n)
