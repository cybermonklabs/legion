import { expect, test } from "bun:test";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter, useLocation } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { renderWithQueries } from "../../__tests__/query-provider";
import { ActivityHeader, ActivityShell } from "./ActivityShell";
import { useActivityScope } from "./activity-address";
import { scopeIssuesQuery } from "./scope-issues";

const ADDRESS =
  "/activity?project=ACT&root=ACT-10&from=2027-01-01T05%3A00%3A00.000Z&to=2027-01-02T05%3A00%3A00.000Z";

function Address() {
  const location = useLocation();
  return <output aria-label="Address">{location.search}</output>;
}

function mountShell(address: string, children = <p>The list of the view</p>) {
  return renderWithQueries(
    <MemoryRouter initialEntries={[address]}>
      <ActivityShell>
        <ActivityHeader>
          <h1>The scope of the view</h1>
        </ActivityHeader>
        {children}
        <Address />
      </ActivityShell>
    </MemoryRouter>
  );
}

function answerScopeReads(): void {
  answerRequests(
    http.get("/api/v1/projects", () =>
      Response.json([{ key: "ACT", name: "Accounts", status: "active" }])
    ),
    http.get("/api/v1/issues", () =>
      Response.json([
        { key: "ACT-10", project: "ACT", status: "in_progress", title: "Move the list" },
      ])
    )
  );
}

function ScopeClearing() {
  const [, setScope] = useActivityScope();
  return (
    <button onClick={() => setScope({ root: "" })} type="button">
      Clear the issue tree
    </button>
  );
}

test("with a project the shell draws the head and the view, and with none it asks for a project instead", async () => {
  const withProject = mountShell(ADDRESS);
  expect(await screen.findByText("The list of the view")).toBeTruthy();
  expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("The scope of the view");
  withProject.unmount();

  mountShell("/activity");
  expect(await screen.findByLabelText("Project")).toBeTruthy();
  expect(screen.queryByText("The list of the view")).toBeNull();
  expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Activity");
});

test("the scope control shows the chosen issue tree and keeps the exact window of the address", async () => {
  answerScopeReads();
  mountShell(ADDRESS);
  expect(await screen.findByLabelText("Project")).toBeTruthy();
  expect(screen.getAllByText("ACT-10").length).toBeGreaterThan(0);
  const address = new URLSearchParams(screen.getByLabelText("Address").textContent ?? "");
  expect(address.get("from")).toBe("2027-01-01T05:00:00.000Z");
  expect(address.get("to")).toBe("2027-01-02T05:00:00.000Z");
});

test("clearing the narrowed scope keeps the project and the window", async () => {
  answerScopeReads();
  const view = mountShell(ADDRESS, <ScopeClearing />);
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: "Clear the issue tree" }));
  const address = new URLSearchParams(screen.getByLabelText("Address").textContent ?? "");
  expect(address.has("root")).toBe(false);
  expect(address.get("project")).toBe("ACT");
  expect(address.get("from")).toBe("2027-01-01T05:00:00.000Z");
  expect(address.get("to")).toBe("2027-01-02T05:00:00.000Z");
  view.unmount();
});

test("the issue tree picker offers the open issues and those finished in the window", async () => {
  const asked: URLSearchParams[] = [];
  answerRequests(
    http.get("/api/v1/projects", () =>
      Response.json([{ key: "ACT", name: "Accounts", status: "active" }])
    ),
    http.get("/api/v1/issues", ({ request }) => {
      const query = new URL(request.url).searchParams;
      asked.push(query);
      return Response.json(
        query.get("open") === "true"
          ? [{ key: "ACT-10", project: "ACT", status: "in_progress", title: "Move the list" }]
          : [{ key: "ACT-11", project: "ACT", status: "done", title: "Ship the list" }]
      );
    })
  );
  mountShell(ADDRESS);
  await userEvent
    .setup()
    .click(await screen.findByRole("button", { name: /^Choose an issue tree/ }));
  expect(await screen.findByRole("option", { name: "ACT-11 · Ship the list" })).toBeTruthy();
  expect(screen.getByRole("option", { name: "ACT-10 · Move the list" })).toBeTruthy();
  const closed = asked.find((query) => query.has("closed_since"));
  expect(closed?.get("closed_since")).toBe("2027-01-01T05:00:00.000Z");
  expect(closed?.getAll("status")).toEqual(["done"]);
});

test("the issue tree picker reads the recent window the page reads when the window starts later", async () => {
  const asked: URLSearchParams[] = [];
  answerRequests(
    http.get("/api/v1/projects", () =>
      Response.json([{ key: "ACT", name: "Accounts", status: "active" }])
    ),
    http.get("/api/v1/issues", ({ request }) => {
      asked.push(new URL(request.url).searchParams);
      return Response.json([]);
    })
  );
  mountShell(
    "/activity?project=ACT&from=2099-01-01T00%3A00%3A00.000Z&to=2099-01-02T00%3A00%3A00.000Z"
  );
  await userEvent
    .setup()
    .click(await screen.findByRole("button", { name: /^Choose an issue tree/ }));
  const weekAgo = Date.now() - 7 * 24 * 60 * 60 * 1000;
  await waitFor(() => expect(asked.some((query) => query.has("closed_since"))).toBe(true));
  const since = asked.find((query) => query.has("closed_since"))?.get("closed_since") ?? "";
  expect(Math.abs(Date.parse(since) - weekAgo)).toBeLessThan(60_000);
});

test("the picker's reads share a cache entry when they read from one start, and no other", () => {
  const window = { from: "2027-01-01T05:00:00.000Z", to: "2027-01-02T05:00:00.000Z" };
  expect(scopeIssuesQuery("ACT", window).queryKey).toEqual(
    scopeIssuesQuery("ACT", window, "2027-01-01T05:00:00Z").queryKey
  );
  const later = { from: "2099-01-01T00:00:00.000Z", to: "2099-01-02T00:00:00.000Z" };
  expect(scopeIssuesQuery("ACT", later).queryKey).not.toEqual(
    scopeIssuesQuery("ACT", later, window.from).queryKey
  );
});
