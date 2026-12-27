import { expect, test } from "bun:test";

import { DELETED_POST_DELIVERY_ERROR, failedSendText } from "./dispatch-api-constants";

const first_tried_at = "2026-12-27T10:02:41.123456Z";
const stopped_at = "2026-12-28T10:02:59Z";

for (const { name, reason, attempt, words } of [
  {
    name: "a send that was tried says when it was first tried and when it stopped",
    reason: "no live session s1",
    attempt: { first_tried_at, stopped_at },
    words:
      "no live session s1. First tried at 10:02 UTC on 27 December, stopped at 10:02 UTC on 28 December.",
  },
  {
    name: "a send that was never tried says so",
    reason: "not sent",
    attempt: { stopped_at },
    words: "not sent. Dispatch never tried it, and stopped at 10:02 UTC on 28 December.",
  },
  {
    name: "a reason that ends its own sentence gets no second full stop",
    reason: "The listener did not answer.",
    attempt: { stopped_at },
    words:
      "The listener did not answer. Dispatch never tried it, and stopped at 10:02 UTC on 28 December.",
  },
  {
    name: "a time with an offset reads in UTC",
    reason: "not sent",
    attempt: { stopped_at: "2027-01-01T01:30:00+02:00" },
    words: "not sent. Dispatch never tried it, and stopped at 23:30 UTC on 31 December.",
  },
  {
    name: "an attempt with no stop reads as its reason alone",
    reason: "not sent",
    attempt: {},
    words: "not sent",
  },
  {
    name: "an attempt that the post's delete ended reads as its reason alone",
    reason: DELETED_POST_DELIVERY_ERROR,
    attempt: { first_tried_at, stopped_at },
    words: DELETED_POST_DELIVERY_ERROR,
  },
]) {
  test(name, () => {
    expect(failedSendText(reason, attempt)).toBe(words);
  });
}
