import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { api } from "../../api/client";
import type { CredentialPendingResponse } from "../../api/types";
import { thePageLeftItThere } from "../doc/readers-place";
import { ADD_SOURCE_PATH } from "../issue/IssueComponentsLine";
import * as push from "../push/browser-push";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ARCHITECTURE_SOURCES_HEADING_ID } from "./ArchitectureSourcesSection";
import { SettingsPage } from "./SettingsPage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function renderPage() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <SettingsPage />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function stubUnrelatedQueries() {
  const deviceQuery = push.pushDeviceQuery;
  return {
    getCredentialCapabilities: spyOn(api, "getCredentialCapabilities").mockResolvedValue({
      dispatch_sign_in: false,
      machine_code_page: false,
    }),
    getDeliverySettings: spyOn(api, "getDeliverySettings").mockResolvedValue(null),
    getLegionDaemon: spyOn(api, "getLegionDaemon").mockResolvedValue(null),
    getPushPublicKey: spyOn(api, "getPushPublicKey").mockResolvedValue({ public_key: null }),
    pushDeviceQuery: spyOn(push, "pushDeviceQuery").mockImplementation((login) => ({
      ...deviceQuery(login),
      queryFn: async () => ({ subscription: null, on: false }),
    })),
    getSignIns: spyOn(api, "getSignIns").mockResolvedValue({ signins: [] }),
    listAgentTokens: spyOn(api, "listAgentTokens").mockResolvedValue([]),
    listArchitectureSources: spyOn(api, "listArchitectureSources").mockResolvedValue([]),
    listProjectDefaultAssignees: spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([]),
    listProjects: spyOn(api, "listProjects").mockResolvedValue([]),
    whoAmI: spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "0",
      kind: "user",
      login: "alice",
    }),
  };
}

// If this test fails because it is brittle, delete it.
test("hides the Live grants section on a Dispatch with no secrets broker", async () => {
  const unrelated = stubUnrelatedQueries();
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue(null);

  try {
    renderPage();

    await waitFor(() => expect(getCredentialPending).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.queryByText("Live grants")).not.toBeInTheDocument());
  } finally {
    cleanup();
    getCredentialPending.mockRestore();
    for (const spy of Object.values(unrelated)) {
      spy.mockRestore();
    }
  }
});

const SECTION_TOP = 900;
const SECTION_TOP_UNDER_GRANTS = 1300;

function installPageLayout(): { placements: number[]; restore: () => void } {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const scrollBy = window.scrollBy;
  let scrolled = 0;
  const placements: number[] = [];
  Object.defineProperty(window, "scrollY", { configurable: true, get: () => scrolled });
  window.scrollBy = ((_x: number, y: number) => {
    scrolled += y;
    placements.push(scrolled);
  }) as typeof window.scrollBy;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const grantsDrawn = [...document.querySelectorAll("h1, h2, h3")].some(
      (heading) => heading.textContent === "Live grants"
    );
    const top =
      this.id === ARCHITECTURE_SOURCES_HEADING_ID
        ? (grantsDrawn ? SECTION_TOP_UNDER_GRANTS : SECTION_TOP) - scrolled
        : 0;
    return { bottom: top, height: 0, top } as DOMRect;
  });
  return {
    placements,
    restore: () => {
      rect.mockRestore();
      window.scrollBy = scrollBy;
      if (scrollY === undefined) {
        Reflect.deleteProperty(window, "scrollY");
      } else {
        Object.defineProperty(window, "scrollY", scrollY);
      }
    },
  };
}

test("an address naming a section opens Settings at that section", async () => {
  const unrelated = stubUnrelatedQueries();
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const layout = installPageLayout();
  try {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <MemoryRouter initialEntries={[ADD_SOURCE_PATH]}>
        <QueryClientProvider client={queryClient}>
          <SettingsPage />
        </QueryClientProvider>
      </MemoryRouter>
    );
    await waitFor(() => expect(window.scrollY).toBe(SECTION_TOP));
    expect(thePageLeftItThere(null)).toBe(true);
    expect(screen.getByRole("heading", { name: "Architecture sources" }).id).toBe(
      ARCHITECTURE_SOURCES_HEADING_ID
    );
  } finally {
    cleanup();
    layout.restore();
    getCredentialPending.mockRestore();
    for (const spy of Object.values(unrelated)) {
      spy.mockRestore();
    }
  }
});

