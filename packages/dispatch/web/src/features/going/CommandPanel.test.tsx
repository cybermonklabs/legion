import { afterEach, expect, test } from "bun:test";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts/dispatch-api-constants";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { StrictMode } from "react";
import { MemoryRouter } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { signedInClient } from "../../__tests__/reloaded-write";
import CommandPanel from "./CommandPanel";

afterEach(cleanup);

for (const action of ["Approve selected", "Reject"] as const) {
  test(`${action} binds the displayed revision and never releases an omitted dependency`, async () => {
    const user = userEvent.setup();
    const client = signedInClient();
    const input = {
      words: "Split the ferry work and change its title",
      line: "do" as const,
      context: { issue: "PORT-2" },
    };
    const starts: unknown[] = [];
    const reviews: unknown[] = [];
    const reversals: string[] = [];
    const path = "/api/v2/going-runs/r1";
    const approved = action === "Approve selected";
    const rows = [
      { row: 0, item: "PORT", class: "create_plain", state: "waiting", arguments: { title: "Berths" }, after: "Berths" },
      { row: 1, item: "PORT-3", class: "field", state: "waiting", needs: [0], before: "PORT-2", after: "$0" },
      { row: 2, item: "PORT-2", class: "field", fields: ["title"], state: "waiting", arguments: { title: "Tides" }, before: "Ferry", after: "Tides" },
    ];
    const plan = { run: "r1", plan: 2, version: "seen", state: "waiting", summary: "Change the ferry work", rows };
    answerRequests(
      http.get("/api/v2/going-runs", () => Response.json({
        items: starts.length ? [{ id: "r1", words: input.words }] : [],
        total: starts.length, offset: 0, limit: 50,
      })),
      http.post("/api/v2/going-runs", async ({ request }) => {
        starts.push(await request.json());
        return Response.json({ id: "r1", words: input.words }, { status: 201 });
      }),
      http.get(path, () => Response.json({
        id: "r1", words: input.words, state: reviews.length ? "done" : "waiting",
        undoable: approved && reviews.length > 0, plan: reviews.length ? undefined : plan,
      })),
      http.put(`${path}/plan-review`, async ({ request }) => {
        reviews.push(await request.json());
        return Response.json({ ...plan, state: approved ? "approved" : "rejected" });
      }),
      http.get(`${path}/events`, () => new Response('id: 1\nevent: end\ndata: {"state":"done"}\n\n', {
        headers: { "Content-Type": "text/event-stream" },
      })),
      http.put(`${path}/reversal`, async ({ request }) => {
        reversals.push(await request.text());
        return Response.json({ run: "r1", lines: [{ plan: 2, row: 2, fields: [
          { field: "title", ok: false, message: "Kept the later edit", by: { kind: "user", id: "bob" } },
        ] }] });
      })
    );
    const view = render(
      <StrictMode>
        <MemoryRouter>
          <QueryClientProvider client={client}><CommandPanel input={input} login="alice" /></QueryClientProvider>
        </MemoryRouter>
      </StrictMode>
    );
    try {
      const [create, move] = await screen.findAllByRole<HTMLInputElement>("checkbox");
      expect(starts).toEqual([input]);
      await user.click(create);
      expect(move.checked).toBe(false);
      expect(move.disabled).toBe(true);
      const title = screen.getByRole("textbox", { name: "Edit title" });
      await user.clear(title);
      await user.type(title, "Crew rota");
      expect(reviews).toEqual([]);
      await user.click(screen.getByRole("button", { name: action }));
      await waitFor(() => expect(reviews).toHaveLength(1));
      expect(reviews[0]).toEqual(approved ? {
        plan: 2, version: "seen", decision: "approve",
        rows: [{ row: 0, tick: false }, { row: 1, tick: false }, { row: 2, tick: true, values: { title: "Crew rota" } }],
      } : { plan: 2, version: "seen", decision: "reject" });
      await waitFor(() => expect(screen.queryByRole("form", { name: "Review changes" })).toBeNull());
      if (approved) {
        await user.click(await screen.findByRole("button", { name: "Undo" }));
        await screen.findByText("title: Kept the later edit (bob)");
        expect(reversals).toEqual([""]);
      } else {
        expect(screen.queryByRole("button", { name: "Undo" })).toBeNull();
        expect(reversals).toEqual([]);
      }
      expect(starts).toHaveLength(1);
    } finally {
      view.unmount();
      client.clear();
    }
  });
}

