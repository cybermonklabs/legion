import { afterEach, beforeEach, expect, test } from "bun:test";
import type { DispatchEvent, IssueSummary } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  cleanup,
  // biome-ignore lint/style/noRestrictedImports: user-event cannot send the mouse moves that activate dnd-kit.
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { HttpResponse, http } from "msw";
import { StrictMode } from "react";
import { MemoryRouter } from "react-router-dom";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { issueSummary } from "../../__tests__/issue-picks";
import { layRowsOut } from "../../__tests__/laid-out-rows";
import { answerRequests } from "../../__tests__/network";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { eventRefreshTargets } from "../../api/event-refresh";
import { userStateQuery, whoAmIQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import { KeymapProvider } from "../../components/KeymapProvider";
import { appKeymap } from "../../hooks/keymap";
import { IssuesAcrossPage } from "./IssuesAcrossPage";
import { issuesAcrossListKey } from "./issues-across-model";

const clientHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
const offsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");

beforeEach(() => {
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid === "issues-across-scroll" ? 600 : clientHeight?.get?.call(this);
    },
  });
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get() {
      return this.hasAttribute("data-issue-row") ? 64 : offsetHeight?.get?.call(this);
    },
  });
});

afterEach(() => {
  cleanup();
  if (clientHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
  else Object.defineProperty(HTMLElement.prototype, "clientHeight", clientHeight);
  if (offsetHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
  else Object.defineProperty(HTMLElement.prototype, "offsetHeight", offsetHeight);
});

function issue(key: string): IssueSummary {
  return { ...issueSummary, key, title: `Work ${key}`, rank: key, status: "todo", labels: [] };
}

function renderPage(
  items: IssueSummary[],
  readPage: (offset: number) => Response | Promise<Response> = (offset) => pageOf(items, offset),
  strict = false
) {
  const reads: string[] = [];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      const params = new URL(request.url);
      reads.push(params.search);
      return readPage(Number(params.searchParams.get("page_token") ?? 0));
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Infinity });
  client.setQueryDefaults(userStateQuery().queryKey, { staleTime: Infinity });
  client.setQueryData(userStateQuery().queryKey, {});
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const page = (
    <MemoryRouter initialEntries={["/issues"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <IssuesAcrossPage />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  render(strict ? <StrictMode>{page}</StrictMode> : page);
  return { client, reads };
}

const shownKeys = () =>
  Array.from(document.querySelectorAll("[data-issue-row]"), (row) =>
    row.getAttribute("data-issue-row")
  );

function pageOf(items: IssueSummary[], offset: number, size = 100): Response {
  return Response.json({
    items: items.slice(offset, offset + size),
    limit: 100,
    next: offset + size < items.length ? `/api/v2/issues?page_token=${offset + size}` : null,
    offset,
    total: items.length,
  });
}

function refreshRank(client: QueryClient, type: "issue.updated" | "project.access_changed") {
  const event = {
    id: 1,
    type,
    issue_key: "AA-1",
    project: "AA",
    payload: { changed: ["rank"], project: "AA" },
  } as DispatchEvent;
  refreshQueries(client, eventRefreshTargets(event, "alice"));
}

function focusIssue(key: string): void {
  act(() => screen.getByRole("row", { name: `${key} Work ${key}` }).focus());
}

test("/issues reads the first page of open issues of every project in board order", async () => {
  const { reads } = renderPage([issue("BB-1"), issue("AA-2")]);
  expect(await screen.findByRole("table", { name: "Issues across projects" })).toBeTruthy();
  expect(screen.getByText(/^2 open issues in board order/)).toBeTruthy();
  expect(reads).toEqual(["?limit=100&open=true&sort=rank&continuation=true"]);
  expect(shownKeys()).toEqual(["BB-1", "AA-2"]);
});

test("the page explains focused keyboard moves and phone dragging under Issues shortcuts", async () => {
  renderPage([issue("AA-1")]);
  const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  act(() => row.focus());
  const description = screen.getByText(/^1 open issue in board order/);
  expect(description).toHaveTextContent("On a phone, press and hold");
  expect(description).toHaveTextContent("With a row focused, press Shift+J");
  expect(appKeymap.describe().filter(({ id }) => id.startsWith("issues-move-"))).toMatchObject([
    { scope: "issues" },
    { scope: "issues" },
  ]);
});

test.each([
  ["J", "K", 0, { after: "BB-1" }],
  ["K", "J", 2, { before: "CC-1" }],
] as const)(
  "Shift+%s sends the one neighbour the issue lands next to, and a refusal reads the list again",
  async (direction, pastEdge, from, rank) => {
    const user = userEvent.setup();
    const items = [issue("BB-1"), issue("CC-1")];
    items.splice(from, 0, issue("AA-1"));
    const original = items.map(({ key }) => key);
    const answer = Promise.withResolvers<void>();
    const writes: unknown[] = [];
    answerRequests(
      http.patch("/api/v1/issues/AA-1", async ({ request }) => {
        writes.push(await request.json());
        await answer.promise;
        return Response.json(
          { code: "RANK_INPUT", error: "rank neighbour does not exist" },
          { status: 400 }
        );
      })
    );
    const { reads } = renderPage(items);
    await screen.findByRole("table", { name: "Issues across projects" });
    const row = () => screen.getByRole("row", { name: "AA-1 Work AA-1" });
    act(() => row().focus());
    try {
      await user.keyboard(`{Shift>}${pastEdge}{/Shift}`);
      expect(shownKeys()).toEqual(original);
      expect(writes).toEqual([]);
      await user.keyboard(`{Shift>}${direction}{/Shift}`);
      await waitFor(() => expect(writes).toEqual([{ rank }]), { timeout: 1500 });
      expect(shownKeys()).toEqual(["BB-1", "AA-1", "CC-1"]);
      expect(row()).toHaveFocus();
      await act(async () => answer.resolve());
      expect(await screen.findByText("rank neighbour does not exist")).toHaveAttribute(
        "role",
        "alert"
      );
      await waitFor(() => expect(shownKeys()).toEqual(original));
      expect(reads).toHaveLength(2);
    } finally {
      await act(async () => answer.resolve());
    }
  }
);

test("a drop on the last row moves the issue after it, and the list is read again once the move lands", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      items.push(...items.splice(0, 1));
      return Response.json({});
    })
  );
  const restoreLayout = layRowsOut("[data-issue-row]", 0);
  const { reads } = renderPage(items);
  try {
    const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
    await act(async () => {
      fireEvent.mouseDown(row, { button: 0, clientX: 10, clientY: 50 });
    });
    await act(async () => {
      fireEvent.mouseMove(document, { clientX: 10, clientY: 60 });
    });
    await act(async () => {
      fireEvent.mouseMove(document, { clientX: 10, clientY: 250 });
    });
    await act(async () => {
      fireEvent.mouseUp(document, { clientX: 10, clientY: 250 });
    });
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "CC-1" } }]), {
      timeout: 1500,
    });
  } finally {
    restoreLayout();
  }
  await waitFor(() => expect(reads).toHaveLength(2));
  expect(shownKeys()).toEqual(["BB-1", "CC-1", "AA-1"]);
});