test("Settings scrolls to the section again once the broker's read has drawn the sections above it", async () => {
  const unrelated = stubUnrelatedQueries();
  const pending = Promise.withResolvers<CredentialPendingResponse>();
  const getCredentialPending = spyOn(api, "getCredentialPending").mockImplementation(
    () => pending.promise
  );
  const getCredentialGrants = spyOn(api, "getCredentialGrants").mockResolvedValue({ grants: [] });
  const layout = installPageLayout();
  try {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <MemoryRouter initialEntries={[ADD_SOURCE_PATH]}>
        <QueryClientProvider client={queryClient}>
          <SettingsPage />
        </QueryClientProvider>
      </MemoryRouter>
    );
    await waitFor(() => expect(layout.placements).toEqual([SECTION_TOP]));
    expect(screen.queryByRole("heading", { name: "Live grants" })).not.toBeInTheDocument();

    pending.resolve({ pending: [] });
    expect(await screen.findByRole("heading", { name: "Live grants" })).toBeDefined();
    await waitFor(() => expect(layout.placements).toEqual([SECTION_TOP, SECTION_TOP_UNDER_GRANTS]));
    expect(thePageLeftItThere(null)).toBe(true);
  } finally {
    cleanup();
    layout.restore();
    getCredentialGrants.mockRestore();
    getCredentialPending.mockRestore();
    for (const spy of Object.values(unrelated)) {
      spy.mockRestore();
    }
  }
});

test.each([
  ["a wheel turn", () => window.dispatchEvent(new WheelEvent("wheel", { deltaY: 120 }))],
  [
    "the scroll position moving",
    () => {
      Object.defineProperty(window, "scrollY", { configurable: true, value: 400, writable: true });
      window.dispatchEvent(new Event("scroll"));
    },
  ],
])(
  "a reader's own scroll (%s) before the broker's read settles keeps Settings from scrolling them back",
  async (_way, readerScrolls) => {
    const unrelated = stubUnrelatedQueries();
    const pending = Promise.withResolvers<CredentialPendingResponse>();
    const getCredentialPending = spyOn(api, "getCredentialPending").mockImplementation(
      () => pending.promise
    );
    const getCredentialGrants = spyOn(api, "getCredentialGrants").mockResolvedValue({ grants: [] });
    const layout = installPageLayout();
    try {
      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      render(
        <MemoryRouter initialEntries={[ADD_SOURCE_PATH]}>
          <QueryClientProvider client={queryClient}>
            <SettingsPage />
          </QueryClientProvider>
        </MemoryRouter>
      );
      await waitFor(() => expect(layout.placements).toEqual([SECTION_TOP]));
      readerScrolls();

      pending.resolve({ pending: [] });
      expect(await screen.findByRole("heading", { name: "Live grants" })).toBeDefined();
      await act(async () => {});
      expect(layout.placements).toEqual([SECTION_TOP]);
    } finally {
      cleanup();
      layout.restore();
      getCredentialGrants.mockRestore();
      getCredentialPending.mockRestore();
      for (const spy of Object.values(unrelated)) {
        spy.mockRestore();
      }
    }
  }
);

test("an address whose # part cannot be decoded opens Settings at its top", async () => {
  const unrelated = stubUnrelatedQueries();
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const layout = installPageLayout();
  try {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <MemoryRouter initialEntries={["/settings#%E0%A4%A"]}>
        <QueryClientProvider client={queryClient}>
          <SettingsPage />
        </QueryClientProvider>
      </MemoryRouter>
    );
    await waitFor(() => expect(getCredentialPending).toHaveBeenCalledTimes(1));
    expect(screen.getByRole("heading", { level: 1, name: "Settings" })).toBeDefined();
    expect(screen.getByRole("heading", { name: "Architecture sources" })).toBeDefined();
    expect(layout.placements).toEqual([]);
  } finally {
    cleanup();
    layout.restore();
    getCredentialPending.mockRestore();
    for (const spy of Object.values(unrelated)) {
      spy.mockRestore();
    }
  }
});

test("lists live grants once credential requests are configured, and Revoke is one plain POST", async () => {
  const user = userEvent.setup();
  const unrelated = stubUnrelatedQueries();
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue({
    pending: [],
  });
  const getCredentialGrants = spyOn(api, "getCredentialGrants").mockResolvedValue({
    grants: [
      {
        approver: "sami@example.com",
        created_at: "2026-09-30T00:00:00Z",
        decided_by: "sami@example.com",
        enrollment: {
          kind: "session",
          operator: "sami@example.com",
          runtime_id: "box-1",
          slot: null,
        },
        expires_at: "2026-09-30T01:00:00Z",
        grant_id: "grant-1",
        granted: "approval",
        names: ["DEEL_API_KEY"],
        record_id: "rec-1",
      },
    ],
  });
  const revokeCredentialGrant = spyOn(api, "revokeCredentialGrant").mockResolvedValue(undefined);

  try {
    renderPage();

    expect(await screen.findByText("Live grants")).toBeDefined();
    expect(await screen.findByText("DEEL_API_KEY")).toBeDefined();
    await user.click(screen.getByRole("button", { name: "Revoke" }));
    await waitFor(() => expect(revokeCredentialGrant).toHaveBeenCalledTimes(1));
    expect(revokeCredentialGrant).toHaveBeenCalledWith("grant-1", keyedAttempt);
  } finally {
    cleanup();
    getCredentialPending.mockRestore();
    getCredentialGrants.mockRestore();
    revokeCredentialGrant.mockRestore();
    for (const spy of Object.values(unrelated)) {
      spy.mockRestore();
    }
  }
});

