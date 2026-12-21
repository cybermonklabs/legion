import { describe, expect, test } from "bun:test";
import {
  DISPATCH_AS_OF_ABSENT_HEADER,
  DISPATCH_AS_OF_HEADER,
  type DispatchEvent,
} from "@legion/contracts";

import { bearerCredential } from "../bearer";
import {
  type CarriedItem,
  type RenderInboundResult,
  renderInbound,
  renderWithWholeBody,
  WHOLE_BODY_TIMEOUT_MS,
  wholeCarriedBody,
} from "../delivery";
import { DispatchClient } from "../dispatch-http";
import { eventTextsWhole } from "../dispatch-picture-tools";
import { pictureAddresses } from "../dispatch-pictures";
import { readInboundCard } from "../inbound-card";

const SERVER = "https://dispatch.example";
const COMMENT_ID = "22222222-2222-4222-8222-222222222222";
const MESSAGE_ID = "33333333-3333-4333-8333-333333333333";
const PICTURE = "dispatch://DSP-1/artifact/shot-png@v1";
/** The comment as it is stored: the picture its author embedded sits past where the event's
 *  share of the body ends. */
const STORED_BODY = `The first paragraph.\n\n![shot.png](${PICTURE})`;
const CARRIED_BODY = "The first paragraph.";

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

/** A Dispatch that answers the one comment read, as `stored` says the comment now stands, and
 *  the read of issue message `MESSAGE_ID`, as `storedMessage` says that message stands,
 *  recording each path; `fail` answers every read 500 instead, which is how a host meets a
 *  Dispatch that is down. */
function dispatch(
  fail = false,
  stored: object = { body: STORED_BODY },
  storedMessage: object = { body: STORED_BODY }
) {
  const requests: string[] = [];
  const fetchImpl = async (input: RequestInfo | URL): Promise<Response> => {
    const url = new URL(input instanceof Request ? input.url : input.toString());
    requests.push(url.pathname);
    if (fail) return json({ code: "INTERNAL", error: "down" }, 500);
    if (url.pathname === `/api/v1/comments/${COMMENT_ID}`) {
      return json({ comment: { ...comment, ...stored }, replies: [] });
    }
    if (url.pathname === `/api/v1/issues/DSP-1/messages/${MESSAGE_ID}`) {
      return json({ message: { ...message, ...storedMessage }, replies: [] });
    }
    return json({ code: "NOT_FOUND", error: "not found" }, 404);
  };
  return {
    requests,
    client: new DispatchClient(SERVER, bearerCredential("token"), fetchImpl as typeof fetch),
  };
}

const comment = {
  id: COMMENT_ID,
  issue_key: "DSP-1",
  artifact_id: null,
  author: { kind: "user" as const, id: "alice" },
  body: CARRIED_BODY,
  anchor: null,
  reply_to: null,
  ask_id: null,
  turn: null,
  resolved: false,
  resolved_by: null,
  resolved_at: null,
  edited_at: null,
  deleted_at: null,
  deleted_by: null,
  suggestion: null,
  reply_block: null,
  answers: null,
  mentions: [],
  deliveries: [],
  created_at: "2026-09-09T00:00:00Z",
};

const message = {
  id: MESSAGE_ID,
  issue_key: "DSP-1",
  author: { kind: "user" as const, id: "alice" },
  body: CARRIED_BODY,
  in_reply_to: null,
  broadcast_id: null,
  reply_block: null,
  deliveries: [],
  edited_at: null,
  deleted_at: null,
  deleted_by: null,
  created_at: "2026-09-09T00:00:00Z",
};

const cutEvent: DispatchEvent = {
  id: 7,
  seq: 7,
  issue_key: "DSP-1",
  type: "comment.created",
  actor: { kind: "user", id: "alice" },
  notify: true,
  created_at: "2026-09-09T00:00:00Z",
  payload: { ...comment, body_truncated: true, artifact_name: "" },
};

const wholeEvent: DispatchEvent = {
  ...cutEvent,
  id: 8,
  seq: 8,
  payload: { ...comment, body: STORED_BODY, artifact_name: "" },
};

/** One inbound envelope as Dispatch's outbox publishes it, carrying `event`; `event` is the
 *  wire event, which a stand-in holds fewer fields of than the schema's own type. */
