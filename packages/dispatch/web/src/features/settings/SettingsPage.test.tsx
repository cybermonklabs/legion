import { beforeAll, expect, spyOn, test } from "bun:test";
import type { CredentialPendingResponse } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { COMPOSITION_MARKS } from "../../__tests__/composition-marks";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressInputMethodKey } from "../../__tests__/input-method-keys";
import { pickIn } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { stubUnrelatedQueries } from "../../__tests__/settings-page-queries";
import { api, notOfferedYetError } from "../../api/client";
import { thePageLeftItThere } from "../../lib/readers-place";
import { ADD_SOURCE_PATH } from "../issue/IssueComponentsLine";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError } from "../writes/keyed-write";
import { ARCHITECTURE_SOURCES_HEADING_ID } from "./ArchitectureSourcesSection";
import { SettingsPage } from "./SettingsPage";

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

const MEMBER = "member@example.com";

function answerOneMember() {
  const member = { kind: "full" };
  const writes: unknown[] = [];
  answerRequests(
    http.get("/api/v2/members", () =>
      Response.json({
        items: [{ email: MEMBER, member_kind: member.kind }],
        limit: 100,
        offset: 0,
        total: 1,
      })
    ),
    http.put("/api/v2/members/:email", async ({ request }) => {
      const input = (await request.json()) as { member_kind: string };
      writes.push(input);
      member.kind = input.member_kind;
      return Response.json({ email: MEMBER, member_kind: member.kind });
    })
  );
  return { member, writes };
}

test("Settings tells a person who is not an administrator nothing about members, and requests none", async () => {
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
    await import("./MembersSection");
    await afterFrameAndTasks();
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(memberReads).toBe(0);
    expect(screen.queryByText(/member/i)).toBeNull();
    expect(screen.queryByText(/loading/i)).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    cleanup();
    credentials.mockRestore();
    for (const spy of Object.values(unrelated)) spy.mockRestore();
  }
});

test.each([
  { start: "full", target: "restricted", picked: "Limited member", refused: true },
  { start: "restricted", target: "full", picked: "Full member", refused: false },
])(
  "an administrator changes a member from $start to $target",
  async ({ start, target, picked, refused }) => {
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
      expect(kind).toHaveTextContent(start === "full" ? /^Full member$/ : /^Limited member$/);
      await pickIn(user, () => kind, picked);
      if (refused) {
        expect(await screen.findByRole("alert")).toHaveTextContent(
          `Limited members are not available yet. ${email} is still a full member.`
        );
      }
      await waitFor(() => expect(kind).toHaveTextContent(/^Full member$/));
      expect(writes).toEqual([[email, { member_kind: target }]]);
    } finally {
      cleanup();
      credentials.mockRestore();
      for (const spy of Object.values(unrelated)) spy.mockRestore();
    }
  }
);

test("while a member's kind is saved every member's list opens and a pick in it writes nothing", async () => {
  const user = userEvent.setup();
  const unrelated = stubUnrelatedQueries(true);
  const credentials = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const [first, second] = ["first@example.com", "second@example.com"];
  const kinds: Record<string, string> = { [first]: "full", [second]: "full" };
  const saved = Promise.withResolvers<void>();
  const writes: unknown[] = [];
  answerRequests(
    http.get("/api/v2/members", () =>
      Response.json({
        items: Object.entries(kinds).map(([email, member_kind]) => ({ email, member_kind })),
        limit: 100,
        offset: 0,
        total: 2,
      })
    ),
    http.put("/api/v2/members/:email", async ({ params, request }) => {
      const input = (await request.json()) as { member_kind: string };
      writes.push([params.email, input.member_kind]);
      await saved.promise;
      kinds[String(params.email)] = input.member_kind;
      return Response.json({ email: params.email, member_kind: input.member_kind });
    })
  );
  try {
    renderPage();
    const kindOf = (email: string) =>
      screen.getByRole("combobox", { name: `Member kind for ${email}` });
    await screen.findByRole("combobox", { name: `Member kind for ${first}` });
    await pickIn(user, () => kindOf(first), "Limited member");
    await waitFor(() => expect(writes).toEqual([[first, "restricted"]]));
    for (const email of [first, second]) {
      expect(kindOf(email)).toHaveAttribute("aria-disabled", "true");
      await pickIn(user, () => kindOf(email), "Limited member");
      expect(kindOf(email)).toHaveAttribute("aria-expanded", "true");
      await user.keyboard("{Escape}");
      await waitFor(() => expect(kindOf(email)).toHaveAttribute("aria-expanded", "false"));
      expect(kindOf(email)).toHaveTextContent(/^Full member$/);
    }

    saved.resolve();
    await waitFor(() => expect(kindOf(first)).toHaveTextContent(/^Limited member$/));
    await waitFor(() => expect(kindOf(second)).not.toHaveAttribute("aria-disabled"));
    expect(writes).toHaveLength(1);
    await pickIn(user, () => kindOf(second), "Limited member");
    await waitFor(() => expect(writes).toHaveLength(2));
  } finally {
    saved.resolve();
    cleanup();
    credentials.mockRestore();
    for (const spy of Object.values(unrelated)) spy.mockRestore();
  }
});

