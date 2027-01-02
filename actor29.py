import os,re,sys
R=sys.argv[1]
F={"packages/contracts/src/actor-label.test.ts":1,"packages/contracts/src/actor-label.ts":1,"packages/dispatch/e2e/agent-view-settings.e2e.ts":1,"packages/dispatch/e2e/inbox-cli.e2e.ts":3,"packages/dispatch/web/src/features/activity/EventBody.test.tsx":1,"packages/envoy-client/src/__tests__/actor-text.test.ts":1,"packages/envoy-client/src/__tests__/ask-comparison.test.ts":1,"packages/envoy-client/src/__tests__/dispatch-answer.test.ts":1,"packages/envoy-client/src/__tests__/dispatch-review.test.ts":4,"packages/envoy-client/src/__tests__/fixtures/command-surface.json":1,"packages/envoy-client/src/__tests__/session-answers.test.ts":1}
for p,n in F.items():
    f=os.path.join(R,p); s=open(f).read(); a="acting through session "; assert s.count(a)==n,(p,s.count(a))
    open(f,"w").write(s.replace(a,"acting through agent "))
print(len(F),"files")
