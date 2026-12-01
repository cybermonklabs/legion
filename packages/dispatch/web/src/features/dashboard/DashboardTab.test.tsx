import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { type RenderResult, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { readLanding, whoAmIQuery } from "../../api/queries";
import type { CommentWithTrees, LandingResponse, LegionIssueResponse } from "../../api/types";
import { askRecord } from "../issue-page/composer-fixture";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { comment, issue, specArtifact } from "../margin/margin-fixture";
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
      decision_changes: null,
      decisions: { decisions: [], document: null, open_questions: [] },
      document: null,
      document_blocks: [],
      issue,
      messages: [],
      open_asks: [],
      results: null,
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

// The outline reader's cold issue page: Dashboard is the view the new page opens on, and it reads
// each unread thread it lists by the thread's own route (`threadQuery`). The landing carries the
// reader's unread threads of the issue, so Dashboard asks for that read as it mounts, beside its
// own first reads, and never after one of them has answered: a thread read that waited on the
// unread threads' own route was the third wave of that page (`e2e/landing-reads.e2e.ts`). Every
// read here but the landing is held unanswered, so the thread's read goes out only if it waits on
// no answer but the landing's.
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

/** Where the issue's one open ask and its one unread thread point: two issues no other read of
 *  the page names, so the names read holds them only where it was given what each cites. */
const ASKED = "dispatch://CORE-8";
const REPLIED = "dispatch://CORE-9";

// The outline reader's cold issue page, whose Dashboard cites references: an open ask waiting on
// the reader whose question cites one, and an unread comment thread whose reply cites another.
// The landing carries the open asks (`openAsksQuery`) and the issue's comments, which hold the
// thread's root and its reply (`heldThreadTexts`), so Dashboard's one names read goes out with
// its first reads, given both, and waits on no other answer: on the open asks' own route, on the
// results or on the thread's own read, each of which was a third wave of that page
// (`e2e/landing-reads.e2e.ts`). Every read but the landing and the names is held unanswered.
test("a cold landing has Dashboard ask for the names its items cite before any other read answers", async () => {
  const root: CommentWithTrees = { ...comment, body: "Which issue holds the waves?", id: THREAD };
  const reply: CommentWithTrees = {
    ...comment,
    author: { id: "s1", kind: "session" },
    body: `The waves are counted in ${REPLIED}.`,
    id: `${THREAD}-reply`,
    reply_to: THREAD,
  };
  const landed: LandingResponse = {
    ...LANDING,
    page: {
      ...LANDING.page,
      issue:
        LANDING.page.issue === null
          ? null
          : {
              ...LANDING.page.issue,
              comments: [root, reply],
              open_asks: [
                askRecord("ask-open", {
                  question: `Does ${ASKED} hold the plan?`,
                  waiting_on: "human",
                  waiting_on_person: "alice",
                }),
              ],
            },
    },
  };
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(landed);
  const asked: string[][] = [];
  const reads = {
    getArtifactBlocks: spyOn(api, "getArtifactBlocks").mockImplementation(held),
    getComment: spyOn(api, "getComment").mockImplementation(held),
    getIssueResults: spyOn(api, "getIssueResults").mockImplementation(held),
    listComments: spyOn(api, "listComments").mockImplementation(held),
    listHandoffs: spyOn(api, "listHandoffs").mockImplementation(held),
    listIssueAsks: spyOn(api, "listIssueAsks").mockImplementation(held),
    listIssueMessages: spyOn(api, "listIssueMessages").mockImplementation(held),
    listMyReplies: spyOn(api, "listMyReplies").mockImplementation(held),
  };
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => {
    asked.push([...refs]);
    return { targets: [] };
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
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

    await waitFor(() => expect(asked).toHaveLength(1));
    expect(asked[0]).toContain(ASKED);
    expect(asked[0]).toContain(REPLIED);
    // Asked for what a block's words cite too (`cites=1`), as the outline asks.
    expect(getReferenceTargets).toHaveBeenCalledWith(expect.any(Array), { cites: true });
    // The thread's own read still goes out, beside the names read, and nothing waits on it.
    expect(reads.getComment).toHaveBeenCalledWith(THREAD);
    expect(reads.listIssueAsks).not.toHaveBeenCalled();
    expect(reads.listMyReplies).not.toHaveBeenCalled();
  } finally {
    view?.unmount();
    getLanding.mockRestore();
    getReferenceTargets.mockRestore();
    for (const spy of Object.values(reads)) spy.mockRestore();
    client.clear();
  }
});
