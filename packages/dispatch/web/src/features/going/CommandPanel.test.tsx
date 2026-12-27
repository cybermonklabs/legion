import { afterEach, expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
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
