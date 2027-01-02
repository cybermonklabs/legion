import { beforeAll, expect, spyOn, test } from "bun:test";
import type { AuthenticatedUser, IssueReferenceSummary } from "@legion/contracts";
import type { PageOfPersonNode, PersonNode } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressWithoutConnection } from "../../__tests__/held-press";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { PERSON_PATH } from "../../lib/app-route-paths";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { PersonPage } from "./PersonPage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const named: IssueReferenceSummary = {
  documents: [],
  key: "CORE-9",
  project: "CORE",
  status: "in_progress",
  title: "Warm the cache",
};

const node: PersonNode = {
  created_at: "2026-11-20T09:00:00Z",
  href: "/issues/CORE-1/comments/comment-1",
  id: "comment-1",
  kind: "comment",
  relations: ["authored_by"],
  title: "Ask **dispatch://CORE-9** first.",
};

test("a node's line is drawn through the renderer, its marks drawn and a reference read as its target", async () => {
  const listPersonNodes = spyOn(api, "listPersonNodes").mockResolvedValue({
    items: [node],
    limit: 50,
    offset: 0,
    total: 1,
  });
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(named);
  const view = render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter initialEntries={["/people/alice"]}>
        <ReferenceNamesProvider>
          <Routes>
            <Route element={<PersonPage />} path="/people/:login" />
          </Routes>
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const list = await view.findByRole("list", { name: "Person nodes" });
    const [row] = within(list).getAllByRole("listitem");
    if (row === undefined) throw new Error("the page drew no row for the node");
    const reference = await within(row).findByRole("link", {
      name: "CORE-9, In progress, Warm the cache",
    });
    expect(reference).toHaveAttribute("href", "/issues/CORE-9");
    expect(row.textContent?.replace(/\s+/g, " ")).toContain("Ask CORE-9 first.");
    expect(row.textContent).not.toContain("Warm the cache");
    expect(row.textContent).not.toContain("**");
    expect(row.textContent).not.toContain("dispatch://");
    const mark = reference.querySelector("svg[data-status-glyph]");
    expect(mark).toHaveAttribute("aria-label", "In progress");
    expect(mark?.parentElement).toHaveClass("whitespace-nowrap");
    expect(reference.textContent?.trim()).toBe("CORE-9");
    expect(row.querySelector("strong")?.textContent?.trim()).toBe("CORE-9");
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
    listPersonNodes.mockRestore();
  }
});

test("a role the line's issue records reads as that role, read by the issue its comment is on", async () => {
  const listPersonNodes = spyOn(api, "listPersonNodes").mockResolvedValue({
    items: [{ ...node, title: "Ask dispatch://role/legion-p-core-1-reviewer first." }],
    limit: 50,
    offset: 0,
    total: 1,
  });
  const collaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue({
    agents: [
      {
        kind: "session",
        last_at: null,
        legion: {
          replaced_at: null,
          replaced_by: null,
          role: "reviewer",
          role_token: "legion-p-core-1-reviewer",
          started_at: "2026-10-26T02:00:00Z",
        },
        reasons: [],
        session_id: "a-reviewer",
        title: "A reviewer",
      },
    ],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["agents"], []);
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/people/alice"]}>
        <ReferenceNamesProvider>
          <Routes>
            <Route element={<PersonPage />} path="/people/:login" />
          </Routes>
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const list = await view.findByRole("list", { name: "Person nodes" });
    const [row] = within(list).getAllByRole("listitem");
    if (row === undefined) throw new Error("the page drew no row for the node");
    await waitFor(() => expect(row.textContent).toContain("Ask legion-p-core-1-reviewer first."));
    expect(collaborators.mock.calls.map((call) => call[0])).toContain("CORE-1");
  } finally {
    view.unmount();
    collaborators.mockRestore();
    listPersonNodes.mockRestore();
  }
});

function commentNode(id: string, overrides: Partial<PersonNode> = {}): PersonNode {
  return {
    created_at: "2026-11-20T00:00:00Z",
    href: `/issues/CORE-1/comments/${id}`,
    id,
    kind: "comment",
    relations: ["authored_by"],
    title: "Agreed.",
    ...overrides,
  };
}

