import { expect, test } from "bun:test";
import { searchMailbox } from "../../test/native/mailbox-order-search";

test.each([
  { seed: 1, count: 3_000, steps: 12 },
  { seed: 10_000, count: 1_500, steps: 24 },
  { seed: 20_000, count: 400, steps: 60 },
])(
  "rules 1 to 5: no copy is lost, given twice or passed unread in $count orders of $steps events",
  (run) => {
    expect([...searchMailbox(run)]).toEqual([]);
  }
);
