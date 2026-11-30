import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { type RenderResult, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { readLanding, whoAmIQuery } from "../../api/queries";
import type { LandingResponse, LegionIssueResponse } from "../../api/types";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { issue, specArtifact } from "../margin/margin-fixture";
import { replyRow } from "../threads/replies-fixture";
import DashboardTab from "./DashboardTab";

/** The root of the one comment thread of `issue` somebody else has written in since the reader
 *  read it. */
const THREAD = "comment-root";

/** The issue landing of `issue` for that reader: the reader's unread threads of the issue are its
 *  `threads` part, and the shell carries nothing. */
const LANDING: LandingResponse = {
  page: {
    board: null,
    document: null,
    inbox: null,
    issue: {
      architecture_sources: [],
      asks: [],
      comments: [],
      coverage: {
        gaps: [],
        has_plan: false,
        issue: issue.key,
        requirements: [],
        spec_artifact_id: specArtifact.id,
      },
      decisions: { decisions: [], document: null, open_questions: [] },
      document: null,
      issue,
      messages: [],
      subscribers: [],
      threads: {
        as_of: "2026-09-09T00:00:00Z",
        limit: 0,
        offset: 0,
        rows: [replyRow(THREAD)],
        total: 1,
      },
      user_state: {},
    },
  },
  shell: {
    agent_states: null,
    agents: null,
    credential_requests: null,
    inbox: null,
    pinned_issues: null,
    priority_summary: null,
    projects: null,
    unread_replies: null,
  },
  viewer: { event_head: "41", kind: "user", login: "alice" },
};

/** A read that never answers, so whatever the page asks for after it waits on it for good. */
function held(): Promise<never> {
  return new Promise(() => undefined);
}

// The outline reader's cold issue page (dispatch://INFRA-6276/spec R9): Dashboard is the view the
// new page opens on, and it reads each unread thread it lists by the thread's own route
// (`threadQuery`). The landing carries the reader's unread threads of the issue, so Dashboard asks
// for that read as it mounts, beside its own first reads, and never after one of them has
// answered: a thread read that waited on the unread threads' own route was the third wave of that
// page (`e2e/landing-reads.e2e.ts`). Every read here but the landing is held unanswered, so the
// thread's read goes out only if it waits on no answer but the landing's.
test("a cold landing has Dashboard ask for an unread thread's own read before any other read answers", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(LANDING);
  const reads = {
    getComment: spyOn(api, "getComment").mockImplementation(held),
    getIssueResults: spyOn(api, "getIssueResults").mockImplementation(held),
    listHandoffs: spyOn(api, "listHandoffs").mockImplementation(held),
    listIssueAsks: spyOn(api, "listIssueAsks").mockImplementation(held),
    listMyReplies: spyOn(api, "listMyReplies").mockImplementation(held),
  };
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  // The issue's Legion state as the live socket leaves it in the cache, so the phase track reads
  // it and subscribes nothing here.
  client.setQueryData(legionIssueQuery(issue.key).queryKey, {
    configured: false,
  } as unknown as LegionIssueResponse);
  let view: RenderResult | undefined;
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, `/issues/${issue.key}`),
    });
    view = render(
      <MemoryRouter>
        <AppProviders client={client}>
          <DashboardTab issueKey={issue.key} page="new" />
        </AppProviders>
      </MemoryRouter>
    );

    await waitFor(() => expect(reads.getComment).toHaveBeenCalledWith(THREAD));
    expect(reads.listMyReplies).not.toHaveBeenCalled();
  } finally {
    view?.unmount();
    getLanding.mockRestore();
    for (const spy of Object.values(reads)) spy.mockRestore();
    client.clear();
  }
});
