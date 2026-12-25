import { expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { signedInClient } from "../../__tests__/reloaded-write";
import { userOnFakeClock } from "../../__tests__/user";
import type { Artifact } from "../../api/types";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { type WriteOutcome, writesOf } from "../writes/write-store";
import { RemoveDocument } from "./DocumentWayBack";
import { normalizeSavedDocumentDelete } from "./document-delete-kind";
import { DeleteModeRefused, DocumentDeleteUnconfirmed } from "./document-delete-write";

const doc: Artifact = {
  id: "test-notes",
  issue_key: "CORE-1",
  project: "CORE",
  name: "Test notes",
  kind: "doc",
  primary: false,
  session_id: null,
  ref_key: "CORE-1/test-notes",
  slug: "test-notes",
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  versions: [],
};
const text = `/api/v1/artifacts/${doc.id}/text`;
const target = `/api/v1/artifacts/${doc.id}`;
const list = "/api/v1/issues/CORE-1/artifacts?include_deleted=true";
const denied = "The owner list denied this read.";
const refused = "The document is pinned.";
const header = "delete-host";
const pending = () => screen.queryByTestId("pending-writes");
const dialog = () => screen.queryByRole("dialog");
const snapshotRows = (): readonly [string, string][] =>
  Object.keys(window.sessionStorage)
    .filter((name) => name.startsWith("dispatch.write:"))
    .map((name) => [name, window.sessionStorage.getItem(name) ?? ""]);
const mode = (document_delete = false, delete_count = 0) =>
  Response.json({ document_delete, delete_count });
const noText = () => Response.json({ code: "ARTIFACT_TEXT_NOT_FOUND" }, { status: 404 });
const marked = () => Response.json({ code: "ARTIFACT_DELETED" }, { status: 410 });
const missing = () =>
  Response.json({ code: "ARTIFACT_NOT_FOUND", error: "artifact not found" }, { status: 404 });
const refusal = () =>
  Response.json({ code: "ARTIFACT_NOT_UNTOUCHED", error: refused }, { status: 409 });

const states = [
  "not sent",
  "retry checking",
  "sending",
  "committed",
  "refused",
  "unconfirmed",
  "stopped",
] as const;
type State = (typeof states)[number];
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
  "hold fails",
  "sign-out succeeds",
  "mode agrees",
  "mode differs",
  "committed reply",
  "definite refusal",
  "ambiguous reply",
  "positive proof",
  "inconclusive proof",
] as const;
type Outcome = "default" | "committed" | "newer" | "older" | "unreadable";
const cells = states.flatMap((state) =>
  transitions.flatMap((event) => {
    const variants: readonly Outcome[] =
      state === "sending" && event === "stop"
        ? ["default", "committed"]
        : event === "mode differs"
          ? state === "retry checking"
            ? ["default", "newer", "older", "unreadable"]
            : state === "not sent"
              ? ["default", "unreadable"]
              : ["default"]
          : ["default"];
    return variants.map((outcome) => ({ state, event, outcome }));
  })
);

