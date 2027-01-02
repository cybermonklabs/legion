import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { decode } from "@toon-format/toon";
import {
  type DispatchCardContext,
  type DispatchEventFrame,
  dispatchCardActor,
  dispatchCardContext,
  dispatchCardPayload,
  dispatchCutBody,
  dispatchEventCard,
  dispatchFrameDropped,
  dispatchNotice,
  dispatchPayloadSessions,
  dispatchReaderStanding,
  encodeInboundCard,
  envelopeMessage,
  eventPictures,
  foreignSessionNamed,
  humanEditTrailer,
  INBOUND_CARD_MAX_BYTES,
  type InboundEnvelope,
  type InboundEnvelopeReading,
  inboundCardBound,
  inboundCardRecord,
  parseDispatchFrame,
  readDispatchEvent,
  readInboundEnvelope,
  renderDispatchPayload,
  targetedDelivery,
  topicNamesReader,
} from "../delivery";
import { parseFrameJSON } from "../frame-json";
import { objectChainPastTheEncoder } from "./deep-json";

const reader = "01a01111-2222-7333-4444-555555555555";
const own = `notifications.agent.${reader}`;
const issueTopic = "notifications.dispatch.issue.DSP-1.>";
const roleTopic = "notifications.role.legion-reviewer";
const person = { kind: "user", id: "alice" };

type Verdict = { readonly name: string; readonly payload: string };

const verdicts = JSON.parse(
  readFileSync(
    new URL("../../../contracts/fixtures/dispatch-frame-verdicts.json", import.meta.url),
    "utf8"
  )
) as readonly Verdict[];

function verdict(name: string): string {
  const found = verdicts.find((candidate) => candidate.name === name);
  if (found === undefined) throw new Error(`the verdict fixture has no case named ${name}`);
  return found.payload;
}

type AskReplyCopy = {
  readonly reader: "A" | "B" | "C" | null;
  readonly topic: string;
  readonly envelope: { readonly topic: string; readonly payload: string };
};

const askReplies = JSON.parse(
  readFileSync(
    new URL("../../../contracts/fixtures/ask-reply-recipients.json", import.meta.url),
    "utf8"
  )
) as {
  readonly issue_key: string;
  readonly ask_id: string;
  readonly sessions: Readonly<Record<"A" | "B" | "C", string>>;
  readonly copies: readonly AskReplyCopy[];
};

function eventFrame(payload: string): DispatchEventFrame {
  const frame = parseDispatchFrame(payload);
  if (!("event" in frame)) throw new Error(`no event read from ${payload}`);
  return frame;
}

function wireEvent(type: string, payload: object, fields: Record<string, unknown> = {}): string {
  return JSON.stringify({
    id: 1,
    issue_key: "DSP-1",
    seq: 7,
    type,
    actor: person,
    notify: true,
    created_at: "2026-09-09T00:00:00Z",
    payload,
    ...fields,
  });
}

function eventOf(type: string, payload: object, fields: Record<string, unknown> = {}) {
  return eventFrame(wireEvent(type, payload, fields)).event;
}

function context(
  envelope: DispatchCardContext["envelope"],
  subject?: string,
  sessionID = reader
): DispatchCardContext {
  return dispatchCardContext(envelope, sessionID, subject);
}

const openAsk = {
  id: "ask-1",
  issue_key: "DSP-1",
  author: person,
  question: "The service needs a public API. Which approach should we use?",
  options: [{ label: "JSON API" }, { label: "MCP API" }],
  multiple: false,
  urgency: "med",
  opened_event_id: 7,
  state: "open",
  answer: null,
  created_at: "2026-09-09T00:00:00Z",
};
const answeredAsk = {
  ...openAsk,
  state: "answered",
  answer: { user: { kind: "user", id: "sami" }, selected: ["JSON API"], text: "Use JSON." },
};

describe("readInboundEnvelope", () => {
  function unrecognisedCard(reading: InboundEnvelopeReading): unknown {
    if (reading.kind !== "unrecognised") {
      throw new Error(`read an envelope: ${JSON.stringify(reading)}`);
    }
    return decode(reading.content);
  }

  test("bytes that are no JSON read as a card that names their subject and none of their text", () => {
    const reading = readInboundEnvelope("not json: secret raw bytes", "notifications.example");

    expect(unrecognisedCard(reading)).toEqual({
      envoy: { topic: "notifications.example", unrecognised: "payload was not JSON" },
    });
    expect(unrecognisedCard(readInboundEnvelope("not json"))).toEqual({
      envoy: { topic: "unknown", unrecognised: "payload was not JSON" },
    });
  });

  test("JSON that no schema reads as an envelope reads as a card that names the envelope", () => {
    for (const raw of ["[1,2]", "5", "null", '"text"']) {
      expect(unrecognisedCard(readInboundEnvelope(raw)), raw).toEqual({
        envoy: { unrecognised: "envelope" },
      });
    }
  });

  test("for a session told every message, the card of bytes that are no envelope holds their text and names their subject", () => {
    const told = { skipNothing: true };

    expect(
      unrecognisedCard(readInboundEnvelope("not json: raw bytes", "notifications.example", told))
    ).toEqual({
      envoy: {
        topic: "notifications.example",
        unrecognised: "payload was not JSON",
        text: "not json: raw bytes",
      },
    });
    expect(unrecognisedCard(readInboundEnvelope("[1,2]", undefined, told))).toEqual({
      envoy: { topic: "unknown", unrecognised: "envelope", text: "[1,2]" },
    });
  });

  test("an envelope the strict schema reads has no parse issues, and reads the retired spelling of no reply as false", () => {
    const reading = readInboundEnvelope(
      JSON.stringify({ event_id: "evt-1", source: "agent", expects_reply: "none", extra: 1 })
    );

    expect(reading).toEqual({
      kind: "envelope",
      envelope: { event_id: "evt-1", source: "agent", expects_reply: false, extra: 1 },
      parseIssues: [],
    });
  });

  test("an envelope only the tolerant schema reads keeps every field it can read and names each one it could not", () => {
    const reading = readInboundEnvelope(
      JSON.stringify({
        event_id: "evt-1",
        source: "agent",
        issued_at: "not a time",
        sender: { title: "Reviewer", roles: 7 },
      })
    );
    if (reading.kind !== "envelope") throw new Error(`read no envelope: ${reading.content}`);

    expect(reading.parseIssues).toEqual(["issued_at", "sender.roles"]);
    expect(reading.envelope.event_id).toBe("evt-1");
    expect(reading.envelope.source).toBe("agent");
    expect(reading.envelope.issued_at).toBeUndefined();
    expect(reading.envelope.sender?.title).toBe("Reviewer");
    expect(reading.envelope.sender?.roles).toBeUndefined();
  });

  test("an envelope with no source reads as from an unknown source, and names the source as an issue", () => {
    const reading = readInboundEnvelope(JSON.stringify({ event_id: "evt-1", payload: "hi" }));

    expect(reading).toMatchObject({
      kind: "envelope",
      envelope: { event_id: "evt-1", source: "unknown", payload: "hi" },
      parseIssues: ["source"],
    });
  });
});

