import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { seedChunk } from "../../__tests__/registry-states";
import type { IssueChild } from "../../api/types";
import { namesValues } from "../refs/agent-registry";
import { ChildIssueFacts, ChildIssueTag } from "./IssueChildren";
import { NoTooltips } from "./NoTooltips";
import { CONTROL_LABELS } from "./page-words";

const child: IssueChild = {
  active_at: "2026-11-05T00:00:00Z",
  blockers: [],
  external_links: [],
  key: "CORE-2",
  status: "in_progress",
  subtree_done: 0,
  subtree_total: 1,
  title: "Draw the children as rows",
};

function drawChild(one: IssueChild): void {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const holder = one.claim?.actor.kind === "session" ? [one.claim.actor.id] : [];
  if (holder.length > 0) seedChunk(client, namesValues({ sessions: holder }), []);
  render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={client}>
        <NoTooltips>
          <ChildIssueFacts child={one} />
          <ChildIssueTag child={one} />
        </NoTooltips>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("a child that waits on nothing and that nobody holds says how it stands, and no more", () => {
  drawChild(child);
  expect(screen.getByText("In progress")).toBeTruthy();
  expect(screen.queryByText("Claimed by")).toBeNull();
  expect(screen.queryByTestId("issue-child-blocked-by")).toBeNull();
});

test("a child an older build answered with a null claim draws its row", () => {
  drawChild({ ...child, claim: null } as unknown as IssueChild);
  expect(screen.getByText("In progress")).toBeTruthy();
  expect(screen.queryByText("Claimed by")).toBeNull();
});

test("a child holding a claim names who holds it", () => {
  drawChild({
    ...child,
    claim: { actor: { id: "alice", kind: "user" }, at: "2026-11-05T01:00:00Z" },
  });
  expect(screen.getByText("Claimed by")).toBeTruthy();
});

test("a child held by a session is named as the page names an author, with no link", () => {
  drawChild({
    ...child,
    claim: {
      actor: {
        id: "0f8e2c4a-5b6d-4e7f-8a9b-0c1d2e3f4a5b",
        kind: "session",
        origin: { session_title: "Legion implementer · CORE-2" },
      },
      at: "2026-11-05T01:00:00Z",
    },
  });
  const facts = screen.getByText("Claimed by").closest("[data-child-facts]");
  const holder = facts?.querySelector("[data-child-holder]");
  expect(holder?.textContent).toContain("Legion implementer · CORE-2");
  expect(facts?.textContent).not.toContain("session:");
  expect(facts?.textContent).not.toContain("0f8e2c4a");
  expect(facts?.querySelectorAll("a")).toHaveLength(0);
  expect(
    holder?.querySelector(
      "[class*='text-blue'], [class*='text-sky'], [class*='text-link'], [class*='text-accent'], [class*='text-focus'], [class*='text-badge-info-ink']"
    )
  ).toBeNull();
});

test("a child held by a session nothing names reads as the page's word for an unnamed agent", () => {
  drawChild({
    ...child,
    claim: {
      actor: { id: "0f8e2c4a-5b6d-4e7f-8a9b-0c1d2e3f4a5b", kind: "session" },
      at: "2026-11-05T01:00:00Z",
    },
  });
  const facts = screen.getByText("Claimed by").closest("[data-child-facts]");
  expect(facts?.querySelector("[data-child-holder]")?.textContent).toBe(
    CONTROL_LABELS.unnamed_author
  );
  expect(facts?.textContent).not.toContain("session:");
  expect(facts?.textContent).not.toContain("0f8e2c4a");
});

test("a child waiting on two issues reads them as two keys", () => {
  const { blockers: _unused, ...olderChild } = child;
  drawChild({ ...olderChild, needs: ["CORE-7", "CORE-8"] } as IssueChild);
  const line = screen.getByTestId("issue-child-blocked-by");
  expect(line.textContent).toBe(" · Blocked by CORE-7, CORE-8");
  expect(
    within(line)
      .getAllByRole("link")
      .map((link) => link.textContent)
  ).toEqual(["CORE-7", "CORE-8"]);
});

test("open blockers show their titles and status; completed blockers are absent", () => {
  drawChild({
    ...child,
    blockers: [
      { key: "CORE-7", status: "done", title: "Finished migration" },
      { key: "CORE-8", status: "todo", title: "Waiting migration" },
    ],
    needs: ["CORE-7", "CORE-8"],
  });
  const line = screen.getByTestId("issue-child-blocked-by");
  expect(within(line).getByRole("link", { name: "CORE-8 · Waiting migration" })).toBeTruthy();
  expect(within(line).getByText("Todo")).toBeTruthy();
  expect(within(line).queryByText(/Finished migration|CORE-7/)).toBeNull();
});

test("a child's key is its row's tag and opens its own page", () => {
  drawChild(child);
  const tag = screen.getByRole("link", { name: "CORE-2" });
  expect(tag.getAttribute("href")).toBe("/issues/CORE-2");
});
