import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import type { CredentialPendingResponse } from "../../api/types";
import { thePageLeftItThere } from "../doc/readers-place";
import { ADD_SOURCE_PATH } from "../issue/IssueComponentsLine";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ARCHITECTURE_SOURCES_HEADING_ID } from "./ArchitectureSourcesSection";
import { SettingsPage } from "./SettingsPage";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

function renderPage(
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <SettingsPage />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** Every query `SettingsPage` and its child sections issue besides the credential pending and
 *  grants reads each test sets, resolved with empty fixtures so the page settles past its own
 *  loading states. */
function stubUnrelatedQueries(admin = false) {
  return {
    getMe: spyOn(api, "getMe").mockResolvedValue({
      admin,
      kind: "user",
      person: "alice",
      member_kind: "full",
      scopes: [],
      cut: null,
      project: null,
      project_scope: null,
      service: null,
      session: null,
      sign_in_required: false,
    }),
    getCredentialCapabilities: spyOn(api, "getCredentialCapabilities").mockResolvedValue({
      dispatch_sign_in: false,
      machine_code_page: false,
    }),
    getDeliverySettings: spyOn(api, "getDeliverySettings").mockResolvedValue(null),
    getLegionDaemon: spyOn(api, "getLegionDaemon").mockResolvedValue(null),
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

test("Settings requests members only for an administrator", async () => {
  const unrelated = stubUnrelatedQueries();
  const credentials = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  let memberReads = 0;
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  answerRequests(
    http.get("/api/v2/members", () => {
      memberReads += 1;
      return Response.json(
        { code: "ADMIN_REQUIRED", error: "Administrator required" },
        { status: 403 }
      );
    })
  );
  try {
    renderPage(queryClient);
    await waitFor(() => expect(queryClient.getQueryData(["me"])).toBeDefined());
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(memberReads).toBe(0);
  } finally {
    cleanup();
    credentials.mockRestore();
    for (const spy of Object.values(unrelated)) spy.mockRestore();
  }
});

test.each([
  { start: "full", target: "restricted", refused: true },
  { start: "restricted", target: "full", refused: false },
])(
  "an administrator changes a member from $start to $target",
  async ({ start, target, refused }) => {
    const user = userEvent.setup();
    const unrelated = stubUnrelatedQueries(true);
    const credentials = spyOn(api, "getCredentialPending").mockResolvedValue(null);
    const email = "member@example.com";
    let member = { email, member_kind: start };
    const writes: unknown[] = [];
    answerRequests(
      http.get("/api/v2/members", () =>
        Response.json({ items: [member], total: 1, offset: 0, limit: 100 })
      ),
      http.put("/api/v2/members/:email", async ({ params, request }) => {
        const input = (await request.json()) as { member_kind: "full" | "restricted" };
        writes.push([params.email, input]);
        if (refused) {
          return Response.json(
            {
              code: "RESTRICTED_MEMBER_UNAVAILABLE",
              error: "making a person a restricted member is not yet available in this release",
            },
            { status: 409 }
          );
        }
        member = { ...member, member_kind: input.member_kind };
        return Response.json(member);
      })
    );
    try {
      renderPage();
      const kind = await screen.findByRole("combobox", { name: `Member kind for ${email}` });
      expect(kind).toHaveValue(start);
      await user.selectOptions(kind, target);
      if (refused) {
        expect(await screen.findByRole("alert")).toHaveTextContent(
          `Limited members are not available yet. ${email} is still a full member.`
        );
      }
      await waitFor(() => expect(kind).toHaveValue("full"));
      expect(writes).toEqual([[email, { member_kind: target }]]);
    } finally {
      cleanup();
      credentials.mockRestore();
      for (const spy of Object.values(unrelated)) spy.mockRestore();
    }
  }
);

test("the Members pager keeps focus while loading an unread page", async () => {
  const user = userEvent.setup();
  const unrelated = stubUnrelatedQueries(true);
  const credentials = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const nextPage = Promise.withResolvers<void>();
  answerRequests(
    http.get("/api/v2/members", async ({ request }) => {
      const offset = Number(new URL(request.url).searchParams.get("offset"));
      if (offset > 0) await nextPage.promise;
      const email = offset === 0 ? "first@example.com" : "last@example.com";
      return Response.json({
        items: [{ email, member_kind: "full" }],
        total: 101,
        offset,
        limit: 100,
      });
    })
  );
  try {
    renderPage();
    const next = await screen.findByRole("button", { name: "Next members" });
    await user.click(next);
    expect(next).toHaveFocus();
    expect(next).toHaveAttribute("aria-disabled", "true");
    nextPage.resolve();
    await screen.findByText("last@example.com");
    expect(next).toHaveFocus();
  } finally {
    nextPage.resolve();
    cleanup();
    credentials.mockRestore();
    for (const spy of Object.values(unrelated)) spy.mockRestore();
  }
});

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

/** Where the section the address names stands down the page: first, and once the broker's read
 *  has drawn Live grants and Sign-ins above it. */
const SECTION_TOP = 900;
const SECTION_TOP_UNDER_GRANTS = 1300;

/** The page's layout and its own scroll. happy-dom lays nothing out and scrolls nothing, so the
 *  rectangle the placement measures and the page's scroll are stated here: Settings brings the
 *  section into view through `placeInView` (`features/doc/readers-place.ts`), which measures
 *  what the browser's own `scrollIntoView()` would do and writes it through the page's
 *  `scrollBy`. `placements` is where each of those writes left the page. */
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

// An issue whose project has no architecture source links to Settings at its Architecture
// sources section (`IssueComponentsLine`'s ADD_SOURCE_PATH); the page opens there, since the app
// routes in the page and the browser's own scroll to a hash never runs (dispatch://INFRA-5200).
// Bringing the section into view is the page's own move, so a landing correction watching the
// page reads it as such (`thePageLeftItThere`).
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

// On a Dispatch with a secrets broker, Live grants and Sign-ins are drawn above Architecture
// sources once the broker's read answers, which moves the section down after the first scroll;
// the page scrolls to it again once that read has settled (dispatch://INFRA-5200).
test("Settings scrolls to the section again once the broker's read has drawn the sections above it", async () => {
  const unrelated = stubUnrelatedQueries();
  // A Dispatch with a secrets broker, whose list answers only once the test says so.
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

// A reader who scrolls before the broker's read settles has gone where they meant to: the page
// does not scroll them back to the section when that read draws Live grants and Sign-ins above it
// (dispatch://INFRA-5200). Each of the reader's ways cancels it: a wheel turn, and the scroll
// position moving from where the page's first scroll left it.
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
    // Its restore puts back the page's own `scrollY`, which the second way overwrites.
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
      // The settled read's render has run its effects by the time its heading is drawn.
      await new Promise((resolve) => setTimeout(resolve, 50));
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

// A `#` part that is no valid percent-encoding names no section: Settings opens at its top and
// stays usable, rather than the decode throwing from the page's effect (dispatch://INFRA-5200).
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

// The list holds every grant of the viewer's sessions, so each row says how it was granted: by the
// policy without asking, or on the approval of a login it names, which can be another person's.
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

// Two roles of one pod hold grants on one runtime id, so each row names its enrollment's slot; a
// grant on an enrollment with no slot names none.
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

// A grant that lasts until its session ends has no expiry, which the broker answers as null; its
// row says so rather than a time read from null (1970), and a grant with an expiry still shows it.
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
    // Two Created times and the one grant's Expires time: the grant with no expiry shows none.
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
