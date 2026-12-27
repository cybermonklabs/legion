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
        return Response.json({ run: "r1", lines: [{ plan: 2, row: 2, fields: [{ field: "title", ok: false, message: "Kept the later edit" }] }] });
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
        await screen.findByText("title: Kept the later edit");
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
