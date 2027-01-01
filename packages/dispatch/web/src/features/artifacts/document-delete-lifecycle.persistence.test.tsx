import { expect, test } from "bun:test";
import { screen, within } from "@testing-library/react";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import {
  denied,
  doc,
  expectCommitted,
  expectRefusal,
  expectSavedRows,
  expectStorageWarning,
  harness,
  header,
  mode,
  pending,
  prepare,
  savedRecord,
  slotPhase,
  snapshotRows,
  target,
  text,
} from "./document-delete-lifecycle-fixture";
import { DELETE_CHANGE_NOT_SAVED, DELETE_NOT_KEPT } from "./document-delete-write";

pressEachControlAtItsOwnPlace();

const queuedLegacyDeletes = ["v1", "v2"].flatMap((version) =>
  (["write", "document-delete"] as const).flatMap((kind) =>
    (["permanent", "recoverable"] as const).map((liveMode) => ({ version, kind, liveMode }))
  )
);

test.each(queuedLegacyDeletes)(
  "queued version-one $kind DELETE on $version waits for deliberate Retry in $liveMode mode",
  ({ version, kind, liveMode }) =>
    onFakeClock(async () => {
      const h = harness();
      const key = "legacy-queued-delete";
      try {
        const raw = JSON.stringify({
          version: 1,
          key,
          kind,
          detail: kind === "write" ? null : { id: doc.id, recoverable: false },
          login: "alice",
          label: "Delete Test notes",
          presentation: "indicator",
          target: null,
          pressedAt: Date.now(),
          sent: false,
          request: { method: "DELETE", path: `/api/${version}/artifacts/${doc.id}` },
          state: { status: "queued" },
        });
        await h.coldLoad([[`dispatch.write:${key}`, raw]]);
        expect(h.deletes()).toEqual([]);
        expect(h.row()).toMatchObject({
          key,
          kind: "document-delete",
          resumed: true,
          sent: false,
          status: "refused",
        });
        expect(savedRecord(key)).toMatchObject({
          approval: { recoverable: false, deleteCount: null },
          priorPossible: false,
        });
        expect(savedRecord(key)).not.toHaveProperty("request");

        const beforeRetry = h.requestCount();
        h.holdCheck();
        await h.retry();
        expect(h.fetchEntries().slice(beforeRetry)).toMatchObject([
          { method: "GET", path: text, cache: "no-store" },
        ]);
        expect(h.hasHeldCheck()).toBe(true);
        expect(h.deletes()).toEqual([]);
        h.releaseCheck(mode(liveMode === "recoverable", 9));
        await h.drain();
        if (liveMode === "permanent") {
          expect(h.deletes()).toHaveLength(1);
          const [wire] = h.deletes();
          if (wire === undefined) throw new Error("Expected the guarded Delete.");
          expect(wire.path).toBe(target);
          expect(savedRecord(key, wire.records)).toMatchObject({
            approval: { recoverable: false, deleteCount: null },
            key,
            phase: "S",
            attempts: 1,
            wireRevision: 1,
          });
          await h.answer(new Response(null, { status: 204 }));
          expectCommitted(h, key);
          return;
        }
        expect(h.deletes()).toEqual([]);
        expectRefusal(h, "R", "indicator", /confirm Delete again/i, false);
        expect(h.row()?.key).toBe(key);
        expect(savedRecord(key)).toMatchObject({
          approval: { recoverable: false, deleteCount: null },
          outcome: { kind: "changed", observed: { recoverable: true, deleteCount: 9 } },
        });
      } finally {
        await h.dispose();
      }
    })
);

const equivalentSavedDeletes = ["v1", "v2"].flatMap((version) =>
  ["artifacts/unused/%2e%2e", "%61rtifacts", "artifacts/"].map((prefix) => ({
    version,
    prefix,
  }))
);

test.each(equivalentSavedDeletes)(
  "a saved equivalent $version artifact DELETE ($prefix) is migrated before startup can send it",
  ({ version, prefix }) =>
    onFakeClock(async () => {
      const h = harness();
      const key = "legacy-normalized-delete";
      const path = `/api/${version}/${prefix}/${doc.id}?source=restored`;
      try {
        await h.coldLoad([
          [
            `dispatch.write:${key}`,
            JSON.stringify({
              version: 1,
              kind: "write",
              key,
              login: "alice",
              label: "Delete Test notes",
              detail: null,
              presentation: "indicator",
              target: null,
              pressedAt: Date.now(),
              sent: false,
              request: { method: "DELETE", path },
              state: { status: "queued" },
            }),
          ],
        ]);
        await h.drain();
        expect(h.deletes()).toEqual([]);
        const record = savedRecord(key);
        expect(record).toMatchObject({
          key,
          id: doc.id,
          kind: "document-delete",
          phase: "R",
          approval: { recoverable: false, deleteCount: null },
        });
        expect(record).not.toHaveProperty("request");
      } finally {
        await h.dispose();
      }
    })
);