describe("topicNamesReader", () => {
  test("the session's inbox names it in each form, the session alone and under a project", () => {
    for (const topic of [
      own,
      `notifications.agent._.${reader}`,
      `notifications.agent.PRIV.${reader}`,
    ]) {
      expect(topicNamesReader(topic, reader), topic).toBe(true);
    }
  });

  test("another session's inbox, an owner topic, a role topic and no topic name no reader", () => {
    const other = "01a02222-3333-7444-8555-666666666666";
    expect(topicNamesReader(`notifications.agent.${other}`, reader)).toBe(false);
    expect(topicNamesReader(own, "01a01111-2222")).toBe(false);
    expect(topicNamesReader(issueTopic, reader)).toBe(false);
    expect(topicNamesReader(roleTopic, reader)).toBe(false);
    expect(topicNamesReader(undefined, reader)).toBe(false);
  });
});

describe("parseDispatchFrame", () => {
  test("a payload that is no JSON reads as no frame", () => {
    expect(parseDispatchFrame("not json")).toEqual({});
  });

  test("an outbox event reads with the notify and quiet its wire event carried, and requests no delivery", () => {
    const frame = eventFrame(verdict("outbox event"));

    expect(frame.event).toMatchObject({ issue_key: "CORE-1", type: "comment.created" });
    expect(frame.notify).toBe(true);
    expect(frame.quiet).toBe(false);
    expect(frame.delivery).toBeUndefined();
  });

  test("a targeted message reads with the delivery it requests", () => {
    const frame = eventFrame(verdict("targeted message"));

    expect(frame.event.type).toBe("message.created");
    expect(frame.delivery).toEqual({ attempt: 1, mode: "btw" });
    expect(frame.quiet).toBeUndefined();
  });

  test("a targeted frame its reader recovers is a rejected delivery, addressed from the delivery", () => {
    expect(parseDispatchFrame(verdict("targeted comment: event.actor removed"))).toEqual({
      rejectedDelivery: {
        resource: "comment",
        id: "11111111-1111-4111-8111-111111111111",
        attempt: 1,
        mode: "steer",
        replyFields: { target: "session:ses_target" },
        issueKey: "CORE-1",
        body: "@ses_target please look",
      },
      malformedDelivery: true,
    });
  });

  test("a targeted frame of which no event is read is malformed and names no delivery", () => {
    expect(parseDispatchFrame(verdict("targeted message: event.type removed"))).toEqual({
      malformedDelivery: true,
    });
  });

  test("a body read whole takes the place of the part a cut event carried, and of the flags that said so", () => {
    for (const cut of [{ body_truncated: true }, { payload_omitted: true }]) {
      const frame = parseDispatchFrame(
        wireEvent("comment.created", { id: "c-4", body: "First part", ...cut }),
        { body: "The whole body.", editedAt: "2026-12-28T01:02:03Z" }
      );
      if (!("event" in frame)) throw new Error("read no event");

      expect(frame.event.payload).toEqual({
        id: "c-4",
        body: "The whole body.",
        edited_at: "2026-12-28T01:02:03Z",
      });
    }
  });

  test("a body read from Dispatch takes the place of a body the event carried whole too", () => {
    const frame = parseDispatchFrame(
      wireEvent("comment.created", { id: "c-4", body: "All of it." }),
      { body: "The body Dispatch answers." }
    );
    if (!("event" in frame)) throw new Error("read no event");

    expect(frame.event.payload).toEqual({ id: "c-4", body: "The body Dispatch answers." });
  });
});

describe("dispatchFrameDropped", () => {
  const comment = { id: "c-9", body: "Slice 3 is pushed." };

  test("a quiet frame is dropped on an owner topic and kept on the session's own and a role's", () => {
    const quiet = eventFrame(wireEvent("comment.delivery", comment, { quiet: true, notify: true }));
    const document = "notifications.dispatch.document.CORE.runbook-md.artifact.version";

    expect(dispatchFrameDropped(quiet, reader, issueTopic)).toBe(true);
    expect(dispatchFrameDropped(quiet, reader, document)).toBe(true);
    expect(dispatchFrameDropped(quiet, reader, own)).toBe(false);
    expect(dispatchFrameDropped(quiet, reader, roleTopic)).toBe(false);
    expect(dispatchFrameDropped(quiet, reader, undefined)).toBe(false);
  });

  test("a frame that is not quiet is kept on an owner topic, whatever its notify says", () => {
    const loud = eventFrame(wireEvent("comment.created", comment, { quiet: false, notify: false }));

    expect(dispatchFrameDropped(loud, reader, issueTopic)).toBe(false);
  });

  test("a frame published before `quiet` is judged by its notify flag", () => {
    const silent = eventFrame(wireEvent("comment.created", comment, { notify: false }));
    const waking = eventFrame(wireEvent("comment.created", comment, { notify: true }));

    expect(dispatchFrameDropped(silent, reader, issueTopic)).toBe(true);
    expect(dispatchFrameDropped(waking, reader, issueTopic)).toBe(false);
  });

  test("the session's own event is dropped on every topic, and another session's is kept", () => {
    const mine = eventFrame(
      wireEvent("comment.created", comment, { actor: { kind: "session", id: reader } })
    );
    const theirs = eventFrame(
      wireEvent("comment.created", comment, { actor: { kind: "session", id: "session-1" } })
    );

    for (const topic of [own, issueTopic, roleTopic]) {
      expect(dispatchFrameDropped(mine, reader, topic), topic).toBe(true);
      expect(dispatchFrameDropped(theirs, reader, topic), topic).toBe(false);
    }
  });
});

