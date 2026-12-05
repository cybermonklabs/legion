import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { answerRequests } from "../../../__tests__/network";
import { issueCollaborators } from "../../../__tests__/search-fixture";
import type { Actor, IssueCollaboratorAgent, IssueDetails } from "../../../api/types";
import { NoTooltips } from "../NoTooltips";
import { ANSWER_LINES, CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { AppProviders } from "../slots/stage-fixtures";
import { ThreadsBar } from "./ThreadChoices";
import { listViewOf } from "./thread-address";
import { ISSUE } from "./threads-view-fixture";

const ROUTE = "10000000-0000-4000-8000-000000000001";
const CLAIM = "10000000-0000-4000-8000-000000000002";
const REVIEWER = "10000000-0000-4000-8000-000000000003";
const UNNAMED = "10000000-0000-4000-8000-000000000004";

/** A collaborator as the live route answers it, including an absent title. */
function agent(sessionId: string, title: string | null): IssueCollaboratorAgent {
  return {
    kind: "session",
    last_at: null,
    legion: null,
    reasons: [],
    session_id: sessionId,
    title,
  };
}

/** The bar under the same providers as Threads, with no list or registry reads of its own. */
function drawBar(issue: IssueDetails = ISSUE, people: readonly Actor[] = []) {
  const client = signedInAsReader(
    new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
  );
  const drawn = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <ThreadsBar
            choice="all"
            issue={issue}
            onChange={() => {}}
            onNewThread={() => {}}
            people={people}
            reader="alice"
            view={listViewOf({ key: issue.key, kind: "threads" })}
            waitingCount={undefined}
          />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  return { client, done: () => drawn.unmount() };
}

test("With reads the issue's agents only on demand and lists the reader, route holder, claim holder, other agents and row authors once", async () => {
  let reads = 0;
  answerRequests(
    http.get("/api/v1/issues/:key/collaborators", () => {
      reads += 1;
      return Response.json(
        issueCollaborators({
          agents: [agent(REVIEWER, "Reviewer"), agent(CLAIM, "Claim agent"), agent(UNNAMED, null)],
          issue_key: ISSUE.key,
        })
      );
    })
  );
  const claimant: Actor = { id: CLAIM, kind: "session", origin: { session_title: "Claim agent" } };
  const routed: Actor = { id: ROUTE, kind: "session", origin: { session_title: "Route agent" } };
  const drawn = drawBar(
    {
      ...ISSUE,
      claim: { actor: claimant, at: "2026-01-01T00:00:00Z" },
      route: `session:${ROUTE}`,
      route_holder: ROUTE,
      route_status: "live",
    },
    [routed, claimant, { id: "bob", kind: "user" }, { id: "alice", kind: "user" }]
  );
  const user = userEvent.setup();
  try {
    expect(reads).toBe(0);
    await user.click(screen.getByRole("button", { name: THREADS_WORDS.filter }));
    expect(reads, "opening Filter reads no extra data before With opens").toBe(0);
    await user.click(screen.getByRole("button", { name: THREADS_WORDS.fields.with }));
    const list = await screen.findByRole("listbox", { name: "With options" });
    await within(list).findByRole("option", { name: "Reviewer" });
    const options = within(list).getAllByRole("option");
    expect(options).toHaveLength(6);
    for (const [index, name] of ["alice", "Route agent", "Claim agent", "Reviewer"].entries()) {
      expect(options[index]).toBe(within(list).getByRole("option", { name }));
    }
    expect(options[4]).toBe(within(list).getByRole("option", { name: "An agent" }));
    expect(options[5]).toBe(within(list).getByRole("option", { name: "bob" }));
    expect(reads).toBe(1);
  } finally {
    drawn.done();
  }
});

for (const refusal of ["request", "registry"] as const) {
  test(`With reports an incomplete ${refusal} read with Retry instead of offering an apparently complete list`, async () => {
    let failed = true;
    let reads = 0;
    answerRequests(
      http.get("/api/v1/issues/:key/collaborators", () => {
        reads += 1;
        if (failed && refusal === "request") {
          return Response.json({ code: "INTERNAL", error: "The read failed." }, { status: 500 });
        }
        return Response.json(
          issueCollaborators({
            agents: failed ? [] : [agent(REVIEWER, "Reviewer")],
            issue_key: ISSUE.key,
            legion_registry: failed ? "unavailable" : "ok",
          })
        );
      })
    );
    const drawn = drawBar();
    const user = userEvent.setup();
    try {
      await user.click(screen.getByRole("button", { name: THREADS_WORDS.filter }));
      await user.click(screen.getByRole("button", { name: THREADS_WORDS.fields.with }));
      const failure = await screen.findByText(ANSWER_LINES.threads_people_unreadable);
      expect(failure).toBeTruthy();
      expect(screen.queryByRole("listbox", { name: "With options" })).toBeNull();
      expect(screen.getAllByText(ANSWER_LINES.threads_people_unreadable)).toHaveLength(1);
      expect(reads).toBe(1);
      failed = false;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() =>
        expect(screen.queryByText(ANSWER_LINES.threads_people_unreadable)).toBeNull()
      );
      const list = await screen.findByRole("listbox", { name: "With options" });
      expect(within(list).getByRole("option", { name: "Reviewer" })).toBeTruthy();
      expect(reads).toBe(2);
    } finally {
      drawn.done();
    }
  });
}
