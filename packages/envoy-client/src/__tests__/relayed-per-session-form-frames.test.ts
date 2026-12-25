import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { decode } from "@toon-format/toon";
import { type ConsumerFrame, createConsumerDelivery } from "../consumer-delivery";
import { renderInbound } from "../delivery";
import type { RelayMessage } from "../relay-frame";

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

const scopeHeader = "Envoy-Scope-Subject";
const subjectHeader = "Envoy-Subject";

function twin(frame: RecordedFrame): RecordedFrame {
  const { [scopeHeader]: _scope, ...headers } = frame.headers;
  return { headers, data: frame.data };
}

function onScope(frame: RecordedFrame): RecordedFrame {
  const { [scopeHeader]: scope, ...headers } = frame.headers;
  if (scope === undefined) throw new Error("the fixture's frame carries no scope header");
  return { headers: { ...headers, [subjectHeader]: scope }, data: frame.data };
}

function relayed(frames: readonly RecordedFrame[] = fixture.frames): {
  readonly handed: ConsumerFrame[];
  readonly replies: string[][];
} {
  const handed: ConsumerFrame[] = [];
  const replies: string[][] = frames.map(() => []);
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
  frames.forEach((frame, index) => {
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

  test("each frame's twin without the scope header is handed and rendered as the frame is", () => {
    for (const frame of fixture.frames) expect(frame.headers[scopeHeader]).toBeDefined();
    const frames = relayed();
    const twins = relayed(fixture.frames.map(twin));
    expect(twins.handed.map((frame) => [frame.subject, frame.data])).toEqual(
      frames.handed.map((frame) => [frame.subject, frame.data])
    );
    expect(twins.replies).toEqual(frames.replies);
    frames.handed.forEach((frame, index) => {
      const taken = twins.handed[index];
      if (taken === undefined)
        throw new Error("the consumer delivery did not hand the twin to the host");
      const rendered = renderInbound(frame.data, fixture.session, frame.subject);
      const renderedTwin = renderInbound(taken.data, fixture.session, taken.subject);
      expect([renderedTwin.skip, renderedTwin.content]).toEqual([rendered.skip, rendered.content]);
    });
  });

  test("a frame relayed on the per-session form that names the session is taken as its own and renders as on its agent subject", () => {
    const { handed, replies } = relayed(fixture.frames.map(onScope));
    expect(handed.map((frame) => [frame.subject, frame.data])).toEqual(
      fixture.frames.map((frame) => [frame.headers[scopeHeader], frame.data])
    );
    for (const answered of replies) expect(answered).toEqual(["received", "done"]);
    for (const frame of handed) {
      const rendered = renderInbound(frame.data, fixture.session, frame.subject);
      expect([rendered.skip, rendered.content], frame.subject).toEqual([
        false,
        renderInbound(frame.data, fixture.session, own).content,
      ]);
    }
  });

  test("a hand-over copy whose scope names the previous session's subject is the session's own by its Envoy-Subject", () => {
    const direct = fixture.frames.find(
      (frame) => frame.headers[scopeHeader] === `notifications.dispatch.agent._.${fixture.session}`
    );
    if (direct === undefined) throw new Error("the fixture holds no frame of a direct message");
    const handOver: RecordedFrame = {
      headers: { ...direct.headers, [scopeHeader]: "notifications.agent.PRIV.ses_forms_prev" },
      data: direct.data,
    };
    const { handed, replies } = relayed([handOver]);
    expect(handed.map((frame) => [frame.subject, frame.data])).toEqual([[own, direct.data]]);
    expect(replies).toEqual([["received", "done"]]);
    const [taken] = handed;
    if (taken === undefined) throw new Error("the consumer delivery did not hand the copy over");
    const rendered = renderInbound(taken.data, fixture.session, taken.subject);
    expect(rendered.skip).toBe(false);
    const card = decode(rendered.content) as unknown as Card;
    expect([card.envoy.to, card.envoy.from]).toEqual([`you (${fixture.session})`, "dispatch"]);
  });

  const { handed } = relayed();
  for (const recorded of fixture.frames) {
    const envelope: unknown = JSON.parse(recorded.data);
    const source = member(envelope, "source");
    test(`renders ${String(source)}'s ${String(member(envelope, "event_id"))} as a card to the session`, () => {
      const frame = handed.find((taken) => taken.data === recorded.data);
      if (frame === undefined)
        throw new Error("the consumer delivery did not hand the frame to the host");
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