function harness() {
  const user = userOnFakeClock();
  let client = signedInClient();
  let writes = writesOf(client);
  let host = true;
  let held = false;
  let preflight: ReturnType<typeof Promise.withResolvers<Response>> | undefined;
  let response: ReturnType<typeof Promise.withResolvers<Response>> | undefined;
  let proof: ReturnType<typeof Promise.withResolvers<Response>> | undefined;
  let read: () => Response = mode;
  const receipts: WriteOutcome[] = [];
  let unlisten = writes.onOutcome((outcome) => receipts.push(outcome));
  const requests: { readonly method: string; readonly path: string; readonly key?: string }[] = [];
  const readAbort = Promise.withResolvers<void>();
  const observe = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const path = String(input);
    const method = init?.method ?? "GET";
    const key =
      method === "DELETE"
        ? writes.rows().find((row) => row.status === "sending" || row.status === "late")?.key
        : undefined;
    requests.push(key === undefined ? { method, path } : { method, path, key });
    if (method === "DELETE" && path === target) {
      if (response !== undefined) throw new Error("Duplicate DELETE while its reply is held");
      response = Promise.withResolvers<Response>();
      return response.promise;
    }
    if (method === "GET" && path === text) {
      if (!held) return read();
      if (preflight !== undefined) throw new Error("Duplicate held preflight");
      preflight = Promise.withResolvers<Response>();
      const gate = preflight;
      init?.signal?.addEventListener(
        "abort",
        () => {
          readAbort.resolve();
          gate.reject(new DOMException("The held read stopped", "AbortError"));
        },
        { once: true }
      );
      return gate.promise;
    }
    if (method === "GET" && path === list) {
      expect(init?.cache).toBe("no-store");
      if (proof !== undefined) throw new Error("Duplicate held proof list");
      proof = Promise.withResolvers<Response>();
      return proof.promise;
    }
    throw new Error(`Unexpected ${method} ${path}`);
  };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(observe, { preconnect: globalThis.fetch.preconnect })
  );
  const tree = () => (
    <QueryClientProvider client={client}>
      {host ? (
        <div data-testid={header}>
          <RemoveDocument
            artifact={doc}
            documentDelete={false}
            isClosed={false}
            onRemoved={() => show(false)}
          />
        </div>
      ) : null}
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  let view = render(tree());
  function show(next: boolean) {
    host = next;
    view.rerender(tree());
  }
  const drain = () => jump(0);
  async function requestConfirmation() {
    await user.click(within(screen.getByTestId(header)).getByRole("button", { name: "Delete" }));
    await drain();
  }
  async function open() {
    await requestConfirmation();
    expect(dialog()).toBeVisible();
  }
  async function pressBusy(owner: HTMLElement, location: "dialog" | "host") {
    const buttons = within(owner).getAllByRole("button", { name: "Deleting…" });
    const controls = buttons.filter(
      (button) => (button.closest("[role=dialog]") !== null) === (location === "dialog")
    );
    expect(controls).toHaveLength(1);
    const control = controls[0];
    if (control === undefined) throw new Error(`Missing busy ${location} control`);
    expect(control).toHaveAttribute("aria-disabled", "true");
    await user.click(control);
    await drain();
  }
  async function confirm() {
    const box = dialog();
    if (box === null) throw new Error("No Delete dialog");
    await user.click(within(box).getByRole("button", { name: "Delete" }));
    await drain();
  }
  async function close() {
    const box = dialog();
    if (box === null) throw new Error("No Delete dialog to close");
    await act(async () => user.click(within(box).getByRole("button", { name: "Cancel" })));
    await drain();
    expect(dialog()).not.toBeInTheDocument();
  }
  function releaseCheck(answer: Response) {
    const gate = preflight;
    if (gate === undefined) throw new Error("No held preflight");
    preflight = undefined;
    held = false;
    gate.resolve(answer);
  }
  async function answer(value: Response) {
    const gate = response;
    if (gate === undefined) throw new Error("No pending DELETE reply");
    response = undefined;
    await act(async () => {
      gate.resolve(value);
    });
    await drain();
  }
  async function readback(value: Response) {
    read = () => value.clone();
    await answer(missing());
  }
  async function answerList(value: Response) {
    const gate = proof;
    if (gate === undefined) throw new Error("No pending owner proof");
    proof = undefined;
    await act(async () => {
      gate.resolve(value);
    });
    await drain();
  }
  async function stop() {
    await jump(SEND_DEADLINE_MS);
    const control = within(screen.getByTestId("pending-writes")).getByRole("button", {
      name: "Stop trying",
    });
    await user.click(control);
    await drain();
  }
  async function reload() {
    const kept = snapshotRows();
    unlisten();
    view.unmount();
    writes.clear();
    // The old document and its in-flight requests cannot deliver a new result to the tab.
    preflight?.resolve(mode());
    response?.resolve(new Response(null, { status: 204 }));
    proof?.resolve(Response.json([]));
    preflight = undefined;
    response = undefined;
    proof = undefined;
    held = false;
    for (const [name, value] of kept) window.sessionStorage.setItem(name, value);
    client = signedInClient();
    writes = writesOf(client);
    unlisten = writes.onOutcome((outcome) => receipts.push(outcome));
    view = render(tree());
    act(() => writes.resume("alice", normalizeSavedDocumentDelete));
    await drain();
  }
  function dispose() {
    unlisten();
    view.unmount();
    writes.clear();
    preflight?.resolve(mode());
    response?.resolve(new Response(null, { status: 204 }));
    proof?.resolve(Response.json([]));
    fetch.mockRestore();
  }
  return {
    open,
    requestConfirmation,
    pressBusy,
    confirm,
    close,
    show,
    stop,
    drain,
    reload,
    dispose,
    answer,
    readback,
    answerList,
    releaseCheck,
    readAbort: readAbort.promise,
    holdCheck: () => {
      held = true;
    },
    setRead: (next: () => Response) => {
      read = next;
    },
    hold: () => act(() => writes.holdFor("alice")),
    release: () => act(() => writes.release("alice")),
    signOut: () => {
      show(false);
      act(() => writes.signedOut("alice"));
    },
    hasWireReply: () => response !== undefined,
    hasProofReply: () => proof !== undefined,
    hasHeldCheck: () => preflight !== undefined,
    deletes: () => requests.filter((request) => request.method === "DELETE"),
    requestCount: () => requests.length,
    row: () => writes.rows()[0],
    rows: () => writes.rows(),
    latest: () => receipts.at(-1),
    retry: async () => {
      await user.click(
        within(screen.getByTestId("pending-writes")).getByRole("button", { name: "Retry" })
      );
      await drain();
    },
    discard: async () => {
      await user.click(
        within(screen.getByTestId("pending-writes")).getByRole("button", { name: "Discard" })
      );
      await drain();
    },
  };
}
type Harness = ReturnType<typeof harness>;

