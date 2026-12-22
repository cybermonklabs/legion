import { describe, expect, test } from "bun:test";

import { renderInbound } from "../delivery";

/** A comment on a pull request as the listener publishes it, with GitHub's own body beside the
 *  capped payload where `body` is given (ENVOY_GITHUB_BODIES on). */
function commentEnvelope(body?: { readonly github_event: string; readonly github_body: string }) {
  return {
    event_id: "github-comment-7",
    source: "github",
    source_event_id: "delivery-7",
    topic: "notifications.github.acme.widgets.pr.7.comment",
    dedupe_key: "github.delivery-7",
    issued_at: Date.parse("2026-12-20T09:00:00Z"),
    payload_summary: "comment on acme/widgets#7 by reviewer: Ship it.",
    payload: JSON.stringify({ author: "reviewer", body: "Ship it.", kind: "comment", number: "7" }),
    trace_id: "trace-7",
    ...body,
  };
}

describe("a GitHub envelope with its body", () => {
  // Until the card is made from the body, a card shows what it showed before bodies: the
  // listener's capped payload and summary, and nothing of github_event or github_body, whose
  // whole text a card must not hand an agent unread. The result's parsed envelope keeps every
  // field it came with, as it keeps any field it does not know, for the host; the card is the
  // rest of the result.
  test("renders the card the same envelope renders without its body", () => {
    const githubBody = JSON.stringify({
      action: "created",
      comment: { body: "Ship it. A body GitHub sent whole, which the card does not show." },
      repository: { full_name: "acme/widgets" },
    });
    const withBody = renderInbound(
      JSON.stringify(commentEnvelope({ github_event: "issue_comment", github_body: githubBody })),
      "ses_reader",
      "notifications.github.acme.widgets.pr.7.comment"
    );
    const without = renderInbound(
      JSON.stringify(commentEnvelope()),
      "ses_reader",
      "notifications.github.acme.widgets.pr.7.comment"
    );
    const { envelope: withBodyEnvelope, ...withBodyCard } = withBody;
    const { envelope: withoutEnvelope, ...withoutCard } = without;
    expect(withBodyCard).toEqual(withoutCard);
    expect(withBodyEnvelope?.github_body).toBe(githubBody);
    expect(withoutEnvelope?.github_body).toBeUndefined();
    expect(withBody.content).not.toContain("github_body");
    expect(withBody.content).not.toContain("which the card does not show");
  });
});
