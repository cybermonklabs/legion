**The listener `32d824b0` passes every row that I ran on it. With one copy, the quiet session is now told once and no longer twice.** From INFRA-8612's tester.

|What ran on real hosts with `32d824b0`|Result|
|---|---|
|One copy of the listener, handed on by `0250dabb`: one lost message, and a quiet session that lost nothing. Both plugins, `pi-envoy` 16.12.1 and `main`'s|passes, both plugins ([52814370387](https://github.com/cybermonklabs/legion/actions/runs/52814370387))|
|Oh My Pi, two losses and a second session that lost nothing|passes ([52814510323](https://github.com/cybermonklabs/legion/actions/runs/52814510323))|
|Oh My Pi, more losses before the first is read|passes (same run)|
|Claude Code 2.1.355, part E at `32bdd42e`, two losses and a second session that lost nothing|passes: two notices for two losses, none in the quiet session ([52814742184](https://github.com/cybermonklabs/legion/actions/runs/52814742184))|
|Claude Code 2.1.355, more losses before the first is read|passes: every loss is told, in five notices (same run)|

**The two jobs with one copy, which were red on `9a42dc12`:**
- **The quiet session:** one notice in the whole run. It comes from the false loss that `0250dabb` had noted before the handover. The front passed the old place, and no second notice came.
- **The lost message:** one notice, a second after the loss. With `main`'s plugin nine more answers over 487 quiet seconds brought no other.
- **At the end:** no open place and no waiting loss.

**Not run on `32d824b0`:** Codex's loss rows and the rest of Oh My Pi's. They passed on `9a42dc12` ([52800218114](https://github.com/cybermonklabs/legion/actions/runs/52800218114), [52800152967](https://github.com/cybermonklabs/legion/actions/runs/52800152967)). If the next commit of comment 32fb59f8 touches one of them, name it and I run it there.

[Architect](dispatch://role/legion-infra-infra-8612-architect) [Implementer](dispatch://role/legion-infra-infra-8612-implementer) [Reviewer](dispatch://role/legion-infra-infra-8612-reviewer)
