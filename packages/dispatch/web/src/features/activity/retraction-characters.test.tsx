import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import { READING_MATH_TEXT } from "../../__tests__/reading-math";
import type { DispatchEvent } from "../../api/types";
import { eventDescription } from "../issue/event-description";
import { activityDescription } from "./activity-model";
import { SentenceParts } from "./SentenceParts";

for (const oneLine of [false, true]) {
  test(`check-retraction-reason: activity and event descriptions keep every math character${oneLine ? " in a one-line host" : " in a wrapping host"}`, () => {
    const event: DispatchEvent = {
      actor: { id: "alice", kind: "user" },
      created_at: "2026-10-21T10:00:00Z",
      id: 1,
      issue_key: "CORE-1",
      notify: false,
      payload: {
        check_block_id: "c1",
        check_issue: "CORE-1",
        commit_sha: "abc123",
        issue: "CORE-1",
        reason: READING_MATH_TEXT,
        result_id: "result-1",
      },
      seq: 1,
      type: "result.retracted",
    };
    for (const [parts, expected] of [
      [
        activityDescription(event),
        `retracted the result of check c1 at abc123: ${READING_MATH_TEXT}`,
      ],
      [
        eventDescription(event),
        `Check c1's result at abc123 was retracted: ${READING_MATH_TEXT}`,
      ],
    ] as const) {
      const view = render(<SentenceParts oneLine={oneLine} parts={parts} />);
      try {
        expect(view.container.textContent).toBe(expected);
        expect(view.container.querySelector("[data-math]")).toBeNull();
      } finally {
        view.unmount();
      }
    }
  });
}
