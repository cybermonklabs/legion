import { expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: Cancel settles the store's promise inside act; user-event turns that environment off until its click timer settles.
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { keptTab } from "../../__tests__/kept-sends-harness";
import { signedInClient } from "../../__tests__/reloaded-write";
import { userOnFakeClock } from "../../__tests__/user";
import type { Artifact } from "../../api/types";
import { KEYED_SEND_ATTEMPT_MS } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { resetWriteStorage } from "../writes/write-storage";
import { type WriteOutcome, writesOf } from "../writes/write-store";
import { RemoveDocument } from "./DocumentWayBack";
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
const snapshotRows = (): readonly [string, string][] => {
  const storage = window.sessionStorage;
  return Array.from({ length: storage.length }, (_, index) => storage.key(index))
    .filter((name): name is string => name?.startsWith("dispatch.write:") === true)
    .map((name) => [name, storage.getItem(name) ?? ""]);
};
function savedRecord(key: string | undefined, records = snapshotRows()): Record<string, unknown> {
  const raw = records.find(([name]) => name === `dispatch.write:${key}`)?.[1];
  if (raw === undefined) throw new Error(`No saved Delete under ${key}`);
  return JSON.parse(raw) as Record<string, unknown>;
}
const mode = (document_delete = false, delete_count = 0) =>
  Response.json({ document_delete, delete_count });
const noText = () => Response.json({ code: "ARTIFACT_TEXT_NOT_FOUND" }, { status: 404 });
const marked = () => Response.json({ code: "ARTIFACT_DELETED" }, { status: 410 });
const missing = () =>
  Response.json({ code: "ARTIFACT_NOT_FOUND", error: "artifact not found" }, { status: 404 });
const refusal = () =>
  Response.json({ code: "ARTIFACT_NOT_UNTOUCHED", error: refused }, { status: 409 });
const noRoute = () =>
  Response.json({ code: "NO_ROUTE", error: `no route for DELETE ${target}` }, { status: 404 });

const states = [
  "not sent",
  "retry checking",
  "sending",
  "committed",
  "refused",
  "unconfirmed",
  "canceled",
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
  "reconfirm",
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
  const tab = keptTab();
  const storageProperty = Object.getOwnPropertyDescriptor(window, "sessionStorage");
  Object.defineProperty(window, "sessionStorage", { configurable: true, value: tab.storage });
  resetWriteStorage();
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
  let abortWire = false;
  const atWire: (readonly [string, string][])[] = [];
  const observe = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const path = String(input);
    const method = init?.method ?? "GET";
    if (method === "DELETE" && path === target) {
      if (response !== undefined) throw new Error("Duplicate DELETE while its reply is held");
      const records = snapshotRows();
      const wire = records
        .map(([, raw]) => JSON.parse(raw) as Record<string, unknown>)
        .filter((record) => record.id === doc.id && record.phase === "S");
      expect(wire).toHaveLength(1);
      const key = wire[0]?.key;
      if (typeof key !== "string") throw new Error("No saved wire revision for the actual DELETE");
      expect(wire[0]).toMatchObject({ version: 2, login: "alice", kind: "document-delete" });
      const headers = new Headers(init?.headers);
      expect(headers.get("Dispatch-Login")).toBe("alice");
      expect(headers.has("Idempotency-Key")).toBe(false);
      requests.push({ method, path, key });
      atWire.push(records);
      response = Promise.withResolvers<Response>();
      if (abortWire) {
        const wire = response;
        init?.signal?.addEventListener(
          "abort",
          () => {
            if (response === wire) response = undefined;
            wire.reject(new DOMException("The outstanding fetch ended", "AbortError"));
          },
          { once: true }
        );
      }
      return response.promise;
    }
    requests.push({ method, path });
    if (method === "DELETE") throw new Error(`Unexpected DELETE for ${path}`);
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
    if (method === "GET" && path === "/auth/whoami")
      return Response.json({ event_head: "0", kind: "user", login: "alice" });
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
  async function confirm(name: "Delete" | "Confirm again" = "Delete") {
    const box = dialog();
    if (box === null) throw new Error("No Delete dialog");
    await user.click(within(box).getByRole("button", { name }));
    await drain();
  }
  async function close() {
    const box = dialog();
    if (box === null) throw new Error("No Delete dialog to close");
    await act(async () => {
      const cancel = within(box).getByRole("button", { name: "Cancel" });
      expect(cancel).toBeEnabled();
      fireEvent.click(cancel);
      await drain();
    });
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
    const current = screen.getByTestId("pending-writes");
    const control = within(current).getByRole("button", { name: "Stop trying" });
    expect(control).toBeVisible();
    await user.click(control);
    await drain();
  }
  async function reload() {
    const kept = snapshotRows();
    await act(async () => {
      unlisten();
      view.unmount();
      writes.clear();
      resetWriteStorage();
      // The old page cannot deliver a result to the replacement store.
      preflight?.resolve(mode());
      response?.resolve(new Response(null, { status: 204 }));
      proof?.resolve(Response.json([]));
      await drain();
    });
    preflight = undefined;
    response = undefined;
    proof = undefined;
    held = false;
    for (const [name, value] of kept) window.sessionStorage.setItem(name, value);
    client = signedInClient();
    writes = writesOf(client);
    unlisten = writes.onOutcome((outcome) => receipts.push(outcome));
    view = render(tree());
    act(() => writes.resume("alice"));
    await drain();
  }
  async function dispose() {
    await act(async () => {
      unlisten();
      view.unmount();
      writes.clear();
      preflight?.resolve(mode());
      response?.resolve(new Response(null, { status: 204 }));
      proof?.resolve(Response.json([]));
      await drain();
    });
    fetch.mockRestore();
    resetWriteStorage();
    tab.close();
    if (storageProperty === undefined) Reflect.deleteProperty(window, "sessionStorage");
    else Object.defineProperty(window, "sessionStorage", storageProperty);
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
    holdGeneration: () => {
      const generation = writes.managedHold("alice");
      if (generation === undefined) throw new Error("The Delete has no hold generation.");
      return generation;
    },
    resolveHold: (generation: number, login: string | null | undefined) =>
      act(() => {
        writes.resolveManagedHold("alice", generation, login);
      }),
    release: () =>
      act(() => {
        const generation = writes.managedHold("alice");
        writes.release("alice");
        if (generation !== undefined) writes.resolveManagedHold("alice", generation, "alice");
      }),
    signOut: () => {
      show(false);
      act(() => writes.signedOut("alice"));
    },
    hasWireReply: () => response !== undefined,
    obeyWireDeadline: () => {
      abortWire = true;
    },
    savesAtWire: () => atWire,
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
  if (state === "not sent") {
    await h.open();
    h.hold();
    await h.confirm();
    expect(h.row()).toMatchObject({ status: "queued", sent: false });
    expect(h.deletes()).toEqual([]);
    return;
  }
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
    if (state === "canceled") {
      h.setRead(mode);
      h.hold();
      await h.confirm();
      await h.close();
      h.release();
      await h.drain();
      expectRefusal(h, "indicator", doc.issue_key ?? undefined);
      expect(h.deletes()).toHaveLength(1);
    }
  }
}

function expectRefusal(h: Harness, owner: "view" | "indicator", reason?: string, sent = true) {
  expect(h.rows()).toHaveLength(1);
  expect(h.row()).toMatchObject({ status: "refused", sent, claimed: owner === "view" });
  expect(savedRecord(h.row()?.key).phase).toEqual(expect.stringMatching(/^[RUAX]$/));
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
    const record = savedRecord(row.key);
    expect(record).toMatchObject({ version: 2, kind: "document-delete", key: row.key, id: doc.id });
    expect(record).not.toHaveProperty("state");
    expect(record).not.toHaveProperty("sent");
    const phases =
      row.status === "refused"
        ? ["R", "U", "A", "X"]
        : row.status === "made"
          ? ["C"]
          : row.status === "queued"
            ? ["N", "P"]
            : ["N", "P", "S", "X"];
    expect(phases.some((phase) => phase === record.phase)).toBe(true);
  }
}

