import { expect, test } from "bun:test";
import { searchMailbox } from "../../test/native/mailbox-order-search";

test.each([
  { seed: 1, count: 250, steps: 12 },
  { seed: 100_000, count: 120, steps: 24 },
  { seed: 200_000, count: 40, steps: 60 },
])(
  "rules 1 to 5 and 9: mail, reads, receipts and gaps keep every statement in $count orders of $steps events",
  (run) => {
    expect([...searchMailbox(run)]).toEqual([]);
  }
);
