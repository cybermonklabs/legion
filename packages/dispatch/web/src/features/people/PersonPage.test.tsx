import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import type {
  AuthenticatedUser,
  IssueReferenceSummary,
  PageOfPersonNode,
  PersonNode,
} from "../../api/types";
import { PERSON_PATH } from "../../app-route-paths";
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

const alice: AuthenticatedUser = { event_head: "0", kind: "user", login: "alice" };
const EMPTY_PAGE = "Nothing this person wrote and nothing delivered to them is recorded yet.";
const NOT_FOUND = "Could not load this page: not found";

function openPerson(login: string, nodes: readonly PersonNode[], reader?: AuthenticatedUser) {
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
  if (reader !== undefined) client.setQueryData(["whoami"], reader);
  const view = render(
    <MemoryRouter initialEntries={[`/people/${encodeURIComponent(login)}`]}>
      <QueryClientProvider client={client}>
        <Routes>
          <Route element={<PersonPage />} path={PERSON_PATH} />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { asked, client, view };
}

test("a person's nodes are read fifty at a time and drawn in the order the pages list them", async () => {
  const user = userEvent.setup();
  const nodes = Array.from({ length: 51 }, (_, index) => commentNode(`comment-${index}`));
  const { asked, view } = openPerson("bob", nodes, alice);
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

test("the page of a login the list holds nothing of says it was not found", async () => {
  const { view } = openPerson("nobody", [], alice);
  try {
    expect(await view.findByText(NOT_FOUND)).toBeInTheDocument();
    expect(view.queryByRole("heading")).toBeNull();
  } finally {
    view.unmount();
  }
});

test.each(["alice", " Alice "])(
  "a reader's own empty page, opened as '%s', is headed by her login and says that nothing is recorded yet",
  async (login) => {
    const { view } = openPerson(login, [], alice);
    try {
      expect(await view.findByRole("heading", { name: "alice" })).toBeInTheDocument();
      expect(view.getByText(EMPTY_PAGE)).toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }
);

type ReaderRead = ReturnType<typeof Promise.withResolvers<AuthenticatedUser>>;

test.each<[string, (read: ReaderRead) => void, string]>([
  ["names this person", (read) => read.resolve(alice), EMPTY_PAGE],
  ["names somebody else", (read) => read.resolve({ ...alice, login: "bob" }), NOT_FOUND],
  ["fails", (read) => read.reject(new Error("boom")), EMPTY_PAGE],
])(
  "an empty page says it is loading while the read of the reader is out, which then %s",
  async (_end, finish, shown) => {
    const read = Promise.withResolvers<AuthenticatedUser>();
    const whoAmI = spyOn(api, "whoAmI").mockReturnValue(read.promise);
    const { client, view } = openPerson("alice", []);
    try {
      await waitFor(() =>
        expect(client.getQueryState(["people", "alice", "nodes"])?.status).toBe("success")
      );
      await afterFrameAndTasks();
      expect(view.queryByText(NOT_FOUND)).toBeNull();
      expect(view.getByRole("status", { name: "Loading this person's nodes" })).toBeInTheDocument();

      finish(read);
      expect(await view.findByText(shown)).toBeInTheDocument();
    } finally {
      view.unmount();
      whoAmI.mockRestore();
    }
  }
);
