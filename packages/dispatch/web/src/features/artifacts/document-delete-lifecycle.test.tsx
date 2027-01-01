import { expect, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import {
  denied,
  dialog,
  doc,
  expectCommitted,
  expectNotified,
  expectRefusal,
  expectRouteReceipt,
  expectSavedRows,
  expectStorageWarning,
  harness,
  header,
  marked,
  missing,
  mode,
  noRoute,
  noText,
  type Phase,
  pending,
  pendingRow,
  phaseOf,
  prepare,
  refusal,
  refused,
  savedRecord,
  slotPhase,
  snapshotRows,
  states,
  target,
  text,
  unauthorized,
} from "./document-delete-lifecycle-fixture";
import { DeleteModeRefused, DocumentDeleteUnconfirmed } from "./document-delete-write";

pressEachControlAtItsOwnPlace();

const transitions = [
  "show",
  "confirm",
  "close",
  "unmount",
  "reload",
  "dialog retry",
  "pending retry",
  "stop",
  "discard",
  "sign-out starts",
  "hold fails",
  "sign-out succeeds",
  "mode agrees",
  "mode differs",
  "reconfirm",
  "committed reply",
  "definite refusal",
  "route not offered",
  "unauthorized",
  "ambiguous reply",
  "positive proof",
  "inconclusive proof",
  "persistence denied",
] as const;
type Outcome =
  | "default"
  | "committed"
  | "newer"
  | "older"
  | "unreadable"
  | "closed"
  | "permanent"
  | "recoverable";
const cells = states.flatMap((state) =>
  transitions.flatMap((event) => {
    const variants: readonly Outcome[] =
      state === "sending" && event === "stop"
        ? ["default", "committed"]
        : state === "sending" && event === "reload"
          ? ["default", "closed"]
          : event === "mode differs"
            ? state === "retry checking"
              ? ["default", "newer", "older", "unreadable"]
              : state === "not sent"
                ? ["default", "unreadable"]
                : ["default"]
            : event === "show" &&
                (state === "refused" ||
                  state === "unconfirmed" ||
                  state === "canceled" ||
                  state === "stopped")
              ? ["permanent", "recoverable"]
              : ["default"];
    return variants.map((outcome) => ({ state, event, outcome }));
  })
);

function expectDeleteMeaning(box: HTMLElement, recoverable: boolean) {
  const canRecover = /\brestore\s+(?:(?:can|will)\s+)?brings? (?:it|the document) back\b/i;
  const cannotRecover = /\bnothing brings it back\b/i;
  const noCopy = /\bkeeps no copy\b/i;
  if (recoverable) {
    expect(box).toHaveTextContent(canRecover);
    expect(box).toHaveTextContent(/\b(?:comments|asks|links)\b[^.]*\bstay\b/i);
    expect(box).not.toHaveTextContent(cannotRecover);
    expect(box).not.toHaveTextContent(noCopy);
  } else {
    expect(box).toHaveTextContent(cannotRecover);
    expect(box).toHaveTextContent(noCopy);
    expect(box).not.toHaveTextContent(canRecover);
  }
}

test("the zero-Delete assertion detects a fetch with no saved permit", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      expect(snapshotRows()).toEqual([]);
      expect(h.deletes()).toEqual([]);
      await h.sendWithoutPermit();
      expect(() => expect(h.deletes()).toEqual([])).toThrow();
      expect(h.deletes()).toMatchObject([{ method: "DELETE", path: target, records: [] }]);
    } finally {
      await h.dispose(false);
    }
  }));