async function prepare(h: Harness, state: State, count = 0) {
  if (state === "not sent") return;
  h.setRead(() => mode(false, count));
  await h.open();
  await h.confirm();
  expect(h.deletes()).toHaveLength(1);
  expect(h.hasWireReply()).toBe(true);
  if (state === "sending") return;
  if (state === "committed") await h.answer(new Response(null, { status: 204 }));
  else if (state === "refused") await h.answer(refusal());
  else {
    await h.readback(noText());
    expect(h.hasProofReply()).toBe(true);
    if (state === "stopped") await h.stop();
    await h.answerList(Response.json({ error: denied }, { status: 403 }));
  }
  expect(h.hasWireReply()).toBe(false);
  if (state === "committed") expect(h.latest()?.kind).toBe("landed");
  else {
    expect(h.row()).toMatchObject({ status: "refused", sent: true, claimed: true });
    expect(within(screen.getByRole("dialog")).getByRole("alert")).toBeVisible();
    expect(pending()).not.toBeInTheDocument();
    if (state === "retry checking") {
      h.holdCheck();
      await h.confirm();
      expect(h.row()).toMatchObject({ status: "sending", sent: true });
      expect(h.hasHeldCheck()).toBe(true);
      expect(h.hasWireReply()).toBe(false);
    }
  }
}

function expectRefusal(h: Harness, owner: "view" | "indicator", reason?: string, sent = true) {
  expect(h.rows()).toHaveLength(1);
  expect(h.row()).toMatchObject({ status: "refused", sent, claimed: owner === "view" });
  const entry = snapshotRows().find(([name]) => name === `dispatch.write:${h.row()?.key}`);
  expect(entry).toBeDefined();
  expect(JSON.parse(entry?.[1] ?? "{}")).toMatchObject({ sent, state: { status: "refused" } });
  if (owner === "view") {
    const shown = within(screen.getByRole("dialog")).getByRole("alert");
    expect(shown).toBeVisible();
    if (reason !== undefined) expect(shown).toHaveTextContent(reason);
    expect(pending()).not.toBeInTheDocument();
  } else {
    const shown = screen.getByTestId("pending-writes");
    expect(shown).toHaveTextContent(doc.name);
    if (reason !== undefined) expect(shown).toHaveTextContent(reason);
    expect(dialog()).not.toBeInTheDocument();
  }
}

function expectSavedRows(h: Harness) {
  const rows = h.rows();
  expect(snapshotRows()).toHaveLength(rows.length);
  for (const row of rows) {
    const raw = window.sessionStorage.getItem(`dispatch.write:${row.key}`);
    expect(raw).not.toBeNull();
    expect(JSON.parse(raw ?? "{}")).toMatchObject({
      key: row.key,
      sent: row.sent,
      state: { status: row.status },
    });
  }
}

