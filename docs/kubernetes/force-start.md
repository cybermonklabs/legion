# Force start

`legion issue force-start <KEY>` requests a new run outside capacity.
The command invokes `dispatch force-start --issue <KEY>`, so it runs on any host whose `dispatch` command reaches Dispatch.
The caller must hold the explicit `force-start` scope.
An operator bearer or worker grant does not replace that scope.
Refused and pending requests exit nonzero.
Keep the printed request id and use the printed Dispatch recovery command when the result is pending.

Only the project's daemon decides whether the run starts.
The project must name its daemon in Dispatch.
The daemon must use `dispatch_token_broker` with its own `legion-daemon:<PROJECT>` session and `legion-status`.
Shared-token mode (`dispatch_token_file`) cannot start or publish a new Force start decision.
Force start bypasses the ceiling and measured signals only.
Pause, workflow membership, dependencies, the applicable design gate, a worker's standing declared wait, tree lifecycle and intake holds still apply.
The operation changes no board rank, numeric classification or merge preference.
A root's architect can start to produce its design.
A member's first phase still waits for its tree's required design gate.
Force start starts any run the ceiling holds: a run that holds no admission slot and no run permit, a queued root, a released child, a member a re-admitted tree brought back and a root handed over from another tree among them.
A run that already holds a slot, or holds its run permit and continues on it, is refused `FORCE_START_ALREADY_STARTED`: it takes its slot back without one.
The first run of a re-admitted root brings back the members its re-admission left, as the ceiling's own promotion of it does.
A daemon without `dispatch_token_broker` answers `FORCE_START_UNAVAILABLE` and records no decision.

A decision committed within the request window remains valid after its deadline.
Retries and restarts return that decision without starting another run.
Publication can continue through a later project pause.
Before rollback, follow [the decision migration's guide](../rollbacks/20261208121431_force_start_decisions.md).