test("opening a signed-in history turn reads its stored answer without starting a run", async () => {
  const user = userEvent.setup();
  const client = signedInClient();
  const starts: string[] = [];
  answerRequests(
    http.post("/api/v2/going-runs", async ({ request }) => {
      starts.push(await request.text());
      return Response.json({}, { status: 400 });
    }),
    http.get("/api/v2/going-runs", () => Response.json({
      items: [{ id: "persisted", words: "Where is the ferry?" }], total: 1, offset: 0, limit: 50,
    })),
    http.get("/api/v2/going-runs/persisted", () => Response.json({
      id: "persisted", words: "Where is the ferry?", state: "done", undoable: false,
    })),
    http.get("/api/v2/going-runs/persisted/events", () => new Response(
      'id: 1\nevent: reply\ndata: {"text":"The east pier"}\n\nid: 2\nevent: end\ndata: {"state":"done"}\n\n',
      { headers: { "Content-Type": "text/event-stream" } }
    ))
  );
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}><CommandPanel login="alice" /></QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const item = await screen.findByRole("option", { name: "Where is the ferry?" });
    await user.selectOptions(screen.getByRole("combobox", { name: "History" }), item);
    await screen.findByText("The east pier");
    expect(starts).toEqual([]);
  } finally {
    view.unmount();
    client.clear();
  }
});

test("an Auto-review run still waits for an explicit decision on the suggestion and message", async () => {
  const user = userEvent.setup();
  const client = signedInClient();
  const path = "/api/v2/going-runs";
  const sent: unknown[] = [];
  const reviews: unknown[] = [];
  const words = "Update the spec and ask the agent to review it";
  const plan = {
    run: "draft", plan: 1, version: "reviewed", mode: "auto_review", state: "waiting",
    summary: "Update the schedule and ask for review.",
    rows: [
      { row: 0, issue: "PORT-2", item: "spec", class: "document", state: "waiting",
        after: { diff: "-Old schedule\\n+New schedule" } },
      { row: 1, issue: "PORT-2", item: "PORT-2", class: "message", state: "waiting", needs: [0],
        after: { target: "session:reader", delivery: "btw", body: "Read the new schedule." } },
    ],
  };
  answerRequests(
    http.get(path, () => Response.json({ items: [], total: 0, limit: 50, offset: 0 })),
    http.post(path, async ({ request }) => {
      sent.push(await request.json());
      return Response.json({ id: sent.length === 1 ? "ask" : "draft", words }, { status: 201 });
    }),
    http.get(`${path}/ask`, () => Response.json({ id: "ask", state: "done", words: "Departures?", finished_at: new Date().toISOString() })),
    http.get(`${path}/:id/events`, () => new Response('event: end\ndata: {"state":"done"}\n\n', { headers: { "Content-Type": "text/event-stream" } })),
    http.get(`${path}/draft`, () => Response.json({ id: "draft", words, state: reviews.length ? "done" : "waiting", plan })),
    http.put(`${path}/draft/plan-review`, async ({ request }) => {
      reviews.push(await request.json());
      return Response.json({ ...plan, state: "approved" });
    })
  );
  const view = render(
    <MemoryRouter initialEntries={["/issues/PORT-2"]}>
      <QueryClientProvider client={client}>
        <CommandPanel input={{ words: "Departures?", line: "ask" }} login="alice" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const mode = await screen.findByRole<HTMLSelectElement>("combobox", { name: "Approval for this run" });
    expect(mode.value).toBe("ask");
    await user.selectOptions(mode, "auto_review");
    await user.type(screen.getByRole("textbox", { name: "Follow up" }), words);
    await user.click(screen.getByRole("button", { name: "Propose changes" }));
    await screen.findByText("Read the new schedule.");
    expect(sent[1]).toMatchObject({ words, line: "do", mode: "auto_review", continues: "ask", context: { issue: "PORT-2" } });
    expect(screen.getByText("To session:reader · btw")).toBeDefined();
    expect(screen.getByText("Show changes").closest("details")?.open).toBe(false);
    expect(reviews).toEqual([]);
    await user.click(screen.getByRole("checkbox", { name: "PORT-2 · Message" }));
    await user.click(screen.getByRole("button", { name: "Approve selected" }));
    await waitFor(() => expect(reviews).toEqual([{
      decision: "approve", plan: 1, version: "reviewed", rows: [{ row: 0, tick: true }, { row: 1, tick: false }],
    }]));
  } finally {
    view.unmount();
    client.clear();
  }
});