test("a drop below every row writes nothing", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      return Response.json({});
    })
  );
  const restoreLayout = layRowsOut("[data-issue-row]", 0);
  const { client, reads } = renderPage(items);
  try {
    const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
    await act(async () => {
      fireEvent.mouseDown(row, { button: 0, clientX: 10, clientY: 50 });
    });
    await act(async () => {
      fireEvent.mouseMove(document, { clientX: 10, clientY: 60 });
    });
    await act(async () => {
      fireEvent.mouseMove(document, { clientX: 10, clientY: 350 });
    });
    await act(async () => {
      fireEvent.mouseUp(document, { clientX: 10, clientY: 350 });
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
  } finally {
    restoreLayout();
  }
  expect(writes).toEqual([]);
  expect(reads).toHaveLength(1);
  expect(shownKeys()).toEqual(["AA-1", "BB-1", "CC-1"]);
});

test("two Shift+J presses while a write is pending send two successive drawn neighbours", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const writes: unknown[] = [];
  const first = Promise.withResolvers<void>();
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      await first.promise;
      return Response.json({});
    })
  );
  renderPage(items);
  await screen.findByRole("table", { name: "Issues across projects" });
  focusIssue("AA-1");
  try {
    const user = userEvent.setup();
    await user.keyboard("{Shift>}J{/Shift}");
    await waitFor(() => expect(shownKeys()).toEqual(["BB-1", "AA-1", "CC-1"]));
    await user.keyboard("{Shift>}J{/Shift}");
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1" } }]));
    expect(shownKeys()).toEqual(["BB-1", "CC-1", "AA-1"]);
    await act(async () => first.resolve());
    await waitFor(() =>
      expect(writes).toEqual([{ rank: { after: "BB-1" } }, { rank: { after: "CC-1" } }])
    );
  } finally {
    await act(async () => first.resolve());
  }
});

