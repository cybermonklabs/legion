# Judge a test that asserts a time by repeated runs

A test that asserts how long its own work takes can be red once without a change that made it slow.
Before you call it the change's or `main`'s, run its target alone: eight times at the head and eight times at `main`, on the same Job class and CPU count.
Report every value.

If both are fast, run the set of targets beside which it was red once on `main` too, since a run alone hides a slowdown that needs load.

## Prove the repair of a race by forcing each order

Prove the repair of a race by forcing each order, not by running the row many times.
Delay one side, then the other, and run the old and the new text in both orders: the old text fails in one of them, and the new text passes in both.
Print the order that came, since a delay does not always change it: one in a handler of `agent_start` holds no model request back, and one in `before_provider_request` does.
Keep the delay shorter than the turn, where the plugin drops a read that is late, or the row waits for a read that never comes.
What the stand-in has received is not yet what the plugin has noted: a row that rests on the plugin's own state waits for that state.