// Every cell of the PR lifecycle table uses the real component, store, and wire adapter.
// For a reply that cannot occur, require no pending wire reply or extra DELETE instead of inventing one.
test.each(cells)("Delete lifecycle: $state / $event ($outcome)", ({ state, event, outcome }) =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await prepare(h, state, outcome === "older" ? 1 : 0);
      const terminalRefusal = state === "refused" || state === "unconfirmed" || state === "stopped";
      const checking = state === "retry checking";
      const reason = state === "refused" ? refused : state === "unconfirmed" ? denied : undefined;
      const before = h.deletes();
      const old = h.row();
      const saved = snapshotRows();
      switch (event) {
        case "show":
          if (state === "not sent") await h.open();
          else if (state === "committed") {
            expect(screen.queryByTestId(header)).not.toBeInTheDocument();
          } else if (state === "sending" || checking) {
            const count = h.requestCount();
            await h.pressBusy(screen.getByTestId(header), "host");
            expect(dialog()).toBeVisible();
            expect(h.row()).toEqual(old);
            expect(h.requestCount()).toBe(count);
          } else {
            await h.close();
            h.setRead(mode);
            const count = h.requestCount();
            await h.open();
            expect(h.requestCount()).toBe(count + 1);
            expectRefusal(h, "view", reason);
            expect(h.row()?.key).toBe(old?.key);
          }
          break;
        case "confirm":
          if (state === "not sent") {
            await h.open();
            await h.confirm();
            expect(h.deletes()).toHaveLength(1);
            return;
          }
          if (state === "sending" || checking) {
            const count = h.requestCount();
            await h.pressBusy(screen.getByRole("dialog"), "dialog");
            expect(h.row()).toEqual(old);
            expect(h.requestCount()).toBe(count);
          } else if (terminalRefusal) {
            await h.close();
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
            expect(pending()).toHaveTextContent(doc.name);
            await h.close();
            h.release();
            await h.drain();
            expectRefusal(h, "indicator", reason);
            expect(h.row()?.key).toBe(old?.key);
          } else expect(dialog()).not.toBeInTheDocument();
          break;
        case "close":
        case "unmount":
        case "reload": {
          if (state === "not sent") {
            await h.open();
            h.hold();
            await h.confirm();
            expect(h.row()).toMatchObject({ status: "queued", sent: false });
          }
          if (event === "close") {
            if (dialog() !== null) await h.close();
            if (checking) expectRefusal(h, "indicator", doc.issue_key ?? undefined);
            if (state === "sending") {
              expect(h.row()).toMatchObject({ key: old?.key, status: "sending", sent: true });
              expectSavedRows(h);
              expect(pending()).toHaveTextContent(/saving 1 change/i);
              await h.answer(new Response(null, { status: 204 }));
              expect(h.latest()?.kind).toBe("landed");
              expect(h.rows()).toEqual([]);
              expect(pending()).not.toBeInTheDocument();
            }
            if (terminalRefusal) {
              expect(h.row()).toMatchObject({ claimed: true });
              const shown = within(screen.getByTestId(header)).getByRole("alert");
              expect(shown).toBeVisible();
              if (reason !== undefined) expect(shown).toHaveTextContent(reason);
              expect(pending()).not.toBeInTheDocument();
            }
          } else if (event === "unmount") {
            h.show(false);
            await h.drain();
            if (terminalRefusal) expectRefusal(h, "indicator", reason);
            else if (checking) expectRefusal(h, "indicator", doc.issue_key ?? undefined);
            else if (state === "sending") expect(pending()).toBeVisible();
          } else {
            if (state === "sending" || checking) h.setRead(marked);
            await h.reload();
            if (terminalRefusal) {
              expectRefusal(h, "indicator", reason);
              expect(h.row()?.key).toBe(old?.key);
            } else if (state === "sending" || checking) {
              expect(h.latest()?.kind).toBe("landed");
              expect(h.rows()).toEqual([]);
            }
          }
          if (state === "not sent") {
            h.release();
            await h.drain();
            expect(h.rows()).toEqual([]);
            expect(dialog()).not.toBeInTheDocument();
          }
          break;
        }
        case "dialog retry":
          if (terminalRefusal) {
            h.setRead(mode);
            await h.confirm();
            expect(h.deletes()).toHaveLength(2);
            const [first, second] = h.deletes();
            expect(first?.key).toBeTruthy();
            expect(second?.key).toBeTruthy();
            if (state === "refused") expect(second?.key).not.toBe(first?.key);
            else expect(second?.key).toBe(first?.key);
            await h.answer(new Response(null, { status: 204 }));
            expect(h.rows()).toEqual([]);
            return;
          }
          if (state === "sending" || checking)
            expect(
              within(screen.getByRole("dialog")).queryByRole("button", { name: "Delete" })
            ).toBeNull();
          else expect(dialog()).not.toBeInTheDocument();
          break;
        case "pending retry":
          if (terminalRefusal) {
            h.show(false);
            expectRefusal(h, "indicator", reason);
            h.setRead(() => mode(true));
            await h.retry();
            const row = h.row();
            expect(row?.status === "refused" && row.refusal).toBeInstanceOf(DeleteModeRefused);
            expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
            expectRefusal(h, "indicator", undefined, state !== "refused");
          } else expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
          break;
        case "stop":
          if (state === "not sent" || checking) {
            if (!checking) {
              await h.open();
              h.holdCheck();
              await h.confirm();
              expect(h.hasHeldCheck()).toBe(true);
            }
            // A preflight read times out by the time the late Stop control would appear.
            await jump(SEND_DEADLINE_MS);
            expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
            expect(h.latest()?.kind).toBe("refused");
            if (checking) expectRefusal(h, "view", doc.issue_key ?? undefined);
            else expect(within(screen.getByRole("dialog")).getByRole("alert")).toBeVisible();
          } else if (state === "sending") {
            await h.stop();
            if (outcome === "committed") {
              await h.answer(new Response(null, { status: 204 }));
              expect(h.latest()?.kind).toBe("landed");
              expect(h.rows()).toEqual([]);
              expect(pending()).not.toBeInTheDocument();
            } else {
              await h.answer(missing());
              expectRefusal(h, "view");
            }
          } else
            expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
          break;
        case "discard":
          if (state === "not sent") {
            await h.open();
            h.hold();
            await h.confirm();
            expect(h.row()).toMatchObject({ status: "queued", sent: false });
            await h.discard();
            h.release();
            await h.drain();
            expect(h.latest()?.kind).toBe("discarded");
            expect(h.rows()).toEqual([]);
            expect(snapshotRows()).toEqual([]);
          } else if (terminalRefusal) {
            h.show(false);
            await h.discard();
            expect(h.rows()).toEqual([]);
            expect(snapshotRows()).toEqual([]);
            expect(pending()).not.toBeInTheDocument();
          } else {
            expect(screen.queryByRole("button", { name: "Discard" })).not.toBeInTheDocument();
          }
          break;
        case "hold fails":
          if (state === "not sent") {
            await h.open();
            h.hold();
            await h.confirm();
            expect(h.deletes()).toEqual([]);
            h.release();
            await h.drain();
            expect(h.deletes()).toHaveLength(1);
            expect(h.hasWireReply()).toBe(true);
            return;
          }
          h.hold();
          if (state === "sending") {
            await h.answer(missing());
            expect(h.row()).toMatchObject({ status: "queued", sent: true });
            h.setRead(marked);
          } else if (checking) {
            await h.readAbort;
            await h.drain();
            expect(h.row()).toMatchObject({ status: "queued", sent: true });
            h.releaseCheck(mode());
            h.setRead(marked);
          }
          h.release();
          await h.drain();
          if (state === "sending" || checking) expect(h.latest()?.kind).toBe("landed");
          if (terminalRefusal) expectRefusal(h, "view", reason);
          break;
        case "sign-out succeeds":
          if (state === "not sent") {
            await h.open();
            h.hold();
            await h.confirm();
          }
          h.signOut();
          expect(h.rows()).toEqual([]);
          expect(snapshotRows()).toEqual([]);
          expect(pending()).not.toBeInTheDocument();
          if (h.hasWireReply()) await h.answer(new Response(null, { status: 204 }));
          break;
        case "mode agrees":
        case "mode differs":
          if (state === "not sent") {
            await h.open();
            h.holdCheck();
            await h.confirm();
          }
          if (state === "not sent" || checking) {
            const prior = h.deletes().length;
            expect(h.hasHeldCheck()).toBe(true);
            const reply =
              outcome === "unreadable"
                ? Response.json({ code: "FORBIDDEN", error: denied }, { status: 403 })
                : outcome === "newer"
                  ? mode(false, 1)
                  : outcome === "older"
                    ? mode()
                    : mode(event === "mode differs");
            await act(async () => h.releaseCheck(reply));
            await h.drain();
            if (event === "mode agrees") {
              expect(h.deletes()).toHaveLength(prior + 1);
              if (checking) expect(h.deletes().at(-1)?.key).toBe(h.deletes()[0]?.key);
              expect(h.hasWireReply()).toBe(true);
              return;
            }
            if (outcome === "newer") {
              expect(h.latest()?.kind).toBe("landed");
              expect(h.rows()).toEqual([]);
              expect(pending()).not.toBeInTheDocument();
              break;
            }
            const result = h.latest();
            const expected =
              outcome === "unreadable" ? DocumentDeleteUnconfirmed : DeleteModeRefused;
            expect(result?.kind === "refused" && result.refusal).toBeInstanceOf(expected);
            if (checking)
              expectRefusal(
                h,
                "view",
                outcome === "unreadable" ? (doc.issue_key ?? undefined) : undefined
              );
            else expect(within(screen.getByRole("dialog")).getByRole("alert")).toBeVisible();
          } else if (state === "sending") {
            expect(h.hasWireReply()).toBe(true);
            expect(h.hasHeldCheck()).toBe(false);
          } else expect(h.hasHeldCheck()).toBe(false);
          break;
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
              expect(h.latest()?.kind).toBe("landed");
              expect(h.rows()).toEqual([]);
              expect(snapshotRows()).toEqual([]);
            } else expectRefusal(h, "view", doc.issue_key ?? undefined);
            break;
          }
          if (state !== "sending") {
            expect(h.hasWireReply()).toBe(false);
            expect(h.hasProofReply()).toBe(false);
            expect(h.row()).toEqual(old);
            expect(snapshotRows()).toEqual(saved);
            break;
          }
          if (event === "committed reply") {
            await h.answer(new Response(null, { status: 204 }));
            expect(h.latest()?.kind).toBe("landed");
            expect(h.rows()).toEqual([]);
          } else if (event === "definite refusal") {
            await h.answer(refusal());
            expectRefusal(h, "view", refused);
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
            if (event === "positive proof") expect(h.latest()?.kind).toBe("landed");
            else {
              const result = h.latest();
              expect(result?.kind === "refused" && result.refusal).toBeInstanceOf(
                DocumentDeleteUnconfirmed
              );
              expectRefusal(h, "view", doc.issue_key ?? undefined);
            }
          }
          break;
      }
      expect(h.deletes()).toEqual(before);
      expectSavedRows(h);
    } finally {
      h.dispose();
    }
  })
);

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
      expectRefusal(h, "indicator", denied);
      expect(h.row()?.key).toBe(key);
      expect(h.deletes()).toHaveLength(1);
    } finally {
      h.dispose();
    }
  }));