test("a rank event during a move preserves the pending order and reads after settlement", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const answer = Promise.withResolvers<void>();
  const started = Promise.withResolvers<void>();
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async () => {
      started.resolve();
      await answer.promise;
      items.push(...items.splice(0, 1));
      return Response.json({});
    })
  );
  const { client, reads } = renderPage(items);
  await screen.findByRole("table", { name: "Issues across projects" });
  focusIssue("AA-1");
  try {
    await userEvent.setup().keyboard("{Shift>}J{/Shift}");
    await started.promise;
    act(() => refreshRank(client, "issue.updated"));
    await waitFor(() => expect(client.isFetching()).toBe(1));
    expect(reads).toHaveLength(1);
    expect(shownKeys()).toEqual(["BB-1", "AA-1", "CC-1"]);
    await act(async () => answer.resolve());
    await waitFor(() => expect(shownKeys()).toEqual(["BB-1", "CC-1", "AA-1"]));
  } finally {
    await act(async () => answer.resolve());
  }
});

test("Shift+J on the last loaded row fetches its neighbour and keeps the moved row focused", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const secondPage = Promise.withResolvers<void>();
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/BB-1", async ({ request }) => {
      writes.push(await request.json());
      items.push(...items.splice(1, 1));
      return Response.json({});
    })
  );
  renderPage(items, async (offset) => {
    if (offset === 2) await secondPage.promise;
    return pageOf(items, offset, 2);
  });
  await screen.findByRole("row", { name: "BB-1 Work BB-1" });
  focusIssue("BB-1");
  try {
    await userEvent.setup().keyboard("{Shift>}J{/Shift}");
    await act(async () => secondPage.resolve());
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "CC-1" } }]));
    expect(screen.getByRole("row", { name: "BB-1 Work BB-1" })).toHaveFocus();
  } finally {
    await act(async () => secondPage.resolve());
  }
});

test.each(["PAGE_TOKEN_EXPIRED", "PAGE_TOKEN_INVALID", "PAGE_TOKEN_FILTERS"])(
  "%s starts a new continued list from the first page",
  async (code) => {
    const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
    let refused = false;
    const { reads } = renderPage(items, (offset) => {
      if (offset > 0 && !refused) {
        refused = true;
        return Response.json({ code, error: "Read the list again" }, { status: 410 });
      }
      return pageOf(items, offset, 2);
    });
    await waitFor(() => expect(shownKeys()).toEqual(["AA-1", "BB-1", "CC-1"]));
    expect(reads.map((read) => new URLSearchParams(read).get("page_token"))).toEqual([
      null,
      "2",
      null,
      "2",
    ]);
  }
);

