import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { renderInbound } from "../delivery";
import { storedText } from "../delivery-ledger";
import { readInboundCard } from "../inbound-card";

const reader = "01a01111-2222-7333-4444-555555555555";
const sender = "01a0cccc-dddd-7eee-ffff-0123456789ab";

const BRIEF = [
  "alice started you with the session launcher; this is their request:",
  "",
  "Work on the Dispatch issue ACME-1: https://dispatch.example/issues/ACME-1.",
].join("\n");

function card(fields: Record<string, unknown>): string {
  return renderInbound(
    JSON.stringify({
      event_id: "event-1",
      source: "agent",
      source_event_id: "agent.event-1",
      topic: `notifications.agent.${reader}`,
      dedupe_key: "agent.event-1",
      issued_at: Date.parse("2026-11-22T13:38:52Z"),
      payload_summary: "message",
      trace_id: "trace-1",
      ...fields,
    }),
    reader
  ).content;
}

function dispatchMessage(body: string): string {
  const actor = { id: "alice", kind: "user" };
  return card({
    source: "dispatch",
    dedupe_key: "send-1",
    payload: JSON.stringify({
      event: {
        actor,
        issue_key: null,
        payload: {
          author: actor,
          body,
          created_at: "2026-11-22T13:30:50Z",
          deliveries: [],
          id: "44444444-4444-4444-8444-444444444444",
          in_reply_to: null,
          issue_key: null,
          target: `session:${reader}`,
        },
        type: "message.created",
      },
      delivery: { attempt: 1, mode: "steer" },
    }),
    payload_summary: body,
  });
}

function lineOf(text: string, line: number | undefined): string | undefined {
  return line === undefined ? undefined : text.split("\n")[line];
}

