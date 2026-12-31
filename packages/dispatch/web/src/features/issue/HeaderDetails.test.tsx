import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import {
  HeaderDetails,
  HeaderDetailsPanel,
  HeaderDetailsRow,
  HeaderDetailsRows,
  useDetailsRefusal,
} from "./HeaderDetails";

function Value({ refusal }: { refusal: string | null }): ReactNode {
  useDetailsRefusal(refusal);
  return null;
}

test("while Details is closed, the refusals of its rows stand in the order of the rows, whichever came first", () => {
  const client = new QueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const header = (repository: string | null, dueDate: string | null) => (
    <QueryClientProvider client={client}>
      <HeaderDetails>
        <HeaderDetailsPanel>
          <HeaderDetailsRows>
            <HeaderDetailsRow id="repository" label="Repository">
              <Value refusal={repository} />
            </HeaderDetailsRow>
            <HeaderDetailsRow id="due-date" label="Due date">
              <Value refusal={dueDate} />
            </HeaderDetailsRow>
          </HeaderDetailsRows>
        </HeaderDetailsPanel>
      </HeaderDetails>
    </QueryClientProvider>
  );
  const said = () => screen.queryAllByRole("alert").map((line) => line.textContent);
  const view = render(header(null, null));
  try {
    expect(said()).toEqual([]);
    view.rerender(header(null, "not a day"));
    expect(said()).toEqual(["Due date: not a day"]);
    view.rerender(header("not a repository", "not a day"));
    expect(said()).toEqual(["Repository: not a repository", "Due date: not a day"]);
    view.rerender(header("not a repository", null));
    expect(said()).toEqual(["Repository: not a repository"]);
  } finally {
    view.unmount();
  }
});