test("a refused refresh hides the list and its count while the reader has no access", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  let allowed = true;
  const { client } = renderPage(items, (offset) =>
    allowed ? pageOf(items, offset) : Response.json({ error: "Access denied" }, { status: 403 })
  );
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  allowed = false;
  await act(async () => {
    await client.refetchQueries({ exact: true, queryKey: issuesAcrossListKey("alice") });
  });
  expect(shownKeys()).toEqual([]);
  expect(screen.queryByText(/^2 open issues/)).toBeNull();
  expect(screen.getByRole("alert")).toHaveTextContent("Could not load open issues.");
  expect(client.getQueryData(issuesAcrossListKey("alice"))).toBeUndefined();
});

test("access loss discards visible rows and drops moves queued under the old access", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const reply = Promise.withResolvers<void>();
  const writes: unknown[] = [];
  let allowed = true;
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      await reply.promise;
      return Response.json({}, { status: 403 });
    })
  );
  const { client } = renderPage(items, (offset) => pageOf(allowed ? items : [], offset));
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  const user = userEvent.setup();
  try {
    await user.keyboard("{Shift>}JJ{/Shift}");
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1" } }]));
    allowed = false;
    act(() => refreshRank(client, "project.access_changed"));
    await waitFor(() => expect(shownKeys()).toEqual([]));
    expect(screen.queryByText(/3 open issues/)).toBeNull();
    await act(async () => reply.resolve());
    await waitFor(() => expect(client.isMutating()).toBe(0));
    expect(writes).toEqual([{ rank: { after: "BB-1" } }]);
    expect(shownKeys()).toEqual([]);
  } finally {
    await act(async () => reply.resolve());
  }
});

test("the mounted query stays in the cache when React repeats effect setup", async () => {
  const rows = [issue("AA-1"), issue("BB-1")];
  const { client } = renderPage(rows, (offset) => pageOf(rows, offset), true);
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  expect(client.getQueryData(issuesAcrossListKey("alice"))).toBeDefined();
});

test("a move inside the loaded page cancels an older next-page read and resumes paging in server order", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1"), issue("DD-1")];
  const oldPage = Promise.withResolvers<void>();
  const oldRead = Promise.withResolvers<void>();
  let triedLaterPage = false;
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      items.splice(1, 0, ...items.splice(0, 1));
      return Response.json({});
    })
  );
  const { reads } = renderPage(items, async (offset) => {
    if (offset > 0 && !triedLaterPage) {
      triedLaterPage = true;
      oldRead.resolve();
      await oldPage.promise;
      return pageOf([issue("AA-1"), issue("CC-1"), issue("BB-1"), issue("DD-1")], offset, 2);
    }
    return pageOf(items, offset, 2);
  });
  try {
    await act(async () => oldRead.promise);
    focusIssue("AA-1");
    await userEvent.setup().keyboard("{Shift>}J{/Shift}");
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1" } }]));
    await waitFor(() => expect(shownKeys()).toEqual(["BB-1", "AA-1", "CC-1", "DD-1"]));
    await act(async () => oldPage.resolve());
    expect(shownKeys()).toEqual(["BB-1", "AA-1", "CC-1", "DD-1"]);
    expect(reads.map((read) => new URLSearchParams(read).get("page_token"))).toEqual([
      null,
      "2",
      null,
      "2",
    ]);
  } finally {
    await act(async () => oldPage.resolve());
  }
});

