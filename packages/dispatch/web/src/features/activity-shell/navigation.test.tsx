import { expect, test } from "bun:test";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter, useLocation } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { renderWithQueries } from "../../__tests__/query-provider";
import { ActivityShell } from "./ActivityShell";
import { useActivityScope } from "./activity-address";
import { claimOf } from "./activity-claims";
import { ClaimNote } from "./ClaimNote";

const ADDRESS =
  "/activity?project=INFRA&root=INFRA-9398&from=2027-01-01T05%3A00%3A00.000Z&to=2027-01-02T05%3A00%3A00.000Z";

function Address() {
  const location = useLocation();
  return <output aria-label="Address">{location.search}</output>;
}

function mountShell(address: string, children = <p>The list of the view</p>) {
  return renderWithQueries(
    <MemoryRouter initialEntries={[address]}>
      <ActivityShell head={<h1>The scope of the view</h1>}>
        {children}
        <Address />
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
  expect(screen.getAllByText("INFRA-9398").length).toBeGreaterThan(0);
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
  expect(address.get("project")).toBe("INFRA");
  expect(address.get("from")).toBe("2027-01-01T05:00:00.000Z");
  expect(address.get("to")).toBe("2027-01-02T05:00:00.000Z");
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
