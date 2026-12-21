import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { renderInbound } from "../delivery";
import { storedText } from "../delivery-ledger";
import { readInboundCard } from "../inbound-card";

const reader = "01a01111-2222-7333-4444-555555555555";
const sender = "01a0cccc-dddd-7eee-ffff-0123456789ab";

/** The brief a session launcher has its claimer publish to the new agent's role: the
 *  listener's publish, which names no session, and asks for no reply. */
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

/** A person's direct message to the reader from Dispatch, as its delivery frame carries it. */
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

/** The card's line `line`, so a row reads the words where the card holds them. */
function lineOf(text: string, line: number | undefined): string | undefined {
  return line === undefined ? undefined : text.split("\n")[line];
}

describe("readInboundCard", () => {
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

  // `renderInbound` writes a payload that says no more than its summary once, as the summary.
  test("reads a short message from its summary", () => {
    const text = card({ source_session: sender, payload_summary: "Status only." });

    const read = readInboundCard(text);

    expect(read).toMatchObject({ from: sender, words: { text: "Status only." } });
    expect(lineOf(text, read?.words?.line)).toBe("  summary: Status only.");
  });

  // A sender that holds a role gets both reply hints, so its words sit past the twelfth line.
  test("finds the words below the reply hints of a sender that holds a role", () => {
    const text = card({
      source_session: sender,
      sender: { session_id: sender, title: "Reviewer", roles: ["legion-reviewer"] },
      payload: "The review is done: two findings.",
    });

    const read = readInboundCard(text);

    expect(read?.from).toBe(`${sender} (Reviewer)`);
    expect(read?.words?.text).toBe("The review is done: two findings.");
    expect(read?.words?.line).toBeGreaterThan(12);
    expect(lineOf(text, read?.words?.line)).toBe('  message: "The review is done: two findings."');
  });

  // A structured message names no words, and the card hands back the object its sender sent, with
  // the summary the card writes beside it, for a host that reads a notice's fields.
  test("reads no words from a structured message, and hands back its object", () => {
    const read = readInboundCard(
      card({ source_session: sender, payload: JSON.stringify({ step: 3, done: false }) })
    );

    expect(read).toEqual({
      bodyNote: undefined,
      dispatch: false,
      from: sender,
      note: undefined,
      words: undefined,
      structured: { step: 3, done: false },
      summary: "message",
    });
  });

  // A sender that gave no summary reads back as the word the card writes for it, `unknown`, so a
  // host that keys on the summary meets that word, not an empty field.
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

  // An empty `message` is no words: a host that drew it would draw a message with nothing in it.
  test("reads no words from an empty message", () => {
    const text = card({ source_session: sender, payload: "", payload_summary: "Nothing here." });
    expect(text).toContain('  message: ""');

    expect(readInboundCard(text)?.words).toBeUndefined();
  });

  // `renderInbound` warns, beside the words, that a body names a session other than its sender.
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

  // The card's `dispatch` block records who wrote the event and the issue it is on, as the
  // renderer took them off the event at delivery: a session by its id and the title it stamped.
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

  // A direct post is a person's words to the session, as a direct message is, so a host draws its
  // body as the card's words. A comment on an issue keeps the event's own layout, with no words.
  test("reads a direct post's body, and none of an issue comment's", () => {
    const actor = { id: "alice", kind: "user" };
    const id = "33333333-3333-4333-8333-333333333333";
    const commentCard = (owner: { issue_key: string | null; direct_session_id: string | null }) =>
      card({
        source: "dispatch",
        payload: JSON.stringify({
          event: {
            id: 61,
            seq: 2,
            actor,
            issue_key: owner.issue_key,
            artifact_id: null,
            notify: true,
            created_at: "2026-11-22T13:30:51Z",
            payload: {
              id,
              ...owner,
              artifact_id: null,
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

    const direct = readInboundCard(commentCard({ issue_key: null, direct_session_id: reader }));
    expect(direct).toMatchObject({ dispatch: true, words: { text: "Look at the build." } });
    expect(direct?.dispatchOwner).toBeUndefined();

    const onIssue = readInboundCard(commentCard({ issue_key: "ACME-1", direct_session_id: null }));
    expect(onIssue).toMatchObject({ dispatch: true, dispatchOwner: "ACME-1", words: undefined });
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

    expect(read).toEqual({
      bodyNote: undefined,
      dispatch: true,
      dispatchActor: { id: "alice", kind: "user" },
      dispatchOwner: "ACME-1",
      from: "dispatch",
      note: undefined,
      words: undefined,
    });
  });

  // What follows the TOON block is no TOON: the line a card published while the session was away
  // ends with, and a picture's placeholder as Oh My Pi's card shows it.
  test("reads a card that ends in lines of its own", () => {
    const text = `${storedText(card({ source_session: sender, payload_summary: "Hi." }), "2026-11-22T13:00:00Z")}\n[picture: image/png]`;

    expect(readInboundCard(text)?.words?.text).toBe("Hi.");
  });

  test("reads nothing from text that is no card", () => {
    expect(readInboundCard("Unsubscribed from ACME-1 by alice")).toBeUndefined();
    expect(readInboundCard(`notice:\n  ${BRIEF.split("\n")[0]}`)).toBeUndefined();
  });
});