describe("dispatchNotice", () => {
  const thread = "5a660655-04ad-4ce0-8a9b-93dd03c412b7";

  test("an unsubscribe names its owner and who did it to the session it names, and is dropped by every other", () => {
    expect(
      dispatchNotice(
        eventOf("subscription.removed", { session_id: reader, by: person }),
        reader,
        issueTopic
      )
    ).toEqual({ kind: "notice", content: "Unsubscribed from DSP-1 by alice" });
    expect(
      dispatchNotice(eventOf("subscription.removed", { session_id: reader }), reader, issueTopic)
    ).toEqual({ kind: "notice", content: "Unsubscribed from DSP-1 by someone" });
    expect(
      dispatchNotice(
        eventOf("subscription.removed", { session_id: "ses_someone_else", by: person }),
        reader,
        issueTopic
      )
    ).toEqual({ kind: "skip" });
  });

  test("an ask's follow gives the session it names the command that undoes it, and is dropped by every other", () => {
    expect(
      dispatchNotice(
        eventOf("ask.follower_added", { ask_id: "ask-1", session_id: reader, by: person }),
        reader,
        issueTopic
      )
    ).toEqual({
      kind: "notice",
      content:
        "Now following ask ask-1 on DSP-1 (added by alice): its answer and replies reach you directly; dispatch unfollow --ask ask-1 to stop following it.",
    });
    expect(
      dispatchNotice(
        eventOf("ask.follower_removed", { ask_id: "ask-1", session_id: reader, by: person }),
        reader,
        issueTopic
      )
    ).toEqual({
      kind: "notice",
      content: "No longer following ask ask-1 on DSP-1 (removed by alice).",
    });
    expect(
      dispatchNotice(
        eventOf("ask.follower_added", { ask_id: "ask-1", session_id: "ses_someone_else" }),
        reader,
        issueTopic
      )
    ).toEqual({ kind: "skip" });
  });

  test("an ask on a document names the document the topic names", () => {
    const notice = dispatchNotice(
      eventOf(
        "ask.follower_removed",
        { ask_id: "ask-1", session_id: reader },
        { issue_key: null, project: "CORE" }
      ),
      reader,
      "notifications.dispatch.document.CORE.spec.ask.follower_removed"
    );

    expect(notice).toEqual({
      kind: "notice",
      content: "No longer following ask ask-1 on CORE / spec (removed by someone).",
    });
  });

  test("a thread's follow and leave each give the session they name the command that undoes it", () => {
    expect(
      dispatchNotice(
        eventOf("thread.follower_added", { comment_id: thread, session_id: reader, by: person }),
        reader,
        issueTopic
      )
    ).toEqual({
      kind: "notice",
      content: `Now following the thread of comment ${thread} on DSP-1 (added by alice): its replies reach you directly; dispatch unfollow --comment ${thread} to stop following it.`,
    });
    const left = dispatchNotice(
      eventOf("thread.follower_removed", { comment_id: thread, session_id: reader, by: person }),
      reader,
      issueTopic
    );
    expect(left?.kind).toBe("notice");
    expect(left?.kind === "notice" && left.content).toEndWith(
      `dispatch follow --comment ${thread} to rejoin.`
    );
    expect(
      dispatchNotice(
        eventOf("thread.follower_removed", { comment_id: thread, session_id: "ses_someone_else" }),
        reader,
        issueTopic
      )
    ).toEqual({ kind: "skip" });
  });

  test("a notice event whose payload names no session is dropped", () => {
    for (const type of ["subscription.removed", "ask.follower_added", "thread.follower_added"]) {
      expect(dispatchNotice(eventOf(type, {}), reader, issueTopic), type).toEqual({ kind: "skip" });
    }
  });

  test("dispatchNotice skips check_in.changed, also for a session told every message", () => {
    for (const session of [reader, "ses_someone_else"]) {
      const payload = {
        check_in_id: "c-1",
        thread_id: thread,
        session_id: session,
        state: "active",
        change: "created",
      };
      expect(dispatchNotice(eventOf("check_in.changed", payload), reader, own), session).toEqual({
        kind: "skip",
      });
      for (const topic of [own, issueTopic]) {
        for (const told of [{}, { skipNothing: true }]) {
          expect(
            renderDispatchPayload(
              wireEvent("check_in.changed", payload),
              dispatchCardContext({ topic }, reader, undefined, told)
            ),
            `${session} on ${topic} ${JSON.stringify(told)}`
          ).toEqual({ kind: "skip" });
        }
      }
    }
  });

  test("every other event is no notice", () => {
    expect(
      dispatchNotice(eventOf("comment.created", { id: "c-1", body: "hi" }), reader, issueTopic)
    ).toBeUndefined();
    expect(dispatchNotice(eventOf("ask.opened", openAsk), reader, issueTopic)).toBeUndefined();
  });
});

describe("renderDispatchPayload", () => {
  test("a payload of which no event is read is unrecognised, with the rejected delivery it names", () => {
    expect(renderDispatchPayload("not json", context({ topic: own }))).toEqual({
      kind: "unrecognised",
    });
    expect(
      renderDispatchPayload(
        verdict("targeted comment: event.actor removed"),
        context({ topic: own })
      )
    ).toMatchObject({
      kind: "unrecognised",
      rejectedDelivery: { resource: "comment", attempt: 1 },
      malformedDelivery: true,
    });
  });

  test("the session's own leave is dropped before it can be a notice", () => {
    const self = { kind: "session", id: reader };
    const payload = wireEvent(
      "subscription.removed",
      { session_id: reader, by: self },
      { actor: self }
    );

    expect(renderDispatchPayload(payload, context({ topic: issueTopic }))).toEqual({
      kind: "skip",
    });
  });

  test("a quiet frame on an owner topic is dropped, the subject the host names before the envelope's topic", () => {
    const payload = wireEvent("comment.created", { id: "c-1", body: "hi" }, { quiet: true });

    expect(renderDispatchPayload(payload, context({ topic: own }, issueTopic))).toEqual({
      kind: "skip",
    });
    expect(renderDispatchPayload(payload, context({ topic: issueTopic }, own)).kind).toBe("event");
  });

  test("a follow is the notice of the session it names", () => {
    const payload = wireEvent("ask.follower_added", { ask_id: "ask-1", session_id: reader });

    expect(renderDispatchPayload(payload, context({ topic: own }))).toMatchObject({
      kind: "notice",
    });
  });

  test("a cut comment rendered with its body read whole carries that body, and no note or item to read", () => {
    const payload = wireEvent("comment.created", {
      id: "c-4",
      body: "First",
      body_truncated: true,
    });

    const cut = renderDispatchPayload(payload, context({ topic: issueTopic }));
    const whole = renderDispatchPayload(payload, context({ topic: issueTopic }), {
      body: "First and last.",
    });

    expect(cut).toMatchObject({ kind: "event", cutItem: { id: "c-4" } });
    expect(whole).toMatchObject({
      kind: "event",
      card: { payload: { id: "c-4", body: "First and last." } },
    });
    expect(whole).not.toHaveProperty("bodyNote");
    expect(whole).not.toHaveProperty("cutItem");
  });

  test("a body read whole that its author edited since carries the edit's mark as its note", () => {
    const payload = wireEvent("comment.created", {
      id: "c-4",
      body: "First",
      body_truncated: true,
    });
    const mark = "edited 2026-09-10T00:00:00Z";

    const whole = renderDispatchPayload(payload, context({ topic: issueTopic }), {
      body: "First, then edited.",
      mark,
    });

    expect(whole).toMatchObject({
      kind: "event",
      card: { payload: { id: "c-4", body: "First, then edited." } },
      bodyNote: mark,
    });
    expect(whole).not.toHaveProperty("cutItem");
  });

  test("a session told every message drops no frame and reads another session's notice as the event's card", () => {
    const told = dispatchCardContext({ topic: issueTopic }, reader, undefined, {
      skipNothing: true,
    });
    const self = { kind: "session", id: reader };

    for (const payload of [
      wireEvent("comment.created", { id: "c-1", body: "hi" }, { quiet: true }),
      wireEvent("comment.created", { id: "c-1", body: "hi" }, { actor: self }),
      wireEvent("ask.follower_added", { ask_id: "ask-1", session_id: "ses_someone_else" }),
    ]) {
      expect(renderDispatchPayload(payload, context({ topic: issueTopic })), payload).toEqual({
        kind: "skip",
      });
      expect(renderDispatchPayload(payload, told).kind, payload).toBe("event");
    }
    expect(
      renderDispatchPayload(
        wireEvent("ask.follower_added", { ask_id: "ask-1", session_id: reader }),
        told
      ).kind
    ).toBe("notice");
  });
});

