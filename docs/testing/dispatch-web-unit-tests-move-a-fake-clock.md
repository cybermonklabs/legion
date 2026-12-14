# Dispatch web unit tests move a fake clock

On the real clock, `packages/dispatch/web/src/__tests__/setup.ts` holds registered timer periods past the 60-second row guard unless the row overrides them.
A row that needs a timer installs a fake clock before arming it and moves that clock across the period.
The fake clock uses production periods unless the row overrides them.
A period that only compares elapsed time and never arms a timer can use `inertOnRealClock: false` to keep its production threshold on both clocks.

`packages/dispatch/web/src/__tests__/timer-crossings.ts` checks timers when they are armed, not when they fire.
Arming a product timer on the real clock with a delay above 0 and below 60,000 ms fails the row and reports the call site and delay.
Zero-delay timers and timers armed by libraries, including TanStack Query, do not count.
A row that overrides a period but does not need it to elapse can set it to 60,000 ms or more instead.
