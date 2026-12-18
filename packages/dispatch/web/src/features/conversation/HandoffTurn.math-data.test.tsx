import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { READING_MATH_TEXT } from "../../__tests__/reading-math";
import type { HandoffSummary } from "../../api/types";
import { HandoffTurn } from "./HandoffTurn";

test("conversation-handoff-data: a JSON string keeps all three formula forms as characters", async () => {
  const text = READING_MATH_TEXT;
  const handoff: HandoffSummary = {
    author: { id: "alice", kind: "user" },
    created_at: "2026-11-19T11:30:00Z",
    id: "handoff-math",
    issue_key: "CORE-1",
    phase: "implement",
    version: 1,
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["handoff", handoff.id], {
    ...handoff,
    body: JSON.stringify({ details: { formula: text } }),
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <HandoffTurn
          current={false}
          item={{
            at: handoff.created_at,
            closed: true,
            handoff,
            id: `handoff:${handoff.id}`,
            kind: "handoff",
          }}
          onPin={() => {}}
          pinned={false}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await userEvent.setup().click(screen.getByRole("button", { name: "Show fields" }));
    const field = view.container.querySelector('[data-handoff-field="details"]');
    expect(field?.querySelector("pre")?.textContent).toBe(
      ["{", `  "formula": ${JSON.stringify(READING_MATH_TEXT)}`, "}"].join("\n")
    );
    expect(field?.querySelector("[data-math]")).toBeNull();
  } finally {
    view.unmount();
  }
});