test("withdrawing a turn also removes its cached History entry", async () => {
  const user = userEvent.setup();
  const client = signedInClient();
  let withdrawn = false;
  answerRequests(
    http.get("/api/v2/going-runs", () => Response.json({
      items: withdrawn ? [] : [{ id: "gone", words: "Private ferry details" }],
      total: withdrawn ? 0 : 1, offset: 0, limit: 50,
    })),
    http.get("/api/v2/going-runs/gone", () => {
      withdrawn = true;
      return Response.json({ code: "GOING_RUN_NOT_FOUND", error: "run not found" }, { status: 404 });
    })
  );
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}><CommandPanel login="alice" /></QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const item = await screen.findByRole("option", { name: "Private ferry details" });
    await user.selectOptions(screen.getByRole("combobox", { name: "History" }), item);
    await screen.findByRole("alert");
    await waitFor(() => expect(screen.queryByText("Private ferry details")).toBeNull());
    expect(withdrawn).toBe(true);
  } finally {
    view.unmount();
    client.clear();
  }
});

for (const [action, reread, status] of [["Stop", 404, 404], ["Undo", 404, 404], ["Stop", 503, 404], ["Undo", 503, 404], ["Stop", 503, 204]] as const) {
  test(`${action} ${status} withdraws the cached title even when the next read returns ${reread}`, async () => {
    const user = userEvent.setup();
    const client = signedInClient();
    const path = "/api/v2/going-runs";
    const stop = action === "Stop";
    let denied = false;
    let readAfterDenial = false;
    const missing = { code: "GOING_RUN_NOT_FOUND", error: "run not found" };
    answerRequests(
      http.get(path, () => denied && status === 204 ? Response.json({ code: "UNAVAILABLE" }, { status: 503 }) : Response.json({
        items: denied ? [] : [{ id: "turn", words: "Tide details" }],
        total: denied ? 0 : 1, offset: 0, limit: 50,
      })),
      http.get(`${path}/turn`, () => {
        if (denied) {
          readAfterDenial = true;
          const error = reread === 404 ? missing : { code: "UNAVAILABLE", error: "server unavailable" };
          return Response.json(error, { status: reread });
        }
        return Response.json({ id: "turn", words: "Tide details", state: stop ? "working" : "done", undoable: !stop });
      }),
      http.get(`${path}/turn/events`, () => new Response('event: end\ndata: {}\n\n', { headers: { "Content-Type": "text/event-stream" } })),
      http.put(`${path}/turn/${stop ? "state" : "reversal"}`, () => {
        denied = true;
        return status === 204 ? new Response(null, { status }) : Response.json(missing, { status });
      })
    );
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}><CommandPanel login="alice" /></QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const choice = await screen.findByRole("option", { name: "Tide details" });
      await user.selectOptions(screen.getByRole("combobox", { name: "History" }), choice);
      await user.click(await screen.findByRole("button", { name: action }));
      await waitFor(() => expect(screen.queryAllByText("Tide details")).toHaveLength(0), { timeout: 2000 });
      await waitFor(() => expect(readAfterDenial).toBe(true), { timeout: 2000 });
      expect(denied).toBe(true);
    } finally {
      view.unmount();
      client.clear();
    }
  });
}