test("changing login stops old queued moves and lets the new reader page before they settle", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const oldReply = Promise.withResolvers<void>();
  const writes: unknown[] = [];
  let signedInAsBob = false;
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      await oldReply.promise;
      return Response.json({});
    })
  );
  const newItems = [issue("DD-1"), issue("EE-1"), issue("FF-1")];
  const { client } = renderPage(items, (offset) =>
    signedInAsBob ? pageOf(newItems, offset, 2) : pageOf(items, offset)
  );
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  try {
    await userEvent.setup().keyboard("{Shift>}JJ{/Shift}");
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1" } }]));
    signedInAsBob = true;
    act(() =>
      client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "bob" })
    );
    await screen.findByRole("row", { name: "FF-1 Work FF-1" });
    expect(shownKeys()).toEqual(["DD-1", "EE-1", "FF-1"]);
    await act(async () => oldReply.resolve());
    await waitFor(() => expect(client.isMutating()).toBe(0));
    expect(writes).toEqual([{ rank: { after: "BB-1" } }]);
    expect(shownKeys()).toEqual(["DD-1", "EE-1", "FF-1"]);
  } finally {
    await act(async () => oldReply.resolve());
  }
});

test("automatic paging stops when the replacement page token is also refused", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const { reads } = renderPage(items, (offset) =>
    offset === 0
      ? pageOf(items, offset, 2)
      : Response.json({ code: "PAGE_TOKEN_EXPIRED", error: "Read again" }, { status: 410 })
  );
  await waitFor(() =>
    expect(reads.map((read) => new URLSearchParams(read).get("page_token"))).toEqual([
      null,
      "2",
      null,
      "2",
    ])
  );
  expect(await screen.findByRole("alert")).toHaveTextContent("Could not load open issues.");
  expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
  expect(shownKeys()).toEqual([]);
});

test.each([
  [403, "ISSUE_FORBIDDEN", "This issue cannot be ranked"],
  [404, "ISSUE_NOT_FOUND", "The issue does not exist"],
  [409, "RANK_CONTENDED", "Rank changed during the move"],
] as const)(
  "HTTP %s reports a refused move and stops later moves in the queue",
  async (status, code, reason) => {
    const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
    const reply = Promise.withResolvers<void>();
    let attempts = 0;
    answerRequests(
      http.patch("/api/v1/issues/AA-1", async () => {
        attempts += 1;
        await reply.promise;
        return Response.json({ code, error: reason }, { status });
      })
    );
    const { reads } = renderPage(items);
    await screen.findByRole("row", { name: "AA-1 Work AA-1" });
    focusIssue("AA-1");
    try {
      await userEvent.setup().keyboard("{Shift>}JJ{/Shift}");
      await waitFor(() => expect(attempts).toBe(1));
      await act(async () => reply.resolve());
      expect(await screen.findByRole("alert")).toHaveTextContent(reason);
      await waitFor(() => expect(shownKeys()).toEqual(["AA-1", "BB-1", "CC-1"]));
      expect(reads).toHaveLength(2);
      expect(attempts).toBe(1);
    } finally {
      await act(async () => reply.resolve());
    }
  }
);

test("a rank-input refusal restores the old order and shows the server's reason during the reread", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  const nextRead = Promise.withResolvers<void>();
  const reply = Promise.withResolvers<void>();
  let refused = false;
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async () => {
      await reply.promise;
      refused = true;
      return Response.json(
        { code: "RANK_INPUT", error: "rank neighbor does not exist" },
        { status: 400 }
      );
    })
  );
  renderPage(items, async (offset) => {
    if (!refused) return pageOf(items, offset);
    await nextRead.promise;
    return pageOf([issue("AA-1")], offset);
  });
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  try {
    await userEvent.setup().keyboard("{Shift>}J{/Shift}");
    await waitFor(() => expect(shownKeys()).toEqual(["BB-1", "AA-1"]));
    await act(async () => reply.resolve());
    expect(await screen.findByRole("alert")).toHaveTextContent("rank neighbor does not exist");
    expect(shownKeys()).toEqual(["AA-1", "BB-1"]);
    expect(screen.getByText(/^2 open issues/)).toBeTruthy();
    await act(async () => nextRead.resolve());
    await waitFor(() => expect(shownKeys()).toEqual(["AA-1"]));
  } finally {
    await act(async () => {
      reply.resolve();
      nextRead.resolve();
    });
  }
});

