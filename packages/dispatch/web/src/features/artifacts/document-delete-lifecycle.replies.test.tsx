import { expect, test } from "bun:test";
import { act } from "@testing-library/react";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { KEYED_SEND_ATTEMPT_MS } from "../writes/keyed-write";
import {
  denied,
  doc,
  expectCommitted,
  expectNotified,
  expectRefusal,
  expectRouteReceipt,
  expectSavedRows,
  type Harness,
  harness,
  list,
  marked,
  mode,
  noRoute,
  noText,
  prepare,
  refusal,
  refused,
  savedRecord,
  snapshotRows,
  target,
  text,
  unauthorized,
} from "./document-delete-lifecycle-fixture";
import { DocumentDeleteUnconfirmed } from "./document-delete-write";

async function prepareWire(h: Harness, earlierSend: boolean) {
  await prepare(h, earlierSend ? "unconfirmed" : "sending");
  if (earlierSend) {
    h.setRead(mode);
    await h.confirm();
    expect(h.deletes()).toHaveLength(2);
    expect(h.hasWireReply()).toBe(true);
  }
}

const routeBackoff = [
  ...[false, true].flatMap((earlierSend) =>
    (["close", "detach", "reload"] as const).map((leave) => ({ earlierSend, leave }))
  ),
  { earlierSend: true, leave: "stop" },
] as const;
test.each([...routeBackoff])(
  "route-not-offered backoff survives $leave without sending (earlier send: $earlierSend)",
  ({ earlierSend, leave }) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        await prepareWire(h, earlierSend);
        const key = h.row()?.key;
        const sends = h.deletes();
        const beforeAnswer = snapshotRows();
        expect(sends).toHaveLength(earlierSend ? 2 : 1);
        await h.answer(noRoute());
        expect(snapshotRows()).not.toEqual(beforeAnswer);
        expectRouteReceipt(h, key, 1, earlierSend ? 2 : 1, earlierSend ? "P" : "N");
        expect(h.waitSnapshots).toEqual([snapshotRows()]);
        expect(savedRecord(key).priorPossible).toBe(earlierSend);
        expect(h.deletes()).toEqual(sends);
        if (leave === "close") await h.close();
        else if (leave === "detach") h.show(false);
        else if (leave === "reload") await h.coldLoad(snapshotRows());
        else {
          await h.stop();
          h.show(false);
        }
        await jump(6_000);
        expect(h.deletes()).toEqual(sends);
        expect(savedRecord(key)).toMatchObject({
          phase: earlierSend ? "U" : "R",
          priorPossible: earlierSend,
        });
        expect(savedRecord(key).revoked).toBe(
          leave === "reload" ? undefined : leave === "stop" ? "stop" : "cancel"
        );
        const phase = earlierSend ? "U" : "R";
        const guidance = earlierSend ? (doc.issue_key ?? undefined) : /release.*try again/i;
        expectRefusal(h, phase, "indicator", guidance);
        expect(h.row()?.key).toBe(key);
        await h.reload();
        expect(h.deletes()).toEqual(sends);
        expectRefusal(h, phase, "indicator", guidance);
        expect(h.row()?.key).toBe(key);
      } finally {
        await h.dispose();
      }
    })
);