function renderPage(items: PersonNode[]) {
  const answer: PageOfPersonNode = { items, limit: 50, offset: 0, total: items.length };
  const listPersonNodes = spyOn(api, "listPersonNodes").mockResolvedValue(answer);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/people/alice"]}>
      <QueryClientProvider client={queryClient}>
        <Routes>
          <Route element={<PersonPage />} path={PERSON_PATH} />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const row = (id: string) =>
    view.container
      .querySelector(`ul[aria-label="Person nodes"] a[href="/issues/CORE-1/comments/${id}"]`)
      ?.closest("li");
  return {
    restore: () => {
      view.unmount();
      listPersonNodes.mockRestore();
    },
    row,
  };
}

test("a row whose comment its author edited says so after its kind, and one nobody edited does not", async () => {
  await warmMarkdownRenderer();
  const page = renderPage([
    commentNode("comment-edited", {
      edited_at: "2026-11-20T00:30:00Z",
      title: "Ship it on Thursday.",
    }),
    commentNode("comment-standing", { title: "Ship it on Friday." }),
  ]);

  try {
    await waitFor(() => {
      expect(page.row("comment-edited")?.textContent).toContain("comment · edited");
      expect(page.row("comment-edited")?.textContent).toContain("Ship it on Thursday.");
      expect(page.row("comment-standing")?.textContent).toContain("Ship it on Friday.");
    });
    expect(page.row("comment-standing")?.textContent).not.toContain("edited");
  } finally {
    page.restore();
  }
});

test("a node's line is drawn from the tree the person nodes read sends of it", async () => {
  const page = renderPage([
    commentNode("comment-treed", {
      title: "Ship it on Thursday.",
      title_tree: displayTree("Ship it on Friday."),
    }),
  ]);

  try {
    await waitFor(() => {
      expect(page.row("comment-treed")?.textContent).toContain("Ship it on Friday.");
    });
    expect(page.row("comment-treed")?.textContent).not.toContain("Thursday");
  } finally {
    page.restore();
  }
});

test("a row whose comment its author deleted keeps its place as the deleted line, with none of its old words", async () => {
  await warmMarkdownRenderer();
  const page = renderPage([
    commentNode("comment-deleted", {
      deleted_at: "2026-11-20T01:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
      edited_at: "2026-11-20T00:30:00Z",
      title: "Hold the deploy until Monday.",
    }),
  ]);

  try {
    await waitFor(() => {
      const row = page.row("comment-deleted");
      expect(row?.textContent).toContain("Deleted by alice");
      expect(row?.textContent).not.toContain("Hold the deploy until Monday.");
    });
    const row = page.row("comment-deleted");
    expect(row?.querySelector("[data-post-deleted]")?.textContent ?? "").toContain(
      "Deleted by alice"
    );
    expect(row?.textContent).not.toContain("edited");
    expect(row?.textContent).toContain("Open");
  } finally {
    page.restore();
  }
});

for (const whole of [true, false]) {
  test(`a ${whole ? "whole" : "piece"} node's line reads its references by the extent the person nodes read names`, async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
      documents: [],
      key: "CORE-1",
      project: "CORE",
      status: "in_progress",
      title: "Cut the release",
    });
    const title = "\ufeffCORE-1 ships Friday.";
    const id = whole ? "comment-whole" : "comment-piece";
    const page = renderPage([
      commentNode(id, {
        title,
        ...(whole
          ? { title_tree: displayTree("CORE-1 ships Friday.") }
          : { title_piece: true, title_tree: displayTree(`\n${title}`) }),
      }),
    ]);
    try {
      if (whole) {
        await waitFor(() => {
          const drawn = page.row(id);
          if (!(drawn instanceof HTMLElement)) throw new Error("the page drew no row for the node");
          expect(
            within(drawn).getByRole("link", { name: "CORE-1, In progress, Cut the release" })
          ).toHaveAttribute("href", "/issues/CORE-1");
        });
        expect(getIssueSummary).toHaveBeenCalledWith("CORE-1");
      } else {
        await waitFor(() => expect(page.row(id)?.textContent).toContain("ships Friday."));
        expect(getIssueSummary).not.toHaveBeenCalled();
        expect(page.row(id)?.querySelector("[data-dispatch-ref]")).toBeNull();
      }
    } finally {
      page.restore();
      getIssueSummary.mockRestore();
    }
  });
}

