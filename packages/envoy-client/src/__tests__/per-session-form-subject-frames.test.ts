import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { type ConsumerFrame, createConsumerDelivery } from "../consumer-delivery";
import { renderInbound } from "../delivery";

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

const scopeHeader = "Envoy-Scope-Subject";

function onScope(frame: RecordedFrame): RecordedFrame {
  const { [scopeHeader]: scope, ...headers } = frame.headers;
  if (scope === undefined) throw new Error("the fixture's frame carries no scope header");
  return { headers: { ...headers, "Envoy-Subject": scope }, data: frame.data };
}

test("a frame relayed on the per-session form that names the session is taken as its own and renders as on its agent subject", () => {
  const frames = fixture.frames.map(onScope);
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
    delivery.receive({
      data: frame.data,
      headers: { get: (name) => frame.headers[name] },
      reply: `_INBOX.forms.${index}`,
    });
  });
  delivery.close();

  expect(handed.map((frame) => [frame.subject, frame.data])).toEqual(
    fixture.frames.map((frame) => [frame.headers[scopeHeader], frame.data])
  );
  for (const answered of replies) expect(answered).toEqual(["received", "done"]);
  const own = `notifications.agent.${fixture.session}`;
  for (const frame of handed) {
    const rendered = renderInbound(frame.data, fixture.session, frame.subject);
    expect([rendered.skip, rendered.content], frame.subject).toEqual([
      false,
      renderInbound(frame.data, fixture.session, own).content,
    ]);
  }
});