test.each([false, true])(
  "verified sign-in preserves the four-attempt NO_ROUTE budget (earlier send: %s)",
  (earlierSend) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        await prepareWire(h, earlierSend);
        const key = h.row()?.key;
        const offset = earlierSend ? 1 : 0;
        const batchPhase = earlierSend ? "P" : "N";
        const finalPhase = earlierSend ? "U" : "R";
        for (const [attempt, delay] of [
          [1, 1_500],
          [2, 2_600],
          [3, 5_100],
          [4, 0],
        ] as const) {
          expect(h.deletes()).toHaveLength(offset + attempt);
          const wire = h.deletes().at(-1);
          expect(wire?.key).toBe(key);
          expect(savedRecord(key, wire?.records)).toMatchObject({
            phase: "S",
            approval: { recoverable: false, deleteCount: 0 },
            turn: earlierSend ? 2 : 1,
            attempts: attempt,
            wireRevision: offset + attempt,
            priorPossible: earlierSend,
          });
          expect(h.hasWireReply()).toBe(true);
          await h.answer(noRoute());
          expectRouteReceipt(
            h,
            key,
            attempt,
            offset + attempt,
            attempt < 4 ? batchPhase : finalPhase
          );
          const afterReceipt = snapshotRows();
          expect(h.waitSnapshots).toHaveLength(Math.min(attempt, 3));
          if (attempt < 4) expect(h.waitSnapshots[attempt - 1]).toEqual(afterReceipt);
          const count = h.requestCount();
          expect(h.deletes()).toHaveLength(offset + attempt);
          if (attempt === 1) {
            h.hold();
            await jump(delay);
            expect(h.requestCount()).toBe(count);
            expect(snapshotRows()).toEqual(afterReceipt);
            await h.verifyRelease();
            expect(h.fetchEntries()[count]).toMatchObject({ method: "GET", path: "/auth/whoami" });
          }
          if (attempt < 4) {
            await jump(delay);
            const fresh = h.fetchEntries().slice(count + (attempt === 1 ? 1 : 0));
            expect(fresh.map(({ method, path }) => [method, path])).toEqual([
              ["GET", text],
              ["DELETE", target],
            ]);
            expect(fresh[0]?.records).toEqual(afterReceipt);
          }
        }
        await jump(6_000);
        expect(h.deletes()).toHaveLength(offset + 4);
        expectNotified(h, finalPhase, key);
        h.show(false);
        expectRefusal(
          h,
          finalPhase,
          "indicator",
          earlierSend ? (doc.issue_key ?? "") : /release.*try again/i
        );
      } finally {
        await h.dispose();
      }
    })
);

const changedBackoff = [
  { earlier: false, nextRead: "higher", phase: "R" },
  { earlier: true, nextRead: "higher", phase: "C" },
  { earlier: false, nextRead: "unreadable", phase: "R" },
  { earlier: true, nextRead: "unreadable", phase: "U" },
  { earlier: false, nextRead: "deadline", phase: "R" },
  { earlier: true, nextRead: "deadline", phase: "U" },
] as const;
test.each([...changedBackoff])(
  "NO_ROUTE rechecks $nextRead instead of repeating Delete (earlier send: $earlier)",
  ({ earlier, nextRead, phase }) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        await prepareWire(h, earlier);
        const key = h.row()?.key;
        const wire = h.deletes();
        await h.answer(noRoute());
        expectRouteReceipt(h, key, 1, earlier ? 2 : 1, earlier ? "P" : "N");
        const reads = h.requestCount();
        if (nextRead === "higher") h.setRead(() => mode(true, 1));
        else if (nextRead === "unreadable")
          h.setRead(() => Response.json({ code: "FORBIDDEN", error: denied }, { status: 403 }));
        else h.holdCheck();
        await jump(1_500);
        expect(h.fetchEntries().slice(reads)).toMatchObject([
          { method: "GET", path: text, cache: "no-store" },
        ]);
        if (nextRead === "deadline") {
          expect(h.hasHeldCheck()).toBe(true);
          await jump(KEYED_SEND_ATTEMPT_MS);
          expect(h.fetchEntries()[reads]?.signal?.aborted).toBe(true);
          h.releaseCheck(mode());
          await h.drain();
        }
        expect(h.deletes()).toEqual(wire);
        if (phase === "C") {
          expectCommitted(h, key);
          expectSavedRows(h);
        } else {
          expectNotified(h, phase, key);
          expectRefusal(h, phase, "view", phase === "U" ? (doc.issue_key ?? "") : undefined, true);
          if (nextRead === "deadline") {
            expectRouteReceipt(h, key, 1, earlier ? 2 : 1, phase);
            expectRefusal(h, phase, "view", /release.*try again/i, true);
          }
        }
      } finally {
        await h.dispose();
      }
    })
);