describe("readDispatchEvent", () => {
  const askReply = {
    id: "c-2",
    body: "Which pool size?",
    ask_id: "ask-1",
    ask_sessions: [reader, "session-c"],
  };

  test("a reply in an ask's thread reads its comment, and whether the reader owns the ask by the sessions it names", () => {
    const event = eventOf("comment.created", askReply);

    const owner = readDispatchEvent(event, reader, issueTopic);
    const other = readDispatchEvent(event, "session-b", issueTopic);

    expect(owner).toMatchObject({ event, sessionID: reader, topic: issueTopic, ownsAsk: true });
    expect(owner.comment).toMatchObject({ id: "c-2", ask_id: "ask-1" });
    expect(other.ownsAsk).toBe(false);
  });

  test("ownership is unknown for a reply that carries no ask sessions, and for a comment in no ask's thread", () => {
    const { ask_sessions: _sessions, ...older } = askReply;

    expect(readDispatchEvent(eventOf("comment.created", older), reader, issueTopic).ownsAsk).toBe(
      undefined
    );
    expect(
      readDispatchEvent(
        eventOf("comment.created", { id: "c-1", body: "hi", ask_id: null }),
        reader,
        issueTopic
      ).ownsAsk
    ).toBeUndefined();
  });

  test("an event that is no comment.created reads no comment", () => {
    const reading = readDispatchEvent(eventOf("comment.edited", askReply), reader, issueTopic);

    expect(reading.comment).toBeUndefined();
    expect(reading.ownsAsk).toBeUndefined();
  });
});

describe("targetedDelivery", () => {
  const message = eventFrame(verdict("targeted message"));
  const comment = eventFrame(verdict("targeted comment"));
  const messageID = "11111111-1111-4111-8111-111111111111";

  test("a targeted message is a message delivery, with the command that answers it on its issue", () => {
    expect(targetedDelivery(message.event, message.delivery)).toEqual({
      delivery: {
        resource: "message",
        id: messageID,
        attempt: 1,
        mode: "btw",
        replyFields: {},
        issueKey: "CORE-1",
        body: "Can this ship?",
      },
      reply: { command: `dispatch message --issue CORE-1 --body ... --in-reply-to ${messageID}` },
    });
  });

  test("a person's direct message, on no issue, is answered by the message it threads under alone", () => {
    const direct = eventFrame(verdict("conversation message"));

    expect(targetedDelivery(direct.event, direct.delivery)).toMatchObject({
      delivery: { resource: "message", issueKey: null, mode: "steer", body: "Look at the build." },
      reply: { command: `dispatch message --body ... --in-reply-to ${messageID}` },
    });
  });

  test("a message cut short, and one copy of a broadcast, say so on the delivery", () => {
    const wire = JSON.parse(verdict("targeted message")) as {
      event: { payload: Record<string, unknown> };
    };
    wire.event.payload["body_truncated"] = true;
    wire.event.payload["broadcast_id"] = "broadcast-1";
    const frame = eventFrame(JSON.stringify(wire));

    expect(targetedDelivery(frame.event, frame.delivery)?.delivery).toMatchObject({
      bodyTruncated: true,
      broadcastId: "broadcast-1",
    });
  });

  test("a targeted comment is a comment delivery addressed by the delivery's own comment and target, with no command of its own", () => {
    expect(targetedDelivery(comment.event, comment.delivery)).toEqual({
      delivery: {
        resource: "comment",
        id: messageID,
        attempt: 1,
        mode: "steer",
        replyFields: { target: "session:ses_target" },
        issueKey: "CORE-1",
        body: "@ses_target please look",
      },
    });
  });

  test("a delivery of the other resource, no delivery, and any other event are no delivery", () => {
    expect(targetedDelivery(message.event, comment.delivery)).toBeUndefined();
    expect(targetedDelivery(comment.event, message.delivery)).toBeUndefined();
    expect(targetedDelivery(message.event, undefined)).toBeUndefined();
    expect(targetedDelivery(eventOf("ask.opened", openAsk), message.delivery)).toBeUndefined();
  });
});

describe("dispatchReaderStanding", () => {
  const { A, B } = askReplies.sessions;
  const first = askReplies.copies.find((copy) => copy.reader === "A");
  if (first === undefined) throw new Error("the fixture holds no copy for A");
  const askReply = eventFrame(first.envelope.payload).event;
  const answersTheAsk = {
    command: `dispatch comment --issue ${askReplies.issue_key} --body ... --reply-to-ask ${askReplies.ask_id}`,
  };
  const targetedComment = eventFrame(verdict("targeted comment"));
  const mention = targetedDelivery(targetedComment.event, targetedComment.delivery);

  test("a reply on the session's own ask is a reply on its ask, with the command that answers the ask", () => {
    expect(
      dispatchReaderStanding(readDispatchEvent(askReply, A, first.topic), first.topic, undefined)
    ).toEqual({ relation: "replied on your ask", reply: answersTheAsk, namedAs: undefined });
  });

  test("a reply on another session's ask is a comment on an issue, with no command that answers the ask", () => {
    const topic = `notifications.agent.${B}`;

    expect(dispatchReaderStanding(readDispatchEvent(askReply, B, topic), topic, undefined)).toEqual(
      { relation: "commented on an issue", reply: undefined, namedAs: undefined }
    );
  });

  test("a mention of a session that does not own the ask keeps the command that answers the ask", () => {
    const topic = `notifications.agent.${B}`;

    expect(dispatchReaderStanding(readDispatchEvent(askReply, B, topic), topic, mention)).toEqual({
      relation: "mentioned you",
      reply: answersTheAsk,
      namedAs: undefined,
    });
  });

  test("an answer that names the session, or the role whose topic carried it, gives the command that replies in the ask's thread", () => {
    const named = eventOf("ask.answered", {
      ...answeredAsk,
      named_targets: [`session:${reader}`, "role:legion-reviewer"],
    });
    const replyInThread = {
      command: "dispatch comment --issue DSP-1 --body ... --reply-to-ask ask-1",
    };

    expect(dispatchReaderStanding(readDispatchEvent(named, reader, own), own, undefined)).toEqual({
      relation: undefined,
      reply: replyInThread,
      namedAs: `session:${reader}`,
    });
    expect(
      dispatchReaderStanding(
        readDispatchEvent(named, "ses_holder", roleTopic),
        roleTopic,
        undefined
      )
    ).toEqual({ relation: undefined, reply: replyInThread, namedAs: "role:legion-reviewer" });
  });

  test("an answer that names neither the session nor its role gives no command", () => {
    const answer = eventOf("ask.answered", { ...answeredAsk, named_targets: ["session:other"] });

    expect(dispatchReaderStanding(readDispatchEvent(answer, reader, own), own, undefined)).toEqual({
      relation: undefined,
      reply: undefined,
      namedAs: undefined,
    });
  });

  test("a comment in no ask's thread gives the command that replies under it, and a targeted message the one that answers it", () => {
    const comment = eventOf("comment.created", { id: "comment-1", body: "Please update this." });
    const message = eventFrame(verdict("targeted message"));
    const delivered = targetedDelivery(message.event, message.delivery);

    expect(
      dispatchReaderStanding(readDispatchEvent(comment, reader, issueTopic), issueTopic, undefined)
    ).toEqual({
      relation: undefined,
      reply: { command: "dispatch comment --issue DSP-1 --body ... --reply-to comment-1" },
      namedAs: undefined,
    });
    expect(
      dispatchReaderStanding(readDispatchEvent(message.event, reader, own), own, delivered).reply
    ).toEqual(delivered?.reply);
  });
});

