import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { seedChunk } from "../../__tests__/registry-states";
import type { IssueChild } from "../../api/types";
import { namesValues } from "../refs/agent-registry";
import { ChildIssueFacts, ChildIssueLead } from "./IssueChildren";
import { NoTooltips } from "./NoTooltips";
import { CONTROL_LABELS } from "./page-words";

/**
 * What a child issue's row of the outline draws: the child as one unit before its title - its
 * status mark, its key and the status in a word (`ChildIssueLead`, the design's 21.2 rule 5 and
 * 22.9 fault 1) - and after the title what blocks it and who holds it. Two builds answer one
 * load balancer during a rollout (`e2e/two-builds.multiprocess.e2e.ts`), so this page can read
 * `GET /api/v1/issues/{key}` from a build whose `IssueChild` carries no `claim` at all, and a
 * field read as `null` alone would put every issue with children into the page's error
 * boundary.
 */

/** A child that waits on nothing and that nobody holds: the read leaves `needs` and `claim` out. */
const child: IssueChild = {
  active_at: "2026-11-05T00:00:00Z",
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
          <ChildIssueLead child={one} />
          <ChildIssueFacts child={one} />
        </NoTooltips>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("a child that waits on nothing and that nobody holds says how it stands, and no more", () => {
  drawChild(child);
  expect(screen.getByText("· In progress ·")).toBeVisible();
  expect(screen.queryByText("Claimed by")).toBeNull();
  expect(screen.queryByTestId("issue-child-blocked-by")).toBeNull();
});

// A Dispatch older than this contract answers a child nobody holds with `claim: null`, and two
// builds answer one load balancer during a rollout.
test("a child an older build answered with a null claim draws its row", () => {
  drawChild({ ...child, claim: null } as unknown as IssueChild);
  expect(screen.getByText("· In progress ·")).toBeVisible();
  expect(screen.queryByText("Claimed by")).toBeNull();
});

test("a child holding a claim names who holds it", () => {
  drawChild({
    ...child,
    claim: { actor: { id: "alice", kind: "user" }, at: "2026-11-05T01:00:00Z" },
  });
  expect(screen.getByText("Claimed by")).toBeTruthy();
});

// R5: a child's holder is named as the page names an author (`AgentName`'s `author`): a session
// by its title, never by its id, in words with no link and not in the application's blue.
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

// R5: a session that neither the registry nor its claim names a title for reads as the page's
// word for an agent nothing names, never as its id.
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

// Two keys drawn with nothing between them read as one key: "Blocked by CORE-7CORE-8" names no
// issue a reader can look up.
test("a child waiting on two issues reads them as two keys", () => {
  drawChild({ ...child, needs: ["CORE-7", "CORE-8"] });
  const line = screen.getByTestId("issue-child-blocked-by");
  // The status word stands before the title now, with the key, so this line is the first fact
  // after it and begins with its own label rather than with a "·" (the triage's item 54).
  expect(line.textContent).toBe("Blocked by CORE-7, CORE-8");
  expect(
    within(line)
      .getAllByRole("link")
      .map((link) => link.textContent)
  ).toEqual(["CORE-7", "CORE-8"]);
});

test("a child's key stands before its title and opens its own page", () => {
  drawChild(child);
  const tag = screen.getByRole("link", { name: "CORE-2" });
  expect(tag.getAttribute("href")).toBe("/issues/CORE-2");
});