const revokedReplies = [
  { leave: "close", reply: "route", earlier: false, phase: "R" },
  { leave: "close", reply: "route", earlier: true, phase: "U" },
  { leave: "detach", reply: "route", earlier: false, phase: "R" },
  { leave: "stop", reply: "route", earlier: false, phase: "R" },
  { leave: "stop", reply: "route", earlier: true, phase: "U" },
  { leave: "stop", reply: "refusal", earlier: false, phase: "R" },
  { leave: "stop", reply: "refusal", earlier: true, phase: "U" },
  { leave: "stop", reply: "401", earlier: false, phase: "R" },
  { leave: "stop", reply: "401", earlier: true, phase: "U" },
  { leave: "stop", reply: "loss", earlier: false, phase: "U" },
] as const;
test.each([...revokedReplies])(
  "late $reply after $leave settles only the outstanding wire (earlier send: $earlier)",
  ({ leave, reply, earlier, phase }) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        await prepareWire(h, earlier);
        const key = h.row()?.key;
        const sends = h.deletes();
        if (leave === "close") await h.close();
        else if (leave === "detach") h.show(false);
        else await h.stop();
        const revoked = leave === "stop" ? "stop" : "cancel";
        expect(savedRecord(key)).toMatchObject({
          phase: leave === "stop" ? "X" : "S",
          revoked,
          wireRevision: sends.length,
        });
        expect(h.hasWireReply()).toBe(true);
        if (reply === "loss") await h.loseReply();
        else {
          const response =
            reply === "route" ? noRoute() : reply === "401" ? unauthorized() : refusal();
          await h.answer(response);
        }
        if (reply === "route") expectRouteReceipt(h, key, 1, sends.length, phase);
        expectNotified(h, phase, key);
        expect(savedRecord(key)).toMatchObject({ phase, revoked });
        if (reply === "401")
          expect(savedRecord(key).outcome).toMatchObject({ kind: "api", status: 401 });
        h.show(false);
        const reason =
          phase === "U"
            ? (doc.issue_key ?? "")
            : reply === "route"
              ? /release.*try again/i
              : reply === "401"
                ? "The test session ended."
                : refused;
        expectRefusal(h, phase, "indicator", reason);
        await jump(6_000);
        expect(h.deletes()).toEqual(sends);
      } finally {
        await h.dispose();
      }
    })
);

const wireReplies = [
  { status: 503, code: "TRANSACTION_TIMEOUT", phase: "R" },
  { status: 503, code: "TRANSACTION_OUTCOME_UNKNOWN", phase: "U" },
  { status: 401, code: "UNAUTHORIZED", phase: "R" },
  { status: 409, code: "DISPATCH_LOGIN_CHANGED", phase: "R" },
  { status: 429, code: undefined, phase: "R" },
  { status: 408, code: "REQUEST_TIMEOUT", phase: "U" },
  { status: 502, code: undefined, phase: "U" },
  { status: 504, code: undefined, phase: "U" },
  { status: 410, code: "API_V1_ENDED", phase: "R" },
] as const;
test.each([...wireReplies])(
  "DELETE response $status / $code has its own persisted outcome",
  (reply) =>
    onFakeClock(async () => {
      const h = harness();
      const message = `Wire refusal from ${reply.status}.`;
      try {
        await prepare(h, "sending");
        await h.answer(
          Response.json({ code: reply.code, error: message }, { status: reply.status })
        );
        expectNotified(h, reply.phase);
        const outcome = h.latest();
        expect(outcome?.kind).toBe("refused");
        if (outcome?.kind !== "refused") throw new Error("The reply did not settle the write.");
        if (reply.phase === "U") expect(outcome.refusal).toBeInstanceOf(DocumentDeleteUnconfirmed);
        else {
          expect(outcome.refusal).not.toBeInstanceOf(DocumentDeleteUnconfirmed);
          expect(outcome.refusal.message).toContain(message);
        }
        expect(h.deletes()).toHaveLength(1);
        expect(snapshotRows()).toHaveLength(1);
        h.show(false);
        await h.reload();
        expect(h.deletes()).toHaveLength(1);
        expectRefusal(
          h,
          reply.phase,
          "indicator",
          reply.phase === "U" ? (doc.issue_key ?? "") : message
        );
      } finally {
        await h.dispose();
      }
    })
);

test("a timed-out guarded fetch leaves an uncertain notice instead of a stuck sending row", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      h.obeyWireDeadline();
      await prepare(h, "sending");
      await jump(KEYED_SEND_ATTEMPT_MS);
      expect(h.hasWireReply()).toBe(false);
      expect(h.deletes()).toHaveLength(1);
      expectNotified(h, "U");
      const outcome = h.latest();
      expect(outcome?.kind === "refused" && outcome.refusal).toBeInstanceOf(
        DocumentDeleteUnconfirmed
      );
      h.show(false);
      expectRefusal(h, "U", "indicator", doc.issue_key ?? undefined);
    } finally {
      await h.dispose();
    }
  }));