test.each([
  ["with a kept answer", () => Response.json({ email: MEMBER, member_kind: "restricted" })],
  [
    "that it was made",
    () => Response.json({ code: "KEY_COMMITTED", error: "made" }, { status: 409 }),
  ],
] as const)(
  "a member's kind that somebody changed since shows once a save is answered %s",
  async (_answered, answer) => {
    const user = userEvent.setup();
    const unrelated = stubUnrelatedQueries(true);
    const credentials = spyOn(api, "getCredentialPending").mockResolvedValue(null);
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    let reads = 0;
    answerRequests(
      http.get("/api/v2/members", () => {
        reads += 1;
        const items = [{ email: MEMBER, member_kind: "full" }];
        return Response.json({ items, limit: 100, offset: 0, total: 1 });
      }),
      http.put("/api/v2/members/:email", () => answer())
    );
    try {
      renderPage(queryClient);
      const kind = await screen.findByRole("combobox", { name: `Member kind for ${MEMBER}` });
      const before = reads;
      await pickIn(user, () => kind, "Limited member");
      await waitFor(() => expect(reads).toBeGreaterThan(before));
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      expect(kind).toHaveTextContent(/^Full member$/);
      expect(screen.queryByRole("alert")).toBeNull();
    } finally {
      cleanup();
      credentials.mockRestore();
      for (const spy of Object.values(unrelated)) spy.mockRestore();
    }
  }
);

test("a member's kind that nobody confirmed says so, and its Retry sends the same change under the same key", async () => {
  const user = userEvent.setup();
  const unrelated = stubUnrelatedQueries(true);
  const credentials = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const sent: { readonly key: string; readonly kind: string }[] = [];
  const save = spyOn(api, "putMember").mockImplementation((email, input, { key, sent: told }) => {
    told?.({ body: input, method: "PUT", path: `/api/v2/members/${encodeURIComponent(email)}` });
    sent.push({ key, kind: input.member_kind });
    return sent.length === 1
      ? Promise.reject(new SendStoppedError())
      : Promise.resolve({ email, member_kind: input.member_kind });
  });
  answerOneMember();
  try {
    renderPage();
    const kind = await screen.findByRole("combobox", { name: `Member kind for ${MEMBER}` });
    await pickIn(user, () => kind, "Limited member");
    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(
      "Dispatch has not confirmed the member change: it may have been saved. Retry sends it " +
        "again. If you retry within 24 hours of the first try, Dispatch makes this change only " +
        "once. After 24 hours, a Retry is a new write, so check first that nobody has made a " +
        "newer change."
    );
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    const [first] = sent;
    expect(first?.kind).toBe("restricted");
    expect(sent).toEqual([first, first]);
  } finally {
    cleanup();
    save.mockRestore();
    credentials.mockRestore();
    for (const spy of Object.values(unrelated)) spy.mockRestore();
  }
});

test("a letter typed over a member's closed kind picks the kind that starts with it at once, and a later read of another kind writes nothing", async () => {
  const user = userEvent.setup();
  const unrelated = stubUnrelatedQueries(true);
  const credentials = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { member, writes } = answerOneMember();
  try {
    renderPage(queryClient);
    const kind = await screen.findByRole("combobox", { name: `Member kind for ${MEMBER}` });
    act(() => kind.focus());
    await user.keyboard("l");
    await waitFor(() => expect(writes).toEqual([{ member_kind: "restricted" }]));
    await waitFor(() => expect(kind).toHaveTextContent(/^Limited member$/));
    expect(kind).toHaveAttribute("aria-expanded", "false");

    member.kind = "full";
    await act(() => queryClient.invalidateQueries({ queryKey: ["members"] }));
    await waitFor(() => expect(kind).toHaveTextContent(/^Full member$/));
    expect(writes).toHaveLength(1);
  } finally {
    cleanup();
    credentials.mockRestore();
    for (const spy of Object.values(unrelated)) spy.mockRestore();
  }
});