function envelopeOf(event: object): string {
  return JSON.stringify({
    event_id: "dispatch-7",
    source: "dispatch",
    source_event_id: "7",
    topic: "notifications.dispatch.issue.DSP-1.comment.created",
    dedupe_key: "dispatch-7",
    issued_at: 1_788_756_072_000,
    payload_summary: "DSP-1 comment created",
    payload: JSON.stringify({ ...event, quiet: false }),
    trace_id: "dispatch-7",
  });
}

/** The stand-in Dispatch's outbox publishes when the bus refuses an event whole: the payload's
 *  top-level fields short enough to send, and `payload_omitted`, with no body at all. */
const omittedEvent = {
  ...cutEvent,
  id: 9,
  seq: 9,
  payload: {
    id: COMMENT_ID,
    issue_key: "DSP-1",
    author: comment.author,
    created_at: comment.created_at,
    payload_omitted: true,
  },
};

// A picture an author embedded past where the event's share of the body ends is named nowhere in
// the event, so the body is read whole from the server before its pictures are listed.
describe("pictures of a body an event carried only in part", () => {
  test("the cut body is read whole, so the picture past the cut is found", async () => {
    const { client, requests } = dispatch();

    const texts = await eventTextsWhole(client, [cutEvent]);

    expect(texts).toEqual([{ text: STORED_BODY, at: cutEvent.created_at }]);
    expect(pictureAddresses(texts[0]?.text ?? "")).toEqual([PICTURE]);
    expect(requests).toEqual([`/api/v1/comments/${COMMENT_ID}`]);
  });

  test("a body that rode whole is not read again", async () => {
    const { client, requests } = dispatch();

    const texts = await eventTextsWhole(client, [wholeEvent]);

    expect(texts).toEqual([{ text: STORED_BODY, at: wholeEvent.created_at }]);
    expect(requests).toEqual([]);
  });

  test("a read that fails leaves the event the part it carried", async () => {
    const { client } = dispatch(true);

    expect(await eventTextsWhole(client, [cutEvent])).toEqual([
      { text: CARRIED_BODY, at: cutEvent.created_at },
    ]);
  });
});