// Every cell of the PR lifecycle table uses the real component, store, and wire adapter.
// For a reply that cannot occur, require no pending wire reply or extra DELETE instead of inventing one.
test.each(cells)("Delete lifecycle: $state / $event ($outcome)", ({ state, event, outcome }) =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await prepare(h, state, outcome === "older" ? 1 : 0);
      const canceled = state === "canceled";
      const terminalRefusal =
        state === "refused" || state === "unconfirmed" || state === "stopped" || canceled;
      const checking = state === "retry checking";
      const reason = state === "refused" ? refused : state === "unconfirmed" ? denied : undefined;
      const before = h.deletes();
      const old = h.row();
      const saved = snapshotRows();
      switch (event) {
        case "show":
          if (state === "committed") {
            expect(screen.queryByTestId(header)).not.toBeInTheDocument();
          } else if (state === "sending" || checking || state === "not sent") {
            const count = h.requestCount();
            await h.pressBusy(screen.getByTestId(header), "host");
            expect(dialog()).toBeVisible();
            expect(h.row()).toEqual(old);
            expect(h.requestCount()).toBe(count);
          } else {
            if (!canceled) await h.close();
            h.setRead(mode);
            const count = h.requestCount();
            await h.open();
            expect(h.requestCount()).toBe(count + 1);
            const notice = screen.getByTestId("pending-writes");
            expect(notice).toHaveTextContent(doc.name);
            if (reason !== undefined) expect(notice).toHaveTextContent(reason);
            expect(h.row()).toMatchObject({ claimed: false, sent: true, status: "refused" });
            expect(h.row()?.key).toBe(old?.key);
          }
          break;
        case "confirm":
          if (state === "sending" || checking || state === "not sent") {
            const count = h.requestCount();
            await h.pressBusy(screen.getByRole("dialog"), "dialog");
            expect(h.row()).toEqual(old);
            expect(h.requestCount()).toBe(count);
          } else if (terminalRefusal) {
            if (!canceled) await h.close();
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
        case "reconfirm": {
          // Only a refused comparison with a complete observed snapshot can open this action.
          if (state !== "refused" && state !== "unconfirmed") {
            expect(h.row()).toEqual(old);
            expect(snapshotRows()).toEqual(saved);
            break;
          }
          h.setRead(() => mode(true));
          await h.confirm();
          expect(h.deletes()).toEqual(before);
          expect(pending()).not.toBeInTheDocument();
          expect(within(screen.getByRole("dialog")).getByRole("alert")).toBeVisible();
          await h.confirm("Confirm again");
          expect(h.deletes()).toHaveLength(before.length + 1);
          expect(h.deletes().at(-1)?.key).not.toBe(old?.key);
          await h.answer(new Response(null, { status: 204 }));
          expect(h.rows()).toEqual([]);
          return;
        }
        case "close":
        case "unmount":
        case "reload": {
          if (state === "not sent")
            expect(h.row()).toMatchObject({ status: "queued", sent: false });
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
            if (canceled) expectRefusal(h, "indicator", reason);
            else if (terminalRefusal) {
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
          if (terminalRefusal && !canceled) {
            h.setRead(mode);
            await h.confirm();
            expect(h.deletes()).toHaveLength(2);
            const [first, second] = h.deletes();
            expect(first?.key).toBeTruthy();
            expect(second?.key).toBeTruthy();
            expect(second?.key).toBe(first?.key);
            await h.answer(new Response(null, { status: 204 }));
            expect(h.rows()).toEqual([]);
            return;
          }
          if (state === "sending" || checking || state === "not sent")
            expect(
              within(screen.getByRole("dialog")).queryByRole("button", { name: "Delete" })
            ).toBeNull();
          else expect(dialog()).not.toBeInTheDocument();
          break;
        case "pending retry":
          if (canceled) {
            expectRefusal(h, "indicator", doc.issue_key ?? undefined);
            expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
          } else if (terminalRefusal) {
            h.show(false);
            expectRefusal(h, "indicator", reason);
            h.setRead(() => mode(true));
            await h.retry();
            const row = h.row();
            const rejected = row?.status === "refused" && row.refusal;
            expect(rejected).toBeInstanceOf(DeleteModeRefused);
            expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
            expectRefusal(h, "indicator");
          } else expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
          break;
        case "stop":
          if (state === "not sent") {
            expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
          } else if (checking) {
            h.hold();
            await h.readAbort;
            await h.drain();
            h.releaseCheck(mode());
            await h.stop();
            h.release();
            await h.drain();
            expect(h.latest()?.kind).toBe("refused");
            expectRefusal(h, "view", doc.issue_key ?? undefined);
          } else if (state === "sending") {
            h.hold();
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
            h.release();
            await h.drain();
          } else
            expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
          break;
        case "discard":
          if (state === "not sent") {
            expect(pending()).toBeVisible();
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
            expect(h.row()).toMatchObject({ status: "queued", sent: false });
            expect(h.deletes()).toEqual([]);
            h.release();
            await h.drain();
            expect(h.deletes()).toHaveLength(1);
            expect(h.hasWireReply()).toBe(true);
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
          if (state === "sending" || checking) expect(h.latest()?.kind).toBe("landed");
          if (canceled) expectRefusal(h, "indicator", doc.issue_key ?? undefined);
          else if (terminalRefusal) expectRefusal(h, "view", reason);
          break;
        case "sign-out succeeds":
          if (state === "not sent")
            expect(h.row()).toMatchObject({ status: "queued", sent: false });
          h.signOut();
          expect(h.rows()).toEqual([]);
          expect(snapshotRows()).toEqual([]);
          expect(pending()).not.toBeInTheDocument();
          if (h.hasWireReply()) await h.answer(new Response(null, { status: 204 }));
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
              return;
            }
            if (outcome === "newer") {
              expect(h.latest()?.kind).toBe("landed");
              expect(h.rows()).toEqual([]);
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
      await h.dispose();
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
      await h.dispose();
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
      await h.dispose();
    }
  }));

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
      expectRefusal(h, "view", refused);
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
        await h.dispose();
      }
    })
);

