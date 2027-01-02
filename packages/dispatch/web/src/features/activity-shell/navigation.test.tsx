import { expect, test } from "bun:test";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { renderWithQueries } from "../../__tests__/query-provider";
import { ActivityShell } from "./ActivityShell";
import { useActivityScope } from "./activity-address";
import { claimOf } from "./activity-claims";
import { ACTIVITY_VIEWS } from "./activity-views";
import { ClaimNote } from "./ClaimNote";

const ADDRESS =
  "/activity?project=INFRA&root=INFRA-9398&from=2027-01-01T05%3A00%3A00.000Z&to=2027-01-02T05%3A00%3A00.000Z";

function mountShell(address: string) {
  return renderWithQueries(
    <MemoryRouter initialEntries={[address]}>
      <ActivityShell view="stuck">
        <p>The list of the view</p>
      </ActivityShell>
    </MemoryRouter>
  );
}

function answerScopeReads(): void {
  answerRequests(
    http.get("/api/v1/projects", () =>
      Response.json([{ key: "INFRA", name: "Infra", status: "active" }])
    ),
    http.get("/api/v1/issues", () =>
      Response.json([
        { key: "INFRA-9398", project: "INFRA", status: "in_progress", title: "Move the list" },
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

test("the views rail lists every registered Activity view and nothing else", async () => {
  mountShell(ADDRESS);
  const rail = await screen.findByRole("navigation", { name: "Activity views" });
  const links = within(rail).getAllByRole("link");
  expect(links.map((link) => link.textContent)).toEqual(ACTIVITY_VIEWS.map((view) => view.label));
  expect(links.map((link) => link.getAttribute("aria-current"))).toEqual(
    ACTIVITY_VIEWS.map((view) => (view.name === "stuck" ? "page" : null))
  );
});

test("a link of the rail carries the project, the issue tree and the window", async () => {
  mountShell(ADDRESS);
  const rail = await screen.findByRole("navigation", { name: "Activity views" });
  const address = new URL(
    within(rail).getByRole("link", { name: "Stuck work" }).getAttribute("href") ?? "",
    "http://dispatch.test"
  );
  expect(address.pathname).toBe("/activity");
  expect(address.searchParams.get("project")).toBe("INFRA");
  expect(address.searchParams.get("root")).toBe("INFRA-9398");
  expect(address.searchParams.get("from")).toBe("2027-01-01T05:00:00.000Z");
  expect(address.searchParams.get("to")).toBe("2027-01-02T05:00:00.000Z");
});

test("with a project the shell draws the view, and with none it asks for a project instead", async () => {
  const withProject = mountShell(ADDRESS);
  expect(await screen.findByText("The list of the view")).toBeTruthy();
  withProject.unmount();

  mountShell("/activity");
  expect(await screen.findByLabelText("Project")).toBeTruthy();
  expect(screen.queryByText("The list of the view")).toBeNull();
});

test("the scope control shows the chosen issue tree and keeps the exact window of the address", async () => {
  answerScopeReads();
  const view = mountShell(ADDRESS);
  expect(await screen.findByLabelText("Project")).toBeTruthy();
  expect(screen.getAllByText("INFRA-9398").length).toBeGreaterThan(0);
  const times = [...view.container.querySelectorAll("time")].map((at) =>
    at.getAttribute("datetime")
  );
  expect(times).toContain("2027-01-01T05:00:00.000Z");
  expect(times).toContain("2027-01-02T05:00:00.000Z");
});

test("clearing the narrowed scope keeps the project and the window", async () => {
  answerScopeReads();
  const view = renderWithQueries(
    <MemoryRouter initialEntries={[ADDRESS]}>
      <ActivityShell view="stuck">
        <ScopeClearing />
      </ActivityShell>
    </MemoryRouter>
  );
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: "Clear the issue tree" }));
  const rail = await screen.findByRole("navigation", { name: "Activity views" });
  const address = new URL(
    within(rail).getByRole("link", { name: "Stuck work" }).getAttribute("href") ?? "",
    "http://dispatch.test"
  );
  expect(address.searchParams.has("root")).toBe(false);
  expect(address.searchParams.get("project")).toBe("INFRA");
  expect(address.searchParams.get("from")).toBe("2027-01-01T05:00:00.000Z");
  expect(address.searchParams.get("to")).toBe("2027-01-02T05:00:00.000Z");
  view.unmount();
});

test("a figure beside an Unknown is not known, whether it is a number or an empty list", () => {
  const view = renderWithQueries(
    <div>
      <ClaimNote
        claim={claimOf<number>(null, {
          detail: "The store holds no count.",
          reason: "count_missing",
        })}
        notKnown="The count is not known"
      >
        {(total: number) => <span>{total}</span>}
      </ClaimNote>
      <ClaimNote
        claim={claimOf<readonly string[]>([], {
          detail: "The roles could not be read.",
          reason: "roles_missing",
        })}
        notKnown="The roles are not known"
      >
        {(roles: readonly string[]) => <span>{roles.join(", ")}</span>}
      </ClaimNote>
    </div>
  );
  expect(screen.getByText("The count is not known")).toBeTruthy();
  expect(screen.getByText("The store holds no count.")).toBeTruthy();
  expect(screen.getByText("The roles are not known")).toBeTruthy();
  expect(screen.getByText("The roles could not be read.")).toBeTruthy();
  expect(screen.queryByText("0")).toBeNull();
  view.unmount();
});

test("control: a figure with no Unknown beside it is drawn, and nothing says it is not known", () => {
  renderWithQueries(
    <ClaimNote claim={claimOf(0, null)} notKnown="The count is not known">
      {(total: number) => <span>{`${total} issues with stuck work`}</span>}
    </ClaimNote>
  );
  expect(screen.getByText("0 issues with stuck work")).toBeTruthy();
  expect(screen.queryByText("The count is not known")).toBeNull();
});
