import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { renderInbound } from "../delivery";
import { STORED_WHILE_AWAY_SUFFIX, storedText } from "../delivery-ledger";
import { HUMAN_EDIT_DIFF_CUT_NOTE } from "../human-edit";
import { isInboundCardStart, isWholeInboundCard, readInboundCard } from "../inbound-card";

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

/** The card `renderInbound` writes for a person's edit of a document with the diff `diff`, which
 *  Dispatch cut where `cut` holds. */
function editCard(diff: string, cut: boolean): string {
  return card({
    source: "dispatch",
    payload: JSON.stringify({
      id: 1,
      issue_key: "ACME-1",
      seq: 7,
      type: "artifact.human_edited",
      actor: { kind: "user", id: "alice" },
      notify: true,
      created_at: "2026-11-22T00:00:00Z",
      payload: {
        artifact_id: "artifact-1",
        name: "spec.md",
        from_version: 4,
        to_version: 7,
        editors: ["alice"],
        diff,
        diff_truncated: cut,
      },
    }),
  });
}

const DIFF =
  "--- previous\n+++ current\n@@ -1 +1 @@\n-The export runs at 02:00.\n+It runs at 04:00.\n";
const STORED_AT = "2026-11-22T13:00:00Z";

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

  test("reads the body of the contract's targeted delivery fixture", () => {
    const payload = readFileSync(
      new URL("../../../contracts/fixtures/dispatch-targeted-delivery.json", import.meta.url),
      "utf8"
    );
    const read = readInboundCard(card({ source: "dispatch", payload }));

    expect(read?.words?.text).toBe("Can this ship?");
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

describe("isWholeInboundCard", () => {
  const hi = card({ source_session: sender, payload_summary: "Hi." });

  test("reads a card's TOON block alone as a whole card", () => {
    expect(isWholeInboundCard(hi)).toBe(true);
    expect(isWholeInboundCard(dispatchMessage("Can this ship?"))).toBe(true);
  });

  // `renderInbound` writes one trailer after a card's TOON block: the diff of a person's edit, as
  // `humanEditDiffBlock` fences it, cuts a diff past 4,096 bytes, and notes where it was cut.
  const trailers = [
    ["a person's edit's diff", editCard(DIFF, false), `${DIFF}\`\`\``],
    [
      "a diff that holds backticks, in a longer fence",
      editCard(`${DIFF}+\`\`\`ts\n`, false),
      "+```ts\n````",
    ],
    [
      "a diff Dispatch cut, and the cut note",
      editCard(DIFF, true),
      `${DIFF}\`\`\`\n${HUMAN_EDIT_DIFF_CUT_NOTE}`,
    ],
    [
      "a diff over 4,096 bytes, and the cut note",
      editCard(`${DIFF}${"+A line the person added.\n".repeat(300)}`, false),
      `+A line the person added.\n\`\`\`\n${HUMAN_EDIT_DIFF_CUT_NOTE}`,
    ],
    ["the cut note alone", editCard("", true), `\n\n${HUMAN_EDIT_DIFF_CUT_NOTE}`],
  ] as const;
  test.each(trailers)("reads a card that ends with %s as a whole card", (_label, text, ending) => {
    expect(text).toEndWith(ending);

    expect(isWholeInboundCard(text)).toBe(true);
  });

  // A card a person pasted above their words is their message, and nothing a host adds after a
  // card's text is part of the card `renderInbound` wrote.
  const goesOn = [
    ["a person's words", `${hi}\n\nWhy?`, "\n\nWhy?"],
    ["a person's words after its diff", `${editCard(DIFF, false)}\n\nWhy?`, "```\n\nWhy?"],
    [
      "the line of a card stored while the session was away",
      storedText(hi, STORED_AT),
      STORED_WHILE_AWAY_SUFFIX,
    ],
    ["a picture's placeholder", `${hi}\n[picture: image/png]`, "\n[picture: image/png]"],
  ] as const;
  test.each(goesOn)("reads a card followed by %s as no whole card", (_label, text, ending) => {
    expect(text).toEndWith(ending);
    expect(readInboundCard(text)).toBeDefined();

    expect(isWholeInboundCard(text)).toBe(false);
  });

  // `humanEditDiffBlock` fences a diff one way: after a blank line, in a fence longer than any
  // run of backticks in the diff, closed by a fence of the same length. A diff fenced any other
  // way after a card's TOON block is no trailer `renderInbound` wrote.
  const edit = editCard(DIFF, false);
  const fenced = `\n\n\`\`\`diff\n${DIFF}\`\`\``;
  const block = edit.slice(0, -fenced.length);
  const misfenced = [
    ["one line break, then its fenced diff", `${block}\n\`\`\`diff\n${DIFF}\`\`\``],
    [
      "a blank line, then a diff fenced with four backticks and closed with three",
      `${block}\n\n\`\`\`\`diff\n${DIFF}\`\`\``,
    ],
    [
      "a blank line, then a fence of three backticks whose diff holds a line of three and words",
      `${block}\n\n\`\`\`diff\n${DIFF}\`\`\`\nWhy?\n\`\`\``,
    ],
  ] as const;
  test.each(misfenced)("reads a card followed by %s as no whole card", (_label, text) => {
    expect(edit).toEndWith(fenced);
    expect(isWholeInboundCard(`${block}${fenced}`)).toBe(true);

    expect(isWholeInboundCard(text)).toBe(false);
  });

  test("reads text that does not open with a card's head as no whole card", () => {
    expect(isWholeInboundCard("Unsubscribed from ACME-1 by alice")).toBe(false);
    expect(isWholeInboundCard("notice:\n  from: alice\n  message: deploy failed")).toBe(false);
  });
});

describe("isInboundCardStart", () => {
  // A card past `codex queue`'s bound is cut inside its TOON block, at any character of it.
  const text = card({ source_session: sender, payload: "The deploy failed at step four." });
  const cuts = [
    ["in the middle of a line", "\n  message: The".length],
    ["right after a line break", 1],
    ["after the first space of a line's indent", 2],
    ["after the whole indent of a line", 3],
  ] as const;
  test.each(cuts)("reads a card cut %s as a card's start", (_label, past) => {
    const line = text.indexOf("\n  message: ");
    expect(line).toBeGreaterThan(0);

    expect(isInboundCardStart(text.slice(0, line + past))).toBe(true);
  });

  test("reads a card's head that goes on with words of no indent as no card's start", () => {
    const start = `envoy:\n  from: bob\n  message: build broke\n\nThe log:\n${"line\n".repeat(800)}`;

    expect(isInboundCardStart(start)).toBe(false);
  });

  // A cut keeps at most the first space of the next line's indent, so a line one space in that
  // goes on with a word is no line of the card's block.
  test("reads a card's block then a line of one space and a word as no card's start", () => {
    expect(isInboundCardStart(`${text}\n `)).toBe(true);

    expect(isInboundCardStart(`${text}\n x`)).toBe(false);
  });
});