const unauthorizedEvents = [false, true].flatMap((earlierSend) =>
  (["comparison", "DELETE"] as const).map((event) => ({ earlierSend, event }))
);
test.each(unauthorizedEvents)(
  "$event 401 ends its exact turn before the store can release sign-in (earlier send: $earlierSend)",
  ({ earlierSend, event }) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        if (earlierSend) await prepare(h, "unconfirmed");
        else await h.open();
        const count = h.deletes().length;
        h.setRead(event === "comparison" ? unauthorized : mode);
        await h.confirm();
        if (event === "DELETE") {
          expect(h.hasWireReply()).toBe(true);
          await h.answer(unauthorized());
        }
        const before = h.deletes();
        const phase = earlierSend ? "U" : "R";
        const key = h.row()?.key;
        expect(before).toHaveLength(count + (event === "DELETE" ? 1 : 0));
        expectNotified(h, phase, key);
        expect(savedRecord(key)).toMatchObject({
          phase,
          outcome: { kind: "api", status: 401, code: "UNAUTHORIZED" },
          turn: earlierSend ? 2 : 1,
          attempts: event === "DELETE" ? 1 : 0,
        });
        const retained = snapshotRows();
        expect(h.refreshes.find((effect) => effect.queryKey[0] === "whoami")?.records).toEqual(
          retained
        );
        h.setRead(mode);
        h.hold();
        h.release();
        await h.drain();
        expect(h.deletes()).toEqual(before);
        expect(snapshotRows()).toEqual(retained);
        await h.reload();
        expect(h.deletes()).toEqual(before);
        expectRefusal(h, phase, "indicator", "The test session ended.", before.length > 0);
      } finally {
        await h.dispose();
      }
    })
);

const staleIdentities = [
  { kind: "same login", identity: "alice" },
  { kind: "signed out", identity: null },
  { kind: "different login", identity: "bob" },
] as const;
test.each([...staleIdentities])(
  "a stale $kind response cannot release or erase a newer Delete hold",
  ({ identity }) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        await prepare(h, "not sent");
        const old = h.holdGeneration();
        h.hold();
        const next = h.holdGeneration();
        expect(next).not.toBe(old);
        const retained = snapshotRows();
        expect(retained).toHaveLength(1);
        h.resolveHold(old, identity);
        await h.drain();
        expect(h.holdGeneration()).toBe(next);
        expect(snapshotRows()).toEqual(retained);
        expect(h.deletes()).toEqual([]);
        h.resolveHold(next, undefined);
        await h.drain();
        expect(snapshotRows()).toEqual(retained);
        expect(h.deletes()).toEqual([]);
        h.release();
        await h.drain();
        expect(h.deletes()).toHaveLength(1);
        await h.answer(new Response(null, { status: 204 }));
        expect(h.rows()).toEqual([]);
      } finally {
        await h.dispose();
      }
    })
);

test.each([false, true])(
  "detaching during a sent Delete's owner proof preserves its outcome (%s)",
  (absent) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        await prepare(h, "sending");
        const key = h.row()?.key;
        await h.readback(noText());
        expect(h.hasProofReply()).toBe(true);
        h.show(false);
        await h.drain();
        expect(savedRecord(key)).toMatchObject({ phase: "S", revoked: "cancel", wireRevision: 1 });
        expect(h.deletes()).toHaveLength(1);
        if (absent) {
          await h.answerList(Response.json([{ id: "different live document" }]));
          expectCommitted(h, key);
          expectSavedRows(h);
        } else {
          await h.answerList(Response.json({ error: denied }, { status: 403 }));
          expect(savedRecord(key)).toMatchObject({
            phase: "U",
            revoked: "cancel",
            wireRevision: 1,
          });
          expectNotified(h, "U", key);
          expectRefusal(h, "U", "indicator", denied);
          await h.reload();
          expectRefusal(h, "U", "indicator", denied);
        }
        expect(h.deletes()).toHaveLength(1);
      } finally {
        await h.dispose();
      }
    })
);

test("Stop blocks a late owner proof from settling the stopped Delete", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await prepare(h, "sending");
      const key = h.row()?.key;
      await h.readback(noText());
      expect(h.hasProofReply()).toBe(true);
      await h.stop();
      expect(savedRecord(key)).toMatchObject({ phase: "X", revoked: "stop", wireRevision: 1 });
      const retained = snapshotRows();
      const effects = h.refreshes.length;
      const receipts = h.receipts.length;
      await h.answerList(Response.json([{ id: "different live document" }]));
      expect(h.latest()?.kind).not.toBe("landed");
      expect(savedRecord(key)).toMatchObject({ phase: "X", revoked: "stop", wireRevision: 1 });
      expect(snapshotRows()).toEqual(retained);
      expect(h.refreshes).toHaveLength(effects);
      expect(h.receipts).toHaveLength(receipts);
      expect(h.deletes()).toHaveLength(1);
    } finally {
      await h.dispose();
    }
  }));

