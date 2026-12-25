"""Splice the tester's rows into a copy of 9fa77274's registration-retry.test.ts.

The copy alone is patched so a session object may start the host itself (started: false) and answer
claims by a function (answerClaims), as the 6c2c29d1 helpers did.
Usage: splice-rows-9fa7.py <head test file> <rows file> <output>
"""

import sys

src, rows, out = open(sys.argv[1]).read(), open(sys.argv[2]).read(), sys.argv[3]


def rep(old: str, new: str) -> None:
    global src
    assert src.count(old) == 1, old[:60]
    src = src.replace(old, new)


rep(
    "  let heldClaim: { arrived: boolean; readonly released: PromiseWithResolvers<void> } | undefined;\n",
    "  let heldClaim: { arrived: boolean; readonly released: PromiseWithResolvers<void> } | undefined;\n"
    "  let claimAnswer: ((session: string, role: string) => Response) | undefined;\n",
)
rep(
    "            if (options.claims === undefined) return claimGranted(session, role);\n",
    "            if (claimAnswer !== undefined) return claimAnswer(session, role);\n"
    "            if (options.claims === undefined) return claimGranted(session, role);\n",
)
rep(
    "      async (host) => {\n        await host.start();\n        const tool = (name: string, parameters: Record<string, unknown>) => {",
    "      async (host) => {\n        if ((options as { started?: boolean }).started !== false) await host.start();\n"
    "        const tool = (name: string, parameters: Record<string, unknown>) => {",
)
rep(
    "          holdClaim: () => {\n            const held = { arrived: false, released: Promise.withResolvers<void>() };\n            heldClaim = held;",
    "          answerClaims: (answer: (session: string, role: string) => Response) => {\n            claimAnswer = answer;\n          },\n"
    "          holdClaim: () => {\n            const held = { arrived: false, released: Promise.withResolvers<void>() };\n            heldClaim = held;",
)
end = "\n  });\n});\n"
assert src.endswith(end), "the file no longer ends with its describe's close"
open(out, "w").write(src[: -len(end)] + "\n" + rows + end)