describe("dispatchCardPayload", () => {
  const uncorrelated = { correlated: false, issuedAt: undefined, toReader: false };

  test("an ask's opening names its ask by ref ahead of its record when the envelope is uncorrelated, and not when it is", () => {
    const reading = readDispatchEvent(eventOf("ask.opened", openAsk), reader, issueTopic);

    const named = dispatchCardPayload(reading, uncorrelated);
    const correlated = dispatchCardPayload(reading, { ...uncorrelated, correlated: true });

    expect(Object.keys(named)[0]).toBe("ask");
    expect(named).toEqual({
      ask: "dispatch://DSP-1/ask/ask-1",
      question: "The service needs a public API. Which approach should we use?",
      options: ["JSON API", "MCP API"],
    });
    expect(correlated).toEqual({
      question: "The service needs a public API. Which approach should we use?",
      options: ["JSON API", "MCP API"],
    });
  });

  test("a reply in an ask's thread shows whose move it is to the ask's own sessions alone", () => {
    const event = eventOf("comment.created", {
      id: "c-2",
      body: "Which pool size?",
      ask_id: "ask-1",
      ask_question: "Which database?",
      ask_state: "open",
      ask_waiting_on: "agent",
      ask_sessions: [reader],
    });
    const correlated = { ...uncorrelated, correlated: true };

    expect(dispatchCardPayload(readDispatchEvent(event, reader, issueTopic), correlated)).toEqual({
      comment: "c-2",
      question: "Which database?",
      reply: "Which pool size?",
      state: "open",
      waiting_on: "agent",
    });
    expect(
      dispatchCardPayload(readDispatchEvent(event, "session-b", issueTopic), correlated)
    ).toEqual({
      comment: "c-2",
      question: "Which database?",
      reply: "Which pool size?",
      state: "open",
    });
  });

  test("any other event shows its payload without Dispatch's bookkeeping, and a target naming the session by the card's to: alone", () => {
    const event = eventOf("comment.created", {
      id: "c-1",
      body: "Please update this.",
      target: `session:${reader}`,
      deliveries: [{ target: "session:x" }],
      rank: "0|hzzzzz:",
      resolved: false,
    });
    const reading = readDispatchEvent(event, reader, issueTopic);

    expect(dispatchCardPayload(reading, { ...uncorrelated, toReader: true })).toEqual({
      payload: { id: "c-1", body: "Please update this." },
    });
    expect(dispatchCardPayload(reading, uncorrelated)).toEqual({
      payload: { id: "c-1", body: "Please update this.", target: `you (session:${reader})` },
    });
  });

  test("a payload whose every field states nothing lays out nothing", () => {
    const reading = readDispatchEvent(
      eventOf("issue.updated", { title: "", labels: [], route: null }),
      reader,
      issueTopic
    );

    expect(dispatchCardPayload(reading, uncorrelated)).toEqual({});
  });
});

describe("dispatchCardActor", () => {
  test("a session's origin is cut to its title, and goes whole when it holds none", () => {
    const session = {
      kind: "session",
      id: "ses_a",
      origin: { session_title: "Fix the widget build", host: "omp", machine: "m-1", pane: "%3" },
    };
    const event = eventOf("comment.created", { id: "c-1" }, { actor: session });
    const untitled = eventOf(
      "comment.created",
      { id: "c-1" },
      { actor: { ...session, origin: { host: "omp" } } }
    );

    expect(dispatchCardActor(event.actor)).toEqual({
      kind: "session",
      id: "ses_a",
      origin: { session_title: "Fix the widget build" },
    });
    expect(dispatchCardActor(untitled.actor)).toEqual({ kind: "session", id: "ses_a" });
  });

  test("an actor with no origin is written as it is", () => {
    const event = eventOf("comment.created", { id: "c-1" });

    expect(dispatchCardActor(event.actor)).toBe(event.actor);
  });
});

describe("dispatchPayloadSessions", () => {
  test("an ask event names the session that asked it, and a person's ask names none", () => {
    const asker = "01a03333-4444-7555-6666-777777777777";
    const bySession = eventOf("ask.answered", {
      ...answeredAsk,
      author: { kind: "session", id: asker },
    });

    expect(dispatchPayloadSessions(readDispatchEvent(bySession, reader, own))).toEqual([asker]);
    expect(
      dispatchPayloadSessions(readDispatchEvent(eventOf("ask.answered", answeredAsk), reader, own))
    ).toEqual([]);
  });

  test("a reply in an ask's thread names the ask's own sessions, and any other event none", () => {
    const reply = eventOf("comment.created", {
      id: "c-2",
      body: "Which?",
      ask_id: "ask-1",
      ask_sessions: ["session-a", "session-c"],
    });

    expect(dispatchPayloadSessions(readDispatchEvent(reply, reader, own))).toEqual([
      "session-a",
      "session-c",
    ]);
    expect(
      dispatchPayloadSessions(
        readDispatchEvent(eventOf("message.created", { id: "m-1", body: "hi" }), reader, own)
      )
    ).toEqual([]);
  });
});

