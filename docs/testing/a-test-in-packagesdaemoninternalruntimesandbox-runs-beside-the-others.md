# A test in `packages/daemon/internal/runtime/sandbox` runs beside the others

In `packages/daemon/internal/runtime/sandbox` [the rule of the section above](a-test-in-a-daemon-package-that-states-the-rule-runs-beside-the-others.md#a-test-in-a-daemon-package-that-states-the-rule-runs-beside-the-others) holds in the e2e build too.
A sandbox test stays serial when it calls `t.Setenv` (`newSetupRig`), writes `gitHubRefreshInterval`, or needs a step to land inside a window of the wall clock, which the comment names.
A test whose launches must not give up while the tests beside it load the runner builds its rig with `withWaitsToTheirSpan()`, which takes the boot timeout to `testwait.DefaultSpan`, or to what is left of the test binary's deadline less `testwait.Margin()` (30 s, or a quarter of a `-timeout` under 2 minutes) when that is sooner.
A second runtime of the same test (`secondRuntime`) builds its own options, so it needs the same timeout too, as `drift_test.go` gives it; #5651 makes `secondRuntime` take the rig's.
A test that asserts which deadline a wait meets sets a `clocktest.Fake` as the runtime's clock (`g.r.clock = fc`) and moves it one recheck at a time (`step`), and runs beside the others.
A launch that must give up at a deadline is checked on both sides of it: still waiting a recheck before, and ended at it (`givesUpAt`).
A test that watches a span pass with no event, such as a held probe across forty of the Prober's refresh ticks with no Secret read, builds its rig inside a `synctest.Test` bubble (`newBubbleProbeRig`), moves the Prober's injected clock by the same span, and waits with the bubble's own waits (`eventuallyInBubble`, `startWatchedInBubble`), since the bubble's `t` panics at `Deadline`.
A test that needs the Sandbox store behind the API holds the Sandbox informer's events (`withHeldSandboxInformer`, `withHeldSandboxEvents`) and releases them itself, rather than delaying each event on the wall clock.
`probeRow` keeps real-clock budgets for definitive refusals and uses the fake-clock driver (`runsOut`) for unfinished rows.
The runtime reads ages against the rig's current time (`g.now` and `Options.Now`).
Keep that time separate from its wait clock (`g.r.clock`).