test.each(COMPOSITION_MARKS)(
  "a letter that an input method takes, marked by %s, writes nothing over a member's closed kind; the same letter alone does",
  async (_mark, form) => {
    const user = userEvent.setup();
    const unrelated = stubUnrelatedQueries(true);
    const credentials = spyOn(api, "getCredentialPending").mockResolvedValue(null);
    const { writes } = answerOneMember();
    try {
      renderPage();
      const kind = await screen.findByRole("combobox", { name: `Member kind for ${MEMBER}` });
      act(() => kind.focus());
      await afterFrameAndTasks();
      pressInputMethodKey(kind, "l", form);
      expect(kind, "a change of the kind is on its way").not.toHaveAttribute("aria-disabled");
      await afterFrameAndTasks();
      expect(writes).toEqual([]);

      await user.keyboard("l");
      await waitFor(() => expect(writes).toEqual([{ member_kind: "restricted" }]));
      await waitFor(() => expect(kind).toHaveTextContent(/^Limited member$/));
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
    const previous = screen.getByRole("button", { name: "Previous members" });
    expect(previous).toHaveAccessibleDescription("This is the first page.");
    expect(previous).not.toHaveAttribute("aria-busy");
    await user.click(next);
    expect(next).toHaveFocus();
    expect(next).toHaveAttribute("aria-disabled", "true");
    for (const step of [next, previous]) expect(step).toHaveAttribute("aria-busy", "true");
    expect(previous).toHaveAttribute("aria-disabled", "true");
    nextPage.resolve();
    await screen.findByText("last@example.com");
    expect(next).toHaveFocus();
    expect(next).toHaveAccessibleDescription("This is the last page.");
    expect(next).not.toHaveAttribute("aria-busy");
    expect(previous).not.toHaveAccessibleDescription();
  } finally {
    nextPage.resolve();
    cleanup();
    credentials.mockRestore();
    for (const spy of Object.values(unrelated)) spy.mockRestore();
  }
});

test("Members that Dispatch refuses to read again give way, pager and all, to its words with no Retry, and a later read with no answer brings Retry, which reads them", async () => {
  const user = userEvent.setup();
  const unrelated = stubUnrelatedQueries(true);
  const credentials = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  let member = { email: "first@example.com", member_kind: "full" };
  let broken: 400 | 503 | undefined;
  answerRequests(
    http.get("/api/v2/members", () =>
      broken !== undefined
        ? Response.json(
            { code: "UNAVAILABLE", error: "the members are out of reach" },
            { status: broken }
          )
        : Response.json({ items: [member], total: 101, offset: 0, limit: 100 })
    ),
    http.put("/api/v2/members/:email", () => {
      broken = 400;
      member = { ...member, member_kind: "restricted" };
      return Response.json(member);
    })
  );
  try {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderPage(queryClient);
    const name = `Member kind for ${member.email}`;
    const kind = await screen.findByRole("combobox", { name });
    await pickIn(user, () => kind, "Limited member");
    expect(await screen.findByRole("alert")).toHaveTextContent("the members are out of reach");
    expect(kind).not.toBeInTheDocument();
    for (const step of ["Previous members", "Next members"]) {
      expect(screen.queryByRole("button", { name: step })).not.toBeInTheDocument();
    }

    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    broken = 503;
    await act(() => queryClient.refetchQueries({ queryKey: ["members"] }));
    const retry = await screen.findByRole("button", { name: "Retry" });
    broken = undefined;
    await user.click(retry);
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(screen.getByRole("combobox", { name })).toHaveTextContent(/^Limited member$/);
    const previous = screen.getByRole("button", { name: "Previous members" });
    const next = screen.getByRole("button", { name: "Next members" });
    expect(previous).toHaveAttribute("aria-disabled", "true");
    expect(previous).toHaveAccessibleDescription("This is the first page.");
    expect(next).not.toHaveAttribute("aria-disabled");
    expect(next).not.toHaveAccessibleDescription();
    for (const step of [previous, next]) expect(step).not.toHaveAttribute("aria-busy");
  } finally {
    cleanup();
    credentials.mockRestore();
    for (const spy of Object.values(unrelated)) spy.mockRestore();
  }
});