const coldCancellations = heldCancellations.flatMap((row) =>
  ["before release", "after release"].map((order) => ({ ...row, order }))
);
test.each(coldCancellations)(
  "a canceled $timing retry on $leave cannot send after cold load $order",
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
        expect(queued).toMatchObject({ phase: "P", priorPossible: true, attempts: 0 });
        expect(h.deletes()).toHaveLength(1);
        if (leave === "close") await h.close();
        else h.show(false);
        expect(savedRecord(original.key)).toMatchObject({
          phase: "A",
          revoked: "cancel",
          priorPossible: true,
          attempts: 0,
          turn: queued.turn,
          wireRevision: queued.wireRevision,
        });
        expect(Number(savedRecord(original.key).revision)).toBeGreaterThan(Number(queued.revision));
        if (order === "after release") {
          h.release();
          await h.drain();
          expect(h.deletes()).toHaveLength(1);
        }
        // Reload copies the acknowledged bytes before cleanup; the original hold may still be open.
        await h.reload();
        expect(h.deletes()).toHaveLength(1);
        expectRefusal(h, "indicator", doc.issue_key ?? undefined);
        expect(h.row()?.key).toBe(original.key);
        expect(savedRecord(original.key)).toMatchObject({ phase: "A", revoked: "cancel" });
      } finally {
        await h.dispose();
      }
    })
);

