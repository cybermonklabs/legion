import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { decode } from "@toon-format/toon";
import { renderInbound } from "../delivery";
import { frameIdentity } from "../host/frame-identity";
import { heldAs, repeats, STILL_HELD } from "../host/identity";

interface NoticeCase {
  readonly name: string;
  readonly session: string;
  readonly subject: string;
  readonly stream_seq: number;
  readonly size: number;
  readonly event_id: string;
  readonly topic: string;
  readonly repo: string;
  readonly trace_id: string;
  readonly bare: boolean;
  readonly notice: string;
}

interface NoticeCard {
  readonly envoy: {
    readonly id?: unknown;
    readonly summary?: unknown;
    readonly message?: Record<string, unknown>;
    readonly unrecognised?: unknown;
  };
}

const fixture = JSON.parse(
  readFileSync(
    new URL("../../../contracts/fixtures/relay-too-large-notice.json", import.meta.url),
    "utf8"
  )
) as { readonly cases: readonly NoticeCase[] };

describe("the relay's notice of a message too large to relay", () => {
  test("the fixture holds the full notice and the bare one", () => {
    expect(fixture.cases.map((notice) => `${notice.name}:${notice.bare}`).sort()).toEqual([
      "bare:true",
      "full:false",
    ]);
  });

  test("a notice that the listener makes again for another copy of the same message is a repeat, and one for another message is not", () => {
    const full = fixture.cases.find(({ bare }) => !bare);
    if (full === undefined) throw new Error("the fixture holds no full notice");
    const { session, subject } = full;
    const again = (eventId: string) => {
      const envelope = JSON.parse(full.notice);
      const payload = JSON.parse(envelope.payload);
      return JSON.stringify({
        ...envelope,
        event_id: "the-second-notice",
        dedupe_key: "envoy.too_large.the-second-notice",
        source_event_id: eventId,
        payload: JSON.stringify({ ...payload, stream_seq: payload.stream_seq + 1 }),
      });
    };
    const identityOf = (raw: string) =>
      frameIdentity(session, renderInbound(raw, session, subject), "mail:1");
    const shown = heldAs(identityOf(full.notice), STILL_HELD);
    expect(repeats(shown, identityOf(again(full.event_id)), 0)).toBe(true);
    expect(repeats(shown, identityOf(again("another-event")), 0)).toBe(false);
  });

  for (const notice of fixture.cases) {
    test(`renders the ${notice.name} notice as a card that says what was not delivered`, () => {
      const rendered = renderInbound(notice.notice, notice.session, notice.subject);
      expect(rendered.skip).toBe(false);
      const card = decode(rendered.content) as unknown as NoticeCard;
      expect(card.envoy.unrecognised).toBeUndefined();
      expect(String(card.envoy.summary).startsWith("a message too large to deliver:")).toBe(true);
      const message = card.envoy.message;
      expect(message).toBeDefined();
      expect(message?.["reason"]).toBe("too_large");
      expect(message?.["stream_seq"]).toBe(notice.stream_seq);
      expect(message?.["size"]).toBe(notice.size);
      expect(Number(message?.["frame_size"])).toBeGreaterThan(notice.size);
      expect(Number(message?.["max_payload"])).toBeGreaterThan(0);
      expect(Number(message?.["frame_size"])).toBeGreaterThan(Number(message?.["max_payload"]));
      if (notice.bare) {
        expect(message?.["original_topic"]).toBe(notice.subject);
        expect(message?.["event_id"]).toBeUndefined();
        expect(message?.["repo"]).toBeUndefined();
      } else {
        expect(message?.["original_topic"]).toBe(notice.topic);
        expect(message?.["event_id"]).toBe(notice.event_id);
        expect(message?.["repo"]).toBe(notice.repo);
        expect(String(card.envoy.summary)).toContain(notice.event_id);
      }
    });

    test(`keeps the ${notice.name} notice's own envelope fields`, () => {
      const rendered = renderInbound(notice.notice, notice.session, notice.subject);
      const envelope = rendered.envelope;
      expect(envelope?.source).toBe("envoy");
      expect(envelope?.topic).toBe(notice.bare ? notice.subject : notice.topic);
      expect(envelope?.dedupe_key?.startsWith("envoy.too_large.")).toBe(true);
      expect(envelope?.event_id).toBeDefined();
      const traceID = (envelope as Record<string, unknown> | undefined)?.["trace_id"];
      if (notice.bare) {
        expect(traceID).not.toBe(notice.trace_id);
      } else {
        expect(traceID).toBe(notice.trace_id);
      }
      const card = decode(rendered.content) as unknown as NoticeCard;
      expect(card.envoy.id).toBe(envelope?.event_id);
    });
  }
});
