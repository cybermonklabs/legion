import { expect, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { KEYED_SEND_ATTEMPT_MS } from "../writes/keyed-write";
import {
  denied,
  dialog,
  doc,
  expectCommitted,
  expectNotified,
  expectRefusal,
  expectSavedRows,
  harness,
  header,
  mode,
  noRoute,
  pending,
  pendingRow,
  prepare,
  refusal,
  refused,
  savedRecord,
  snapshotRows,
  target,
  text,
} from "./document-delete-lifecycle-fixture";

pressEachControlAtItsOwnPlace();

test("a fresh check refusal does not hide an earlier claimed Delete", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await prepare(h, "unconfirmed");
      const key = h.row()?.key;
      await h.close();
      expect(pending()).not.toBeInTheDocument();
      const later = "You cannot read the document now.";
      h.setRead(() => Response.json({ code: "FORBIDDEN", error: later }, { status: 403 }));
      await h.requestConfirmation();
      expect(within(screen.getByTestId(header)).getByRole("alert")).toHaveTextContent(later);
      expectRefusal(h, "U", "indicator", denied);
      expect(h.row()?.key).toBe(key);
      expect(h.deletes()).toHaveLength(1);
    } finally {
      await h.dispose();
    }
  }));

test.each(["cancel", "commit"] as const)(
  "a fresh confirmation pins the earlier unconfirmed result until %s",
  (settle) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        await prepare(h, "unconfirmed");
        const original = h.row();
        const kept = snapshotRows();
        await h.close();
        h.setRead(mode);
        await h.open();
        expect(snapshotRows()).toEqual(kept);
        h.hold();
        await h.confirm();
        const next = h.rows().find((row) => row.key !== original?.key);
        expect(savedRecord(next?.key)).toMatchObject({
          phase: "N",
          replaces: { key: original?.key },
        });
        expect(pendingRow(original?.id)).toHaveTextContent(denied);
        if (settle === "cancel") {
          await h.close();
          h.release();
          await h.drain();
          expectRefusal(h, "U", "indicator", denied);
          expect(snapshotRows()).toEqual(kept);
          expect(h.deletes()).toHaveLength(1);
        } else {
          h.release();
          await h.drain();
          expect(h.deletes()).toHaveLength(2);
          expect(pendingRow(original?.id)).toHaveTextContent(denied);
          expect(h.deletes().at(-1)?.records).toContainEqual(kept[0]);
          await h.answer(new Response(null, { status: 204 }));
          expectCommitted(h, next?.key);
          expect(pendingRow(original?.id)).not.toBeInTheDocument();
          expectSavedRows(h);
        }
      } finally {
        await h.dispose();
      }
    })
);

test("a dialog Retry shows the new refusal without claiming the earlier send was undone", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await prepare(h, "unconfirmed");
      const key = h.row()?.key;
      h.setRead(mode);
      await h.confirm();
      expect(h.deletes()).toHaveLength(2);
      await h.answer(refusal());
      expectNotified(h, "U");
      expectRefusal(h, "U", "view", refused);
      expect(within(screen.getByRole("dialog")).getByRole("alert")).toHaveTextContent(
        doc.issue_key ?? ""
      );
      expect(h.row()?.key).toBe(key);
      expect(within(screen.getByRole("dialog")).getByRole("alert")).not.toHaveTextContent(denied);
    } finally {
      await h.dispose();
    }
  }));

const heldCancellations = [
  { timing: "queued", leave: "close" },
  { timing: "queued", leave: "unmount" },
  { timing: "rejoined", leave: "close" },
  { timing: "rejoined", leave: "unmount" },
] as const;
test.each([...heldCancellations])(
  "cancel a $timing Delete on $leave without sending",
  ({ timing, leave }) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        await h.open();
        expect(snapshotRows()).toEqual([]);
        if (timing === "queued") h.hold();
        else h.holdCheck();
        await h.confirm();
        const key = h.row()?.key;
        expect(savedRecord(key)).toMatchObject({
          phase: "N",
          approval: { recoverable: false, deleteCount: 0 },
          turn: 1,
        });
        const before = h.receipts.length;
        if (timing === "rejoined") {
          expect(h.hasHeldCheck()).toBe(true);
          h.hold();
          await h.readAbort;
          await h.drain();
          h.releaseCheck(mode());
        }
        expect(h.row()).toMatchObject({ status: "queued", sent: false });
        expect(h.deletes()).toEqual([]);
        if (leave === "close") await h.close();
        else h.show(false);
        await h.drain();
        expectNotified(h, "A", key);
        const name = `dispatch.write:${key}`;
        const raw = h.receipt()?.records.find(([slot]) => slot === name)?.[1];
        if (raw === undefined) throw new Error("Cancel did not write its record before pruning.");
        expect(h.removals).toContainEqual({ name, raw });
        expect(h.deleteHoldChanges).toEqual([true, false]);
        h.release();
        await h.drain();
        expect(h.deletes()).toEqual([]);
        expect(h.receipts).toHaveLength(before + 1);
        expect(h.deleteHoldChanges).toEqual([true, false]);
        expect(snapshotRows()).toEqual([]);
        if (leave === "close") await h.open();
        expect(h.rows()).toEqual([]);
      } finally {
        await h.dispose();
      }
    })
);

