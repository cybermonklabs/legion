import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { decode } from "@toon-format/toon";
import { type ConsumerFrame, createConsumerDelivery } from "../consumer-delivery";
import { renderInbound } from "../delivery";
import type { RelayMessage } from "../relay-frame";

// The frames the listener relayed to one session of its copy on each per-session form, recorded
// by the listener's TestEachPerSessionFormReachesOnlyTheSessionItNames (run 2). This file uses
// only what the client of the release before the forms has, so it runs, with the fixture, against
// that release's client too.
interface RecordedFrame {
  readonly headers: Readonly<Record<string, string>>;
  readonly data: string;
}

const fixture = JSON.parse(
  readFileSync(
    new URL("../../../contracts/fixtures/relayed-per-session-form-frames.json", import.meta.url),
    "utf8"
  )
) as { readonly session: string; readonly frames: readonly RecordedFrame[] };

interface Card {
  readonly envoy: {
    readonly to?: unknown;
    readonly from?: unknown;
    readonly summary?: unknown;
    readonly message?: unknown;
    readonly dispatch?: unknown;
    readonly unrecognised?: unknown;
  };
}

function relayed(): { readonly handed: ConsumerFrame[]; readonly replies: string[][] } {
  const handed: ConsumerFrame[] = [];
  const replies: string[][] = fixture.frames.map(() => []);
  const delivery = createConsumerDelivery({
    sessionID: fixture.session,
    host: {
      deliver(frame) {
        handed.push(frame);
        frame.done();
      },
      gap: () => undefined,
      log: () => undefined,
    },
    publish: (reply, body) => {
      replies[Number(reply.slice(reply.lastIndexOf(".") + 1))]?.push(body);
    },
    ledger: { delivered: () => false, liveFailed: async () => false },
    persist: () => true,
    every: () => () => undefined,
  });
  fixture.frames.forEach((frame, index) => {
    const message: RelayMessage = {
      data: frame.data,
      headers: { get: (name) => frame.headers[name] },
      reply: `_INBOX.forms.${index}`,
    };
    delivery.receive(message);
  });
  delivery.close();
  return { handed, replies };
}

function member(value: unknown, name: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, name) : undefined;
}

describe("the frames of a session's per-session forms", () => {
  const own = `notifications.agent.${fixture.session}`;

  test("the fixture holds a frame of Dispatch, of GitHub and of Envoy", () => {
    const sources = fixture.frames.map((frame) => member(JSON.parse(frame.data), "source"));
    expect([...new Set(sources)].sort()).toEqual(["dispatch", "envoy", "github"]);
  });

  test("the consumer delivery hands each frame to the host as the session's own, then answers it done", () => {
    const { handed, replies } = relayed();
    expect(handed.map((frame) => frame.data)).toEqual(fixture.frames.map((frame) => frame.data));
    for (const frame of handed) expect(frame.subject).toBe(own);
    for (const answered of replies) expect(answered).toEqual(["received", "done"]);
  });

  const { handed } = relayed();
  for (const recorded of fixture.frames) {
    const envelope: unknown = JSON.parse(recorded.data);
    const source = member(envelope, "source");
    test(`renders ${String(source)}'s ${String(member(envelope, "event_id"))} as a card to the session`, () => {
      const frame = handed.find((taken) => taken.data === recorded.data);
      if (frame === undefined) throw new Error("the consumer delivery did not hand the frame to the host");
      const rendered = renderInbound(frame.data, fixture.session, frame.subject);
      expect(rendered.skip).toBe(false);
      const card = decode(rendered.content) as unknown as Card;
      expect(card.envoy.to).toBe(`you (${fixture.session})`);
      expect(card.envoy.from).toBe(source);
      expect(card.envoy.unrecognised).toBeUndefined();
      if (source === "dispatch") {
        expect(card.envoy.dispatch).toBeDefined();
      } else if (source === "github") {
        expect(member(card.envoy.message, "repo")).toBe("acme/pub");
      } else {
        expect(card.envoy.summary).toBeDefined();
      }
    });
  }
});