describe("eventPictures", () => {
  const shot = "dispatch://DSP-1/artifact/shot-png@v1";

  test("a message's body, an answer's text and a resolution's reason carry the pictures they embed", () => {
    expect(
      eventPictures(eventOf("message.created", { id: "m-1", body: `See ![s](${shot})` }))
    ).toEqual([shot]);
    expect(
      eventPictures(
        eventOf("ask.answered", {
          ...answeredAsk,
          answer: { ...answeredAsk.answer, text: `![s](${shot})` },
        })
      )
    ).toEqual([shot]);
    expect(
      eventPictures(
        eventOf("ask.resolved", {
          ...openAsk,
          resolution: { kind: "declined", reason: `![s](${shot})` },
        })
      )
    ).toEqual([shot]);
  });

  test("a text that only names a picture, or shows one from another website, carries none", () => {
    expect(
      eventPictures(
        eventOf("comment.created", {
          id: "c-1",
          body: `The picture is at ${shot}, and here is another: ![x](https://example.com/x.png)`,
        })
      )
    ).toEqual([]);
  });
});

describe("dispatchCutBody", () => {
  test("a body carried in part earns the note that names the route answering it whole, and the item to read", () => {
    expect(
      dispatchCutBody(
        eventOf("comment.created", { id: "c-4", body: "First", body_truncated: true })
      )
    ).toEqual({
      bodyNote: "the body is its first part only; read it whole with GET /api/v2/comments/c-4",
      cutItem: { resource: "comment", id: "c-4", issueKey: "DSP-1" },
    });
  });

  test("an event too large for the bus earns the note that it carries no body", () => {
    expect(
      dispatchCutBody(
        eventOf("message.created", { id: "m-1", payload_omitted: true }, { issue_key: null })
      )
    ).toEqual({
      bodyNote:
        "this event carries no body: it was too large for the bus; read it whole with GET /api/v2/messages/m-1",
      cutItem: { resource: "message", id: "m-1", issueKey: null },
    });
  });

  test("a cut body that names no item earns the note alone", () => {
    expect(
      dispatchCutBody(eventOf("comment.created", { body: "First", body_truncated: true }))
    ).toEqual({ bodyNote: "the body is its first part only" });
  });

  test("a body carried whole earns neither", () => {
    expect(dispatchCutBody(eventOf("comment.created", { id: "c-4", body: "All of it." }))).toEqual(
      {}
    );
  });

  test("a body carried whole earns the mark of an edit or a delete since as its note, and a cut body its own note", () => {
    const mark = "Deleted by user alice at 2026-09-10T00:00:00Z";

    expect(dispatchCutBody(eventOf("comment.created", { id: "c-4", body: "" }), mark)).toEqual({
      bodyNote: mark,
    });
    expect(
      dispatchCutBody(
        eventOf("comment.created", { id: "c-4", body: "First", body_truncated: true }),
        mark
      )
    ).toEqual({
      bodyNote: "the body is its first part only; read it whole with GET /api/v2/comments/c-4",
      cutItem: { resource: "comment", id: "c-4", issueKey: "DSP-1" },
    });
  });
});

describe("humanEditTrailer", () => {
  const edit = {
    artifact_id: "artifact-1",
    name: "spec.md",
    from_version: 4,
    to_version: 7,
    editors: ["person@example.com"],
    diff: "--- previous\n+++ current\n@@ -1 +1 @@\n-The export runs at 02:00 UTC.\n+The export runs at 04:00 UTC.\n",
    diff_truncated: false,
  };

  test("a person's edit is followed by its diff as a fenced block, which says when the diff was cut", () => {
    expect(humanEditTrailer(eventOf("artifact.human_edited", edit))).toBe(
      `\`\`\`diff\n${edit.diff}\`\`\``
    );
    expect(
      humanEditTrailer(eventOf("artifact.human_edited", { ...edit, diff_truncated: true }))
    ).toBe(`\`\`\`diff\n${edit.diff}\`\`\`\n(diff cut at 4,096 bytes)`);
  });

  test("any other event, and an edit its schema does not read, is followed by nothing", () => {
    expect(humanEditTrailer(eventOf("artifact.version", { artifact_id: "artifact-1" }))).toBe("");
    expect(humanEditTrailer(eventOf("artifact.human_edited", { diff: 5 }))).toBe("");
  });
});

describe("dispatchEventCard", () => {
  test("a direct message on the session's inbox names no owner and no target, and is the delivery the frame requests", () => {
    const frame = eventFrame(verdict("conversation message"));
    const inbox = "notifications.agent.ses_target";

    const card = dispatchEventCard(frame, context({ topic: inbox }, inbox, "ses_target"));

    expect(card.card).toEqual({
      type: "message.created",
      attempt: 1,
      actor: { kind: "user", id: "alice" },
      payload: { id: "11111111-1111-4111-8111-111111111111", body: "Look at the build." },
    });
    expect(card.delivery).toMatchObject({ resource: "message", issueKey: null, mode: "steer" });
    expect(card.targetedPost).toEqual({
      attempt: 1,
      message: "11111111-1111-4111-8111-111111111111",
    });
    expect(card.reply).toEqual({
      command: "dispatch message --body ... --in-reply-to 11111111-1111-4111-8111-111111111111",
    });
    expect(card.actor).toEqual({ kind: "user", id: "alice" });
    expect(card.inReplyTo).toBeUndefined();
  });

  test("the card names the actor with its session's origin cut to the title, and the host gets the actor whole", () => {
    const actor = {
      kind: "session",
      id: "ses_a",
      origin: { session_title: "Fix the widget build", host: "omp", machine: "m-1", pane: "%3" },
    };
    const frame = eventFrame(wireEvent("comment.created", { id: "c-1", body: "Done." }, { actor }));

    const card = dispatchEventCard(frame, context({ topic: own }, own));

    expect(card.card.actor).toEqual({
      kind: "session",
      id: "ses_a",
      origin: { session_title: "Fix the widget build" },
    });
    expect(card.actor).toEqual(actor);
  });

  test("a correlated answer names its ask by ref through re: alone, and the card says the answer named the session", () => {
    const frame = eventFrame(
      wireEvent("ask.answered", { ...answeredAsk, named_targets: [`session:${reader}`] })
    );

    const card = dispatchEventCard(frame, context({ topic: own, in_reply_to: "ask-1" }, own));

    expect(card.inReplyTo).toBe("dispatch://DSP-1/ask/ask-1");
    expect(card.card).not.toHaveProperty("ask");
    expect(card.card).toMatchObject({
      owner: "DSP-1",
      type: "ask.answered",
      named: `the answer names you (session:${reader})`,
      question: "The service needs a public API. Which approach should we use?",
      answer: "JSON API - Use JSON.",
    });
  });

  test("a document's event names the document the subject names, and carries its cut body's note, item and pictures", () => {
    const shot = "dispatch://CORE/artifact/shot-png@v1";
    const frame = eventFrame(
      wireEvent(
        "comment.created",
        { id: "c-4", body: `See ![s](${shot})`, body_truncated: true },
        { issue_key: null, project: "CORE" }
      )
    );
    const subject = "notifications.dispatch.document.CORE.spec.comment.created";

    const card = dispatchEventCard(frame, context({ topic: own }, subject));

    expect(card.card.owner).toBe("CORE / spec");
    expect(card.bodyNote).toBe(
      "the body is its first part only; read it whole with GET /api/v2/comments/c-4"
    );
    expect(card.cutItem).toEqual({ resource: "comment", id: "c-4", issueKey: null });
    expect(card.pictures).toEqual([shot]);
    expect(card.trailer).toBe("");
  });
});