test("Confirm again authorizes the newly observed count, not the count it refused", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      h.setRead(() => mode(false, 6));
      await h.open();
      h.setRead(() => mode(false, 7));
      await h.confirm();
      expect(h.deletes()).toEqual([]);
      const result = h.latest();
      expect(result?.kind === "refused" && result.refusal).toBeInstanceOf(DeleteModeRefused);
      const previous = savedRecord(h.row()?.key);
      expect(previous).toMatchObject({
        phase: "R",
        approval: { recoverable: false, deleteCount: 6 },
        attempts: 0,
      });
      await h.confirm("Confirm again");
      const [send] = h.deletes();
      expect(send).toMatchObject({ method: "DELETE", path: target });
      expect(h.deletes()).toHaveLength(1);
      expect(send?.key).not.toBe(previous.key);
      expect(savedRecord(send?.key, h.savesAtWire()[0])).toMatchObject({
        phase: "S",
        approval: { recoverable: false, deleteCount: 7 },
        attempts: 1,
      });
      await h.answer(new Response(null, { status: 204 }));
      expect(h.latest()?.kind).toBe("landed");
    } finally {
      await h.dispose();
    }
  }));

test.each([false, true])(
  "Cancel in route-not-offered backoff keeps its outcome across reload (earlier send: %s)",
  (earlierSend) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        if (earlierSend) {
          await prepare(h, "unconfirmed");
          h.setRead(mode);
          await h.confirm();
        } else {
          await prepare(h, "sending");
        }
        const key = h.row()?.key;
        const sends = h.deletes();
        const beforeAnswer = snapshotRows();
        expect(sends).toHaveLength(earlierSend ? 2 : 1);
        await h.answer(noRoute());
        expect(snapshotRows()).not.toEqual(beforeAnswer);
        expect(savedRecord(key)).toMatchObject({
          phase: earlierSend ? "P" : "N",
          priorPossible: earlierSend,
        });
        expect(h.hasWireReply()).toBe(false);
        await h.close();
        await jump(6_000);
        expect(h.deletes()).toEqual(sends);
        expect(savedRecord(key)).toMatchObject({
          phase: earlierSend ? "U" : "R",
          revoked: "cancel",
          priorPossible: earlierSend,
        });
        expectRefusal(h, "indicator", earlierSend ? (doc.issue_key ?? undefined) : "release");
        expect(h.row()?.key).toBe(key);
        await h.reload();
        expect(h.deletes()).toEqual(sends);
        expectRefusal(h, "indicator", earlierSend ? (doc.issue_key ?? undefined) : "release");
        expect(h.row()?.key).toBe(key);
      } finally {
        await h.dispose();
      }
    })
);