// A host that prompts its agent with the frame reads the whole body into the card first:
// `renderInbound` names the item whose body the event carried in part, or not at all, the host
// reads that item, and a second render is given the body it answered.
describe("renderInbound and a body an event did not carry whole", () => {
  const SESSION = "ses_reader";
  const ITEM: CarriedItem = { resource: "comment", id: COMMENT_ID, issueKey: "DSP-1" };

  test("names the cut item, and the body read whole lands on the card with no note", async () => {
    const { client, requests } = dispatch();

    const cut = renderInbound(envelopeOf(cutEvent), SESSION);
    expect(cut.cutItem).toEqual(ITEM);
    expect(cut.content).toContain("the body is its first part only");

    const body = await wholeCarriedBody(client, ITEM, SESSION);
    const whole = renderInbound(envelopeOf(cutEvent), SESSION, undefined, body);

    expect(body).toEqual({ body: STORED_BODY });
    expect(requests).toEqual([`/api/v1/comments/${COMMENT_ID}`]);
    expect(whole.content).toContain(`body: ${JSON.stringify(STORED_BODY)}`);
    expect(whole.content).not.toContain("first part only");
    expect(whole.cutItem).toBeUndefined();
  });

  test("names the item of a stand-in whose body the bus dropped, and takes its body too", async () => {
    const { client, requests } = dispatch();

    const omitted = renderInbound(envelopeOf(omittedEvent), SESSION);
    expect(omitted.cutItem).toEqual(ITEM);
    expect(omitted.content).toContain(
      `this event carries no body: it was too large for the bus; read it whole with GET /api/v1/comments/${COMMENT_ID}`
    );

    const body = await wholeCarriedBody(client, ITEM, SESSION);
    const whole = renderInbound(envelopeOf(omittedEvent), SESSION, undefined, body);

    expect(requests).toEqual([`/api/v1/comments/${COMMENT_ID}`]);
    expect(whole.content).toContain(`body: ${JSON.stringify(STORED_BODY)}`);
    expect(whole.content).not.toContain("too large for the bus");
    expect(whole.cutItem).toBeUndefined();
  });

  test("keeps the part it carried, and the note, when the read fails or the body rode whole", async () => {
    const failing = dispatch(true).client;

    expect(await wholeCarriedBody(failing, ITEM, SESSION)).toBeUndefined();
    const kept = renderInbound(envelopeOf(cutEvent), SESSION, undefined, undefined);
    // A text holding no blank line is written as a plain scalar, where the whole body above,
    // which holds one, is written quoted.
    expect(kept.content).toContain(`body: ${CARRIED_BODY}`);
    expect(kept.content).toContain(
      `the body is its first part only; read it whole with GET /api/v1/comments/${COMMENT_ID}`
    );

    const rode = renderInbound(envelopeOf(wholeEvent), SESSION);
    expect(rode.cutItem).toBeUndefined();
    expect(rode.content).not.toContain("first part only");
  });

  // A direct post belongs to no issue or document, and Dispatch reads one by its id only for a
  // session in its conversation, so the host reads its whole body as the session it reached.
  test("reads a direct post's whole body as the session it reached", async () => {
    const requests: string[] = [];
    const fetchImpl = async (input: RequestInfo | URL): Promise<Response> => {
      const url = new URL(input instanceof Request ? input.url : input.toString());
      requests.push(`${url.pathname}${url.search}`);
      return json({
        comment: { ...comment, issue_key: null, direct_session_id: SESSION, body: STORED_BODY },
        replies: [],
      });
    };
    const client = new DispatchClient(SERVER, bearerCredential("token"), fetchImpl as typeof fetch);

    const body = await wholeCarriedBody(
      client,
      { resource: "comment", id: COMMENT_ID, issueKey: null },
      SESSION
    );

    expect(body).toEqual({ body: STORED_BODY });
    expect(requests).toEqual([`/api/v1/comments/${COMMENT_ID}?session=${SESSION}`]);
  });

  // A delete clears the body, so the card's body is empty and the deleted line every read prints
  // for a deleted post stands beside it as its body note, never in the body's place.
  test("an item deleted since the event has an empty body and the deleted line as its note", async () => {
    const deletion = {
      deleted_at: "2026-09-10T00:00:00Z",
      deleted_by: { kind: "user", id: "alice" },
    };
    const mark = "Deleted by user alice at 2026-09-10T00:00:00Z";
    const deleted = dispatch(false, { body: "", ...deletion }, { body: "", ...deletion }).client;
    // The event's carried part embeds the picture, so the card lists it until the body read whole
    // replaces that part.
    const cutWithPicture = {
      ...cutEvent,
      payload: { ...comment, body: STORED_BODY, body_truncated: true, artifact_name: "" },
    };
    expect(renderInbound(envelopeOf(cutWithPicture), SESSION).pictures).toEqual([PICTURE]);

    const body = await wholeCarriedBody(deleted, ITEM, SESSION);
    expect(body).toEqual({ body: "", mark });
    const whole = renderInbound(envelopeOf(cutWithPicture), SESSION, undefined, body);
    const card = readInboundCard(whole.content);
    expect(card?.bodyNote).toBe(mark);
    expect(card?.words).toBeUndefined();
    expect(whole.content).not.toContain(CARRIED_BODY);
    expect(whole.content).not.toContain("first part only");
    expect(whole.pictures).toBeUndefined();
    expect(
      await wholeCarriedBody(
        deleted,
        { resource: "message", id: MESSAGE_ID, issueKey: "DSP-1" },
        SESSION
      )
    ).toEqual({ body: "", mark });
  });

  // A card that re-reads the post holds the words the post holds now, which an edit since the
  // event replaced, so it says it was edited and when: as its body note, so its body is the stored
  // body alone and the live view can match it against its own stored copy.
  test("a card that re-reads an item edited since holds its words and the edited mark as its note", async () => {
    const edit = { body: STORED_BODY, edited_at: "2026-09-10T00:00:00Z" };
    const marked = { body: STORED_BODY, mark: "edited 2026-09-10T00:00:00Z" };
    const { client, requests } = dispatch(false, edit, edit);

    const body = await wholeCarriedBody(client, ITEM, SESSION);
    expect(body).toEqual(marked);
    expect(requests).toEqual([`/api/v1/comments/${COMMENT_ID}`]);
    const whole = renderInbound(envelopeOf(cutEvent), SESSION, undefined, body);
    expect(whole.content).toContain(`body: ${JSON.stringify(STORED_BODY)}`);
    expect(readInboundCard(whole.content)?.bodyNote).toBe("edited 2026-09-10T00:00:00Z");
    expect(whole.content).not.toContain("first part only");
    expect(
      await wholeCarriedBody(
        client,
        { resource: "message", id: MESSAGE_ID, issueKey: "DSP-1" },
        SESSION
      )
    ).toEqual(marked);
  });

  // A card that prints only what its delivery frame carried is a delivery Dispatch already sent,
  // and keeps what it carried, with no mark, though Dispatch now holds the post edited. Each frame
  // here carries an edited_at of its own, so a card that printed a mark from its frame would print
  // one.
  test("a card that prints only what its frame carried carries no edited mark", () => {
    const edited_at = "2026-09-10T00:00:00Z";
    const rode = renderInbound(
      envelopeOf({
        ...wholeEvent,
        payload: { ...comment, body: STORED_BODY, edited_at, artifact_name: "" },
      }),
      SESSION
    );
    expect(rode.content).toContain(`body: ${JSON.stringify(STORED_BODY)}`);
    expect(rode.content).not.toContain("· edited");

    const kept = renderInbound(
      envelopeOf({
        ...cutEvent,
        payload: { ...comment, edited_at, body_truncated: true, artifact_name: "" },
      }),
      SESSION,
      undefined,
      undefined
    );
    expect(kept.content).toContain(`body: ${CARRIED_BODY}`);
    expect(kept.content).not.toContain("· edited");
  });

  // A read at a cut leaves out the body of a post its event cut and an edit since replaced
  // (`Dispatch-As-Of-Absent`). Such a post can carry its edit time all the same, and the card
  // then keeps the part its event carried, never an edit mark with no words before it.
  test("a body a read at a cut leaves out keeps the part the event carried", async () => {
    const cut = "2026-09-09T12:00:00Z";
    const { body: _left, ...edited } = { ...comment, edited_at: "2026-09-09T06:00:00Z" };
    const fetchImpl = async (_input: RequestInfo | URL): Promise<Response> =>
      new Response(JSON.stringify({ comment: edited, replies: [] }), {
        headers: {
          "Content-Type": "application/json",
          [DISPATCH_AS_OF_HEADER]: "2026-09-09T12:00:00.000000Z",
          [DISPATCH_AS_OF_ABSENT_HEADER]: "/comment/body",
        },
      });
    const client = new DispatchClient(SERVER, bearerCredential("token"), fetchImpl as typeof fetch);

    expect(await wholeCarriedBody(client, ITEM, SESSION, { asOf: cut })).toBeUndefined();
    expect(await eventTextsWhole(client, [cutEvent], { asOf: cut })).toEqual([
      { text: CARRIED_BODY, at: cutEvent.created_at },
    ]);
  });
});