describe("envelopeMessage", () => {
  test("a JSON payload apart from its summary is the message, laid out, beside the summary", () => {
    expect(
      envelopeMessage({ payload: '{"kind":"notice","count":3}', payload_summary: "notice" })
    ).toEqual({
      summary: "notice",
      message: { kind: "notice", count: 3 },
    });
  });

  test("a payload that is its summary is the summary alone", () => {
    expect(envelopeMessage({ payload: "hello", payload_summary: "hello" })).toEqual({
      summary: "hello",
    });
  });

  test("a text whose head is its summary, cut with an ellipsis or not, is the message alone", () => {
    const head = "A".repeat(159);
    const text = `${head}B long first line.\n\nSecond paragraph.`;

    expect(envelopeMessage({ payload: text, payload_summary: `${head}…` })).toEqual({
      message: text,
    });
    expect(envelopeMessage({ payload: text, payload_summary: head })).toEqual({ message: text });
  });

  test("a payload that is no JSON is its text, and an envelope that gives no summary says unknown", () => {
    expect(envelopeMessage({ payload: "plain words" })).toEqual({
      summary: "unknown",
      message: "plain words",
    });
    expect(envelopeMessage({ payload: '{"a":1}' })).toEqual({
      summary: "unknown",
      message: { a: 1 },
    });
    expect(envelopeMessage({})).toEqual({ summary: "unknown" });
  });
});

describe("foreignSessionNamed", () => {
  const sender = "01a0bbbb-cccc-7ddd-eeee-0123456789ab";
  const foreign = "01a0cccc-dddd-7eee-ffff-0123456789ab";
  const another = "01a0dddd-eeee-7fff-aaaa-0123456789ab";

  test("a session the payload names that is not the sender is the foreign session", () => {
    expect(
      foreignSessionNamed({ source_session: sender, payload: `Ask ${foreign} for it.` }, reader, [])
    ).toBe(foreign);
  });

  test("the sender, the reader and the sessions the event's own payload names are no foreign session", () => {
    const envelope = {
      source_session: sender,
      payload_summary: `From ${sender} to ${reader}`,
      payload: `${sender} asked ${reader}; ${foreign} owns the ask.`,
    };

    expect(foreignSessionNamed(envelope, reader, [foreign])).toBeUndefined();
    expect(foreignSessionNamed(envelope, reader, [])).toBe(foreign);
  });

  test("the summary is read before the payload, and the first session that is not exempt is the one", () => {
    expect(
      foreignSessionNamed(
        {
          source_session: sender,
          payload_summary: `About ${another}`,
          payload: `About ${foreign}`,
        },
        reader,
        []
      )
    ).toBe(another);
    expect(
      foreignSessionNamed(
        { source_session: sender, payload: `${sender}, then ${foreign}` },
        reader,
        []
      )
    ).toBe(foreign);
  });

  test("an id that is no session's names no foreign session", () => {
    expect(
      foreignSessionNamed(
        { payload: "11111111-1111-4111-8111-111111111111 and ses_target" },
        reader,
        []
      )
    ).toBeUndefined();
  });
});

describe("inboundCardRecord", () => {
  const sender = "01a0bbbb-cccc-7ddd-eeee-0123456789ab";
  const agent: InboundEnvelope = {
    event_id: "evt-1",
    source: "agent",
    source_session: sender,
    topic: own,
    issued_at: 1_767_225_601_000,
    payload_summary: "hello",
    payload: "hello",
    sender: { title: "Reviewer", roles: ["legion-reviewer"] },
  };
  const agentContext = context(agent);
  const hints = {
    reply_with: {
      tool: "envoy_send",
      args: { session_id: sender, in_reply_to: "evt-1", message: "..." },
    },
    reply_role: {
      tool: "envoy_publish",
      args: { topic: "notifications.role.legion-reviewer", message: "..." },
    },
  };

  test("a sender that wants no reply gets neither reply hint, and one that invites a reply gets both", () => {
    const noReply = inboundCardRecord(
      { ...agent, expects_reply: false },
      agentContext,
      [],
      undefined
    );

    expect(noReply.expects_reply).toBe(false);
    expect(noReply).not.toHaveProperty("reply_with");
    expect(noReply).not.toHaveProperty("reply_role");
    for (const expects_reply of ["optional", "required"] as const) {
      expect(
        inboundCardRecord({ ...agent, expects_reply }, agentContext, [], undefined)
      ).toMatchObject({
        expects_reply,
        ...hints,
      });
    }
    expect(inboundCardRecord(agent, agentContext, [], undefined)).toMatchObject(hints);
  });

  test("a Dispatch event's own reply command is withheld when its sender wants no reply", () => {
    const payload = wireEvent("comment.created", { id: "comment-1", body: "hi" });
    const envelope: InboundEnvelope = {
      event_id: "d-1",
      source: "dispatch",
      topic: issueTopic,
      payload,
    };
    const event = renderDispatchPayload(payload, context(envelope));
    if (event.kind !== "event") throw new Error(`read no event card: ${event.kind}`);

    expect(inboundCardRecord(envelope, context(envelope), [], event).reply_with).toEqual({
      command: "dispatch comment --issue DSP-1 --body ... --reply-to comment-1",
    });
    expect(
      inboundCardRecord({ ...envelope, expects_reply: false }, context(envelope), [], event)
    ).not.toHaveProperty("reply_with");
  });

  test("a card writes its fields in one order", () => {
    const record = inboundCardRecord(
      {
        ...agent,
        source: "weird",
        payload_summary: "a note",
        payload: `{"names":"${"01a0cccc-dddd-7eee-ffff-0123456789ab"}"}`,
        kept_at: 1_767_225_600_000,
        expires_at: 1_767_225_700_000,
        urgency: "high",
        expects_reply: "optional",
        in_reply_to: "evt-0",
        supersedes: "evt-00",
      },
      agentContext,
      ["issued_at"],
      undefined
    );

    expect(Object.keys(record)).toEqual([
      "to",
      "from",
      "at",
      "id",
      "kept_at",
      "by",
      "urgency",
      "expects_reply",
      "re",
      "supersedes",
      "reply_role",
      "summary",
      "message",
      "note",
      "unrecognised",
    ]);
    expect(record).toMatchObject({
      to: `you (${reader})`,
      from: `${sender} (Reviewer)`,
      at: "2026-01-01T00:00:01Z",
      kept_at: "2026-01-01T00:00:00Z",
      by: "2026-01-01T00:01:40Z",
      note: `body names session 01a0cccc-dddd-7eee-ffff-0123456789ab; the sender is ${sender}`,
      unrecognised: "issued_at, source=weird",
    });
  });

  test("a source the card could not read is named once, and a source it does not know by its value", () => {
    expect(
      inboundCardRecord({ ...agent, source: "unknown" }, agentContext, ["source"], undefined)
        .unrecognised
    ).toBe("source");
    expect(
      inboundCardRecord({ ...agent, source: "weird" }, agentContext, [], undefined).unrecognised
    ).toBe("source=weird");
    expect(inboundCardRecord(agent, agentContext, [], undefined)).not.toHaveProperty(
      "unrecognised"
    );
  });

  test("a Dispatch envelope that shows no event names its payload unrecognised, and lays out its summary only when it carries no payload", () => {
    const dispatch: InboundEnvelope = {
      event_id: "d-1",
      source: "dispatch",
      payload_summary: "DSP-1 ask answered",
    };

    const unread = inboundCardRecord({ ...dispatch, payload: "not json" }, context(dispatch), [], {
      kind: "unrecognised",
    });
    const empty = inboundCardRecord(dispatch, context(dispatch), [], undefined);

    expect(unread).toMatchObject({ unrecognised: "payload" });
    expect(unread).not.toHaveProperty("summary");
    expect(unread).not.toHaveProperty("message");
    expect(unread).not.toHaveProperty("dispatch");
    expect(empty).toMatchObject({ summary: "DSP-1 ask answered", unrecognised: "payload" });
  });

  test("for a session told every message, a Dispatch envelope that shows no event lays out its topic, summary and text", () => {
    const dispatch: InboundEnvelope = {
      event_id: "d-1",
      source: "dispatch",
      topic: issueTopic,
      payload_summary: "DSP-1 ask answered",
      payload: "not json",
    };
    const told = dispatchCardContext(dispatch, reader, undefined, { skipNothing: true });

    const record = inboundCardRecord(dispatch, told, [], { kind: "unrecognised" });

    expect(record).toMatchObject({
      topic: issueTopic,
      summary: "DSP-1 ask answered",
      text: "not json",
      unrecognised: "payload",
    });
    expect(record).not.toHaveProperty("dispatch");
  });

  test("a Dispatch event's card holds its block, the ref of the thread it continues and its cut body's note", () => {
    const payload = wireEvent("message.created", {
      id: "m-2",
      body: "Ship it",
      body_truncated: true,
    });
    const envelope: InboundEnvelope = {
      event_id: "d-1",
      source: "dispatch",
      topic: issueTopic,
      in_reply_to: "message-1",
      payload_summary: "Dispatch update",
      payload,
    };
    const event = renderDispatchPayload(payload, context(envelope));
    if (event.kind !== "event") throw new Error(`read no event card: ${event.kind}`);

    const record = inboundCardRecord(envelope, context(envelope), [], event);

    expect(record).toMatchObject({
      re: "dispatch://DSP-1/message/message-1",
      dispatch: event.card,
      body_note: "the body is its first part only; read it whole with GET /api/v2/messages/m-2",
    });
    expect(record).not.toHaveProperty("summary");
  });
});

