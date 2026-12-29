import { expect, test } from "bun:test";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { copy, page, STORED, session, under } from "../../test/native/session-bench";
import type { SessionMailHost } from "../native/host";
import { newSession, type Session, type SessionAct, type SessionEvent } from "../native/session";
import { SessionActor, type SessionActorOptions } from "../native/session-actor";

function rig() {
  const clock = new Timeline(0, 12);
  const sent: {
    call: Parameters<SessionActorOptions["send"]>[0];
    answer: Parameters<SessionActorOptions["send"]>[1];
    malformed: () => void;
    dropped: boolean;
  }[] = [];
  const given: Parameters<SessionMailHost["give"]>[0][] = [];
  const failed: unknown[] = [];
  const words: string[] = [];
  const options: SessionActorOptions = {
    session,
    options: { changes: [], isNew: false, listConfirmedAt: clock.now() },
    clock,
    random: () => 0,
    host: {
      give: (item) => {
        given.push(item);
      },
      tell: () => {},
      tellSession: (notice) => {
        words.push(notice.kind);
      },
      save: async () => {},
      wholeList: async () => "not-known",
    },
    send: (call, answer, malformed) => {
      const entry = { call, answer, malformed, dropped: false };
      sent.push(entry);
      return () => {
        entry.dropped = true;
      };
    },
    moved: () => {},
    beatBy: (at) => {
      words.push(`beat ${at}`);
    },
    signInAgain: (done) => done(),
    ready: () => {
      words.push("ready");
    },
    endPresence: () => {
      words.push("end");
    },
    line: () => {},
    failed: (_what, error) => {
      failed.push(error);
    },
  };
  const actor = new SessionActor(options);
  const answer = (result: unknown) => {
    const last = sent.at(-1);
    if (last === undefined) throw new Error("no request");
    last.answer({ request_id: "id", result } as Parameters<typeof last.answer>[0]);
  };
  const start = () => {
    actor.on({ kind: "up", under });
    actor.on({ kind: "capabilities", capabilities: ["steer"] });
    answer(STORED);
    answer(page([copy(1), copy(2)]));
  };
  return { clock, actor, options, sent, given, failed, words, answer, start };
}

test("S3 actor: requests are cancelled when their step no longer waits", () => {
  const r = rig();
  r.actor.on({ kind: "up", under });
  expect(r.sent).toHaveLength(1);
  r.actor.on({ kind: "down" });
  expect(r.sent[0]?.dropped).toBe(true);
  r.actor.on({ kind: "up", under });
  expect(r.sent).toHaveLength(2);
  r.actor.end();
});

for (const failure of ["throw", "reject"] as const) {
  test(`S3 actor: give ${failure} becomes one failure before any later item`, async () => {
    const r = rig();
    const error = new Error("host failed");
    r.options.host.give = () => {
      if (failure === "throw") throw error;
      return Promise.reject(error);
    };
    r.start();
    await r.clock.runUntil(0);
    expect(r.failed).toEqual([error]);
    expect(r.actor.session.row.entries.filter(({ place }) => place.kind === "open")).toEqual([]);
    r.options.host.give = (item) => {
      r.given.push(item);
      item.answer("handled");
    };
    await r.clock.runUntil(5000);
    expect(r.given.map((item) => item.kind)).toEqual(["message", "message"]);
    r.actor.end();
  });
}

test("S3 actor: synchronous not-now is known before the next give", () => {
  const r = rig();
  r.options.host.give = (item) => {
    r.given.push(item);
    item.answer("not-now");
  };
  r.start();
  expect(r.given).toHaveLength(1);
  expect(r.given[0]).not.toHaveProperty("role");
  r.actor.end();
});

class Scripted extends SessionActor {
  readonly heard: SessionEvent[] = [];
  acts: SessionAct[] = [];
  protected step(state: Session, event: SessionEvent) {
    this.heard.push(event);
    const acts = this.acts.splice(0);
    return { state, acts };
  }
}

for (const operation of ["save", "whole"] as const) {
  for (const failure of ["throw", "reject"] as const) {
    test(`S3 actor: ${operation} ${failure} has one immediate failed event`, async () => {
      const r = rig();
      const error = new Error("durable host failed");
      const fail = () => {
        if (failure === "throw") throw error;
        return Promise.reject(error);
      };
      if (operation === "save") r.options.host.save = fail;
      else r.options.host.wholeList = fail;
      const actor = new Scripted(r.options);
      actor.acts =
        operation === "save"
          ? [
              {
                kind: "save",
                id: 7,
                news: { answered: [], refused: [], takenOn: [], takenOff: [] },
              },
            ]
          : [{ kind: "whole" }];
      actor.on({ kind: "time" });
      await r.clock.runUntil(0);
      expect(actor.heard.filter((event) => event.kind === `${operation}-failed`)).toEqual(
        operation === "save" ? [{ kind: "save-failed", id: 7 }] : [{ kind: "whole-failed" }]
      );
      expect(r.failed).toEqual([error]);
      actor.end();
      r.actor.end();
    });
  }
}

test("S3 actor: completed durable host calls return their ids and whole-list words", async () => {
  const r = rig();
  const actor = new Scripted(r.options);
  actor.acts = [
    { kind: "save", id: 3, news: { answered: [], refused: [], takenOn: [], takenOff: [] } },
    { kind: "whole" },
    { kind: "beat-by", at: 3000 },
    { kind: "ready" },
    { kind: "end-presence" },
    { kind: "tell", notice: { kind: "last-handled", messageId: "m1" } },
  ];
  actor.on({ kind: "time" });
  await r.clock.runUntil(0);
  expect(actor.heard).toContainEqual({ kind: "saved", id: 3 });
  expect(actor.heard).toContainEqual({ kind: "whole", words: "not-known" });
  expect(r.words).toEqual(["beat 3000", "ready", "end", "last-handled"]);
  actor.end();
  r.actor.end();
  expect(
    newSession({ session, options: { changes: [], isNew: false, listConfirmedAt: r.clock.now() } })
      .capabilities
  ).toEqual([]);
});
