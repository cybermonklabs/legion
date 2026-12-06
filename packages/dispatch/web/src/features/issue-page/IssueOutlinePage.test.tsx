import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../../api/client";
import { IssueOutlinePage } from "./IssueOutlinePage";

/** Draws the page at an issue's address with the issue's read refused as `error`. A failed read
 *  draws before any slot mounts, so nothing but the router and the query client stands around it. */
function drawRefused(error: ApiError): RenderResult {
  getIssue.mockRejectedValue(error);
  return render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <IssueOutlinePage />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

let getIssue: Mock<typeof api.getIssue>;

beforeEach(() => {
  getIssue = spyOn(api, "getIssue");
});

afterEach(() => {
  getIssue.mockRestore();
});

// A release that rolls out answers a page of the new build from a server of the one before it,
// and a server before `/api/v2` answers every `/api/v2` read `404 NOT_FOUND` "no route for ...".
// The client asks again as often as it does and then rejects with a 404 of its own that carries
// `NO_ROUTE_ROLLING_RELEASE_MESSAGE` (`isOlderBuild`). That 404 says nothing of the issue, so the
// page must not tell a reader that it does not exist.
test("an issue read that met no route on every attempt says a new release is in progress, not that the issue is missing", async () => {
  const view = drawRefused(
    new ApiError(404, { code: "NOT_FOUND", error: NO_ROUTE_ROLLING_RELEASE_MESSAGE })
  );
  try {
    expect(await screen.findByText(NO_ROUTE_ROLLING_RELEASE_MESSAGE)).not.toBeNull();
    expect(screen.queryByRole("heading", { name: "Issue not found" })).toBeNull();
    expect(screen.queryByText(/doesn't exist, or you don't have access to it/)).toBeNull();
    // A read can be asked for again, and no control of the state sends a write.
    expect(screen.getByRole("button", { name: "Retry" })).not.toBeNull();
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(screen.getAllByRole("button").map((button) => button.textContent)).toEqual(["Retry"]);
  } finally {
    view.unmount();
  }
});

test("an issue read that the server answers 404 NOT_FOUND still says the issue is not found", async () => {
  const view = drawRefused(new ApiError(404, { code: "NOT_FOUND", error: "no such issue" }));
  try {
    expect(await screen.findByRole("heading", { name: "Issue not found" })).not.toBeNull();
    expect(
      screen.getByText("CORE-1 doesn't exist, or you don't have access to it.")
    ).not.toBeNull();
    expect(screen.queryByText(NO_ROUTE_ROLLING_RELEASE_MESSAGE)).toBeNull();
  } finally {
    view.unmount();
  }
});
