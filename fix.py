p="packages/pi-envoy/extensions/envoy.test.ts"; s=open(p).read()
a='''          await clock.steps(5_000, 250);
          expect({ stored: stored.get("ses_delivery"), isLastAnswered: last.answered }).toEqual({
            stored: 0,
            isLastAnswered: false,
          });
'''
assert s.count(a)==1
open(p,"w").write(s.replace(a,'''          await clock.steppingUntil(
            "Dispatch to store the resumed session's 0",
            () => stored.get("ses_delivery") === 0,
            30_000,
            250
          );
          expect(last.answered).toBe(false);
'''))
