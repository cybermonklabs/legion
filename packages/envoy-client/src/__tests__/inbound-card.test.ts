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

function envelope(fields: Record<string, unknown>): string {
  return JSON.stringify({
    event_id: "event-1",
    source: "agent",
    source_event_id: "agent.event-1",
    topic: `notifications.agent.${reader}`,
    dedupe_key: "agent.event-1",
    issued_at: Date.parse("2026-11-22T13:38:52Z"),
    payload_summary: "message",
    trace_id: "trace-1",
    ...fields,
  });
}

function card(fields: Record<string, unknown>): string {
  return renderInbound(envelope(fields), reader).content;
}

/** A person's direct message to the reader from Dispatch, as its delivery frame carries it. */
function dispatchMessageFields(
  body: string,
  options: { readonly target?: string; readonly broadcastId?: string; readonly mode?: "btw" } = {}
) {
  const actor = { id: "alice", kind: "user" };
  return {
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
          target: options.target ?? `session:${reader}`,
          ...(options.broadcastId === undefined ? {} : { broadcast_id: options.broadcastId }),
        },
        type: "message.created",
      },
      delivery: { attempt: 1, mode: options.mode ?? "steer" },
    }),
    payload_summary: body,
  };
}

test("a legacy Dispatch delivery keeps its body and refs with or without the optional attachment field", () => {
  const subject = `notifications.agent.${reader}`;
  const ref = `dispatch://agent/${reader}/artifact/shot@v1`;
  const body = `See ![shot.png](${ref})`;
  const fields = dispatchMessageFields(body);
  const text = "α line\r\nlast line\n";
  const source = "example : 1 = 1 := rfl\n";
  const png = "iVBORw0KGgo=";
  const attachments = JSON.stringify([
    { name: "shot.png", media_type: "image/png", size: 8, data: png },
    {
      name: "notes.txt",
      media_type: "text/plain",
      size: Buffer.byteLength(text),
      data: Buffer.from(text).toString("base64"),
    },
    {
      name: "example.lean",
      media_type: "application/octet-stream",
      size: Buffer.byteLength(source),
      data: Buffer.from(source).toString("base64"),
    },
    { name: "raw", media_type: "application/octet-stream", size: 2, data: "AGE=" },
    {
      name: 'big\n"file"',
      media_type: "application/octet-stream",
      size: 300_000,
      reason: "Too large to carry in this delivery.",
    },
    { omitted_count: 2 },
  ]);
  const legacy = renderInbound(envelope(fields), reader, subject);
  const extended = envelope({ ...fields, dispatch_attachments: attachments });
  const inline = renderInbound(extended, reader, subject);

  expect(legacy.attachmentBlocks).toBeUndefined();
  expect(legacy.pictures).toEqual([ref]);
  expect(inline.pictures).toBeUndefined();
  expect(readInboundCard(inline.content)?.words?.text).toBe(body);
  expect(inline.content).toBe(legacy.content);
  expect(card({ ...fields, dispatch_attachments: attachments })).toBe(legacy.content);
  expect(inline.attachmentBlocks).toEqual([
    { type: "text", text: 'Dispatch attachment "shot.png" ("image/png", 8 bytes)' },
    { type: "image", mimeType: "image/png", data: png },
    {
      type: "text",
      text: `Dispatch attachment "notes.txt" ("text/plain", ${Buffer.byteLength(text)} bytes) — UTF-8 text:\n${text}`,
    },
    {
      type: "text",
      text: `Dispatch attachment "example.lean" ("application/octet-stream", ${Buffer.byteLength(source)} bytes) — UTF-8 text:\n${source}`,
    },
    {
      type: "text",
      text: 'Dispatch attachment "raw" ("application/octet-stream", 2 bytes) — base64:\nAGE=',
    },
    {
      type: "text",
      text: 'Dispatch attachment "big\\n\\"file\\"" ("application/octet-stream", 300000 bytes) — omitted: "Too large to carry in this delivery."',
    },
    { type: "text", text: "2 more omitted files could not be listed in this delivery." },
  ]);

  for (const dispatch_attachments of [
    null,
    "{",
    "[]",
    JSON.stringify([{ name: "x", media_type: "text/plain", size: 1, data: "Yh==" }]),
  ]) {
    const malformed = renderInbound(envelope({ ...fields, dispatch_attachments }), reader, subject);
    expect(malformed.content).toBe(legacy.content);
    expect(malformed.pictures).toEqual([ref]);
    expect(malformed.attachmentBlocks).toBeUndefined();
  }
  const single = renderInbound(
    envelope({ ...fields, dispatch_attachments: JSON.stringify([{ omitted_count: 1 }]) }),
    reader,
    subject
  );
  expect(single.attachmentBlocks).toEqual([
    { type: "text", text: "1 more omitted file could not be listed in this delivery." },
  ]);
  const misplaced = renderInbound(
    envelope({
      ...fields,
      dispatch_attachments: JSON.stringify([{ omitted_count: 1 }, { omitted_count: 2 }]),
    }),
    reader,
    subject
  );
  expect(misplaced.attachmentBlocks).toBeUndefined();
});