const terminalSaveFaults = [
  { transition: "P to A", from: "P", to: "A" },
  { transition: "S to C", from: "S", to: "C" },
] as const;
test.each([...terminalSaveFaults])(
  "a failed $transition save keeps exactly the original bytes",
  ({ from, to }) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        if (from === "P") {
          await prepare(h, "unconfirmed");
          h.setRead(mode);
          h.hold();
          await h.confirm();
        } else await prepare(h, "sending");
        const key = h.row()?.key;
        const prior = snapshotRows();
        expectSavedRows(h, from);
        const before = h.deletes();
        const refreshes = h.refreshes.length;
        h.denySave((name, raw) => name === `dispatch.write:${key}` && slotPhase(raw) === to);
        if (to === "A") {
          await h.close();
          expect(within(screen.getByTestId(header)).getByRole("alert")).toHaveTextContent(
            DELETE_CHANGE_NOT_SAVED
          );
        } else await h.answer(new Response(null, { status: 204 }));
        h.show(false);
        expect(h.saves.filter((save) => save.denied).map(({ raw }) => slotPhase(raw))).toEqual([
          to,
        ]);
        expect(snapshotRows()).toEqual(prior);
        expect(h.latest()?.kind).toBe("refused");
        expectStorageWarning(h, h.row()?.id);
        h.denySave(() => false);
        h.release();
        h.staleRetry(h.row()?.id);
        await h.drain();
        expect(h.refreshes).toHaveLength(refreshes);
        expect(h.deletes()).toEqual(before);
        expect(snapshotRows()).toEqual(prior);
        h.setRead(mode);
        await h.coldLoad(prior);
        await jump(6_000);
        expectRefusal(h, "U", "indicator", doc.issue_key ?? undefined);
        expect(h.row()?.key).toBe(key);
        expect(h.deletes()).toEqual(before);
      } finally {
        await h.dispose();
      }
    })
);

test("a failed first confirmation save starts neither a queue nor a comparison", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await h.open();
      expect(snapshotRows()).toEqual([]);
      h.denySave((_name, raw) => slotPhase(raw) === "N");
      await h.confirm();
      expect(h.saves.filter((save) => save.denied).map(({ raw }) => slotPhase(raw))).toEqual(["N"]);
      expect(h.queued).toEqual([]);
      expect(h.requestCount()).toBe(1);
      expectSavedRows(h);
      const alert = within(screen.getByRole("dialog")).getByRole("alert");
      expect(alert).toHaveTextContent(DELETE_NOT_KEPT);
      expect(alert).not.toHaveTextContent(DELETE_CHANGE_NOT_SAVED);
      await h.coldLoad([]);
      expect(h.deletes()).toEqual([]);
      expectSavedRows(h);
    } finally {
      await h.dispose();
    }
  }));

test("a refused Discard leaves its exact bytes and notice until a confirmed removal", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await prepare(h, "unconfirmed");
      h.show(false);
      const prior = snapshotRows();
      const notice = h.row();
      if (notice === undefined) throw new Error("No kept Delete notice to discard.");
      const receiptsBefore = h.receipts.length;
      const attempts = h.removals.length;
      const slot = prior[0];
      if (slot === undefined) throw new Error("No retained Delete to discard");
      h.denyRemove(slot[0]);
      await h.discard();
      expect(h.removals.slice(attempts)).toEqual([{ name: slot[0], raw: slot[1] }]);
      expect(snapshotRows()).toEqual(prior);
      expectRefusal(h, "U", "indicator", denied);
      expectStorageWarning(h, notice?.id);
      expect(
        h.receipts
          .slice(receiptsBefore)
          .some(({ outcome }) => outcome.kind === "discarded" && outcome.write.key === notice.key)
      ).toBe(false);
      h.denyRemove(undefined);
      await h.reload();
      expectRefusal(h, "U", "indicator", denied);
      await h.discard();
      expect(h.latest()?.kind).toBe("discarded");
      expect(snapshotRows()).toEqual([]);
      await h.reload();
      expect(pending()).not.toBeInTheDocument();
      expect(h.deletes()).toHaveLength(1);
    } finally {
      await h.dispose();
    }
  }));