test("a stopped move after a network error reports doubt and reads the server's order", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const sent = Promise.withResolvers<void>();
  answerRequests(
    http.patch("/api/v1/issues/AA-1", () => {
      items.push(
        ...items.splice(
          items.findIndex(({ key }) => key === "AA-1"),
          1
        )
      );
      sent.resolve();
      return HttpResponse.error();
    })
  );
  const { client } = renderPage(items);
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  await onFakeClock(async () => {
    await act(async () => {
      fireEvent.keyDown(screen.getByRole("row", { name: "AA-1 Work AA-1" }), {
        key: "J",
        code: "KeyJ",
        shiftKey: true,
      });
      await sent.promise;
    });
    await stopTheLateWrite(client);
    await tick(1_000);
    expect(screen.getByRole("alert")).toHaveTextContent("it may have been made");
    expect(shownKeys()).toEqual(["BB-1", "CC-1", "AA-1"]);
  });
});

test("a drop on a row from a later page writes that row as the neighbour", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      items.push(...items.splice(0, 1));
      return Response.json({});
    })
  );
  const restoreLayout = layRowsOut("[data-issue-row]", 0);
  const { reads } = renderPage(items, (offset) => pageOf(items, offset, 2));
  try {
    await screen.findByRole("row", { name: "CC-1 Work CC-1" });
    const row = screen.getByRole("row", { name: "AA-1 Work AA-1" });
    await act(async () => {
      fireEvent.mouseDown(row, { button: 0, clientX: 10, clientY: 50 });
    });
    await act(async () => {
      fireEvent.mouseMove(document, { clientX: 10, clientY: 60 });
    });
    await act(async () => {
      fireEvent.mouseMove(document, { clientX: 10, clientY: 250 });
    });
    await act(async () => {
      fireEvent.mouseUp(document, { clientX: 10, clientY: 250 });
    });
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "CC-1" } }]));
    expect(await screen.findByText("Moving AA-1 after CC-1.")).toBeTruthy();
    await waitFor(() => expect(reads).toHaveLength(4));
    expect(shownKeys()).toEqual(["BB-1", "CC-1", "AA-1"]);
  } finally {
    restoreLayout();
  }
});

test("a keypress names the drawn neighbour if a fresh cache no longer has it", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      return Response.json({});
    })
  );
  const { client } = renderPage(items);
  const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  await act(async () => {
    client.setQueryData(issuesAcrossListKey("alice"), {
      pageParams: [undefined],
      pages: [{ items: [issue("AA-1"), issue("CC-1")], next: undefined, total: 2 }],
    });
    fireEvent.keyDown(row, { key: "J", code: "KeyJ", shiftKey: true });
  });
  await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1" } }]));
});

test("a failed reread after a refused move offers Retry alongside the restored order", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  let failRead = false;
  answerRequests(
    http.patch("/api/v1/issues/AA-1", () => {
      failRead = true;
      return Response.json({ code: "RANK_CONTENDED", error: "The rank changed" }, { status: 409 });
    })
  );
  renderPage(items, (offset) =>
    failRead ? Response.json({ error: "Try later" }, { status: 503 }) : pageOf(items, offset)
  );
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  const user = userEvent.setup();
  await user.keyboard("{Shift>}J{/Shift}");
  expect(await screen.findByText("The rank changed")).toHaveAttribute("role", "alert");
  expect(await screen.findByText("Could not load open issues.")).toBeTruthy();
  expect(shownKeys()).toEqual(["AA-1", "BB-1"]);
  failRead = false;
  await user.click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(shownKeys()).toEqual(["AA-1", "BB-1"]));
});

test("a terminal continuation with a mismatched total shows an error instead of a count", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  renderPage(items, (offset) =>
    offset === 0
      ? pageOf(items, offset, 2)
      : Response.json({ items: items.slice(2), limit: 100, next: null, offset, total: 4 })
  );
  expect(await screen.findByRole("alert")).toHaveTextContent("Could not load open issues.");
  expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
  expect(shownKeys()).toEqual([]);
});