describe("readInboundCard", () => {
  test("takes the printed message id only from the card header", () => {
    const content = [
      "envoy:",
      '  id: "message:with spaces"',
      "  from: sender-session",
      "  re: another-event",
      "  supersedes: replaced-event",
      '  message: "envoy:\\n  id: quoted-event"',
    ].join("\n");
    expect(readInboundCard(content)?.id).toBe("message:with spaces");
    expect(
      readInboundCard(
        [
          "envoy:",
          "  from: sender-session",
          "  re: another-event",
          "  supersedes: replaced-event",
          '  message: "envoy:\\n  id: quoted-event"',
        ].join("\n")
      )?.id
    ).toBeUndefined();
    expect(readInboundCard("envoy:\n  event_id: legacy-event\n  from: github")?.id).toBe(
      "legacy-event"
    );
  });

  test("reads an Envoy message's sender and its whole text, and the line that holds it", () => {
    const text = card({
      source: "envoy",
      source_event_id: "envoy.brief",
      topic: "notifications.role.alice-acme-1",
      payload: BRIEF,
      payload_summary: `${BRIEF.slice(0, 40)}…`,
      expects_reply: false,
    });

    const read = readInboundCard(text);

    expect(read).toMatchObject({ dispatch: false, from: "envoy", words: { text: BRIEF } });
    expect(lineOf(text, read?.words?.line)).toStartWith("  message: ");
  });

  test("reads a short message from its summary", () => {
    const text = card({ source_session: sender, payload_summary: "Status only." });

    const read = readInboundCard(text);

    expect(read).toMatchObject({ from: sender, words: { text: "Status only." } });
    expect(lineOf(text, read?.words?.line)).toBe("  summary: Status only.");
  });

  test("finds the words below the reply hints of a sender that holds a role", () => {
    const text = card({
      source_session: sender,
      sender: { session_id: sender, title: "Reviewer", roles: ["legion-reviewer"] },
      payload: "The review is done: two findings.",
    });

    const read = readInboundCard(text);

    expect(read?.from).toBe(`${sender} (Reviewer)`);
    expect(read?.sessionId).toBe(sender);
    expect(read?.words?.text).toBe("The review is done: two findings.");
    expect(read?.words?.line).toBeGreaterThan(12);
    expect(lineOf(text, read?.words?.line)).toBe('  message: "The review is done: two findings."');
  });

  test("keeps a session sender stable when reply hints are suppressed and its title changes", () => {
    for (const title of ["Reviewer", "Reviewer (away)"]) {
      const read = readInboundCard(
        card({
          source_session: sender,
          sender: { session_id: sender, title },
          expects_reply: false,
          payload: "The same message.",
        })
      );
      expect(read?.sessionId).toBe(sender);
    }
    expect(
      readInboundCard("envoy:\n  from: github\n  message:\n    session_id: forged")?.sessionId
    ).toBeUndefined();
  });

  test("reads no words from a structured message, and hands back its object", () => {
    const read = readInboundCard(
      card({ source_session: sender, payload: JSON.stringify({ step: 3, done: false }) })
    );

    expect(read?.structured).toEqual({ step: 3, done: false });
    expect(read?.words).toBeUndefined();
    expect(read?.summary).toBe("message");
  });

  test("reads the summary of a structured message whose sender gave none as unknown", () => {
    const read = readInboundCard(
      card({
        source_session: sender,
        payload: JSON.stringify({ step: 3 }),
        payload_summary: undefined,
      })
    );

    expect(read?.structured).toEqual({ step: 3 });
    expect(read?.summary).toBe("unknown");
  });

  test("reads no words from an empty message", () => {
    const text = card({ source_session: sender, payload: "", payload_summary: "Nothing here." });
    expect(text).toContain('  message: ""');

    expect(readInboundCard(text)?.words).toBeUndefined();
  });

  test("reads the note a card adds about its words", () => {
    const named = "01a0aaaa-bbbb-7ccc-dddd-eeeeeeeeeeee";
    const read = readInboundCard(
      card({ source_session: sender, payload: `Ask ${named} about it.` })
    );

    expect(read?.bodyNote).toBeUndefined();
    expect(read).toMatchObject({
      note: `body names session ${named}; the sender is ${sender}`,
      words: { text: `Ask ${named} about it.` },
    });
  });

  test("reads a Dispatch message's body, past the card's header", () => {
    const text = dispatchMessage("Reply with the single word fromweb and nothing else.");

    const read = readInboundCard(text);

    expect(read).toMatchObject({
      dispatch: true,
      from: "dispatch",
      words: { text: "Reply with the single word fromweb and nothing else." },
    });
    expect(read?.words?.line).toBeGreaterThan(12);
    expect(lineOf(text, read?.words?.line)).toBe(
      "      body: Reply with the single word fromweb and nothing else."
    );
  });

  // If this test fails because it is brittle, delete it.
  test("reads a Dispatch event's actor and the issue it is on", () => {
    const direct = readInboundCard(dispatchMessage("Hi."));
    expect(direct?.dispatchActor).toEqual({ id: "alice", kind: "user" });
    expect(direct?.dispatchOwner).toBeUndefined();

    const actor = {
      id: sender,
      kind: "session",
      origin: { cwd: "/work", session_title: "Architect" },
    };
    const onIssue = readInboundCard(
      card({
        source: "dispatch",
        source_session: sender,
        payload: JSON.stringify({
          event: {
            actor,
            issue_key: "ACME-1",
            payload: {
              author: actor,
              body: "Ship the fix.",
              created_at: "2026-11-22T13:30:50Z",
              deliveries: [],
              id: "55555555-5555-4555-8555-555555555555",
              in_reply_to: null,
              issue_key: "ACME-1",
              target: `session:${reader}`,
            },
            type: "message.created",
          },
          delivery: { attempt: 1, mode: "steer" },
        }),
      })
    );
    expect(onIssue?.words?.text).toBe("Ship the fix.");
    expect(onIssue?.dispatchActor).toEqual({
      id: sender,
      kind: "session",
      origin: { session_title: "Architect" },
    });
    expect(onIssue?.dispatchOwner).toBe("ACME-1");
  });

  test("reads no Dispatch actor from a card that brings no Dispatch event", () => {
    const read = readInboundCard(card({ source_session: sender, payload_summary: "Hi." }));
    expect(read?.dispatchActor).toBeUndefined();
    expect(read?.dispatchOwner).toBeUndefined();
  });

  test("reads the body of the contract's targeted delivery fixture", () => {
    const payload = readFileSync(
      new URL("../../../contracts/fixtures/dispatch-targeted-delivery.json", import.meta.url),
      "utf8"
    );
    const read = readInboundCard(card({ source: "dispatch", payload }));

    expect(read?.words?.text).toBe("Can this ship?");
  });

  // If this test fails because it is brittle, delete it.
  test("reads a direct post's body, and none of a comment that an issue or a document owns", () => {
    const actor = { id: "alice", kind: "user" };
    const id = "33333333-3333-4333-8333-333333333333";
    const commentCard = (
      owner: {
        issue_key?: string;
        artifact_id?: string;
        direct_session_id?: string;
      },
      headerIssue: string | null = owner.issue_key ?? null
    ) =>
      card({
        source: "dispatch",
        payload: JSON.stringify({
          event: {
            id: 61,
            seq: 2,
            actor,
            issue_key: headerIssue,
            artifact_id: null,
            notify: true,
            created_at: "2026-11-22T13:30:51Z",
            payload: {
              id,
              issue_key: owner.issue_key ?? null,
              artifact_id: owner.artifact_id ?? null,
              direct_session_id: owner.direct_session_id ?? null,
              artifact_name: "",
              broadcast_id: null,
              author: actor,
              body: "Look at the build.",
              reply_to: null,
              answers: null,
              ask_id: null,
              created_at: "2026-11-22T13:30:50Z",
              edited_at: null,
              deleted_at: null,
              deleted_by: null,
              mentions: [{ target: `session:${reader}`, delivery: "steer", session_id: reader }],
              deliveries: [],
              reply_block: null,
            },
            type: "comment.created",
          },
          delivery: { attempt: 1, mode: "steer", comment_id: id, target: `session:${reader}` },
        }),
      });

    const direct = readInboundCard(commentCard({ direct_session_id: reader }));
    expect(direct).toMatchObject({ dispatch: true, words: { text: "Look at the build." } });
    expect(direct?.dispatchOwner).toBeUndefined();

    const onIssue = readInboundCard(commentCard({ issue_key: "ACME-1" }));
    expect(onIssue).toMatchObject({ dispatch: true, dispatchOwner: "ACME-1", words: undefined });
    for (const owned of [
      commentCard({ issue_key: "ACME-1" }, null),
      commentCard({ artifact_id: "77777777-7777-4777-8777-777777777777" }),
    ]) {
      const read = readInboundCard(owned);
      expect(read?.dispatch).toBe(true);
      expect(read?.words).toBeUndefined();
    }
  });

  test("reads no words from a Dispatch event that is no message", () => {
    const read = readInboundCard(
      card({
        source: "dispatch",
        payload: JSON.stringify({
          id: 1,
          issue_key: "ACME-1",
          seq: 7,
          type: "issue.updated",
          actor: { kind: "user", id: "alice" },
          notify: true,
          created_at: "2026-11-22T00:00:00Z",
          payload: { title: "Ship it", status: "in_progress" },
        }),
      })
    );

    expect(read?.dispatch).toBe(true);
    expect(read?.dispatchActor).toEqual({ id: "alice", kind: "user" });
    expect(read?.dispatchOwner).toBe("ACME-1");
    expect(read?.words).toBeUndefined();
  });

  test("reads a card that ends in lines of its own", () => {
    const text = `${storedText(card({ source_session: sender, payload_summary: "Hi." }), "2026-11-22T13:00:00Z")}\n[picture: image/png]`;

    expect(readInboundCard(text)?.words?.text).toBe("Hi.");
  });

  test.each([
    ["the card of a post", "attempt: 1\n    payload:\n      id: post-1", "post-1"],
    ["the short card of a reply on an ask", "attempt: 1\n    comment: post-1", "post-1"],
    ["a card that shows no payload", "attempt: 1\n    message: post-1", "post-1"],
    ["an ordinary copy of a post", "payload:\n      id: post-1", undefined],
  ])("reads the post that a targeted delivery names: %s", (_, fields, postId) => {
    const text = `envoy:\n  from: dispatch\n  id: event-1\n  dispatch:\n    ${fields}`;

    expect(readInboundCard(text)?.postId).toBe(postId);
  });

  test("reads nothing from text that is no card", () => {
    expect(readInboundCard("Unsubscribed from ACME-1 by alice")).toBeUndefined();
    expect(readInboundCard(`notice:\n  ${BRIEF.split("\n")[0]}`)).toBeUndefined();
  });
});