const coldCancellations = [
  ...heldCancellations.flatMap((row) =>
    (["before release", "after release"] as const).map((order) => ({ ...row, order }))
  ),
  { timing: "queued", leave: "keep", order: "live control" },
  { timing: "rejoined", leave: "keep", order: "live control" },
] as const;
test.each([...coldCancellations])(
  "held $timing retry: $leave / $order",
  ({ timing, leave, order }) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        await prepare(h, "unconfirmed");
        const original = h.row();
        if (original === undefined) throw new Error("The first DELETE lost its kept outcome.");
        h.setRead(mode);
        if (timing === "queued") h.hold();
        else h.holdCheck();
        await h.confirm();
        if (timing === "rejoined") {
          expect(h.hasHeldCheck()).toBe(true);
          h.hold();
          await h.readAbort;
          await h.drain();
          h.releaseCheck(mode());
        }
        expect(h.row()).toMatchObject({ key: original.key, status: "queued", sent: true });
        const queued = savedRecord(original.key);
        expect(queued).toMatchObject({
          phase: "P",
          priorPossible: true,
          attempts: 0,
          turn: 2,
          wireRevision: 1,
        });
        expect(h.deletes()).toHaveLength(1);
        const release = h.releaseOf();
        if (leave === "keep") {
          const count = h.requestCount();
          release();
          await h.drain();
          expect(h.deletes()).toHaveLength(2);
          expect(
            h
              .fetchEntries()
              .slice(count)
              .map(({ method, path }) => [method, path])
          ).toEqual([
            ["GET", text],
            ["DELETE", target],
          ]);
          expect(savedRecord(original.key)).toMatchObject({
            phase: "S",
            turn: 2,
            wireRevision: 2,
            approval: { recoverable: false, deleteCount: 0 },
          });
          await h.answer(new Response(null, { status: 204 }));
          expectCommitted(h, original.key);
          return;
        }
        if (leave === "close") await h.close();
        else h.show(false);
        await h.drain();
        const crashBytes = snapshotRows();
        expect(savedRecord(original.key, crashBytes)).toMatchObject({
          phase: "A",
          revoked: "cancel",
          priorPossible: true,
          attempts: 0,
          turn: queued.turn,
          wireRevision: queued.wireRevision,
          approval: { recoverable: false, deleteCount: 0 },
          outcome: { kind: "unknown" },
        });
        expect(savedRecord(original.key, crashBytes).revision).toBe(Number(queued.revision) + 1);
        expectNotified(h, "A", original.key);
        if (order === "after release") {
          release();
          await h.drain();
          expect(h.deletes()).toHaveLength(1);
        }
        await h.coldLoad(crashBytes, order === "before release");
        if (order === "before release") {
          expect(h.holdGeneration()).toBeGreaterThan(0);
          expect(snapshotRows()).toEqual(crashBytes);
          expect(h.deletes()).toHaveLength(1);
          const count = h.requestCount();
          release();
          await h.verifyRelease();
          expect(h.managedHold()).toBeUndefined();
          expect(h.fetchEntries().slice(count)).toMatchObject([
            { method: "GET", path: "/auth/whoami" },
          ]);
        }
        await jump(6_000);
        expect(h.deletes()).toHaveLength(1);
        expectRefusal(h, "A", "indicator", doc.issue_key ?? undefined);
        expect(h.row()?.key).toBe(original.key);
        expect(snapshotRows()).toEqual(crashBytes);
        const notice = pendingRow(h.row()?.id);
        if (notice === null) throw new Error("Cold load lost the canceled Delete");
        expect(within(notice).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
        h.staleRetry(h.row()?.id);
        await h.drain();
        expect(h.deletes()).toHaveLength(1);
        expect(snapshotRows()).toEqual(crashBytes);
      } finally {
        await h.dispose();
      }
    })
);