test("inline attachments require the addressed Dispatch session subject and fit the aggregate raw bound", () => {
  const subject = `notifications.agent.${reader}`;
  const fields = dispatchMessageFields("body");
  const bytes = Buffer.alloc(96 * 1024);
  const file = {
    name: "file",
    media_type: "application/octet-stream",
    size: bytes.length,
    data: bytes.toString("base64"),
  };
  const wire = (files: readonly unknown[]) => JSON.stringify(files);
  const dispatch_attachments = wire([file, file]);
  const addressed = envelope({ ...fields, dispatch_attachments });

  expect(renderInbound(addressed, reader, subject).attachmentBlocks).toHaveLength(2);
  expect(
    renderInbound(addressed, reader, "notifications.role.reviewer").attachmentBlocks
  ).toBeUndefined();
  expect(
    renderInbound(addressed, reader, `notifications.agent.${sender}`).attachmentBlocks
  ).toBeUndefined();
  expect(renderInbound(addressed, reader).attachmentBlocks).toBeUndefined();
  for (const delivery of [
    { target: "role:reviewer" },
    { broadcastId: "broadcast" },
    { mode: "btw" },
  ] as const) {
    const raw = envelope({ ...dispatchMessageFields("body", delivery), dispatch_attachments });
    expect(renderInbound(raw, reader, subject).attachmentBlocks).toBeUndefined();
  }
  const stamp = envelope({ ...fields, dispatch_attachments, role: "reviewer" });
  expect(renderInbound(stamp, reader, subject).attachmentBlocks).toBeUndefined();
  const large = envelope({ ...fields, dispatch_attachments: wire([file, file, file]) });
  expect(renderInbound(large, reader, subject).attachmentBlocks).toBeUndefined();
});

// An expert's PDF of proof notes under the 192 KiB bound is neither a picture nor UTF-8 text.
// Handed to the model as base64 text it is about 224,000 tokens: on the issue pod's stack a
// Claude Code session given a 194,000-byte PDF answered "Prompt is too long" to every later
// message, and an Oh My Pi session's turn failed with "prompt is too long: 233775 tokens >
// 200000 maximum" and never answered the person (dispatch://LINUX-2467).
test("a binary file inside the bound reaches the model by name, type and size, without its base64", () => {
  const subject = `notifications.agent.${reader}`;
  const bytes = Buffer.alloc(194_000);
  bytes.write("%PDF-1.7\n");
  for (let i = 9; i < bytes.length; i++) bytes[i] = (i * 151 + 7) % 256;
  const data = bytes.toString("base64");
  const dispatch_attachments = JSON.stringify([
    { name: "notes.pdf", media_type: "application/pdf", size: bytes.length, data },
  ]);
  const raw = envelope({ ...dispatchMessageFields("See my proof notes."), dispatch_attachments });
  const blocks = renderInbound(raw, reader, subject).attachmentBlocks;

  expect(blocks).toBeDefined();
  const text = (blocks ?? [])
    .flatMap((block) => (block.type === "text" ? [block.text] : []))
    .join("\n");
  expect(text).toContain('"notes.pdf" ("application/pdf", 194000 bytes)');
  expect(text).not.toContain(data.slice(0, 64));
  expect(text.length).toBeLessThan(4096);
});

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
    const text = card(
      dispatchMessageFields("Reply with the single word fromweb and nothing else.")
    );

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
