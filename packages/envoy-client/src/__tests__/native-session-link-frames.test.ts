import { expect, test } from "bun:test";
import { SESSION } from "../../test/native/hub-bench";
import { linked } from "../../test/native/mail-link-bench";
import { readRequest, requestRightsFit, wireFaults } from "../../test/native/session-judge/wire";
import type { SessionRequest } from "../native/session";

const LEVEL = 0;
const CALLS: readonly SessionRequest[] = [
  {
    verb: "list",
    request: {
      start: false,
      whole: false,
      base: null,
      new_session: false,
      add: [],
      remove: [],
      saved: [],
    },
  },
  { verb: "mail", request: { after: new Map() } },
  {
    verb: "receipt",
    request: {
      mailbox_id: "m1",
      log_id: "l1",
      places: new Map(),
      handled: null,
      gaps: [],
      given_again: [],
    },
  },
  {
    verb: "refuse",
    request: { mailbox_id: "m1", session: SESSION, seq: 1n, reason: { kind: "unreadable" } },
  },
];

/** What the server got, in the form that the judge of the orders reads. */
const frames = ({ hub }: ReturnType<typeof linked>) =>
  hub.published.map(({ subject, data, reply, headers }) => ({
    subject,
    body: data,
    headers: (headers?.keys() ?? []).flatMap((name) =>
      (headers?.values(name) ?? []).map((value) => [name, value] as const)
    ),
    ...(reply === undefined ? {} : { reply }),
  }));

test.each(CALLS)(
  "the judge of the orders finds no fault in what the link sends: $verb",
  async (call) => {
    const r = linked();
    r.link.ask(
      call,
      () => {},
      () => {}
    );
    const [frame, ...more] = frames(r);
    if (frame === undefined) throw new Error("nothing was sent");
    expect(more).toEqual([]);
    expect(wireFaults(call.verb, frame, LEVEL)).toEqual([]);
    expect(requestRightsFit(frame, LEVEL)).toBe(true);
    expect(readRequest(call.verb, frame.body)?.request).toEqual(call);
    await r.link.close();
  }
);

test("the judge of the orders finds no fault in the heartbeat that the link sends", async () => {
  const r = linked();
  r.link.beat(false, () => {}, {});
  const [frame] = frames(r);
  if (frame === undefined) throw new Error("nothing was sent");
  expect(wireFaults("heartbeat", frame, LEVEL)).toEqual([]);
  await r.link.close();
});