describe("inboundCardBound", () => {
  test("a card holds at least the hub's largest frame", () => {
    expect(inboundCardBound('{"source":"agent"}', undefined)).toBe(INBOUND_CARD_MAX_BYTES);
    expect(inboundCardBound('{"source":"agent"}', "a short body")).toBe(INBOUND_CARD_MAX_BYTES);
  });

  test("a card holds twice the frame, and twice a body read whole as the card writes it, when that is more", () => {
    const raw = "x".repeat(600_000);
    const controls = "\u0001".repeat(100_000);

    expect(inboundCardBound(raw, undefined)).toBe(1_200_000);
    expect(inboundCardBound("{}", "y".repeat(600_000))).toBe(2 * (2 + 600_000));
    expect(inboundCardBound(raw, controls)).toBe(2 * (600_000 + 6 * 100_000));
  });
});

describe("encodeInboundCard", () => {
  const head = { from: "sender", at: "unknown", id: "evt-1" };

  test("a card within its bound is the record laid out, with no reason to show the payload as text", () => {
    const message = { kind: "notice", items: [1, 2, 3] };

    const text = encodeInboundCard({ ...head, message }, JSON.stringify(message), 4_096);

    expect(decode(text.card)).toEqual({ envoy: { ...head, message } });
    expect(text).not.toHaveProperty("payloadShownAsText");
  });

  test("a layout over the bound shows the payload as the text its sender sent, and says why", () => {
    const message = { kind: "notice", items: Array.from({ length: 40 }, (_, index) => index) };
    const payload = JSON.stringify(message);

    const text = encodeInboundCard({ ...head, summary: "notice", message }, payload, 96);

    expect(text.payloadShownAsText).toBe("its layout is larger than the 96 bytes a card holds");
    expect(decode(text.card)).toEqual({ envoy: { ...head, summary: "notice", message: payload } });
  });

  test("a payload too deep for the encoder is shown as its text, with what the encoder threw", () => {
    const text = encodeInboundCard(
      { ...head, message: parseFrameJSON(objectChainPastTheEncoder) },
      objectChainPastTheEncoder,
      inboundCardBound(objectChainPastTheEncoder, undefined)
    );

    expect(text.payloadShownAsText).toBeString();
    expect(text.payloadShownAsText).not.toContain("layout is larger");
    expect(decode(text.card)).toEqual({ envoy: { ...head, message: objectChainPastTheEncoder } });
  });

  test("a throw the payload is not behind is thrown", () => {
    expect(() =>
      encodeInboundCard(
        { ...head, message: parseFrameJSON(objectChainPastTheEncoder) },
        undefined,
        INBOUND_CARD_MAX_BYTES
      )
    ).toThrow();
  });

  test("a message that is text is not held to the bound", () => {
    const words = "A line of a long review.\n".repeat(20);

    const text = encodeInboundCard({ ...head, message: words }, words, 96);

    expect(text).not.toHaveProperty("payloadShownAsText");
    expect(decode(text.card)).toEqual({ envoy: { ...head, message: words } });
  });

  test("a Dispatch block over the bound is shown as its JSON text", () => {
    const deep = parseFrameJSON(`${'{"a":'.repeat(300)}1${"}".repeat(300)}`);
    const dispatch = { owner: "DSP-1", type: "widget.noted", actor: person, payload: deep };

    const text = encodeInboundCard({ ...head, dispatch }, "the frame's payload", 8_192);

    expect(text.payloadShownAsText).toBe("its layout is larger than the 8192 bytes a card holds");
    expect(decode(text.card)).toEqual({ envoy: { ...head, dispatch: JSON.stringify(dispatch) } });
    expect(Buffer.byteLength(text.card)).toBeLessThanOrEqual(8_192);
  });
});
