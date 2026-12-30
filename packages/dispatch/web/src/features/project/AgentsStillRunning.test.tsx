import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import type { ProjectRunning } from "../../api/types";
import { AgentsStillRunning } from "./AgentsStillRunning";

const agents = Array.from({ length: 10 }, (_, at) => ({
  machine: `box-${at}`,
  session: `ses-${at}`,
  title: `Sort numbers ${at}`,
}));

function renderList(running: ProjectRunning, onRetry = () => {}) {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <AgentsStillRunning onRetry={onRetry} retrying={false} running={running} />
      </MemoryRouter>
    </QueryClientProvider>
  );
}

test("each agent has its title with a link and its machine", () => {
  const view = renderList({ agents: agents.slice(0, 2), more: 0, unread: false });
  try {
    const list = screen.getByRole("list", { name: "Agents still running" });
    const rows = within(list).getAllByRole("listitem");
    expect(rows.map((row) => row.textContent)).toEqual([
      "Sort numbers 0box-0",
      "Sort numbers 1box-1",
    ]);
    expect(within(list).getByRole("link", { name: "Sort numbers 1" })).toHaveAttribute(
      "href",
      expect.stringContaining("ses-1")
    );
    expect(within(list).getAllByRole("img", { name: "Running" })).toHaveLength(2);
  } finally {
    view.unmount();
  }
});

test("after ten agents comes the number of the others", () => {
  const view = renderList({ agents, more: 3, unread: false });
  try {
    const rows = screen.getAllByRole("listitem");
    expect(rows).toHaveLength(11);
    expect(rows.at(-1)).toHaveTextContent(/^3 more$/);
  } finally {
    view.unmount();
  }
});

test("without a running agent there is no list", () => {
  const view = renderList({ agents: [], more: 0, unread: false });
  try {
    expect(view.container).toBeEmptyDOMElement();
  } finally {
    view.unmount();
  }
});

test("a list that Dispatch could not read shows the error, and Retry reads again", async () => {
  let retried = 0;
  const view = renderList({ agents: [], more: 0, unread: true }, () => {
    retried += 1;
  });
  try {
    expect(screen.getByRole("heading", { name: "Agents still running" })).toBeInTheDocument();
    const error = screen.getByRole("alert");
    expect(error).toHaveTextContent("Could not load agents.");
    await userEvent.setup().click(within(error).getByRole("button", { name: "Retry" }));
    expect(retried).toBe(1);
  } finally {
    view.unmount();
  }
});
