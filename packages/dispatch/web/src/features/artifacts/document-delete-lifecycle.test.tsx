import { expect, spyOn, test } from "bun:test";
import { sleep } from "@legion/contracts/dispatch-api-constants";
import { QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: Cancel settles the store's promise inside act; user-event turns that environment off until its click timer settles.
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { keptTab } from "../../__tests__/kept-sends-harness";
import { signedInClient } from "../../__tests__/reloaded-write";
import { requestPath } from "../../__tests__/request-path";
import { userOnFakeClock } from "../../__tests__/user";
import { api, createApiClient } from "../../api/client";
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
const pendingRow = (id: number | undefined) =>
  pending()?.querySelector<HTMLElement>(`[data-pending-write="${id}"]`) ?? null;
type SavedRows = readonly [string, string][];
const snapshotRows = (): SavedRows => {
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
const unauthorized = () =>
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
function slotPhase(raw: string) {
  const record: unknown = JSON.parse(raw);
  return record !== null && typeof record === "object" && "phase" in record
    ? record.phase
    : undefined;
}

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

function harness(documentDeleteHint = false) {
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
        // Fetch must start before a microtask queued by the actual permission save.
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
    abandoned.push({ view, writes, unlisten, tab });
    // Copy the crash bytes into a different tab before retiring the old storage singleton.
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
type Harness = ReturnType<typeof harness>;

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

const phaseOf = {
  "not sent": "N",
  "retry checking": "P",
  sending: "S",
  committed: "C",
  refused: "R",
  unconfirmed: "U",
  canceled: "A",
  stopped: "X",
} as const;
type Phase = (typeof phaseOf)[State];

function expectCommitted(h: Harness, key: string | undefined, refresh = true) {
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
  if (!refresh) return;
  for (const queryKey of [
    ["artifact", doc.id],
    ["artifacts", doc.issue_key],
  ]) {
    const effect = h.refreshes.find((event) => event.queryKey[0] === queryKey[0]);
    expect(effect?.queryKey).toEqual(queryKey);
    expect(
      h.saves
        .slice(0, effect?.saveCount)
        .filter((save) => save.name === name)
        .at(-1)
    ).toEqual(completed);
  }
}

function expectNotified(h: Harness, phase: "R" | "U" | "A" | "X", key = h.row()?.key) {
  const receipt = h.receipt();
  expect(receipt?.outcome).toMatchObject({ kind: "refused", write: { key } });
  expect(savedRecord(key, receipt?.records).phase).toBe(phase);
}

function expectRouteReceipt(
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

function expectStorageWarning(h: Harness, id: number | undefined) {
  const notice = pendingRow(id);
  if (notice === null) throw new Error("The failed save lost its pending row");
  expect(notice).toHaveTextContent(/could not keep.*in this tab/i);
  expect(within(notice).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  expect(within(notice).queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
  expect(h.hasWireReply()).toBe(false);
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
          expectCommitted(h, key, false);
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

async function prepare(h: Harness, state: State, count = 0) {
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

async function prepareWire(h: Harness, earlierSend: boolean) {
  await prepare(h, earlierSend ? "unconfirmed" : "sending");
  if (earlierSend) {
    h.setRead(mode);
    await h.confirm();
    expect(h.deletes()).toHaveLength(2);
    expect(h.hasWireReply()).toBe(true);
  }
}

function expectRefusal(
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

function expectSavedRows(h: Harness, ...phases: readonly Phase[]) {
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

test.each(cells)("Delete lifecycle: $state / $event ($outcome)", ({ state, event, outcome }) =>
  onFakeClock(async () => {
    const h = harness(event === "show" && outcome === "permanent");
    try {
      await prepare(h, state, outcome === "older" ? 1 : 0);
      const canceled = state === "canceled";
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
            await h.pressBusy(screen.getByTestId(header), "host");
            expect(dialog()).toBe(open);
            expect(open.textContent).toBe(copy);
            unchanged();
          } else {
            if (!canceled) await h.close();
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
            await h.pressBusy(screen.getByRole("dialog"), "dialog");
            unchanged();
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
            if (canceled) expectRefusal(h, "A", "indicator", reason);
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
              expectCommitted(h, old?.key, false);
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
          if (terminalRefusal && !canceled) {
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
            await h.stop();
            h.release();
            await h.drain();
            expect(h.latest()?.kind).toBe("refused");
            next = "X";
            expectRefusal(h, "X", "view", doc.issue_key ?? undefined);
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
              expectRefusal(h, "U", "view");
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
            expectRefusal(h, terminalPhase, canceled ? "indicator" : "view", reason);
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
          else if (terminalRefusal) expectRefusal(h, terminalPhase, "view", reason);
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
      await h.pressBusy(screen.getByRole("dialog"), "dialog");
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
        if (to === "A") await h.close();
        else await h.answer(new Response(null, { status: 204 }));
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
      expect(within(screen.getByRole("dialog")).getByRole("alert")).toHaveTextContent(
        /could not keep.*in this tab/i
      );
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
          expectCommitted(h, key, false);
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