test("canceling a fresh confirmation preserves the earlier unconfirmed result", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await prepare(h, "unconfirmed");
      const key = h.row()?.key;
      await h.close();
      h.setRead(mode);
      await h.open();
      h.hold();
      await h.confirm();
      await h.close();
      h.release();
      await h.drain();
      expectRefusal(h, "indicator", denied);
      expect(h.row()?.key).toBe(key);
      expect(h.deletes()).toHaveLength(1);
      expect(snapshotRows()).toHaveLength(1);
    } finally {
      h.dispose();
    }
  }));

test("a dialog Retry shows its new refusal instead of its earlier uncertain answer", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await prepare(h, "unconfirmed");
      const key = h.row()?.key;
      h.setRead(mode);
      await h.confirm();
      expect(h.deletes()).toHaveLength(2);
      await h.answer(refusal());
      expectRefusal(h, "view", refused);
      expect(h.row()?.key).toBe(key);
      expect(within(screen.getByRole("dialog")).getByRole("alert")).not.toHaveTextContent(denied);
    } finally {
      h.dispose();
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
        expect(h.row()).toMatchObject({ status: "queued", sent: false });
        expect(h.deletes()).toEqual([]);
        if (leave === "close") await h.close();
        else h.show(false);
        h.release();
        await h.drain();
        expect(h.deletes()).toEqual([]);
        expect(h.rows()).toEqual([]);
      } finally {
        h.dispose();
      }
    })
);
