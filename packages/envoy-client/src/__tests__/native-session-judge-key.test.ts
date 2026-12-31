import { expect, test } from "bun:test";
import {
  encodeSessionMailRequest,
  ROLE_AUTHORITY_HEADER,
  sessionServiceSubject,
} from "@legion/contracts/envoy-native";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { Bench, NOW, page, read } from "../../test/native/session-judge/cases";
import { rightsAt, SESSION } from "../../test/native/session-judge/context";
import { SessionService } from "../../test/native/session-mail/service";
import { play } from "../../test/native/session-orders/events";
import { changes } from "../../test/native/session-orders/host-side";
import { startAt } from "../../test/native/session-orders/starts";
import { NEXT_TOPIC } from "../../test/native/session-orders/topic-events";
import { World } from "../../test/native/session-orders/world";

const request = (id: string) => ({
  subject: sessionServiceSubject("mail", SESSION, rightsAt(1).context),
  headers: [[ROLE_AUTHORITY_HEADER, rightsAt(1).authority]] as const,
  body: new TextEncoder().encode(
    encodeSessionMailRequest({ request_id: id.repeat(32), after: new Map() })
  ),
});

test("R2-9: queued duplicate R and queued open R have two state texts", async () => {
  const leftClock = new Timeline(NOW);
  const rightClock = new Timeline(NOW);
  const left = new SessionService(leftClock);
  const right = new SessionService(rightClock);
  const connect = (service: SessionService) =>
    service.connect({ session: SESSION, program: "program-1", rights: rightsAt(1).scope });
  const a = connect(left);
  const b = connect(right);
  left.plan("mail", { request: { twiceBy: 100 } });
  left.send(a, request("a"));
  await leftClock.runUntil(NOW);
  left.plan("mail", { request: "lost" });
  left.send(a, request("b"));
  right.send(b, request("b"));
  await rightClock.runUntil(NOW);
  right.settings.isAway = true;
  right.plan("mail", { request: { twiceBy: 100 } });
  right.send(b, request("a"));
  await rightClock.runUntil(NOW);
  right.settings.isAway = false;
  expect(left.text()).not.toBe(right.text());
  const leftJudge = new Bench();
  const rightJudge = new Bench();
  leftJudge.signed();
  rightJudge.signed();
  const r = leftJudge.send(read);
  leftJudge.answer(r, page());
  leftJudge.send(read);
  const s = rightJudge.send(read);
  rightJudge.answer(s, page());
  const open = rightJudge.send(read);
  leftJudge.answer(r, page());
  rightJudge.answer(open, page());
  leftJudge.send(read);
  rightJudge.send(read);
  expect(leftJudge.judge.faults.some((fault) => fault.includes("one_at_a_time"))).toBe(true);
  expect(rightJudge.judge.faults.some((fault) => fault.includes("one_at_a_time"))).toBe(false);
});

test("each retained open call and deadline changes judge text", () => {
  const a = new Bench();
  const b = new Bench();
  a.signed();
  b.signed();
  const call = a.send(read);
  b.send(read);
  a.refuse(call, "unavailable", 30_000);
  expect(
    a.judge.text(
      NOW,
      new Map([[call, "mail 1"]]),
      () => true,
      () => true
    )
  ).not.toEqual(
    b.judge.text(
      NOW,
      new Map([[call, "mail 1"]]),
      () => true,
      () => true
    )
  );
});

test("a stored gap's time remains in the key before it reaches the host", () => {
  const first = startAt("a page half given");
  const left = new World(first);
  const right = new World(first);
  play(left, "a gap is stored");
  play(left, "time passes");
  play(right, "time passes");
  play(right, "a gap is stored");
  expect(left.key()).not.toBe(right.key());
  expect(left.key(true)).not.toBe(right.key(true));
});

test("a pending list call's wasFollowed proof changes the state text", () => {
  const left = startAt("idle");
  changes(left, NEXT_TOPIC);
  const right = new World(left);
  right.state = {
    ...right.state,
    attempts: right.state.attempts.map((attempt) =>
      attempt.kind !== "list"
        ? attempt
        : {
            ...attempt,
            list: {
              ...attempt.list,
              changes: attempt.list.changes.map((word) => ({ ...word, wasFollowed: true })),
            },
          }
    ),
  };
  expect(left.key()).not.toBe(right.key());
});

test("a heartbeat query's target number remains in the state key", () => {
  const left = startAt("idle");
  const right = new World(left);
  left.state = {
    ...left.state,
    follows: {
      ...left.state.follows,
      otherList: { after: left.state.follows.calls, listSeq: 1n, write: "write-1" },
    },
  };
  right.state = {
    ...right.state,
    follows: {
      ...right.state.follows,
      otherList: { after: right.state.follows.calls, listSeq: 9n, write: "write-9" },
    },
  };
  expect(left.key()).not.toBe(right.key());
});
