# Judge a test that asserts a time by repeated runs

A test that asserts how long its own work takes can be red once without a change that made it slow.
Before you call it the change's or `main`'s, run its target alone: eight times at the head and eight times at `main`, on the same Job class and CPU count.
Report every value.

If both are fast, run the set of targets beside which it was red once on `main` too, since a run alone hides a slowdown that needs load.