test("the page stays, under its line, when a later read gets no answer, and goes when Dispatch refuses it", async () => {
  const listPersonNodes = spyOn(api, "listPersonNodes").mockResolvedValue({
    limit: 50,
    offset: 0,
    items: [{ ...node, title: "Ask first." }],
    total: 1,
  });
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/people/alice"]}>
        <ReferenceNamesProvider>
          <Routes>
            <Route element={<PersonPage />} path="/people/:login" />
          </Routes>
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const readAgain = () => act(() => client.refetchQueries({ queryKey: ["people", "alice"] }));
  try {
    await view.findByRole("list", { name: "Person nodes" });

    listPersonNodes.mockRejectedValue(noAnswer());
    await readAgain();
    await view.findByText("Could not refresh this page. Showing what was last loaded.");
    const list = view.getByRole("list", { name: "Person nodes" });
    expect(within(list).getAllByRole("listitem")).toHaveLength(1);

    listPersonNodes.mockRejectedValue(refusal());
    await readAgain();
    await view.findByText(/^Could not load this page:/);
    expect(view.queryByRole("list", { name: "Person nodes" })).toBeNull();
  } finally {
    view.unmount();
    client.clear();
    listPersonNodes.mockRestore();
  }
});

test("Show more that Dispatch refuses keeps the page and the focus on it, under an error, and the page goes once the whole list is refused", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const more = Promise.withResolvers<never>();
  const listPersonNodes = spyOn(api, "listPersonNodes").mockImplementation((_login, page) =>
    (page?.offset ?? 0) === 0
      ? Promise.resolve({
          limit: 1,
          offset: 0,
          items: [{ ...node, title: "Ask first." }],
          total: 2,
        })
      : more.promise
  );
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/people/alice"]}>
        <main tabIndex={-1}>
          <Routes>
            <Route element={<PersonPage />} path={PERSON_PATH} />
          </Routes>
        </main>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const pressed = await view.findByRole("button", { name: "Show more" });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await act(async () => more.reject(refusal()));
    await view.findByText("Could not refresh this page. Showing what was last loaded.");
    expect(pressed).toHaveFocus();
    expect(pressed).toHaveAccessibleName("Show more");
    expect(view.getByText("Ask first.")).toBeVisible();
    expect(view.queryByText(/^Could not load this page:/)).toBeNull();

    listPersonNodes.mockRejectedValue(refusal());
    await act(() => client.refetchQueries({ queryKey: ["people", "alice"] }));
    await view.findByText(/^Could not load this page:/);
    expect(view.queryByText("Ask first.")).toBeNull();
  } finally {
    stopFocusFixup();
    view.unmount();
    client.clear();
    listPersonNodes.mockRestore();
  }
});

test("Retry after a failed Show more reads the page that failed, and a page that never loaded says why", async () => {
  const asked: number[] = [];
  const listPersonNodes = spyOn(api, "listPersonNodes").mockImplementation(async (_login, page) => {
    const offset = page?.offset ?? 0;
    asked.push(offset);
    if (asked.length === 1) throw new TypeError("Failed to fetch");
    if (asked.length === 3) throw noAnswer();
    const row = {
      ...node,
      href: `/issues/CORE-1/comments/c${offset}`,
      id: `c${offset}`,
      title: "Ask.",
    };
    return { items: [row], limit: 1, offset, total: 2 };
  });
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/people/alice"]}>
        <Routes>
          <Route element={<PersonPage />} path={PERSON_PATH} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const user = userEvent.setup();
  try {
    await view.findByText("Could not load this page: network error");
    await act(() => client.refetchQueries({ queryKey: ["people", "alice"] }));
    await user.click(await view.findByRole("button", { name: "Show more" }));
    await user.click(await view.findByRole("button", { name: "Retry" }));
    await waitFor(() => expect(view.getAllByRole("listitem")).toHaveLength(2));
    expect(asked).toEqual([0, 0, 1, 1]);
  } finally {
    view.unmount();
    client.clear();
    listPersonNodes.mockRestore();
  }
});