for (const redacted of [true, false]) {
  test(`${redacted ? "withdrawn" : "stored"} end after a visible reply and unavailable status read`, async () => {
    const user = userEvent.setup();
    const client = signedInClient();
    const path = "/api/v2/going-runs";
    let ended = false;
    let statusFailed = false;
    let refreshedHistory = false;
    let finish!: () => void;
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        const encoder = new TextEncoder();
        controller.enqueue(encoder.encode('id: 1\nevent: reply\ndata: {"text":"Private departure"}\n\n'));
        finish = () => {
          ended = true;
          const id = redacted ? "" : "id: 2\n";
          controller.enqueue(encoder.encode(`${id}event: end\ndata: {"state":"failed","reason":"CALL_REFUSED","offers":[]}\n\n`));
          controller.close();
        };
      },
    });
    answerRequests(
      http.get(path, () => {
        if (ended) refreshedHistory = true;
        const items = ended && redacted ? [] : [{ id: "open", words: "Ferry ticket" }];
        return Response.json({ items, total: items.length, offset: 0, limit: 50 });
      }),
      http.get(`${path}/open`, () => {
        if (!ended) return Response.json({ id: "open", words: "Ferry ticket", state: "working" });
        statusFailed = true;
        return Response.json({ code: "UNAVAILABLE", error: "status unavailable" }, { status: 503 });
      }),
      http.get(`${path}/open/events`, () => new Response(stream, { headers: { "Content-Type": "text/event-stream" } }))
    );
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}><CommandPanel login="alice" /></QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const choice = await screen.findByRole("option", { name: "Ferry ticket" });
      await user.selectOptions(screen.getByRole("combobox", { name: "History" }), choice);
      await screen.findByText("Private departure");
      finish();
      await waitFor(() => expect(statusFailed).toBe(true));
      await screen.findByRole("alert");
      expect(screen.queryByText("Private departure")).toBeNull();
      expect(screen.queryAllByRole("option", { name: "Ferry ticket" })).toHaveLength(redacted ? 0 : 1);
      expect(refreshedHistory).toBe(redacted);
    } finally {
      view.unmount();
      client.clear();
    }
  });
}

for (const status of [401, 403, 404, 503, "offline", "rolling release"] as const) {
  test(`opening events returns ${status} before unavailable status and History reads`, async () => {
    const user = userEvent.setup();
    const client = signedInClient();
    const path = "/api/v2/going-runs";
    const title = "Private sailing time";
    const unavailable = () => Response.json({ code: "UNAVAILABLE", error: "status unavailable" }, { status: 503 });
    let attempted = false;
    answerRequests(
      http.get(path, () => attempted ? unavailable() : Response.json({
        items: [{ id: "turn", words: title }], total: 1, offset: 0, limit: 50,
      })),
      http.get(`${path}/turn`, () => attempted ? unavailable() : Response.json({
        id: "turn", words: title, state: "working",
      })),
      http.get(`${path}/turn/events`, () => {
        attempted = true;
        if (status === "rolling release") {
          return Response.json({ code: "NOT_FOUND", error: NO_ROUTE_ROLLING_RELEASE_MESSAGE }, { status: 404 });
        }
        return status === "offline" ? Response.error() : Response.json({ error: "stream unavailable" }, { status });
      })
    );
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}><CommandPanel login="alice" /></QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const choice = await screen.findByRole("option", { name: title });
      const history = ["going-history", "alice"];
      expect(client.getQueryData(history)).toBeDefined();
      await user.selectOptions(screen.getByRole("combobox", { name: "History" }), choice);
      await screen.findByText("status unavailable");
      if (status === 503 || status === "offline" || status === "rolling release") {
        expect(screen.getByRole("option", { name: title })).toBeDefined();
        expect(client.getQueryData(history)).toBeDefined();
      } else {
        expect(screen.queryByRole("option", { name: title })).toBeNull();
        expect(client.getQueryData(history)).toBeUndefined();
      }
    } finally {
      view.unmount();
      client.clear();
    }
  });
}