test.each(cells)("Delete lifecycle: $state / $event ($outcome)", ({ state, event, outcome }) =>
  onFakeClock(async () => {
    const h = harness(event === "show" && outcome === "permanent");
    try {
      await prepare(h, state, outcome === "older" ? 1 : 0);
      const canceled = state === "canceled";
      const closed = canceled || state === "stopped";
      const terminalRefusal =
        state === "refused" || state === "unconfirmed" || state === "stopped" || canceled;
      const terminalPhase =
        state === "refused" || state === "unconfirmed" || canceled ? phaseOf[state] : "X";
      const checking = state === "retry checking";
      const reason = state === "refused" ? refused : state === "unconfirmed" ? denied : undefined;
      const before = h.deletes();
      const old = h.row();
      const staleId = old?.id ?? h.latest()?.write.id;
      const saved = snapshotRows();
      const requestCount = h.requestCount();
      const unchanged = () => {
        expect(h.row()).toEqual(old);
        expect(snapshotRows()).toEqual(saved);
        expect(h.requestCount()).toBe(requestCount);
      };
      let next: Phase | undefined = state === "committed" ? undefined : phaseOf[state];
      switch (event) {
        case "show": {
          if (state === "committed") {
            expect(screen.queryByTestId(header)).not.toBeInTheDocument();
            expect(dialog()).not.toBeInTheDocument();
            unchanged();
          } else if (state === "sending" || checking || state === "not sent") {
            const open = screen.getByRole("dialog");
            const copy = open.textContent;
            const busy = h.behindDialog(screen.getByTestId(header), "Deleting…");
            expect(busy).toHaveAttribute("aria-disabled", "true");
            expect(dialog()).toBe(open);
            expect(open.textContent).toBe(copy);
            unchanged();
          } else {
            if (!closed) await h.close();
            const count = h.requestCount();
            const recoverable = outcome === "recoverable";
            h.holdCheck();
            await h.requestConfirmation();
            expect(h.fetchEntries().slice(count)).toMatchObject([
              { method: "GET", path: text, cache: "no-store" },
            ]);
            expect(dialog()).not.toBeInTheDocument();
            h.releaseCheck(mode(recoverable, 7));
            await h.drain();
            expectDeleteMeaning(screen.getByRole("dialog"), recoverable);
            expect(h.requestCount()).toBe(count + 1);
            const notice = pendingRow(old?.id);
            expect(notice).toBeVisible();
            expect(notice).toHaveTextContent(doc.name);
            if (reason !== undefined) expect(notice).toHaveTextContent(reason);
            expect(h.row()).toMatchObject({ claimed: false, sent: true, status: "refused" });
            expect(h.row()?.key).toBe(old?.key);
            expect(snapshotRows()).toEqual(saved);

            h.hold();
            await h.confirm();
            const fresh = h.rows().find((row) => row.key !== old?.key);
            expect(fresh).toMatchObject({ status: "queued", sent: false });
            expect(savedRecord(fresh?.key)).toMatchObject({
              phase: "N",
              approval: { recoverable, deleteCount: 7 },
            });
            expect(h.requestCount()).toBe(count + 1);
            await h.close();
            h.release();
            await h.drain();
            expect(snapshotRows()).toEqual(saved);
          }
          break;
        }
        case "confirm":
          if (state === "sending" || checking || state === "not sent") {
            await h.pressBusy(screen.getByRole("dialog"));
            unchanged();
          } else if (terminalRefusal) {
            if (!closed) await h.close();
            h.setRead(mode);
            await h.open();
            h.hold();
            await h.confirm();
            expect(h.rows()).toHaveLength(2);
            expect(h.rows().find((row) => row.key === old?.key)).toMatchObject({
              claimed: false,
              sent: true,
              status: "refused",
            });
            const fresh = h.rows().find((row) => row.key !== old?.key);
            expect(fresh).toMatchObject({ status: "queued", sent: false });
            expect(pendingRow(old?.id)).toHaveTextContent(doc.name);
            expect(savedRecord(fresh?.key).phase).toBe("N");
            expect(savedRecord(old?.key)).toEqual(savedRecord(old?.key, saved));
            await h.close();
            h.release();
            await h.drain();
            expectRefusal(h, terminalPhase, "indicator", reason);
            expect(h.row()?.key).toBe(old?.key);
          } else expect(dialog()).not.toBeInTheDocument();
          break;
        case "reconfirm": {
          if (state !== "refused" && state !== "unconfirmed") {
            const box = dialog();
            const controls = box === null ? screen : within(box);
            expect(
              controls.queryByRole("button", { name: "Confirm again" })
            ).not.toBeInTheDocument();
            unchanged();
            break;
          }
          h.setRead(() => mode(true));
          await h.confirm();
          expect(h.deletes()).toEqual(before);
          expect(pending()).not.toBeInTheDocument();
          expectSavedRows(h, state === "refused" ? "R" : "U");
          expect(within(screen.getByRole("dialog")).getByRole("alert")).toBeVisible();
          await h.confirm("Confirm again");
          expect(h.deletes()).toHaveLength(before.length + 1);
          expect(h.deletes().at(-1)?.key).not.toBe(old?.key);
          await h.answer(new Response(null, { status: 204 }));
          expectCommitted(h, h.deletes().at(-1)?.key);
          expectSavedRows(h);
          return;
        }
        case "close":
        case "unmount":
        case "reload": {
          if (state === "not sent")
            expect(h.row()).toMatchObject({ status: "queued", sent: false });
          if (event === "close") {
            if (dialog() !== null) await h.close();
            if (checking) {
              next = "A";
              expectRefusal(h, "A", "indicator", doc.issue_key ?? undefined);
            }
            if (state === "sending") {
              expect(h.row()).toMatchObject({ key: old?.key, status: "sending", sent: true });
              expectSavedRows(h, "S");
              expect(savedRecord(old?.key)).toMatchObject({ revoked: "cancel", wireRevision: 1 });
              expect(pendingRow(old?.id)).toHaveTextContent(doc.name);
              await h.answer(new Response(null, { status: 204 }));
              next = undefined;
              expectCommitted(h, old?.key);
              expect(pending()).not.toBeInTheDocument();
            }
            if (closed) expectRefusal(h, terminalPhase, "indicator", reason);
            else if (terminalRefusal) {
              expect(h.row()).toMatchObject({ claimed: true });
              const shown = within(screen.getByTestId(header)).getByRole("alert");
              expect(shown).toBeVisible();
              if (reason !== undefined) expect(shown).toHaveTextContent(reason);
              expect(pendingRow(old?.id)).not.toBeInTheDocument();
            }
          } else if (event === "unmount") {
            h.show(false);
            await h.drain();
            if (terminalRefusal) expectRefusal(h, terminalPhase, "indicator", reason);
            else if (checking) {
              next = "A";
              expectRefusal(h, "A", "indicator", doc.issue_key ?? undefined);
            } else if (state === "sending") {
              expect(pendingRow(old?.id)).toHaveTextContent(doc.name);
              expect(savedRecord(old?.key)).toMatchObject({ revoked: "cancel", wireRevision: 1 });
            }
          } else if (outcome === "closed") {
            await h.close();
            const kept = snapshotRows();
            expect(savedRecord(old?.key, kept)).toMatchObject({ phase: "S", revoked: "cancel" });
            h.setRead(mode);
            await h.coldLoad(kept);
            await jump(6_000);
            next = "U";
            expectRefusal(h, "U", "indicator", doc.issue_key ?? undefined);
            expect(savedRecord(old?.key)).toMatchObject({ revoked: "cancel", wireRevision: 1 });
          } else {
            if (state === "sending" || checking) h.setRead(marked);
            await h.reload();
            if (terminalRefusal) {
              expectRefusal(h, terminalPhase, "indicator", reason);
              expect(h.row()?.key).toBe(old?.key);
            } else if (state === "sending" || checking) {
              next = undefined;
              expectCommitted(h, old?.key);
            }
          }
          if (state === "not sent") {
            next = undefined;
            h.release();
            await h.drain();
            expect(h.rows()).toEqual([]);
            expect(dialog()).not.toBeInTheDocument();
          }
          break;
        }
        case "dialog retry":
          if (terminalRefusal && !closed) {
            h.setRead(mode);
            await h.confirm();
            expect(h.deletes()).toHaveLength(2);
            const [first, second] = h.deletes();
            expect(first?.key).toBeTruthy();
            expect(second?.key).toBeTruthy();
            expect(second?.key).toBe(first?.key);
            await h.answer(new Response(null, { status: 204 }));
            expectCommitted(h, old?.key);
            expectSavedRows(h);
            return;
          }
          if (state === "sending" || checking || state === "not sent")
            expect(
              within(screen.getByRole("dialog")).queryByRole("button", { name: "Delete" })
            ).toBeNull();
          else expect(dialog()).not.toBeInTheDocument();
          unchanged();
          break;
        case "pending retry":
          if (canceled) {
            expectRefusal(h, "A", "indicator", doc.issue_key ?? undefined);
            expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
            h.staleRetry(staleId);
            unchanged();
          } else if (terminalRefusal) {
            h.show(false);
            expectRefusal(h, terminalPhase, "indicator", reason);
            h.setRead(() => mode(true));
            await h.retry();
            const row = h.row();
            const rejected = row?.status === "refused" && row.refusal;
            expect(rejected).toBeInstanceOf(DeleteModeRefused);
            next = state === "refused" ? "R" : "U";
            expectRefusal(h, next, "indicator");
            const notice = pendingRow(old?.id);
            if (notice === null) throw new Error("Missing the retried notice");
            expect(within(notice).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
          } else {
            expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
            h.staleRetry(staleId);
            unchanged();
          }
          break;
        case "stop":
          if (state === "not sent") {
            expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
            expect(h.staleStop(staleId)).toBe(false);
            unchanged();
          } else if (checking) {
            h.hold();
            await h.readAbort;
            await h.drain();
            h.releaseCheck(mode());
            h.behindDialog(h.notice(), "Stop trying");
            await h.close();
            expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
            h.release();
            await h.drain();
            next = "A";
            expectRefusal(h, "A", "indicator", doc.issue_key ?? undefined);
          } else if (state === "sending") {
            h.hold();
            await h.stop();
            expect(savedRecord(old?.key)).toMatchObject({
              phase: "X",
              revoked: "stop",
              wireRevision: 1,
            });
            expect(h.hasWireReply()).toBe(true);
            if (outcome === "committed") {
              await h.answer(new Response(null, { status: 204 }));
              next = undefined;
              expectCommitted(h, old?.key);
              expect(pending()).not.toBeInTheDocument();
            } else {
              await h.answer(missing());
              next = "U";
              expectRefusal(h, "U", "indicator");
            }
            h.release();
            await h.drain();
          } else {
            expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
            expect(h.staleStop(staleId)).toBe(false);
            unchanged();
          }
          break;
        case "discard":
          if (state === "not sent") {
            next = undefined;
            expect(pendingRow(old?.id)).toBeVisible();
            expect(h.row()).toMatchObject({ status: "queued", sent: false });
            await h.discard();
            h.release();
            await h.drain();
            expect(h.latest()?.kind).toBe("discarded");
            expect(h.rows()).toEqual([]);
            expect(snapshotRows()).toEqual([]);
          } else if (terminalRefusal) {
            next = undefined;
            h.show(false);
            await h.discard();
            expect(h.rows()).toEqual([]);
            expect(snapshotRows()).toEqual([]);
            expect(pending()).not.toBeInTheDocument();
          } else {
            expect(screen.queryByRole("button", { name: "Discard" })).not.toBeInTheDocument();
            expect(h.staleDiscard(staleId)).toBe(false);
            unchanged();
          }
          break;
        case "sign-out starts": {
          if (state === "not sent") {
            h.holdCheck();
            h.release();
            await h.drain();
          }
          const comparing = state === "not sent" || checking;
          expect(h.hasHeldCheck()).toBe(comparing);
          expect(h.hasWireReply()).toBe(state === "sending");
          const count = h.requestCount();
          h.hold();
          if (comparing) {
            await h.readAbort;
            h.releaseCheck(mode());
          }
          await h.drain();
          expect(h.requestCount()).toBe(count);
          expect(snapshotRows()).toEqual(saved);
          if (comparing) {
            expect(h.row()).toMatchObject({
              key: old?.key,
              status: "queued",
              signingOutElsewhere: true,
            });
            expect(pendingRow(old?.id)).toHaveTextContent(/sign-in/);
          } else if (state === "sending") {
            expect(h.row()).toMatchObject({ key: old?.key, status: "sending" });
            expect(h.hasWireReply()).toBe(true);
          } else if (terminalRefusal) {
            expectRefusal(h, terminalPhase, closed ? "indicator" : "view", reason);
          } else {
            expect(dialog()).not.toBeInTheDocument();
            expect(h.rows()).toEqual([]);
          }
          break;
        }
        case "hold fails":
          if (state === "not sent") {
            expect(h.row()).toMatchObject({ status: "queued", sent: false });
            expect(h.deletes()).toEqual([]);
            h.release();
            await h.drain();
            expect(h.deletes()).toHaveLength(1);
            expect(h.hasWireReply()).toBe(true);
            expectSavedRows(h, "S");
            return;
          }
          h.hold();
          if (state === "sending") {
            await h.answer(new Response(null, { status: 204 }));
          } else if (checking) {
            await h.readAbort;
            await h.drain();
            expect(h.row()).toMatchObject({ status: "queued", sent: true });
            h.releaseCheck(mode());
            h.setRead(marked);
          }
          h.release();
          await h.drain();
          if (state === "sending" || checking) {
            next = undefined;
            expectCommitted(h, old?.key);
          }
          if (canceled) expectRefusal(h, "A", "indicator", doc.issue_key ?? undefined);
          else if (terminalRefusal)
            expectRefusal(h, terminalPhase, closed ? "indicator" : "view", reason);
          break;
        case "sign-out succeeds":
          if (state === "not sent")
            expect(h.row()).toMatchObject({ status: "queued", sent: false });
          h.signOut();
          next = undefined;
          expect(h.rows()).toEqual([]);
          expect(snapshotRows()).toEqual([]);
          expect(pending()).not.toBeInTheDocument();
          if (h.hasWireReply()) {
            const receipts = h.receipts.length;
            const refreshes = h.refreshes.length;
            await h.answer(new Response(null, { status: 204 }));
            expect(h.receipts).toHaveLength(receipts);
            expect(h.refreshes).toHaveLength(refreshes);
          }
          break;
        case "mode agrees":
        case "mode differs":
          if (state === "not sent") {
            h.holdCheck();
            h.release();
            await h.drain();
          }
          if (state === "not sent" || checking) {
            const prior = h.deletes().length;
            expect(h.hasHeldCheck()).toBe(true);
            const reply =
              outcome === "unreadable"
                ? Response.json({ code: "FORBIDDEN", error: denied }, { status: 403 })
                : outcome === "newer"
                  ? mode(true, 1)
                  : outcome === "older"
                    ? mode()
                    : mode(event === "mode differs");
            await act(async () => h.releaseCheck(reply));
            await h.drain();
            if (event === "mode agrees") {
              expect(h.deletes()).toHaveLength(prior + 1);
              if (checking) expect(h.deletes().at(-1)?.key).toBe(h.deletes()[0]?.key);
              expect(h.hasWireReply()).toBe(true);
              expectSavedRows(h, "S");
              return;
            }
            if (outcome === "newer") {
              next = undefined;
              expectCommitted(h, old?.key);
              expect(pending()).not.toBeInTheDocument();
              break;
            }
            const result = h.latest();
            const refused = result?.kind === "refused" && result.refusal;
            if (outcome === "unreadable" && !checking) {
              expect(refused).toBeInstanceOf(Error);
              expect(refused).not.toBeInstanceOf(DocumentDeleteUnconfirmed);
              expect(refused).toHaveProperty("message", denied);
            } else {
              const expected =
                outcome === "unreadable" ? DocumentDeleteUnconfirmed : DeleteModeRefused;
              expect(refused).toBeInstanceOf(expected);
            }
            next = checking ? "U" : "R";
            if (checking)
              expectRefusal(
                h,
                "U",
                "view",
                outcome === "unreadable" ? (doc.issue_key ?? undefined) : undefined
              );
            else expectRefusal(h, "R", "view", undefined, false);
          } else {
            expect(h.hasWireReply()).toBe(state === "sending");
            expect(h.hasHeldCheck()).toBe(false);
            unchanged();
          }
          break;
        case "route not offered":
          if (state === "sending") {
            await h.answer(noRoute());
            next = "N";
            expectRouteReceipt(h, old?.key, 1, 1, "N");
          } else {
            expect(h.hasWireReply()).toBe(false);
            unchanged();
          }
          break;
        case "unauthorized":
          if (state === "not sent") {
            h.holdCheck();
            h.release();
            await h.drain();
          }
          if (state === "not sent" || checking) {
            expect(h.hasHeldCheck()).toBe(true);
            await act(async () => h.releaseCheck(unauthorized()));
            await h.drain();
          } else if (state === "sending") {
            await h.answer(unauthorized());
          } else {
            expect(h.hasHeldCheck()).toBe(false);
            expect(h.hasWireReply()).toBe(false);
            unchanged();
            break;
          }
          next = checking ? "U" : "R";
          expectNotified(h, next);
          expect(savedRecord(old?.key).outcome).toMatchObject({
            kind: "api",
            status: 401,
            code: "UNAUTHORIZED",
          });
          expectRefusal(h, next, "view", "The test session ended.", state !== "not sent");
          break;
        case "persistence denied": {
          if (state === "not sent") {
            h.holdCheck();
            h.release();
            await h.drain();
          }
          h.denySave((name) => name === `dispatch.write:${old?.key}`);
          const effects = h.refreshes.length;
          const canTry =
            checking ||
            state === "not sent" ||
            state === "sending" ||
            (terminalRefusal && !canceled);
          if (checking || state === "not sent") {
            expect(h.hasHeldCheck()).toBe(true);
            await act(async () => h.releaseCheck(mode()));
            await h.drain();
          } else if (state === "sending") {
            await h.answer(Response.json({ code: "TRANSACTION_OUTCOME_UNKNOWN" }, { status: 503 }));
          } else if (canTry) {
            h.show(false);
            await h.retry();
          } else {
            expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
            expect(h.hasWireReply()).toBe(false);
            h.staleRetry(staleId);
            unchanged();
          }
          const attemptedPhase =
            state === "sending"
              ? "U"
              : checking || state === "not sent"
                ? "S"
                : state === "refused"
                  ? "N"
                  : "P";
          expect(h.saves.filter((save) => save.denied).map(({ raw }) => slotPhase(raw))).toEqual(
            canTry ? [attemptedPhase] : []
          );
          expect(snapshotRows()).toEqual(saved);
          if (canTry) {
            h.show(false);
            expectStorageWarning(h, old?.id);
            h.denySave(() => false);
            h.release();
            const count = h.requestCount();
            h.staleRetry(staleId);
            await h.drain();
            expect(h.requestCount()).toBe(count);
            expect(h.refreshes).toHaveLength(effects);
            expect(snapshotRows()).toEqual(saved);
            if (state === "sending" || state === "not sent") {
              h.setRead(mode);
              await h.coldLoad(saved);
              if (state === "sending") {
                next = "U";
                expectRefusal(h, "U", "indicator", doc.issue_key ?? undefined);
                expect(h.row()?.key).toBe(old?.key);
              } else next = undefined;
            }
          }
          break;
        }
        case "committed reply":
        case "definite refusal":
        case "ambiguous reply":
        case "positive proof":
        case "inconclusive proof":
          if (checking && (event === "positive proof" || event === "inconclusive proof")) {
            await act(async () => h.releaseCheck(noText()));
            await h.drain();
            await h.answerList(
              event === "positive proof"
                ? Response.json([{ id: "another document" }])
                : Response.json([{ id: doc.id }])
            );
            if (event === "positive proof") {
              next = undefined;
              expectCommitted(h, old?.key);
            } else {
              next = "U";
              expectRefusal(h, "U", "view", doc.issue_key ?? undefined);
            }
            break;
          }
          if (state !== "sending") {
            expect(h.hasWireReply()).toBe(false);
            expect(h.hasProofReply()).toBe(false);
            unchanged();
            break;
          }
          if (event === "committed reply") {
            await h.answer(new Response(null, { status: 204 }));
            next = undefined;
            expectCommitted(h, old?.key);
          } else if (event === "definite refusal") {
            await h.answer(refusal());
            next = "R";
            expectNotified(h, "R");
            expectRefusal(h, "R", "view", refused);
          } else if (event === "ambiguous reply") {
            await h.readback(noText());
            expect(h.hasProofReply()).toBe(true);
            expect(h.row()).toMatchObject({ status: "sending", sent: true });
            expect(h.latest()).toBeUndefined();
          } else {
            await h.readback(noText());
            await h.answerList(
              event === "positive proof"
                ? Response.json([{ id: "another document" }])
                : Response.json([{ id: doc.id }])
            );
            if (event === "positive proof") {
              next = undefined;
              expectCommitted(h, old?.key);
            } else {
              next = "U";
              expectNotified(h, "U");
              const result = h.latest();
              expect(result?.kind === "refused" && result.refusal).toBeInstanceOf(
                DocumentDeleteUnconfirmed
              );
              expectRefusal(h, "U", "view", doc.issue_key ?? undefined);
            }
          }
          break;
      }
      expect(h.deletes()).toEqual(before);
      expectSavedRows(h, ...(next === undefined ? [] : [next]));
    } finally {
      await h.dispose();
    }
  })
);
