import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { received, serve } from "../../__tests__/fake-server";
import { emptyPage } from "../../__tests__/network";
import { api } from "../../api/client";
import type { PageOfPersonNode, PersonNode } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PERSON_PATH } from "../refs/page-routes";
import { issueSummary } from "../refs/reference-fixture";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { PersonPage } from "./PersonPage";

// The line draws through the shared renderer, whose Markdown engine loads lazily, and the rows
// run in random order, so the file loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The issue the node's line names, as its summary read answers it. */
const named = issueSummary({ key: "CORE-9", status: "in_progress", title: "Warm the cache" });

/** One comment alice wrote, as the person nodes read sends it: the first line of its text, which
 *  holds a mark and a reference, and no tree of that line. */
const node: PersonNode = {
  created_at: "2026-11-20T09:00:00Z",
  href: "/issues/CORE-1/comments/comment-1",
  id: "comment-1",
  kind: "comment",
  relations: ["authored_by"],
  title: "Ask **dispatch://CORE-9** first.",
};

// The reading list's `person-node-title`: the line is drawn by the renderer, never as the
// characters its author typed. Its mark is drawn as a mark, so no `**` shows, and its reference
// reads as its target, a link to that issue: the issue's status mark and its key on one line, its
// title in the link's accessible name alone.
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

// The line is read with its own issue as the text's source: a role reference reads as the role
// the issue its comment is on records, read by that issue.
test("a role the line's issue records reads as that role, read by the issue its comment is on", async () => {
  const listPersonNodes = spyOn(api, "listPersonNodes").mockResolvedValue({
    items: [{ ...node, title: "Ask dispatch://role/legion-p-core-1-reviewer first." }],
    limit: 50,
    offset: 0,
    total: 1,
  });
  const collaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue({
    issue_key: "CORE-1",
    items: [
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
    legion_registry: "ok",
    limit: 50,
    offset: 0,
    total: 1,
  });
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

/** One comment of the person's, by its id, with `overrides` over a standing comment's fields. */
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

function renderPage(rows: PersonNode[]) {
  const answer: PageOfPersonNode = { items: rows, limit: 50, offset: 0, total: rows.length };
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
  /** The row of the node `id`, by the path its Open link goes to. */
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

test("a row whose comment its author deleted keeps its place as the deleted line, with none of its old words", async () => {
  // With the engine loaded a title paints in the same pass as the deleted line, so a title the
  // row drew would be on the page when the check below first passes.
  await warmMarkdownRenderer();
  const page = renderPage([
    commentNode("comment-deleted", {
      deleted_at: "2026-11-20T01:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
      // An edit before the delete: the deleted line says what became of the text, and no edited
      // mark stands beside it.
      edited_at: "2026-11-20T00:30:00Z",
      // The title stays beside the marks, so only the row's own reading of the marks keeps it
      // off the page.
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
    // The words are the deleted line's own (`DeletedBody`), in the title's place.
    expect(row?.querySelector("[data-post-deleted]")?.textContent ?? "").toContain(
      "Deleted by alice"
    );
    expect(row?.textContent).not.toContain("edited");
    expect(row?.textContent).toContain("Open");
  } finally {
    page.restore();
  }
});

/** Renders the page at the address `/people/<address>`, over the real client: the network layer
 *  answers what the test set up, so the request the page makes is the one asserted. */
function renderAt(address: string) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter initialEntries={[`/people/${address}`]}>
      <QueryClientProvider client={queryClient}>
        <Routes>
          <Route element={<PersonPage />} path={PERSON_PATH} />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// `GET /api/v2/nodes` names no person in its page, so the page heads itself with the login of its
// address, folded as the server folds a login (`fold.Login`: trim, then lower-case A to Z alone),
// and the read names the address's login as written, which the server folds the same way.
test("the page reads GET /api/v2/nodes for its person and heads the page with the login folded as the server folds it", async () => {
  await warmMarkdownRenderer();
  serve("get", "/api/v2/nodes", {
    items: [commentNode("comment-1")],
    limit: 50,
    offset: 0,
    total: 1,
  });
  const view = renderAt(encodeURIComponent(" Alice "));
  try {
    const heading = await view.findByRole("heading", { level: 1 });
    expect(heading.textContent).toBe("alice");
    // The person's node the read answered is drawn, so the read has come.
    await waitFor(() =>
      expect(view.getByRole("list", { name: "Person nodes" })).toHaveTextContent("Agreed.")
    );
    const asked = received({ method: "get", route: "/api/v2/nodes" });
    expect(asked.map(({ query }) => query.person)).toEqual([" Alice "]);
    expect(asked.map(({ query }) => query.limit)).toEqual(["50"]);
  } finally {
    view.unmount();
  }
});

// A person whom the reader may not open answers an empty page on `/api/v2`, where `/api/v1`
// answered `404`: the page draws its empty state, not "Could not load this page".
test("a person the reader may not open draws the empty state", async () => {
  serve("get", "/api/v2/nodes", emptyPage);
  const view = renderAt("bob");
  try {
    expect(await view.findByRole("region", { name: "Person empty state" })).toBeTruthy();
    expect(view.queryByText(/Could not load this page/u)).toBeNull();
    expect(view.getByRole("heading", { level: 1 }).textContent).toBe("bob");
  } finally {
    view.unmount();
  }
});