test("a verified sign-out hold does not reset the route-not-offered wire budget", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await prepare(h, "sending");
      const key = h.row()?.key;
      await h.answer(noRoute());
      h.hold();
      await jump(1_500);
      expect(h.deletes()).toHaveLength(1);
      h.release();
      await jump(1_500);
      for (const [attempts, delay] of [
        [2, 2_600],
        [3, 5_100],
        [4, 0],
      ] as const) {
        expect(h.deletes()).toHaveLength(attempts);
        expect(h.hasWireReply()).toBe(true);
        await h.answer(noRoute());
        await jump(delay);
      }
      expect(h.deletes()).toHaveLength(4);
      expect(h.deletes().every((request) => request.key === key)).toBe(true);
      expect(h.savesAtWire()).toHaveLength(4);
      expect(h.row()?.status).toBe("refused");
      h.show(false);
      expectRefusal(h, "indicator", "release");
    } finally {
      await h.dispose();
    }
  }));

const wireReplies = [
  { status: 503, code: "TRANSACTION_TIMEOUT", uncertain: false },
  { status: 503, code: "TRANSACTION_OUTCOME_UNKNOWN", uncertain: true },
  { status: 401, code: "UNAUTHORIZED", uncertain: false },
  { status: 409, code: "DISPATCH_LOGIN_CHANGED", uncertain: false },
  { status: 429, code: undefined, uncertain: false },
  { status: 408, code: "REQUEST_TIMEOUT", uncertain: true },
  { status: 502, code: undefined, uncertain: true },
  { status: 504, code: undefined, uncertain: true },
  { status: 410, code: "API_V1_ENDED", uncertain: false },
];
test.each(wireReplies)("DELETE response $status / $code has its own persisted outcome", (reply) =>
  onFakeClock(async () => {
    const h = harness();
    const message = `Wire refusal from ${reply.status}.`;
    try {
      await prepare(h, "sending");
      await h.answer(Response.json({ code: reply.code, error: message }, { status: reply.status }));
      const outcome = h.latest();
      expect(outcome?.kind).toBe("refused");
      if (outcome?.kind !== "refused") throw new Error("The reply did not settle the write.");
      if (reply.uncertain) expect(outcome.refusal).toBeInstanceOf(DocumentDeleteUnconfirmed);
      else {
        expect(outcome.refusal).not.toBeInstanceOf(DocumentDeleteUnconfirmed);
        expect(outcome.refusal.message).toContain(message);
      }
      expect(h.deletes()).toHaveLength(1);
      expect(snapshotRows()).toHaveLength(1);
      h.show(false);
      await h.reload();
      expect(h.deletes()).toHaveLength(1);
      expect(screen.getByTestId("pending-writes")).toHaveTextContent(
        reply.uncertain ? (doc.issue_key ?? "") : message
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
      const outcome = h.latest();
      expect(outcome?.kind === "refused" && outcome.refusal).toBeInstanceOf(
        DocumentDeleteUnconfirmed
      );
      h.show(false);
      expectRefusal(h, "indicator", doc.issue_key ?? undefined);
    } finally {
      await h.dispose();
    }
  }));

const failedTransitions = [
  "sending to unknown",
  "retry to canceled",
  "sending to completed",
] as const;
test.each([...failedTransitions])(
  "a failed managed save (%s) keeps exactly the original bytes",
  (transition) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        if (transition === "retry to canceled") {
          await prepare(h, "unconfirmed");
          h.setRead(mode);
          h.hold();
          await h.confirm();
        } else await prepare(h, "sending");
        const prior = snapshotRows();
        expect(prior).toHaveLength(1);
        const wireCount = h.deletes().length;
        const storage = window.sessionStorage;
        const save = storage.setItem.bind(storage);
        const fault = spyOn(storage, "setItem").mockImplementation((name, value) => {
          if (name === prior[0]?.[0])
            throw new DOMException("Tab storage could not save this record.", "QuotaExceededError");
          save(name, value);
        });
        try {
          if (transition === "retry to canceled") await h.close();
          else if (transition === "sending to completed")
            await h.answer(new Response(null, { status: 204 }));
          else
            await h.answer(Response.json({ code: "TRANSACTION_OUTCOME_UNKNOWN" }, { status: 503 }));
          expect(fault).toHaveBeenCalled();
          expect(snapshotRows()).toEqual(prior);
          expect(h.latest()?.kind).not.toBe("landed");
        } finally {
          fault.mockRestore();
        }
        await h.reload();
        expect(h.deletes()).toHaveLength(wireCount);
        expect(screen.getByTestId("pending-writes")).toHaveTextContent(doc.issue_key ?? "");
      } finally {
        await h.dispose();
      }
    })
);