test("Show more is busy and takes no second press while the next page is out, and leaves its focus on the page once the last one is in", async () => {
  const user = userEvent.setup();
  const next = Promise.withResolvers<PageOfPersonNode>();
  const first: PageOfPersonNode = { items: [node], limit: 1, offset: 0, total: 2 };
  const listPersonNodes = spyOn(api, "listPersonNodes").mockImplementation(async (_login, page) =>
    page?.offset === 0 ? first : next.promise
  );
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(named);
  const view = render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter initialEntries={["/people/alice"]}>
        <main>
          <ReferenceNamesProvider>
            <Routes>
              <Route element={<PersonPage />} path="/people/:login" />
            </Routes>
          </ReferenceNamesProvider>
        </main>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const more = await view.findByRole("button", { name: "Show more" });
    expect(more).not.toHaveAttribute("aria-busy");
    await user.click(more);
    expect(more).toHaveTextContent("Loading…");
    expect(more).toHaveAttribute("aria-busy", "true");
    expect(more).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(listPersonNodes).toHaveBeenCalledTimes(2);

    next.resolve({ ...first, items: [{ ...node, id: "comment-2" }], offset: 1 });
    await waitFor(() => expect(more).not.toBeInTheDocument());
    await waitFor(() =>
      expect(view.getByRole("list", { name: "Person nodes" })).toContainElement(
        document.activeElement as HTMLElement
      )
    );
  } finally {
    next.resolve(first);
    view.unmount();
    listPersonNodes.mockRestore();
    getIssueSummary.mockRestore();
  }
});

test("Show more pressed without a connection leaves its focus on the page once the last page is in", async () => {
  const listPersonNodes = spyOn(api, "listPersonNodes").mockImplementation(
    async (_login, page) => ({
      items: [page?.offset === 0 ? node : { ...node, id: "comment-2" }],
      limit: 1,
      offset: page?.offset ?? 0,
      total: 2,
    })
  );
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(named);
  const view = render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter initialEntries={["/people/alice"]}>
        <main>
          <ReferenceNamesProvider>
            <Routes>
              <Route element={<PersonPage />} path="/people/:login" />
            </Routes>
          </ReferenceNamesProvider>
        </main>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const more = await view.findByRole("button", { name: "Show more" });
    await pressWithoutConnection(userEvent.setup(), more, "Show more");
    await waitFor(() => expect(more).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(view.getByRole("list", { name: "Person nodes" })).toContainElement(
      document.activeElement as HTMLElement
    );
  } finally {
    view.unmount();
    listPersonNodes.mockRestore();
    getIssueSummary.mockRestore();
  }
});

const reader: AuthenticatedUser = { event_head: "0", kind: "user", login: "alice" };
const EMPTY_PAGE = "Nothing this person wrote and nothing delivered to them is recorded yet.";

function openPerson(login: string, nodes: readonly PersonNode[]) {
  const asked: string[] = [];
  answerRequests(
    http.get("/api/v2/nodes", ({ request }) => {
      const { search, searchParams } = new URL(request.url);
      asked.push(search);
      const limit = Number(searchParams.get("limit"));
      const offset = Number(searchParams.get("offset"));
      const items = nodes.slice(offset, offset + limit);
      return Response.json({ items, limit, offset, total: nodes.length });
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], reader);
  const view = render(
    <MemoryRouter initialEntries={[`/people/${encodeURIComponent(login)}`]}>
      <QueryClientProvider client={client}>
        <Routes>
          <Route element={<PersonPage />} path={PERSON_PATH} />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { asked, view };
}

test("a person's nodes are read fifty at a time and drawn in the order the pages list them", async () => {
  const user = userEvent.setup();
  const nodes = Array.from({ length: 51 }, (_, index) => commentNode(`comment-${index}`));
  const { asked, view } = openPerson("bob", nodes);
  const drawn = () =>
    view.getAllByRole("link", { name: "Open" }).map((link) => link.getAttribute("href"));
  try {
    await user.click(await view.findByRole("button", { name: "Show more" }));
    await waitFor(() => expect(drawn()).toEqual(nodes.map(({ href }) => href)));
    expect(view.queryByRole("button", { name: "Show more" })).toBeNull();
    expect(asked).toEqual(["?person=bob&limit=50&offset=0", "?person=bob&limit=50&offset=50"]);
  } finally {
    view.unmount();
  }
});

test.each([
  ["alice", "alice"],
  [" Alice ", "alice"],
  ["nobody", "nobody"],
])(
  "an empty page opened as '%s' is headed by the login and says that nothing is recorded yet",
  async (login, heading) => {
    const { view } = openPerson(login, []);
    try {
      expect(await view.findByRole("heading", { name: heading })).toBeInTheDocument();
      expect(view.getByText(EMPTY_PAGE)).toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }
);
