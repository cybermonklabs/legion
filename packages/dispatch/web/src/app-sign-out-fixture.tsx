import { spyOn } from "bun:test";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, getConfig, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { endAsAReload } from "./__tests__/draft-matrix-fixture";
import { installFakeLiveSockets } from "./__tests__/live-socket-harness";
import { answerIssuePatches } from "./__tests__/send-answers";
import { wholeText } from "./__tests__/whole-text";
import { ApiError, api, NetworkError } from "./api/client";
import { liveSocketFor } from "./api/live-socket";
import { DispatchQueryClient } from "./api/query-client";
import { AuthGate } from "./app";
import { loadDocumentTransport } from "./features/doc/connection";
import { createEditor } from "./features/doc/editor";
import { DocumentRuntime, type DocumentRuntimeValue } from "./features/doc/runtime";
import type { UnsentChange } from "./features/shell/sign-in-channel";
import { resetWriteStorage } from "./features/writes/write-storage";
import { plainWrite, writesOf } from "./features/writes/write-store";

export function renderApp({
  at = "/",
  confirm = () => true,
  documents = { createEditor, loadTransport: loadDocumentTransport },
  logout = async () => ({ ok: true as const }),
  queryClient: firstClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false } },
  }),
  reloads = true,
  whoAmI,
}: {
  at?: string;
  confirm?: () => boolean;
  documents?: DocumentRuntimeValue;
  logout?: () => Promise<{ ok: true }>;
  queryClient?: QueryClient;
  /** False: the page asks for its reload, and the browser leaves it as it stands. */
  reloads?: boolean;
  whoAmI: () => Promise<{ event_head: string; kind: "user"; login: string }>;
}) {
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
    spyOn(api, "whoAmI").mockImplementation(whoAmI),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getInbox").mockResolvedValue([]),
  ];
  answerIssuePatches().mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
  );
  const logoutSpy = spyOn(api, "logout").mockImplementation(logout);
  let queryClient = firstClient;
  const draw = () =>
    render(
      <MemoryRouter initialEntries={[at]}>
        <QueryClientProvider client={queryClient}>
          <DocumentRuntime.Provider value={documents}>
            <AuthGate />
          </DocumentRuntime.Provider>
        </QueryClientProvider>
      </MemoryRouter>
    );
  let view = draw();
  const end = () => {
    view.unmount();
    liveSocketFor(queryClient).close();
  };
  const loadAgain = () => {
    endAsAReload(() => {
      end();
      resetWriteStorage();
    });
    queryClient = new DispatchQueryClient({ defaultOptions: firstClient.getDefaultOptions() });
    view = draw();
    act(() => {
      window.dispatchEvent(new Event("pageshow"));
    });
  };
  let leavePrompts = 0;
  const reload = spyOn(window.location, "reload").mockImplementation(() => {
    const leaving = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(leaving);
    if (leaving.defaultPrevented) leavePrompts += 1;
    if (reloads) queueMicrotask(loadAgain);
  });
  return {
    asked,
    get leavePrompts() {
      return leavePrompts;
    },
    logout: logoutSpy,
    get queryClient() {
      return queryClient;
    },
    reload,
    sockets: sockets.sockets,
    teardown: () => {
      end();
      sockets.restore();
      for (const spy of spies) spy.mockRestore();
      logoutSpy.mockRestore();
      reload.mockRestore();
      window.matchMedia = originalMatchMedia;
      window.confirm = originalConfirm;
    },
  };
}

/**
 * On a held clock `findBy*` keeps an `act` open while it waits, and the answers to the first reads of
 * a page that loads again inside it land outside every `act`.
 */
export async function pageLoadedAgainFor(login: string): Promise<void> {
  await getConfig().asyncWrapper(() =>
    turnsUntil(
      `the page to load again for ${login}`,
      () => screen.queryByText(wholeText(`Signed in as ${login}`)) !== null
    )
  );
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

export function otherTab(id: string, unsent: readonly UnsentChange[] | "silent" = []): OtherTab {
  const channel = new BroadcastChannel("dispatch-sign-in");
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