test("a Members pager kept while the server does not offer members yet says so on both its steps until Retry reads it", async () => {
  const user = userEvent.setup();
  const unrelated = stubUnrelatedQueries(true);
  const credentials = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const items = [{ email: "first@example.com", member_kind: "full" as const }];
  const listMembers = spyOn(api, "listMembers").mockResolvedValue({
    items,
    limit: 100,
    offset: 0,
    total: 101,
  });
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, retryDelay: 0 } },
  });
  try {
    renderPage(queryClient);
    const next = await screen.findByRole("button", { name: "Next members" });
    const previous = screen.getByRole("button", { name: "Previous members" });
    const notOffered = notOfferedYetError();
    listMembers.mockRejectedValue(notOffered);
    await act(() => queryClient.invalidateQueries({ queryKey: ["members"] }));
    expect(await screen.findByRole("alert")).toHaveTextContent(notOffered.message);
    for (const step of [previous, next]) {
      expect(step).toHaveAttribute("aria-disabled", "true");
      expect(step).not.toHaveAttribute("aria-busy");
      expect(step).toHaveAccessibleDescription(notOffered.message);
    }

    listMembers.mockResolvedValue({ items, limit: 100, offset: 0, total: 101 });
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(previous).toHaveAccessibleDescription("This is the first page.");
    expect(next).not.toHaveAttribute("aria-disabled");
  } finally {
    cleanup();
    listMembers.mockRestore();
    credentials.mockRestore();
    for (const spy of Object.values(unrelated)) spy.mockRestore();
  }
});

test("a Members pager is busy while a member's kind is saved, then keeps each step's own state when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const unrelated = stubUnrelatedQueries(true);
  const credentials = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const saved = Promise.withResolvers<void>();
  let starting = false;
  answerRequests(
    http.get("/api/v2/members", ({ request }) => {
      if (starting) return Response.json({ error: "Dispatch is starting" }, { status: 503 });
      const offset = Number(new URL(request.url).searchParams.get("offset"));
      const email = offset === 0 ? "first@example.com" : "last@example.com";
      return Response.json({
        items: [{ email, member_kind: "full" }],
        total: 101,
        offset,
        limit: 100,
      });
    }),
    http.put("/api/v2/members/:email", async () => {
      await saved.promise;
      starting = true;
      return Response.json({ email: "first@example.com", member_kind: "restricted" });
    })
  );
  try {
    renderPage(new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } }));
    const kind = await screen.findByRole("combobox", { name: "Member kind for first@example.com" });
    const previous = screen.getByRole("button", { name: "Previous members" });
    const next = screen.getByRole("button", { name: "Next members" });
    await pickIn(user, () => kind, "Limited member");
    for (const step of [previous, next]) {
      await waitFor(() => expect(step).toHaveAttribute("aria-busy", "true"));
      expect(step).toHaveAttribute("aria-disabled", "true");
    }
    saved.resolve();
    await screen.findByText("Could not refresh the members. Showing what was last loaded.");
    expect(kind).toHaveTextContent(/^Limited member$/);
    expect(previous).toHaveAccessibleDescription("This is the first page.");
    expect(next).not.toHaveAttribute("aria-disabled");
    expect(next).not.toHaveAccessibleDescription();
    for (const step of [previous, next]) expect(step).not.toHaveAttribute("aria-busy");

    starting = false;
    await user.click(next);
    await screen.findByText("last@example.com");
  } finally {
    saved.resolve();
    cleanup();
    credentials.mockRestore();
    for (const spy of Object.values(unrelated)) spy.mockRestore();
  }
});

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
  const getCredentialGrants = spyOn(api, "getCredentialGrants").mockResolvedValue([]);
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
    const getCredentialGrants = spyOn(api, "getCredentialGrants").mockResolvedValue([]);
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
  const getCredentialGrants = spyOn(api, "getCredentialGrants").mockResolvedValue([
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
  ]);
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
  const getCredentialGrants = spyOn(api, "getCredentialGrants").mockResolvedValue([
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
  ]);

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
  const getCredentialGrants = spyOn(api, "getCredentialGrants").mockResolvedValue([
    grant("grant-1", "implementer-g1"),
    grant("grant-2", "reviewer-g1"),
    grant("grant-3", null),
  ]);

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
  const getCredentialGrants = spyOn(api, "getCredentialGrants").mockResolvedValue([
    grant("grant-1", null),
    grant("grant-2", "2026-09-30T01:00:00Z"),
  ]);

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