const lostReplies = [
  { proof: "typed deletion", phase: "C" },
  { proof: "live at same count", phase: "U" },
  { proof: "retired route", phase: "U" },
  { proof: "empty owner list", phase: "C" },
  { proof: "malformed owner list", phase: "U" },
  { proof: "owner not found", phase: "U" },
] as const;
test.each([...lostReplies])(
  "missing DELETE status with $proof settles as $phase",
  ({ proof, phase }) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        await prepare(h, "sending");
        const key = h.row()?.key;
        const before = h.requestCount();
        if (proof === "typed deletion") h.setRead(marked);
        else if (proof === "retired route")
          h.setRead(() => Response.json({ code: "API_V1_ENDED" }, { status: 410 }));
        else if (proof !== "live at same count") h.setRead(noText);
        await h.loseReply();
        const ownerList = proof.endsWith("owner list") || proof === "owner not found";
        expect(h.hasProofReply()).toBe(ownerList);
        expect(
          h
            .fetchEntries()
            .slice(before)
            .map(({ method, path, cache }) => [method, path, cache])
        ).toEqual([["GET", text, "no-store"], ...(ownerList ? [["GET", list, "no-store"]] : [])]);
        if (ownerList) {
          const response =
            proof === "empty owner list"
              ? Response.json([])
              : proof === "malformed owner list"
                ? Response.json([{ id: 9 }])
                : Response.json({ code: "ISSUE_NOT_FOUND" }, { status: 404 });
          await h.answerList(response);
        }
        expect(h.deletes()).toHaveLength(1);
        if (phase === "C") {
          expectCommitted(h, key);
          expectSavedRows(h);
        } else {
          expectNotified(h, "U", key);
          expectRefusal(h, "U", "view", doc.issue_key ?? undefined);
          expect(h.refreshes).toEqual([]);
        }
      } finally {
        await h.dispose();
      }
    })
);

test("a stale 204 cannot settle a replacement Delete even for the same login", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await prepare(h, "sending");
      const oldKey = h.row()?.key;
      const stale = h.takeWireReply();
      h.signOut();
      h.signedIn();
      h.show(true);
      h.setRead(() => mode(false, 7));
      await h.open();
      await h.confirm();
      const before = snapshotRows();
      const current = h.row();
      const effects = h.refreshes.length;
      const receipts = h.receipts.length;
      expect(h.deletes()).toHaveLength(2);
      expect(current?.key).not.toBe(oldKey);
      expect(savedRecord(current?.key, before)).toMatchObject({
        phase: "S",
        approval: { recoverable: false, deleteCount: 7 },
      });
      await act(async () => stale.resolve(new Response(null, { status: 204 })));
      await h.drain();
      expect(snapshotRows()).toEqual(before);
      expect(h.row()).toEqual(current);
      expect(h.refreshes).toHaveLength(effects);
      expect(h.receipts).toHaveLength(receipts);
      expect(h.deletes()).toHaveLength(2);
      await h.answer(new Response(null, { status: 204 }));
      expectCommitted(h, current?.key);
    } finally {
      await h.dispose();
    }
  }));

test("a late startup proof cannot settle a replacement turn on the same saved key", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await prepare(h, "sending");
      const key = h.row()?.key;
      h.setRead(noText);
      await h.reload();
      expectRefusal(h, "U", "indicator", doc.issue_key ?? undefined);
      expect(h.hasProofReply()).toBe(true);
      expect(h.deletes()).toHaveLength(1);
      h.setRead(mode);
      await h.retry();
      const before = snapshotRows();
      expect(savedRecord(key, before)).toMatchObject({ phase: "S", turn: 2, wireRevision: 2 });
      expect(h.hasWireReply()).toBe(true);
      const effects = h.refreshes.length;
      const receipts = h.receipts.length;
      await h.answerList(Response.json([{ id: "different live document" }]));
      expect(h.refreshes).toHaveLength(effects);
      expect(h.receipts).toHaveLength(receipts);
      expect(snapshotRows()).toEqual(before);
      expect(h.deletes()).toHaveLength(2);
      await h.answer(new Response(null, { status: 204 }));
      expectCommitted(h, key);
      expectSavedRows(h);
      expect(h.receipts).toHaveLength(receipts + 1);
    } finally {
      await h.dispose();
    }
  }));
