import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { deliverySettings } from "../../__tests__/delivery-settings";
import { openLiveSocket } from "../../__tests__/evals-fixture";
import {
  errorFrame,
  type FakeLiveSockets,
  installFakeLiveSockets,
} from "../../__tests__/live-socket-harness";
import { api } from "../../api/client";
import { KeymapProvider } from "../shell/KeymapProvider";
import { ProjectPage } from "./ProjectPage";

// A project's Evals tab mounts from the key in its address, before the read of the projects
// answers (dispatch://INFRA-2918/comment/b0fc2a92-62d9-46ea-846f-5c30454db472, with the conditions
// of dispatch://INFRA-2918/comment/3a288763-509a-4bfa-a443-aea13a6924c6): the page draws what it
// shows of the project only once that read answers, and NotFound then for a key it does not list,
// and the tab draws no number Dispatch refused.

/** The project the reads below list. */
const CORE = {
  created_at: "2026-09-10T00:00:00Z",
  gated_steps: [],
  key: "CORE",
  name: "Core",
  open_asks: 0,
  proven_sessions: false,
};

const restores: (() => void)[] = [];
afterEach(() => {
  cleanup();
  for (const restore of restores.splice(0).reverse()) restore();
});

/** The page at `/projects/<key>/evals`, its read of the projects out until the row answers it
 *  (`answer`), and the page's live socket. */
function renderTab(key: string): {
  answer: (projects: (typeof CORE)[]) => Promise<void>;
  sockets: FakeLiveSockets;
} {
  const projects = Promise.withResolvers<(typeof CORE)[]>();
  const sockets = installFakeLiveSockets();
  const spies = [
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "listProjects").mockImplementation(() => projects.promise),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getLegionDaemon").mockResolvedValue(null),
    spyOn(api, "getProjectDeliverySettings").mockResolvedValue(deliverySettings(key)),
  ];
  restores.push(() => {
    for (const spy of spies) spy.mockRestore();
    sockets.restore();
  });
  render(
    <MemoryRouter initialEntries={[`/projects/${key}/evals`]}>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <KeymapProvider>
          <ProjectPage />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    answer: async (listed) => {
      await act(async () => {
        projects.resolve(listed);
        await projects.promise;
      });
    },
    sockets,
  };
}

/** Every number a chart or a card of the page draws. */
const numbers = () =>
  document.querySelectorAll("[data-value], [data-values], [data-window-statistic]");

test("the Evals tab mounts from its address's key before the projects read answers, and the project's header only after", async () => {
  const { answer } = renderTab("CORE");
  // The tab's sections are in the page while the read is out; nothing names the project yet.
  const cards = await waitFor(() => {
    const section = document.querySelector('[data-section="cards"]');
    if (section === null) throw new Error("the tab drew no section");
    return section;
  });
  expect(screen.queryByText("Loading project…")).toBeNull();
  expect(screen.queryByRole("heading", { name: "Core" })).toBeNull();
  expect(screen.queryByRole("tablist", { name: "Project" })).toBeNull();

  // The read answers: the header and the tab strip draw over the same tab, not a new one.
  await answer([CORE]);
  expect(await screen.findByRole("heading", { name: "Core" })).toBeInTheDocument();
  expect(screen.getByRole("tab", { name: "Evals" })).toHaveAttribute("aria-selected", "true");
  expect(document.querySelector('[data-section="cards"]')).toBe(cards);
});

test("an unknown key: the tab draws no number of the views Dispatch refuses, and the page is not found once the projects read answers", async () => {
  const { answer, sockets } = renderTab("MISSING");
  // Dispatch refuses each of the tab's views for a key that is no project.
  const socket = await openLiveSocket(sockets);
  await waitFor(() =>
    expect(
      socket.subscribes().filter((frame) => frame.view.kind === "evals").length
    ).toBeGreaterThan(0)
  );
  for (const frame of socket.subscribes().filter((one) => one.view.kind === "evals")) {
    act(() => socket.receive(errorFrame(frame.sub, "NOT_FOUND", "no such project")));
  }
  await waitFor(() =>
    expect(document.querySelector('[data-section="cards"]')).toHaveAttribute("data-state", "failed")
  );
  expect(numbers()).toHaveLength(0);
  expect(screen.queryByRole("heading", { name: "MISSING" })).toBeNull();

  // The read answers with no such project: not found, and nothing of the tab stays.
  await answer([CORE]);
  expect(await screen.findByRole("heading", { name: "Page not found" })).toBeInTheDocument();
  expect(document.querySelector("[data-section]")).toBeNull();
  expect(numbers()).toHaveLength(0);
});
