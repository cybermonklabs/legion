import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { READING_MATH_LINE } from "../../__tests__/reading-math";
import type { DispatchEvent } from "../../api/types";
import { ActivityLine } from "./ActivityLine";
import { activityDescription } from "./activity-model";

for (const [nodeType, quote] of [
  ["native-math", "Compare x^2 first."],
  ["literal-text", READING_MATH_LINE],
] as const) {
  test(`anchor-quote: the activity line shows the ${nodeType} quote as characters`, () => {
    const event: DispatchEvent = {
      actor: { id: "alice", kind: "user" },
      created_at: "2026-11-19T11:30:00Z",
      id: 1,
      issue_key: "CORE-1",
      notify: false,
      payload: {
        ...commentDeliveryFields(),
        anchor: {
          artifact_id: "spec",
          block_id: "p1",
          mark_id: "mark-1",
          orphaned: false,
          quote,
          version: 1,
        },
        artifact_name: "spec.md",
        ask_id: null,
        author: { id: "alice", kind: "user" },
        body: "Please compare.",
        created_at: "2026-11-19T11:30:00Z",
        edited_at: null,
        id: "quote-comment",
        issue_key: "CORE-1",
        reply_to: null,
        resolved: false,
        resolved_at: null,
        resolved_by: null,
        suggestion: null,
        turn: null,
      },
      seq: 1,
      type: "comment.created",
    };
    const description = activityDescription(event);
    const view = render(
      <MemoryRouter>
        <ActivityLine description={description} event={event} issueKey="CORE-1" />
      </MemoryRouter>
    );
    try {
      const sentence = view.container.querySelector("span");
      expect(sentence?.textContent).toBe(`commented on spec.md: “${quote}”`);
      expect(view.container.querySelector("[data-math]")).toBeNull();
    } finally {
      view.unmount();
    }
  });
}
