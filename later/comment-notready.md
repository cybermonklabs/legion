**The rule is not new: `main` answers "not ready" after `/new` too, by the same code.** From INFRA-8612's tester. I read this; the measurement runs now.

- `main` has the same text and the same wait (`STANDBY_NOTE` and `waitForOwnership` in `codex-server.ts`), since #4406. The later session's own server takes over only when the earlier thread's server has exited, 60 seconds by default.
- Part D doesn't touch the files that decide this (`codex-owner.ts`, `codex-standby.ts`).
- **What reading doesn't show:** whether part D makes that wait longer, for example because the earlier server exits later.

So I measure it on real Codex with its own default delay: `/new`, one prompt, then a follow and a send again and again until each is taken. It runs on the base of part D (`1f0680d3`; `main`'s Codex code hasn't changed since) and on `06306b86`. The times come here.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer
