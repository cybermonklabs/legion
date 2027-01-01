import { expect, spyOn } from "bun:test";
import { sleep } from "@legion/contracts/dispatch-api-constants";
import { QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: Cancel settles the store's promise inside act; user-event turns that environment off until its click timer settles.
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { jump } from "../../__tests__/fake-clock";
import { keptTab } from "../../__tests__/kept-sends-harness";
import { signedInClient } from "../../__tests__/reloaded-write";
import { requestPath } from "../../__tests__/request-path";
import { userOnFakeClock } from "../../__tests__/user";
import { api, createApiClient } from "../../api/client";
import type { Artifact } from "../../api/types";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { resetWriteStorage } from "../writes/write-storage";
import { type WriteOutcome, writesOf } from "../writes/write-store";
import { RemoveDocument } from "./DocumentWayBack";
import { DELETE_CHANGE_NOT_SAVED, DELETE_NOT_KEPT } from "./document-delete-write";

export const doc: Artifact = {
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
export const text = `/api/v1/artifacts/${doc.id}/text`;
export const target = `/api/v1/artifacts/${doc.id}`;
export const list = "/api/v1/issues/CORE-1/artifacts?include_deleted=true";
export const denied = "The owner list denied this read.";
export const refused = "The document is pinned.";
export const header = "delete-host";
export const pending = () => screen.queryByTestId("pending-writes");
export const dialog = () => screen.queryByRole("dialog");
export const pendingRow = (id: number | undefined) =>
  pending()?.querySelector<HTMLElement>(`[data-pending-write="${id}"]`) ?? null;
type SavedRows = readonly [string, string][];
export const snapshotRows = (): SavedRows => {
  const storage = window.sessionStorage;
  return Array.from({ length: storage.length }, (_, index) => storage.key(index))
    .filter((name): name is string => name?.startsWith("dispatch.write:") === true)
    .map((name) => [name, storage.getItem(name) ?? ""]);
};
export function savedRecord(
  key: string | undefined,
  records = snapshotRows()
): Record<string, unknown> {
  const raw = records.find(([name]) => name === `dispatch.write:${key}`)?.[1];
  if (raw === undefined) throw new Error(`No saved Delete under ${key}`);
  return JSON.parse(raw) as Record<string, unknown>;
}
export const mode = (document_delete = false, delete_count = 0) =>
  Response.json({ document_delete, delete_count });
export const noText = () => Response.json({ code: "ARTIFACT_TEXT_NOT_FOUND" }, { status: 404 });
export const marked = () => Response.json({ code: "ARTIFACT_DELETED" }, { status: 410 });
export const missing = () =>
  Response.json({ code: "ARTIFACT_NOT_FOUND", error: "artifact not found" }, { status: 404 });
export const refusal = () =>
  Response.json({ code: "ARTIFACT_NOT_UNTOUCHED", error: refused }, { status: 409 });
export const noRoute = () =>
  Response.json({ code: "NO_ROUTE", error: `no route for DELETE ${target}` }, { status: 404 });
export const unauthorized = () =>
  Response.json({ code: "UNAUTHORIZED", error: "The test session ended." }, { status: 401 });

type FetchEntry = {
  method: string;
  path: string;
  headers: Headers;
  cache: RequestCache | undefined;
  body: RequestInit["body"];
  signal: RequestInit["signal"];
  records: SavedRows;
  saveCount: number;
  afterSaveMicrotask: boolean;
  key?: string;
};
type SlotWrite = { name: string; raw: string; denied: boolean };
export function slotPhase(raw: string) {
  const record: unknown = JSON.parse(raw);
  return record !== null && typeof record === "object" && "phase" in record
    ? record.phase
    : undefined;
}

export const states = [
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

export function harness(documentDeleteHint = false) {
  const user = userOnFakeClock();
  let tab = keptTab();
  const storageProperty = Object.getOwnPropertyDescriptor(window, "sessionStorage");
  Object.defineProperty(window, "sessionStorage", { configurable: true, value: tab.storage });
  resetWriteStorage();
  const saves: SlotWrite[] = [];
  const removals: { name: string; raw: string | null }[] = [];
  const requests: FetchEntry[] = [];
  const saveMicrotasks = new Set<string>();
  const storageObservers: (() => void)[] = [];
  let denySave: (name: string, raw: string) => boolean = () => false;
  let denyRemove: string | undefined;
  function observeStorage(storage: Storage) {
    const set = storage.setItem.bind(storage);
    const remove = storage.removeItem.bind(storage);
    const save = spyOn(storage, "setItem").mockImplementation((name, raw) => {
      if (name.startsWith("dispatch.write:")) {
        const denied = denySave(name, raw);
        saves.push({ name, raw, denied });
        if (denied) throw new DOMException("Tab storage refused Delete.", "QuotaExceededError");
      }
      set(name, raw);
      if (name.startsWith("dispatch.write:") && slotPhase(raw) === "S") {
        void Promise.resolve().then(() => saveMicrotasks.add(raw));
      }
    });
    const forget = spyOn(storage, "removeItem").mockImplementation((name) => {
      if (name.startsWith("dispatch.write:")) removals.push({ name, raw: storage.getItem(name) });
      if (name === denyRemove)
        throw new DOMException("Tab storage refused removal.", "QuotaExceededError");
      remove(name);
    });
    storageObservers.push(() => {
      save.mockRestore();
      forget.mockRestore();
    });
  }
  observeStorage(tab.storage);
  let client = signedInClient();
  let writes = writesOf(client);
  let host = true;
  let held = false;
  let preflight: ReturnType<typeof Promise.withResolvers<Response>> | undefined;
  let response: ReturnType<typeof Promise.withResolvers<Response>> | undefined;
  let proof: ReturnType<typeof Promise.withResolvers<Response>> | undefined;
  let read: () => Response = mode;
  const receipts: { outcome: WriteOutcome; records: SavedRows; saveCount: number }[] = [];
  const refreshes: { queryKey: readonly unknown[]; records: SavedRows; saveCount: number }[] = [];
  const deleteHoldChanges: boolean[] = [];
  const queued: SavedRows[] = [];
  function observePage() {
    client.setQueryData(["artifact", doc.id], doc);
    client.setQueryData(["artifacts", doc.issue_key], [doc]);
    const unqueue = writes.subscribe(() => {
      if (writes.rows().some((row) => row.status === "queued")) queued.push(snapshotRows());
    });
    const uncache = client.getQueryCache().subscribe((event) => {
      if (event.type === "updated" && event.action.type === "invalidate") {
        refreshes.push({
          queryKey: event.query.queryKey,
          records: snapshotRows(),
          saveCount: saves.length,
        });
      }
    });
    const unoutcome = writes.onOutcome((outcome) =>
      receipts.push({ outcome, records: snapshotRows(), saveCount: saves.length })
    );
    return () => {
      uncache();
      unqueue();
      unoutcome();
    };
  }
  let unlisten = observePage();
  const readAbort = Promise.withResolvers<void>();
  let abortWire = false;
  let ignoreReadAbort = false;
  const observe = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const method = init?.method ?? "GET";
    const path = requestPath(input, method);
    const records = snapshotRows();
    const entry: FetchEntry = {
      method,
      path,
      records,
      headers: new Headers(init?.headers),
      cache: init?.cache,
      body: init?.body,
      signal: init?.signal,
      saveCount: saves.length,
      afterSaveMicrotask: false,
    };
    requests.push(entry);
    if (method === "DELETE" && path === target) {
      const wire = records.find(([, raw]) => slotPhase(raw) === "S");
      if (wire !== undefined) {
        entry.key = wire[0].slice("dispatch.write:".length);
        entry.afterSaveMicrotask = saveMicrotasks.has(wire[1]);
      }
      if (response !== undefined) throw new Error("Duplicate DELETE while its reply is held");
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
          if (!ignoreReadAbort)
            gate.reject(new DOMException("The held read stopped", "AbortError"));
        },
        { once: true }
      );
      return gate.promise;
    }
    if (method === "GET" && path === "/auth/whoami")
      return Response.json({ event_head: "0", kind: "user", login: "alice" });
    if (method === "GET" && path === list) {
      if (proof !== undefined) throw new Error("Duplicate held proof list");
      proof = Promise.withResolvers<Response>();
      return proof.promise;
    }
    throw new Error(`Unexpected ${method} ${path}`);
  };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(observe, { preconnect: globalThis.fetch.preconnect })
  );
  const waitSnapshots: SavedRows[] = [];
  const transport = createApiClient(observe, undefined, (delay, signal) => {
    waitSnapshots.push(snapshotRows());
    return sleep(delay, signal);
  });
  const deleteTransport = spyOn(api, "deleteArtifact").mockImplementation(
    transport.deleteArtifact.bind(transport)
  );
  const tree = () => (
    <QueryClientProvider client={client}>
      {host ? (
        <div data-testid={header}>
          <RemoveDocument
            artifact={doc}
            documentDelete={documentDeleteHint}
            isClosed={false}
            onDeleteHoldChange={(holding) => deleteHoldChanges.push(holding)}
            onRemoved={() => show(false)}
          />
        </div>
      ) : null}
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  let bodyBeforePage = new Set(Array.from(document.body.children));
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
  async function pressBusy(box: HTMLElement) {
    const control = within(box).getByRole("button", { name: "Deleting…" });
    expect(control).toHaveAttribute("aria-disabled", "true");
    await user.click(control);
    await drain();
  }
  function behindDialog(owner: HTMLElement, name: string) {
    expect(dialog()).toBeVisible();
    expect(within(owner).queryByRole("button", { name })).not.toBeInTheDocument();
    const control = within(owner).getByRole("button", { name, hidden: true });
    expect(control.closest("[role=dialog]")).toBeNull();
    return control;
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
  function takeWireReply() {
    const gate = response;
    if (gate === undefined) throw new Error("No pending DELETE reply");
    response = undefined;
    return gate;
  }
  async function deliver(value: Response | Error) {
    const gate = takeWireReply();
    await act(async () => {
      if (value instanceof Error) gate.reject(value);
      else gate.resolve(value);
    });
    await drain();
  }
  const answer = (value: Response) => deliver(value);
  const loseReply = () => deliver(new TypeError("The connection was lost"));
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
    if (dialog() !== null) {
      behindDialog(currentNotice(), "Stop trying");
      await close();
    }
    const control = within(currentNotice()).getByRole("button", { name: "Stop trying" });
    expect(control).toBeVisible();
    await user.click(control);
    await drain();
  }
  function currentNotice() {
    const row = pendingRow(writes.rows()[0]?.id);
    if (row === null) throw new Error("The exact Delete row is missing from Pending changes");
    return row;
  }
  const abandoned: {
    view: typeof view;
    writes: typeof writes;
    unlisten: typeof unlisten;
    tab: typeof tab;
  }[] = [];
  async function startPage(heldAtStartup = false) {
    client = signedInClient();
    writes = writesOf(client);
    unlisten = observePage();
    bodyBeforePage = new Set(Array.from(document.body.children));
    view = render(tree());
    act(() => {
      if (heldAtStartup) writes.holdFor("alice");
      writes.resume("alice");
    });
    await drain();
  }
  async function coldLoad(kept: SavedRows, heldAtStartup = false) {
    const fresh = keptTab();
    for (const [name, raw] of kept) fresh.storage.setItem(name, raw);
    view.container.remove();
    // The old tree still owns its portals and removes them itself, so they stay attached.
    for (const node of Array.from(document.body.children)) {
      if (!bodyBeforePage.has(node)) node.setAttribute("hidden", "");
    }
    abandoned.push({ view, writes, unlisten, tab });
    resetWriteStorage();
    tab = fresh;
    Object.defineProperty(window, "sessionStorage", { configurable: true, value: tab.storage });
    observeStorage(tab.storage);
    expect(snapshotRows()).toEqual(kept);
    await startPage(heldAtStartup);
  }
  async function reload() {
    const kept = snapshotRows();
    await act(async () => {
      unlisten();
      view.unmount();
      writes.clear();
      resetWriteStorage();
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
    await startPage();
  }
  function releaseOf(store = writes) {
    return () =>
      act(() => {
        const generation = store.managedHold("alice");
        store.release("alice");
        if (generation !== undefined) store.resolveManagedHold("alice", generation, "alice");
      });
  }
  async function dispose(checkWires = true) {
    await act(async () => {
      unlisten();
      view.unmount();
      writes.clear();
      for (const page of abandoned) {
        page.unlisten();
        page.view.unmount();
        page.writes.clear();
        page.tab.close();
      }
      preflight?.resolve(mode());
      response?.resolve(new Response(null, { status: 204 }));
      proof?.resolve(Response.json([]));
      await drain();
    });
    fetch.mockRestore();
    deleteTransport.mockRestore();
    resetWriteStorage();
    tab.close();
    for (const restore of storageObservers) restore();
    if (storageProperty === undefined) Reflect.deleteProperty(window, "sessionStorage");
    else Object.defineProperty(window, "sessionStorage", storageProperty);
    if (checkWires) expectPermittedWires(requests, saves, saveMicrotasks);
  }
  return {
    open,
    requestConfirmation,
    pressBusy,
    behindDialog,
    notice: currentNotice,
    confirm,
    close,
    show,
    stop,
    drain,
    reload,
    coldLoad,
    dispose,
    answer,
    loseReply,
    takeWireReply,
    readback,
    answerList,
    releaseCheck,
    readAbort: readAbort.promise,
    holdCheck: (surviveAbort = false) => {
      ignoreReadAbort = surviveAbort;
      held = true;
    },
    setRead: (next: () => Response) => {
      read = next;
    },
    hold: () => act(() => writes.holdFor("alice")),
    managedHold: () => writes.managedHold("alice"),
    holdGeneration: () => {
      const generation = writes.managedHold("alice");
      if (generation === undefined) throw new Error("The Delete has no hold generation.");
      return generation;
    },
    resolveHold: (generation: number, login: string | null | undefined) =>
      act(() => {
        writes.resolveManagedHold("alice", generation, login);
      }),
    release: () => releaseOf()(),
    releaseOf,
    verifyRelease: () =>
      act(async () => {
        writes.release("alice");
        await writes.verifyManagedIdentity("alice");
      }),
    signOut: () => {
      show(false);
      act(() => writes.signedOut("alice"));
    },
    signedIn: () => act(() => writes.signedIn("alice")),
    hasWireReply: () => response !== undefined,
    obeyWireDeadline: () => {
      abortWire = true;
    },
    fetchEntries: () => requests,
    saves,
    waitSnapshots,
    removals,
    deleteHoldChanges,
    queued,
    refreshes,
    receipt: () => receipts.at(-1),
    receipts,
    denySave: (deny: typeof denySave) => {
      denySave = deny;
    },
    denyRemove: (name: string | undefined) => {
      denyRemove = name;
    },
    sendWithoutPermit: async () => {
      const sent = globalThis.fetch(`${location.origin}${target}`, {
        method: "DELETE",
        headers: { "Dispatch-Login": "alice", "Dispatch-Web-Capabilities": "document-delete" },
      });
      await answer(refusal());
      await sent;
    },
    hasProofReply: () => proof !== undefined,
    hasHeldCheck: () => preflight !== undefined,
    deletes: () => requests.filter((request) => request.method === "DELETE"),
    requestCount: () => requests.length,
    row: () => writes.rows()[0],
    rows: () => writes.rows(),
    latest: () => receipts.at(-1)?.outcome,
    staleRetry: (id: number | undefined) =>
      act(() => {
        if (id !== undefined) writes.retry(id);
      }),
    staleStop: (id: number | undefined) => id !== undefined && writes.stop(id),
    staleDiscard: (id: number | undefined) => id !== undefined && writes.discard(id),
    retry: async () => {
      await user.click(within(currentNotice()).getByRole("button", { name: "Retry" }));
      await drain();
    },
    discard: async () => {
      await user.click(within(currentNotice()).getByRole("button", { name: "Discard" }));
      await drain();
    },
  };
}
export type Harness = ReturnType<typeof harness>;

function expectPermittedWires(
  requests: readonly FetchEntry[],
  saves: readonly SlotWrite[],
  saveMicrotasks: ReadonlySet<string>
) {
  for (const [index, entry] of requests.entries()) {
    if (entry.method === "GET" && (entry.path === text || entry.path === list))
      expect(entry.cache).toBe("no-store");
    if (entry.method !== "DELETE") continue;
    expect(entry.path).toBe(target);
    expect(entry.headers.get("Dispatch-Login")).toBe("alice");
    expect(entry.headers.get("Dispatch-Web-Capabilities")?.split(",")).toContain("document-delete");
    expect(entry.headers.has("Idempotency-Key")).toBe(false);
    expect(requests[index - 1]).toMatchObject({ method: "GET", path: text, cache: "no-store" });
    expect(entry.afterSaveMicrotask).toBe(false);
    expect(entry.body ?? null).toBeNull();
    const active = entry.records.filter(([, raw]) => slotPhase(raw) === "S");
    expect(active).toHaveLength(1);
    const name = `dispatch.write:${entry.key}`;
    const previous = saves.slice(0, entry.saveCount).filter((save) => save.name === name);
    const [check, sent] = previous.slice(-2);
    if (check === undefined || sent === undefined) throw new Error(`No saved permit for ${name}`);
    expect(active).toEqual([[name, sent.raw]]);
    expect(requests[index - 1]?.records).toContainEqual([name, check.raw]);
    expect(sent.denied).toBe(false);
    expect(saveMicrotasks.has(sent.raw)).toBe(true);
    expect(check.denied).toBe(false);
    const approval = savedRecord(entry.key, [[name, check.raw]]);
    expect(savedRecord(entry.key, entry.records)).toMatchObject({
      version: 2,
      kind: "document-delete",
      phase: "S",
      key: entry.key,
      login: "alice",
      id: doc.id,
      approval: approval.approval,
      turn: approval.turn,
      attempts: Number(approval.attempts) + 1,
      wireRevision: Number(approval.wireRevision) + 1,
      revision: Number(approval.revision) + 1,
    });
  }
}

export const phaseOf = {
  "not sent": "N",
  "retry checking": "P",
  sending: "S",
  committed: "C",
  refused: "R",
  unconfirmed: "U",
  canceled: "A",
  stopped: "X",
} as const;
export type Phase = (typeof phaseOf)[State];

export function expectCommitted(h: Harness, key: string | undefined) {
  const receipt = h.receipt();
  expect(receipt?.outcome).toMatchObject({ kind: "landed", write: { key } });
  const name = `dispatch.write:${key}`;
  const completed = h.saves
    .slice(0, receipt?.saveCount)
    .filter((save) => save.name === name && !save.denied)
    .at(-1);
  expect(completed).toBeDefined();
  expect(completed && slotPhase(completed.raw)).toBe("C");
  expect(receipt?.records.find(([slot]) => slot === name)).toBeUndefined();
  for (const queryKey of [
    ["artifact", doc.id],
    ["artifacts", doc.issue_key],
  ]) {
    const queryName = queryKey.join(" ");
    const effect = h.refreshes.find((event) => event.queryKey[0] === queryKey[0]);
    expect(effect?.queryKey, `a refresh of ${queryName} after ${name} committed`).toEqual(queryKey);
    expect(
      h.saves
        .slice(0, effect?.saveCount)
        .filter((save) => save.name === name)
        .at(-1),
      `the last save of ${name} before the refresh of ${queryName}`
    ).toEqual(completed);
  }
}

export function expectNotified(h: Harness, phase: "R" | "U" | "A" | "X", key = h.row()?.key) {
  const receipt = h.receipt();
  expect(receipt?.outcome).toMatchObject({ kind: "refused", write: { key } });
  expect(savedRecord(key, receipt?.records).phase).toBe(phase);
}

export function expectRouteReceipt(
  h: Harness,
  key: string | undefined,
  attempts: number,
  wireRevision: number,
  phase: "N" | "P" | "R" | "U"
) {
  expect(h.hasWireReply()).toBe(false);
  expect(savedRecord(key)).toMatchObject({
    phase,
    attempts,
    wireRevision,
    outcome: { kind: "route" },
  });
}

export function expectStorageWarning(h: Harness, id: number | undefined) {
  const notice = pendingRow(id);
  if (notice === null) throw new Error("The failed save lost its pending row");
  expect(notice).toHaveTextContent(DELETE_CHANGE_NOT_SAVED);
  expect(notice).not.toHaveTextContent(DELETE_NOT_KEPT);
  expect(within(notice).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  expect(within(notice).queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
  expect(h.hasWireReply()).toBe(false);
}

export async function prepare(h: Harness, state: State, count = 0) {
  if (state === "not sent") {
    await h.open();
    h.hold();
    await h.confirm();
    expect(h.row()).toMatchObject({ status: "queued", sent: false });
    expectSavedRows(h, "N");
    expect(h.deletes()).toEqual([]);
    return;
  }
  h.setRead(() => mode(false, count));
  await h.open();
  await h.confirm();
  expect(h.deletes()).toHaveLength(1);
  expect(savedRecord(h.deletes()[0]?.key, h.deletes()[0]?.records)).toMatchObject({
    phase: "S",
    approval: { recoverable: false, deleteCount: count },
    turn: 1,
    wireRevision: 1,
    revision: 2,
    attempts: 1,
  });
  expect(h.hasWireReply()).toBe(true);
  if (state === "sending") {
    expectSavedRows(h, "S");
    return;
  }
  if (state === "committed") await h.answer(new Response(null, { status: 204 }));
  else if (state === "refused") await h.answer(refusal());
  else {
    await h.readback(noText());
    expect(h.hasProofReply()).toBe(true);
    if (state === "stopped") await h.stop();
    await h.answerList(Response.json({ error: denied }, { status: 403 }));
  }
  expect(h.hasWireReply()).toBe(false);
  if (state === "committed") expectCommitted(h, h.deletes()[0]?.key);
  else if (state === "stopped") expectRefusal(h, "X", "indicator");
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
      expectRefusal(h, "A", "indicator", doc.issue_key ?? undefined);
      expect(h.deletes()).toHaveLength(1);
    }
  }
  expectSavedRows(h, ...(state === "committed" ? [] : [phaseOf[state]]));
}

export function expectRefusal(
  h: Harness,
  phase: "R" | "U" | "A" | "X",
  owner: "view" | "indicator",
  reason?: string | RegExp,
  sent = true
) {
  expect(h.rows()).toHaveLength(1);
  expect(h.row()).toMatchObject({ status: "refused", sent, claimed: owner === "view" });
  expectSavedRows(h, phase);
  if (owner === "view") {
    const shown = within(screen.getByRole("dialog")).getByRole("alert");
    expect(shown).toBeVisible();
    if (reason !== undefined) expect(shown).toHaveTextContent(reason);
    expect(pendingRow(h.row()?.id)).not.toBeInTheDocument();
  } else {
    const shown = pendingRow(h.row()?.id);
    expect(shown).toBeVisible();
    expect(shown).toHaveTextContent(doc.name);
    if (reason !== undefined) expect(shown).toHaveTextContent(reason);
    expect(dialog()).not.toBeInTheDocument();
  }
}

export function expectSavedRows(h: Harness, ...phases: readonly Phase[]) {
  const rows = h.rows();
  const records = snapshotRows();
  expect(records).toHaveLength(rows.length);
  expect(rows).toHaveLength(phases.length);
  for (const [index, row] of rows.entries()) {
    const record = savedRecord(row.key, records);
    expect(record).toMatchObject({ version: 2, kind: "document-delete", key: row.key, id: doc.id });
    expect(record).not.toHaveProperty("state");
    expect(record).not.toHaveProperty("sent");
    expect(record.phase).toBe(phases[index]);
  }
}
