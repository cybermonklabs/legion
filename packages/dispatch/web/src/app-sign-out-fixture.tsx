import { spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { installFakeLiveSockets } from "./__tests__/live-socket-harness";
import { answerIssuePatches } from "./__tests__/send-answers";
import { ApiError, api, NetworkError } from "./api/client";
import { liveSocketFor } from "./api/live-socket";
import { AuthGate } from "./app";
import type { UnsentChange } from "./features/shell/sign-in-channel";
import { writesOf } from "./features/writes/useWrites";
import { plainWrite } from "./features/writes/write-store";

export function renderApp({
  at = "/",
  confirm = () => true,
  logout = async () => ({ ok: true as const }),
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  whoAmI,
}: {
  at?: string;
  confirm?: () => boolean;
  logout?: typeof api.logout;
  queryClient?: QueryClient;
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
  const view = render(
    <MemoryRouter initialEntries={[at]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate />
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
      logoutSpy.mockRestore();
      window.matchMedia = originalMatchMedia;
      window.confirm = originalConfirm;
    },
  };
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
