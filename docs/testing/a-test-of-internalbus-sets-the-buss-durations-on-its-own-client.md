# A test of `internal/bus` sets the bus's durations on its own client

A test of `packages/envoy/internal/bus` waits out no duration of the bus.

A timer of the bus's own code runs on a clock that the test gives its client (`clock.Clock`, which `clocktest` fakes), and the test moves that clock after the code has armed the timer.
The clock options are `WithClock`, `WithDialClock`, `WithStartClock`, `WithKeepClock`, `WithPullClock`, `WithStreamSubjectsRefreshClock`, `WithWindowClock`, `WithPublishAcknowledgementClock` and `WithReconnectErrClock`.

No clock reaches a timer that nats.go runs itself.
The test sets such a timer short on its own client, and only where no verdict reads how long the timer took: `WithReconnectWait` for the 1 s `ReconnectWait`, `WithRequestWait` for the 10 s request wait, and `WithSilentCutPingInterval` for the pings of `WithSilentCutDetection`.
A test that needs nats.go to redial soon gives `WithReconnectWait` the package's one short wait, `shortReconnectWait` (`bus.ShortReconnectWait` in package `bus_test`), and waits for the reconnect it needs.
A client whose requests, start and stored writes the test needs answered takes its waits through `answered` (`bus.Answered`), which ends each of them at the test's give-up and not at a fixed time.
A test on the real clock sets `WithCorePublishWait(UntilGiveUp(t))` when it needs a core publish answered.
This keeps that publish's bound at the test's give-up instead of `publishBound`'s 5 s.
No deployment sets this option.

An option that sets a duration of the bus's own code, such as `WithKeepInterval` or `WithStreamSubjectsRefresh`, is not a way to shorten a wait: the test moves the timer's clock.

Each of these goes through the options of one client, never through a variable of the package.
So no duration keeps a test from running beside the others, and each test calls `t.Parallel()` first or says why not, as "[A test in a package whose tests run beside each other](a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other)" asks and `TestEveryTestCallsParallelOrSaysWhyNot` checks.
A `natslive` file of the package follows the same rule.