test.each(["confirmation", "wire gate"])("storage failure at %s cannot send Delete", (stage) =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await h.open();
      let prior: ReturnType<typeof snapshotRows> = [];
      if (stage === "wire gate") {
        h.holdCheck();
        await h.confirm();
        expect(h.hasHeldCheck()).toBe(true);
        prior = snapshotRows();
        expect(prior).toHaveLength(1);
      }
      const storage = window.sessionStorage;
      const save = storage.setItem.bind(storage);
      const fault = spyOn(storage, "setItem").mockImplementation((name, value) => {
        if (name.startsWith("dispatch.write:"))
          throw new DOMException("Tab storage refused Delete.", "QuotaExceededError");
        save(name, value);
      });
      try {
        if (stage === "wire gate") {
          await act(async () => h.releaseCheck(mode()));
          await h.drain();
        } else await h.confirm();
        expect(fault).toHaveBeenCalled();
        expect(h.deletes()).toEqual([]);
        expect(snapshotRows()).toEqual(prior);
      } finally {
        fault.mockRestore();
      }
      await h.reload();
      expect(h.deletes()).toEqual([]);
    } finally {
      await h.dispose();
    }
  })
);

test("a refused Discard leaves its exact bytes and notice until a confirmed removal", () =>
  onFakeClock(async () => {
    const h = harness();
    try {
      await prepare(h, "unconfirmed");
      h.show(false);
      const prior = snapshotRows();
      const remove = window.sessionStorage.removeItem.bind(window.sessionStorage);
      const fault = spyOn(window.sessionStorage, "removeItem").mockImplementation((name) => {
        if (name === prior[0]?.[0])
          throw new DOMException("Tab storage refused removal.", "QuotaExceededError");
        remove(name);
      });
      try {
        await h.discard();
        expect(fault).toHaveBeenCalled();
        expect(snapshotRows()).toEqual(prior);
        expectRefusal(h, "indicator", denied);
        expect(h.latest()?.kind).not.toBe("discarded");
      } finally {
        fault.mockRestore();
      }
      await h.reload();
      expectRefusal(h, "indicator", denied);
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

test.each([false, true])(
  "a comparison 401 does not restart Delete when Alice can sign in again (earlier send: %s)",
  (earlierSend) =>
    onFakeClock(async () => {
      const h = harness();
      try {
        if (earlierSend) await prepare(h, "unconfirmed");
        else await h.open();
        const before = h.deletes();
        h.setRead(() =>
          Response.json({ code: "UNAUTHORIZED", error: "The test session ended." }, { status: 401 })
        );
        await h.confirm();
        expect(h.deletes()).toEqual(before);
        expect(h.latest()?.kind).toBe("refused");
        h.setRead(mode);
        h.hold();
        h.release();
        await h.drain();
        expect(h.deletes()).toEqual(before);
        await h.reload();
        expect(h.deletes()).toEqual(before);
        expectRefusal(
          h,
          "indicator",
          earlierSend ? (doc.issue_key ?? undefined) : "The test session ended.",
          earlierSend
        );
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
          expect(h.latest()?.kind).toBe("landed");
          expect(h.rows()).toEqual([]);
          expect(snapshotRows()).toEqual([]);
        } else {
          await h.answerList(Response.json({ error: denied }, { status: 403 }));
          expect(savedRecord(key)).toMatchObject({
            phase: "U",
            revoked: "cancel",
            wireRevision: 1,
          });
          expectRefusal(h, "indicator", denied);
          await h.reload();
          expectRefusal(h, "indicator", denied);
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
      await h.answerList(Response.json([{ id: "different live document" }]));
      expect(h.latest()?.kind).not.toBe("landed");
      expect(savedRecord(key)).toMatchObject({ phase: "X", revoked: "stop", wireRevision: 1 });
      expect(h.deletes()).toHaveLength(1);
    } finally {
      await h.dispose();
    }
  }));