test("names how each grant was granted: automatically, or approved by whom", async () => {
  const unrelated = stubUnrelatedQueries();
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue({
    pending: [],
  });
  const enrollment = {
    kind: "session",
    operator: "sami@example.com",
    runtime_id: "example-host-devbox:4242:1",
    slot: null,
  };
  const getCredentialGrants = spyOn(api, "getCredentialGrants").mockResolvedValue({
    grants: [
      {
        approver: "mallory@example.com",
        created_at: "2026-09-30T00:00:00Z",
        decided_by: "mallory@example.com",
        enrollment,
        expires_at: "2026-09-30T01:00:00Z",
        grant_id: "grant-1",
        granted: "approval",
        names: ["DEEL_API_KEY"],
        record_id: "rec-1",
      },
      {
        approver: null,
        created_at: "2026-09-30T00:00:00Z",
        decided_by: null,
        enrollment,
        expires_at: "2026-09-30T01:00:00Z",
        grant_id: "grant-2",
        granted: "automatic",
        names: ["GWS_READ_TOKEN"],
        record_id: null,
      },
    ],
  });

  try {
    renderPage();

    expect(await screen.findByRole("columnheader", { name: "Granted" })).toBeDefined();
    expect(screen.getByRole("cell", { name: "Approved by mallory@example.com" })).toBeDefined();
    expect(screen.getByRole("cell", { name: "Automatically" })).toBeDefined();
    expect(screen.getAllByRole("button", { name: "Revoke" })).toHaveLength(2);
  } finally {
    cleanup();
    getCredentialPending.mockRestore();
    getCredentialGrants.mockRestore();
    for (const spy of Object.values(unrelated)) {
      spy.mockRestore();
    }
  }
});

test("two grants on one pod read apart by their slots", async () => {
  const unrelated = stubUnrelatedQueries();
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue({
    pending: [],
  });
  const grant = (grantId: string, slot: string | null) => ({
    approver: "sami@example.com",
    created_at: "2026-09-30T00:00:00Z",
    decided_by: "sami@example.com",
    enrollment: { kind: "pod", operator: "", runtime_id: "3f9c-pod-uid", slot },
    expires_at: "2026-09-30T01:00:00Z",
    grant_id: grantId,
    granted: "approval" as const,
    names: ["DEEL_API_KEY"],
    record_id: `rec-${grantId}`,
  });
  const getCredentialGrants = spyOn(api, "getCredentialGrants").mockResolvedValue({
    grants: [
      grant("grant-1", "implementer-g1"),
      grant("grant-2", "reviewer-g1"),
      grant("grant-3", null),
    ],
  });

  try {
    renderPage();

    expect(await screen.findByRole("cell", { name: /slot implementer-g1/ })).toBeDefined();
    expect(screen.getByRole("cell", { name: /slot reviewer-g1/ })).toBeDefined();
    const unslotted = screen.getAllByRole("cell", { name: "pod · 3f9c-pod-uid · —" });
    expect(unslotted).toHaveLength(1);
  } finally {
    cleanup();
    getCredentialPending.mockRestore();
    getCredentialGrants.mockRestore();
    for (const spy of Object.values(unrelated)) {
      spy.mockRestore();
    }
  }
});

test("a grant with no expiry says it ends when its session ends", async () => {
  const unrelated = stubUnrelatedQueries();
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue({
    pending: [],
  });
  const grant = (grantId: string, expiresAt: string | null) => ({
    approver: null,
    created_at: "2026-09-30T00:00:00Z",
    decided_by: null,
    enrollment: { kind: "session", operator: "sami@example.com", runtime_id: "box-1", slot: null },
    expires_at: expiresAt,
    grant_id: grantId,
    granted: "automatic" as const,
    names: [grantId === "grant-1" ? "DEEL_API_KEY" : "GWS_READ_TOKEN"],
    record_id: null,
  });
  const getCredentialGrants = spyOn(api, "getCredentialGrants").mockResolvedValue({
    grants: [grant("grant-1", null), grant("grant-2", "2026-09-30T01:00:00Z")],
  });

  try {
    renderPage();

    expect(await screen.findByRole("cell", { name: "When the session ends" })).toBeDefined();
    expect(document.querySelectorAll("time[datetime='2026-09-30T01:00:00Z']")).toHaveLength(1);
    expect(document.querySelectorAll("time")).toHaveLength(3);
  } finally {
    cleanup();
    getCredentialPending.mockRestore();
    getCredentialGrants.mockRestore();
    for (const spy of Object.values(unrelated)) {
      spy.mockRestore();
    }
  }
});