test("rows use the reader's last read sequence for the unread mark", async () => {
  const { client } = renderPage([{ ...issue("AA-1"), last_seq: 5 }]);
  act(() => {
    client.setQueryData(userStateQuery().queryKey, {
      "AA-1": { dismissed: null, last_read_seq: 5, pinned: false, seq: 1 },
    });
  });
  const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  expect(within(row).queryByLabelText("Unread")).toBeNull();
});

test("the row describes keyboard moves and a pointer can move it without dragging", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      items.reverse();
      return Response.json({});
    })
  );
  renderPage(items);
  const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  const instructions = row.getAttribute("aria-describedby");
  expect(document.getElementById(instructions ?? "")).toHaveTextContent("Shift+J");
  await userEvent.setup().click(within(row).getByRole("button", { name: "Move AA-1 down" }));
  await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1" } }]));
  await waitFor(() => expect(shownKeys()).toEqual(["BB-1", "AA-1"]));
});

test("dragging from an issue link does not move the row", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      return Response.json({});
    })
  );
  const restoreLayout = layRowsOut("[data-issue-row]", 0);
  const { client } = renderPage(items);
  try {
    const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
    const link = within(row).getByRole("link", { name: "AA-1" });
    await act(async () => fireEvent.mouseDown(link, { button: 0, clientX: 10, clientY: 50 }));
    await act(async () => fireEvent.mouseMove(document, { clientX: 10, clientY: 60 }));
    await act(async () => fireEvent.mouseMove(document, { clientX: 10, clientY: 250 }));
    await act(async () => fireEvent.mouseUp(document, { clientX: 10, clientY: 250 }));
    expect(client.isMutating()).toBe(0);
    expect(writes).toEqual([]);
    expect(shownKeys()).toEqual(["AA-1", "BB-1", "CC-1"]);
  } finally {
    restoreLayout();
  }
});

test("Show more pressed during a refresh uses the next token from the refresh", async () => {
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  const refresh = Promise.withResolvers<void>();
  const entered = Promise.withResolvers<void>();
  let refreshed = false;
  const { client, reads } = renderPage(items, async (offset) => {
    if (!refreshed) return pageOf(items, offset);
    if (offset > 0) return pageOf(items, offset === 700 ? 100 : offset);
    entered.resolve();
    await refresh.promise;
    return Response.json({
      items: items.slice(0, 100),
      limit: 100,
      next: "/api/v2/issues?page_token=700",
      offset: 0,
      total: items.length,
    });
  });
  const button = await screen.findByRole("button", { name: "Show more" });
  const box = screen.getByTestId("issues-across-scroll");
  Object.defineProperty(box, "scrollHeight", { value: items.length * 64 });
  Object.defineProperty(box, "scrollTo", {
    value: (options: ScrollToOptions) => {
      box.scrollTop = options.top ?? 0;
      queueMicrotask(() => box.dispatchEvent(new Event("scroll")));
    },
  });
  try {
    refreshed = true;
    act(() => void client.refetchQueries({ exact: true, queryKey: issuesAcrossListKey("alice") }));
    await act(async () => entered.promise);
    await userEvent.setup().click(button);
    await act(async () => {
      refresh.resolve();
      const frame = Promise.withResolvers<void>();
      requestAnimationFrame(() => frame.resolve());
      await frame.promise;
    });
    await screen.findByText(/^101 open issues/);
    await waitFor(() =>
      expect(screen.getByRole("row", { name: "AA-101 Work AA-101" })).toHaveFocus()
    );
    expect(reads.map((read) => new URLSearchParams(read).get("page_token"))).toEqual([
      null,
      null,
      "700",
    ]);
  } finally {
    await act(async () => refresh.resolve());
  }
});