test("canceling a held same-key Retry preserves the first DELETE's coded 409 across cold load", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await prepare(h, "refused");
      const original = h.row();
      if (original === undefined) throw new Error("The first DELETE lost its refusal.");
      const { key } = original;
      const sent = h.deletes();
      expect(sent).toHaveLength(1);
      const previous = savedRecord(key);
      expect(previous).toMatchObject({
        phase: "R",
        priorPossible: false,
        wireRevision: 1,
        outcome: { kind: "api", status: 409, code: "ARTIFACT_NOT_UNTOUCHED", message: refused },
      });

      const beforeRetry = h.requestCount();
      h.hold();
      await h.confirm();
      expect(h.row()).toMatchObject({ key, status: "queued", sent: true });
      const queued = savedRecord(key);
      expect(queued).toMatchObject({
        phase: "N",
        attempts: 0,
        turn: 2,
        wireRevision: 1,
        outcome: previous.outcome,
      });
      expect(h.requestCount()).toBe(beforeRetry);
      expect(h.deletes()).toEqual(sent);

      await h.close();
      const crashBytes = snapshotRows();
      const slot = `dispatch.write:${key}`;
      expect(crashBytes.map(([name]) => name)).toEqual([slot]);
      const canceled = savedRecord(key, crashBytes);
      expect(canceled).toMatchObject({
        key,
        phase: "R",
        attempts: 0,
        revoked: "cancel",
        priorPossible: false,
        wireRevision: previous.wireRevision,
        outcome: previous.outcome,
      });
      const lastSave = h.saves.filter(({ name, denied }) => name === slot && !denied).at(-1);
      if (lastSave === undefined) throw new Error("Cancel did not save the previous refusal.");
      expect(crashBytes).toEqual([[slot, lastSave.raw]]);

      await h.coldLoad(crashBytes, true);
      expect(h.holdGeneration()).toBeGreaterThan(0);
      expect(snapshotRows()).toEqual(crashBytes);
      expect(h.deletes()).toEqual(sent);
      expect(h.row()).toMatchObject({ key, status: "refused", sent: true, claimed: false });
      const heldNotice = pendingRow(h.row()?.id);
      expect(heldNotice).toBeVisible();
      expect(heldNotice).toHaveTextContent(doc.name);
      expect(heldNotice).toHaveTextContent(refused);
      const beforeRelease = h.requestCount();
      await h.verifyRelease();
      expect(h.managedHold()).toBeUndefined();
      await jump(6_000);
      expect(h.fetchEntries().slice(beforeRelease)).toMatchObject([
        { method: "GET", path: "/auth/whoami" },
      ]);
      expect(h.deletes()).toEqual(sent);
      expect(h.row()).toMatchObject({ key, status: "refused", sent: true, claimed: false });
      const notice = pendingRow(h.row()?.id);
      expect(notice).toBeVisible();
      expect(notice).toHaveTextContent(doc.name);
      expect(notice).toHaveTextContent(refused);
      expect(notice).not.toHaveTextContent(/could not confirm|may have reached/i);
      expect(snapshotRows()).toEqual(crashBytes);
    } finally {
      await h.dispose();
    }
  }));