for (const status of [401, 403, 404, 503, "offline"] as const) {
  test(`History refresh handles ${status} after a successful page`, async () => {
    const client = signedInClient();
    const history = ["going-history", "alice"];
    const title = "Private sailing time";
    let failure = false;
    answerRequests(http.get("/api/v2/going-runs", () => {
      if (!failure) return Response.json({
        items: [{ id: "turn", words: title }], total: 1, offset: 0, limit: 50,
      });
      return status === "offline" ? Response.error() : Response.json({ error: "history unavailable" }, { status });
    }));
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}><CommandPanel login="alice" /></QueryClientProvider>
      </MemoryRouter>
    );
    try {
      await screen.findByRole("option", { name: title });
      failure = true;
      await act(async () => { await client.invalidateQueries({ queryKey: history, exact: true }); });
      await screen.findByRole("alert");
      if (status === 503 || status === "offline") {
        expect(screen.getByRole("option", { name: title })).toBeDefined();
        expect(client.getQueryData(history)).toBeDefined();
      } else {
        expect(screen.queryByRole("option", { name: title })).toBeNull();
        expect(client.getQueryData(history)).toBeUndefined();
      }
      failure = false;
      await act(async () => { await client.invalidateQueries({ queryKey: history, exact: true }); });
      await screen.findByRole("option", { name: title });
      await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    } finally {
      view.unmount();
      client.clear();
    }
  });
}

test("Older revalidates the earlier History titles and accounts for shifted offsets", async () => {
  const user = userEvent.setup();
  const client = signedInClient();
  let withdrawn = false;
  const title = "Withdrawn sailing time";
  answerRequests(http.get("/api/v2/going-runs", ({ request }) => {
    const offset = Number(new URL(request.url).searchParams.get("offset"));
    const turns = [title, "Still visible", "Older visible"].slice(withdrawn ? 1 : 0);
    const items = turns.slice(offset, offset + 1).map((words) => ({ id: words, words }));
    return Response.json({ items, total: turns.length, offset, limit: 1 }, { headers: { "Dispatch-History-Revision": withdrawn ? "new" : "old" } });
  }));
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}><CommandPanel login="alice" /></QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByRole("option", { name: title });
    withdrawn = true;
    await user.click(screen.getByRole("button", { name: "Older" }));
    await screen.findByRole("option", { name: "Older visible" });
    expect(screen.queryByRole("option", { name: title })).toBeNull();
    expect(screen.getByRole("option", { name: "Still visible" })).toBeDefined();
    expect(JSON.stringify(client.getQueryData(["going-history", "alice"]))).not.toContain(title);
    expect(screen.queryByRole("button", { name: "Older" })).toBeNull();
  } finally {
    view.unmount();
    client.clear();
  }
});

for (const replacement of [false, true]) {
  test(`Older discards mixed pages after withdrawal with replacement=${replacement}`, async () => {
    const user = userEvent.setup();
    const client = signedInClient();
    let changed = false;
    const title = "Removed from the first page";
    const visible = ["Newer", "Boundary", "Oldest"];
    const current = replacement ? ["Just arrived", ...visible] : visible;
    answerRequests(http.get("/api/v2/going-runs", ({ request }) => {
      const offset = Number(new URL(request.url).searchParams.get("offset"));
      if (offset === 2) changed = true;
      const turns = changed ? current : [title, ...visible];
      const items = turns.slice(offset, offset + 2).map((words) => ({ id: words, words }));
      return Response.json({ items, total: turns.length, offset, limit: 2 }, {
        headers: { "Dispatch-History-Revision": changed ? "new" : "old" },
      });
    }));
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}><CommandPanel login="alice" /></QueryClientProvider>
      </MemoryRouter>
    );
    try {
      await screen.findByRole("option", { name: title });
      await user.click(screen.getByRole("button", { name: "Older" }));
      await screen.findByRole("option", { name: "Oldest" });
      expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual(["History", ...current]);
      expect(JSON.stringify(client.getQueryData(["going-history", "alice"]))).not.toContain(title);
    } finally {
      view.unmount();
      client.clear();
    }
  });
}
