import { expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { keptWrites } from "./__tests__/kept-sends-harness";
import { installFakeLiveSockets } from "./__tests__/live-socket-harness";
import { requestPath } from "./__tests__/request-path";
import { answerIssuePatches } from "./__tests__/send-answers";
import { wholeText } from "./__tests__/whole-text";
import { ApiError, api, NetworkError } from "./api/client";
import { liveSocketFor } from "./api/live-socket";
import { whoAmIQuery } from "./api/queries";
import { AuthGate } from "./app";
import type { DurableDeleteRecord } from "./features/artifacts/document-delete-kind";
import type { SignInChannel, UnsentChange } from "./features/shell/sign-in-channel";
import { writesOf } from "./features/writes/useWrites";
import { plainWrite } from "./features/writes/write-kind";
import { resetWriteStorage } from "./features/writes/write-storage";
import type { ManagedDeletePress } from "./features/writes/write-store";

export function whoAmIReadWhenAsked(): QueryClient {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  return queryClient;
}

export function renderApp({
  at = "/",
  confirm = () => true,
  logout,
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  signIns,
  whoAmI,
}: {
  at?: string;
  confirm?: () => boolean;
  logout?: typeof api.logout;
  queryClient?: QueryClient;
  signIns?: SignInChannel;
  whoAmI?: () => Promise<{ event_head: string; kind: "user"; login: string }>;
} = {}) {
  const sockets = installFakeLiveSockets();
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const originalConfirm = window.confirm;
  const asked: string[] = [];
  window.confirm = (message?: string) => {
    asked.push(message ?? "");
    return confirm();
  };
  const spies = [
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getInbox").mockResolvedValue([]),
  ];
  const identitySpy =
    whoAmI === undefined ? undefined : spyOn(api, "whoAmI").mockImplementation(whoAmI);
  answerIssuePatches().mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
  );
  const logoutSpy = spyOn(api, "logout");
  if (logout !== undefined) logoutSpy.mockImplementation(logout);
  else if (whoAmI !== undefined) logoutSpy.mockResolvedValue({ ok: true });
  const view = render(
    <MemoryRouter initialEntries={[at]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate signIns={signIns} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    asked,
    logout: logoutSpy,
    queryClient,
    sockets,
    teardown: () => {
      view.unmount();
      liveSocketFor(queryClient).close();
      sockets.restore();
      for (const spy of spies) spy.mockRestore();
      identitySpy?.mockRestore();
      logoutSpy.mockRestore();
      window.matchMedia = originalMatchMedia;
      window.confirm = originalConfirm;
    },
  };
}

interface RequestAtFetch {
  method: string;
  path: string;
  headers: Headers;
  cache: RequestCache | undefined;
  saved: ReadonlyMap<string, string | null>;
}

export const deletePath = (id: string) => `/api/v2/artifacts/${id}`;
export const deleteTextPath = (id: string) => `/api/v1/artifacts/${id}/text`;
export const deleteMode = () => Response.json({ document_delete: true, delete_count: 7 });
export const earlierDeleteUncertain = () =>
  Response.json(
    { code: "TRANSACTION_OUTCOME_UNKNOWN", error: "The answer was lost." },
    { status: 503 }
  );

export function identityAnswer(login: "alice" | "bob" | null | undefined): Response {
  if (login === undefined) {
    return Response.json({ error: "Identity is temporarily unavailable." }, { status: 503 });
  }
  if (login === null) {
    return Response.json({ code: "NO_IDENTITY", error: "Sign in again." }, { status: 401 });
  }
  return Response.json({ event_head: "0", kind: "user", login });
}

export function observeDeleteFetch(
  answer: (request: RequestAtFetch) => Response | Promise<Response> | undefined
) {
  const original = globalThis.fetch;
  const requests: RequestAtFetch[] = [];
  const intercept = (input: RequestInfo | URL, init?: RequestInit) => {
    const raw = input instanceof Request ? input : undefined;
    const method = init?.method ?? raw?.method ?? "GET";
    const request: RequestAtFetch = {
      method,
      path: requestPath(input, method),
      headers: new Headers(init?.headers ?? raw?.headers),
      cache: init?.cache ?? raw?.cache,
      saved: new Map(
        keptWrites().map((name) => [name, window.sessionStorage.getItem(name)] as const)
      ),
    };
    requests.push(request);
    return Promise.resolve(answer(request) ?? original(input, init));
  };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(intercept, { preconnect: original.preconnect })
  );
  const deletes = () => requests.filter(({ method }) => method === "DELETE");
  return {
    requests,
    deletes,
    documentTraffic: () =>
      requests.filter(
        ({ method, path }) => method === "DELETE" || path.startsWith("/api/v1/artifacts/")
      ),
    restore: () => fetch.mockRestore(),
  };
}

export const deleteSlot = (key: string) => `dispatch.write:${key}`;
export const deleteBytes = (key: string) => window.sessionStorage.getItem(deleteSlot(key));

export function assertDeleteWire(request: RequestAtFetch, key: string, id: string, turn: number) {
  expect(request.method).toBe("DELETE");
  expect(request.path).toBe(deletePath(id));
  expect(request.headers.get("Dispatch-Login")).toBe("alice");
  expect(request.headers.get("Dispatch-Web-Capabilities")?.split(",")).toContain("document-delete");
  expect(request.headers.get("Idempotency-Key")).toBe(key);
  expect(JSON.parse(request.saved.get(deleteSlot(key)) ?? "null")).toMatchObject({
    phase: "S",
    login: "alice",
    key,
    id,
    turn,
    approval: { recoverable: true, deleteCount: 7 },
  });
}