// The one read every host makes before it shows a card whose body its event carried in part: the
// client for the shared bound, the read, and the card again with the body read whole.
describe("renderWithWholeBody", () => {
  const SESSION = "ses_reader";
  const render = (whole: Parameters<typeof renderInbound>[3]) =>
    renderInbound(envelopeOf(cutEvent), SESSION, undefined, whole);

  test("reads the cut item through a client given the shared bound, and renders the card again", async () => {
    const edit = { body: STORED_BODY, edited_at: "2026-09-10T00:00:00Z" };
    const { client, requests } = dispatch(false, edit, edit);
    const bounds: number[] = [];

    const whole = await renderWithWholeBody(
      render(undefined),
      SESSION,
      async (ms) => {
        bounds.push(ms);
        return client;
      },
      render
    );

    expect(bounds).toEqual([WHOLE_BODY_TIMEOUT_MS]);
    expect(requests).toEqual([`/api/v1/comments/${COMMENT_ID}`]);
    expect(whole.content).toContain(`body: ${JSON.stringify(STORED_BODY)}`);
    expect(readInboundCard(whole.content)?.bodyNote).toBe("edited 2026-09-10T00:00:00Z");
  });

  test("keeps the card as it is where the event carried the body whole, or no read answers", async () => {
    const rode = renderInbound(envelopeOf(wholeEvent), SESSION);
    let asked = 0;
    const counted = async () => {
      asked += 1;
      return dispatch().client;
    };
    expect(await renderWithWholeBody(rode, SESSION, counted, render)).toBe(rode);
    expect(asked).toBe(0);

    const cut: RenderInboundResult = render(undefined);
    for (const client of [
      async () => undefined,
      async () => Promise.reject(new Error("no config")),
      async () => dispatch(true).client,
    ]) {
      expect(await renderWithWholeBody(cut, SESSION, client, render)).toBe(cut);
    }
  });
});
