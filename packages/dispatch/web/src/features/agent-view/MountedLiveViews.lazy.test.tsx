import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { onFakeClock } from "../../__tests__/fake-clock";
import { type FakeLiveSockets, installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { seedChunk } from "../../__tests__/registry-states";
import { installResizeObserver, type ResizeControl } from "../../__tests__/scroll-box";
import { createApiClient } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import { userAgentStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { openInteractiveScope, READ_SCOPE_QUIET_MS } from "../../api/read-purpose";
import type { Agent } from "../../api/types";
import { namesValues } from "../refs/agent-registry";
import { AgentWorkspaceNavigation, WorkspaceLink } from "../refs/WorkspaceLink";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useAgentWorkspace } from "./agent-workspace";
import { LiveViewRoute, MountedLiveViews } from "./MountedLiveViews";

// A live view's code comes in a chunk of its own, which can take longer than a scope's quiet
// wait. The view's reads are the reads of the press that opened it all the same: what its pane
// draws while the chunk loads holds the scope open (`useReadScopeHold`). Every row of
// `MountedLiveViews.test.tsx` opens a view, so this row is in a file of its own for a cold first
// run. Warm reruns keep the resolved lazy view and can draw and read within the press's scope.

const PLANNER = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const LOGIN = "sami";

const planner: Agent = {
  capabilities: [],
  dir: "/workspaces/legion",
  host: "planner-host",
  last_activity: null,
  last_seen: Date.now(),
  machine_id: "planner-host",
  open_asks: 0,
  roles: [],
  session_id: PLANNER,
  state: "running",
  title: "Planner",
};

let sockets: FakeLiveSockets;
let resize: ResizeControl;

beforeEach(() => {
  sockets = installFakeLiveSockets();
  resize = installResizeObserver();
});

afterEach(() => {
  resize.restore();
  sockets.restore();
  window.sessionStorage.removeItem(`dispatch.agents.open:${LOGIN}`);
  window.sessionStorage.removeItem(`dispatch.agents.pane-share:${LOGIN}`);
  window.sessionStorage.removeItem(`dispatch.agents.last-live:${LOGIN}`);
  window.__dispatchLiveViews = undefined;
});

/** The shell's layout, as `app.tsx` draws it: the route keeps the address and the host owns the
 *  live views. */
function Shell(): ReactNode {
  const workspace = useAgentWorkspace(LOGIN, false);
  return (
    <AgentWorkspaceNavigation.Provider value={workspace.navigation}>
      <WorkspaceLink to={`/agents/${PLANNER}/live`}>Open Planner</WorkspaceLink>
      <Routes>
        <Route element={<h1>Agents</h1>} path="/agents" />
        <Route element={<LiveViewRoute />} path="/agents/:sessionId/live" />
      </Routes>
      <MountedLiveViews
        collapsed={false}
        compact={false}
        onCollapsedChange={() => {}}
        onSheetClose={() => {}}
        onWidthChange={() => {}}
        sheetOpen={false}
        width={240}
        workspace={workspace}
      />
    </AgentWorkspaceNavigation.Provider>
  );
}

test("a live view's first read, once its code lands after the quiet wait, is the press's that opened it", async () => {
  // Each read the page sends, as `<purpose> <path>`, with no answer: the row reads only what
  // each named itself.
  const sent: string[] = [];
  const client = new DispatchQueryClient({
    api: createApiClient((input, init) => {
      sent.push(`${new Headers(init?.headers).get("Dispatch-Web-Read")} ${String(input)}`);
      const { promise, reject } = Promise.withResolvers<Response>();
      const signal = init?.signal;
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    }),
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  // What the column of open agents draws, read already and fresh, so the press that opens the
  // view reads none of it: a read of its own would hold the scope open by itself. The column names
  // its agents through the chunk of the roster their names make (`useAgentText`); no list of every
  // session is held, so none is seeded.
  seedChunk(client, namesValues({ sessions: [PLANNER] }), [planner]);
  client.setQueryData(userAgentStateQuery().queryKey, {});
  const view = render(
    <MemoryRouter initialEntries={["/agents"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <Shell />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const link = await screen.findByRole("link", { name: "Open Planner" });
    await onFakeClock(async () => {
      // The press opens a scope, as the page's watch of presses does, and the view. It is one
      // synchronous click: user-event lets promises run between its events, and the chunk's
      // load could land there.
      openInteractiveScope(client);
      act(() => link.click());
      // When the pane is still undrawn, no other read may hold the scope open. A warm rerun
      // can already have drawn the view and started its reads inside the press's scope.
      if (screen.getByTestId("agent-live-view").childElementCount === 0) {
        expect(client.isFetching()).toBe(0);
      }
      // On a cold run, the quiet wait runs out before the chunk lands.
      act(() => {
        jest.advanceTimersByTime(READ_SCOPE_QUIET_MS * 2);
      });
    });
    await waitFor(() => expect(sent.length).toBeGreaterThan(0));
    expect(sent[0]).toStartWith("interactive ");
  } finally {
    view.unmount();
    liveSocketFor(client).close();
    client.clear();
  }
});
