import { describe, expect, test } from "bun:test";

import { renderInbound } from "../delivery";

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
    expect(withBodyEnvelope?.["github_body"]).toBe(githubBody);
    expect(withoutEnvelope?.["github_body"]).toBeUndefined();
    expect(withBody.content).not.toContain("github_body");
    expect(withBody.content).not.toContain("which the card does not show");
  });
});

function pullRequestEnvelope(payload: Readonly<Record<string, string>>) {
  return {
    event_id: "github-pr-7",
    source: "github",
    source_event_id: "delivery-8",
    topic: "notifications.github.acme.widgets.pr.7",
    dedupe_key: "github.delivery-8",
    issued_at: Date.parse("2026-12-20T09:00:00Z"),
    payload_summary: "PR acme/widgets#7 reopened by author: A change",
    payload: JSON.stringify(payload),
    trace_id: "trace-8",
  };
}

describe("a GitHub pull request envelope with the attribution inputs of its cut body", () => {
  test("renders the card the same envelope renders without them, and hands the envelope on whole", () => {
    const cut = {
      kind: "pr",
      action: "reopened",
      number: "7",
      body: "The first part of a long body.",
      body_truncated: "true",
    };
    const inputs = JSON.stringify({
      version: 1,
      keys: ["ACME-9"],
      cites: [],
      trailers: ["Dispatch: ACME-9, a line past the cut"],
    });
    const withInputs = renderInbound(
      JSON.stringify(pullRequestEnvelope({ ...cut, body_inputs: inputs })),
      "ses_reader",
      "notifications.github.acme.widgets.pr.7"
    );
    const without = renderInbound(
      JSON.stringify(pullRequestEnvelope(cut)),
      "ses_reader",
      "notifications.github.acme.widgets.pr.7"
    );
    expect(without.content).toContain("The first part of a long body.");
    expect(withInputs.content).toBe(without.content);
    expect(withInputs.content).not.toContain("body_inputs");
    expect(withInputs.content).not.toContain("a line past the cut");
    expect(JSON.parse(withInputs.envelope?.payload ?? "{}").body_inputs).toBe(inputs);
  });
});

describe("a session id only the cut body's attribution inputs name", () => {
  test("renders no note about a foreign session, since the card shows no inputs", () => {
    const session = "01a01111-2222-7333-4444-555555555555";
    const rendered = renderInbound(
      JSON.stringify(
        pullRequestEnvelope({
          kind: "pr",
          action: "reopened",
          number: "7",
          body: "The first part of a long body.",
          body_truncated: "true",
          body_inputs: JSON.stringify({
            version: 1,
            keys: ["ACME-9"],
            cites: [],
            trailers: [`Dispatch: ACME-9 for session ${session}`],
          }),
        })
      ),
      "ses_reader",
      "notifications.github.acme.widgets.pr.7"
    );
    expect(rendered.content).toContain("The first part of a long body.");
    expect(rendered.content).not.toContain("body names session");
    expect(rendered.content).not.toContain(session);
  });
});