test.each(["api", "route"])(
  "a new Retry that times out before sending does not present its earlier %s reply as current",
  (kind) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        if (kind === "api") await prepare(h, "refused");
        else {
          await prepare(h, "sending");
          await h.answer(noRoute());
          await h.close();
        }
        const key = h.row()?.key;
        const original = savedRecord(key);
        const wires = h.deletes();
        expect(wires).toHaveLength(1);
        expect(original).toMatchObject({ phase: "R", outcome: { kind }, wireRevision: 1 });

        const reads = h.requestCount();
        h.holdCheck();
        if (kind === "api") await h.confirm();
        else await h.retry();
        expect(h.hasHeldCheck()).toBe(true);
        expect(h.fetchEntries().slice(reads)).toMatchObject([
          { method: "GET", path: text, cache: "no-store" },
        ]);
        expect(savedRecord(key)).toMatchObject({
          phase: "N",
          attempts: 0,
          turn: 2,
          outcome: original.outcome,
        });
        expect(h.deletes()).toEqual(wires);

        await jump(KEYED_SEND_ATTEMPT_MS);
        expect(h.fetchEntries()[reads]?.signal?.aborted).toBe(true);
        h.releaseCheck(mode());
        if (kind === "api") h.show(false);
        await h.drain();
        expect(h.deletes()).toEqual(wires);
        expectNotified(h, "R", key);
        expectRefusal(h, "R", "indicator", /\b(?:check|verify)\b.*\bdelet\w*/iu);
        const notice = pendingRow(h.row()?.id);
        expect(notice).toBeVisible();
        expect(notice).not.toHaveTextContent(refused);
        expect(notice).not.toHaveTextContent(/release.*try again/i);
        expect(savedRecord(key)).toMatchObject({ key, phase: "R", wireRevision: 1, attempts: 0 });
        expect(savedRecord(key)).not.toHaveProperty("outcome");
      } finally {
        await h.dispose();
      }
    })
);

test.each([7, 8])("Confirm again saves count 7 but compares against live count %s", (liveCount) =>
  onFakeClock(async () => {
    const h = harness();
    try {
      h.setRead(() => mode(false, 6));
      await h.open();
      expect(snapshotRows()).toEqual([]);
      expect(h.fetchEntries()).toMatchObject([{ method: "GET", path: text, records: [] }]);
      h.setRead(() => mode(false, 7));
      h.hold();
      await h.confirm();
      const key = h.row()?.key;
      const approved = snapshotRows();
      expect(savedRecord(key, approved)).toMatchObject({
        phase: "N",
        approval: { recoverable: false, deleteCount: 6 },
        attempts: 0,
        turn: 1,
      });
      expect(h.queued[0]).toEqual(approved);
      expect(h.requestCount()).toBe(1);
      await h.pressBusy(screen.getByRole("dialog"));
      expect(snapshotRows()).toEqual(approved);
      h.release();
      await h.drain();
      expect(h.fetchEntries()[1]).toMatchObject({ method: "GET", path: text, records: approved });
      expect(h.deletes()).toEqual([]);
      expectRefusal(h, "R", "view", /count changed/i, false);
      expect(savedRecord(key).outcome).toMatchObject({
        kind: "changed",
        observed: { recoverable: false, deleteCount: 7 },
      });
      h.setRead(() => mode(false, liveCount));
      await h.confirm("Confirm again");
      const fresh = h.rows().find((row) => row.key !== key);
      expect(fresh).toBeDefined();
      expect(savedRecord(fresh?.key)).toMatchObject({
        phase: liveCount === 7 ? "S" : "R",
        approval: { recoverable: false, deleteCount: 7 },
        attempts: liveCount === 7 ? 1 : 0,
        turn: 1,
      });
      if (liveCount === 7) {
        expect(h.deletes()).toMatchObject([{ method: "DELETE", path: target, key: fresh?.key }]);
        await h.answer(new Response(null, { status: 204 }));
        expectCommitted(h, fresh?.key);
        expectSavedRows(h);
      } else {
        expect(h.deletes()).toEqual([]);
        expect(savedRecord(fresh?.key).outcome).toMatchObject({
          kind: "changed",
          observed: { recoverable: false, deleteCount: 8 },
        });
        expectNotified(h, "R", fresh?.key);
        expect(
          within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm again" })
        ).toBeEnabled();
      }
    } finally {
      await h.dispose();
    }
  })
);

test("a late opening read cannot create approval or reopen a detached dialog", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      h.holdCheck(true);
      await h.requestConfirmation();
      expect(h.hasHeldCheck()).toBe(true);
      expect(snapshotRows()).toEqual([]);
      h.show(false);
      expect(h.fetchEntries()[0]?.signal?.aborted).toBe(true);
      await act(async () => h.releaseCheck(mode(false, 6)));
      await h.drain();
      h.show(true);
      expect(dialog()).not.toBeInTheDocument();
      expect(h.requestCount()).toBe(1);
      expect(h.deletes()).toEqual([]);
      expectSavedRows(h);
      h.setRead(() => mode(false, 7));
      await h.open();
      expect(h.requestCount()).toBe(2);
      expectSavedRows(h);
    } finally {
      await h.dispose();
    }
  }));