export function assertSingleDelete(traffic: readonly RequestAtFetch[], key: string, id: string) {
  expect(traffic.map(({ method, path }) => [method, path])).toEqual([
    ["GET", deleteTextPath(id)],
    ["DELETE", deletePath(id)],
  ]);
  const [read, attempt] = traffic;
  expect(read?.cache).toBe("no-store");
  if (attempt === undefined) throw new Error("No DELETE reached fetch.");
  assertDeleteWire(attempt, key, id, 1);
}

export function confirmDelete(queryClient: QueryClient, id: string, label: string) {
  const writes = writesOf(queryClient);
  const result: { press?: ManagedDeletePress } = {};
  act(() => {
    result.press = writes.confirmDocumentDelete({
      id,
      label,
      approval: { recoverable: true, deleteCount: 7 },
    });
  });
  const press = result.press;
  const key = writes.rows().find((row) => row.id === press?.id)?.key;
  if (press === undefined || key === undefined) throw new Error(`No saved Delete for ${id}`);
  return { ...press, key, raw: () => deleteBytes(key) };
}

export function pendingDeleteRow(id: number) {
  return (
    screen
      .queryByRole("region", { name: "Pending changes" })
      ?.querySelector<HTMLElement>(`[data-pending-write="${id}"]`) ?? null
  );
}

interface SavedDeleteFixture {
  key: string;
  label: string;
  raw: string;
}

export function seedRefusedDelete(login: "alice" | "bob"): SavedDeleteFixture {
  const key = `${login}-saved-delete`;
  const label = `Delete ${login}'s saved notes`;
  const raw = JSON.stringify({
    key,
    label,
    login,
    id: `${login}-saved-notes`,
    kind: "document-delete",
    version: 2,
    approval: { recoverable: false, deleteCount: 4 },
    phase: "R",
    revision: 3,
    turn: 1,
    wireRevision: 1,
    attempts: 1,
    priorPossible: false,
    owner: undefined,
    revoked: undefined,
    replaces: undefined,
    outcome: {
      kind: "api",
      code: "ARTIFACT_NOT_UNTOUCHED",
      status: 409,
      message: "Notes are pinned.",
    },
    pressedAt: Date.now(),
  } satisfies DurableDeleteRecord);
  window.sessionStorage.setItem(deleteSlot(key), raw);
  return { key, label, raw };
}

export async function expectSavedDeleteVisible(client: QueryClient, saved: SavedDeleteFixture) {
  await waitFor(() => {
    const row = writesOf(client)
      .rows()
      .find(({ key }) => key === saved.key);
    if (row === undefined) throw new Error(`No row for ${saved.key}`);
    expect(pendingDeleteRow(row.id)).toHaveTextContent(saved.label);
  });
  expect(deleteBytes(saved.key)).toBe(saved.raw);
}

export async function expectBobOnFreshLoad(bob: SavedDeleteFixture) {
  const kept = keptWrites().flatMap((name) => {
    const bytes = window.sessionStorage.getItem(name);
    return bytes === null ? [] : ([[name, bytes]] as const);
  });
  expect(kept).toContainEqual([deleteSlot(bob.key), bob.raw]);
  resetWriteStorage();
  for (const [name, bytes] of kept) window.sessionStorage.setItem(name, bytes);
  const app = renderApp();
  try {
    await screen.findByText(wholeText("Signed in as bob"));
    await expectSavedDeleteVisible(app.queryClient, bob);
    expect(
      writesOf(app.queryClient)
        .rows()
        .map(({ key }) => key)
    ).toEqual([bob.key]);
  } finally {
    app.teardown();
  }
}

export function aliceWrite(
  queryClient: QueryClient,
  attempts: string[],
  label: string,
  refuse = false
): Promise<unknown> {
  let pressed: Promise<unknown> = Promise.resolve();
  act(() => {
    pressed = writesOf(queryClient)
      .run({
        detail: null,
        kind: plainWrite,
        label,
        method: "PATCH",
        presentation: "indicator",
        write: (bounds) => {
          attempts.push(label);
          bounds.sent?.({
            body: { status: "done" },
            method: "PATCH",
            path: "/api/v1/issues/CORE-1",
          });
          return Promise.reject(
            refuse
              ? new ApiError(422, { code: "ISSUE_INPUT", error: "refused" })
              : new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
          );
        },
      })
      .catch((error: unknown) => error);
  });
  return pressed;
}

export interface OtherTab {
  readonly close: () => void;
  readonly say: (message: object) => void;
  readonly told: unknown[];
}

export function otherTab(
  id: string,
  unsent: readonly UnsentChange[] | "silent" = [],
  channelName = "dispatch-sign-in"
): OtherTab {
  const channel = new BroadcastChannel(channelName);
  const told: unknown[] = [];
  let closed = false;
  channel.addEventListener("message", (event: MessageEvent) => {
    told.push(event.data);
    const data: unknown = event.data;
    if (typeof data !== "object" || data === null || unsent === "silent") return;
    const ask: unknown = Reflect.get(data, "ask");
    if (typeof ask === "string") channel.postMessage({ answer: ask, tab: id, unsent });
  });
  channel.postMessage({ hello: true, tab: id });
  return {
    close: () => {
      if (closed) return;
      closed = true;
      channel.postMessage({ gone: true, tab: id });
      channel.close();
    },
    say: (message: object) => channel.postMessage({ ...message, tab: id }),
    told,
  };
}
