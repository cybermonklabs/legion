/**
 * What the landing read does for a page (`api/queries.ts`): one request answers the viewer, the
 * shell and the page the browser is loading, and every part of that answer is put under the key
 * the route it stands in for already uses. A key seeded that way is fresh, so the read a
 * component makes when it mounts is answered out of the cache and sends no request: these rows
 * make each of those reads and prove that no `api` method behind it was called.
 *
 * A read of a key is made here with `fetchQuery`, which decides whether to fetch by the rule a
 * mounting `useQuery` decides by - is this key's data older than `staleTime` - so a key these
 * rows read without a request is a key a component mounts without one.
 *
 * Every read below is made through the factory its page's own reader mounts (`api/queries.ts`),
 * which is the factory the seed takes that key from too. So these rows prove that the landing
 * writes every part it carries under that factory's key, and that the part is fresh: a seed
 * that wrote a part under any other key fails the row that reads it. They cannot find a key
 * that drifted between the seed and a reader, because there is one key and no second copy of
 * it to drift - a key renamed in its factory moves the reader, the seed and the row here
 * together. A reader that stopped taking its key from the factory is outside what these rows
 * read, since they mount no component.
 */

import { expect, spyOn, test } from "bun:test";
import { NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts/dispatch-api-constants";
import type { QueryClient } from "@tanstack/react-query";

import { ApiError, api } from "../api/client";
import {
  agentMessagesQuery,
  artifactBlocksQuery,
  artifactQueryOptions,
  asksWaitingCountQuery,
  askThreadQuery,
  dashboardRepliesQuery,
  decisionChangesQuery,
  dismissedThreadsQuery,
  documentReadQuery,
  inboxQuery,
  inboxThreadsQuery,
  issueCoverageQuery,
  issueDecisionsQuery,
  issueMessagesQuery,
  issueQuery,
  issueResultsQuery,
  liveTextQueryOptions,
  myRepliesCountQuery,
  openAsksQuery,
  ownerAsksQuery,
  ownerCommentsQuery,
  ownerSubscribersQuery,
  pinnedIssuesQuery,
  prioritySummaryQuery,
  projectArchitectureSourcesQuery,
  projectArtifactQuery,
  projectIssuesQuery,
  projectsQuery,
  readLanding,
  referencesQuery,
  userAgentStateQuery,
  userStateQuery,
  whoAmIQuery,
} from "../api/queries";
import type {
  AuthenticatedUser,
  CredentialPendingResponse,
  IssueDetails,
  LandingInboxOpenedReads,
} from "../api/types";
import { credentialPendingQuery } from "../features/credentials/pending";
import { comment, issue, specArtifact } from "../features/margin/margin-fixture";
import { agentStatesQuery, agentsQuery } from "../features/refs/agent-registry";
import {
  architectureSources,
  askThread,
  conversation,
  coverage,
  dashboardClient,
  issueLanding,
  landing,
  openAsks,
  planBlocks,
  prioritySummary,
  projectDocument,
  projectDocumentReferences,
  readsBehindTheLanding,
  results,
  shell,
  threads,
  unreadThreads,
} from "./landing-fixtures";

test("an issue landing seeds its page keys and leaves conditional shell reads unseeded", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(issueLanding());
  const whoAmI = spyOn(api, "whoAmI");
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  // The address the browser is loading, which is where the entry reads its page from: the
  // router reads the same one (`BrowserRouter` in `main.tsx`).
  window.history.pushState({}, "", "/issues/CORE-1");
  try {
    const viewer = await client.fetchQuery(whoAmIQuery());

    expect(getLanding).toHaveBeenCalledWith(
      { key: "CORE-1", page: "issue" },
      { signal: expect.any(AbortSignal) }
    );
    expect(viewer).toEqual({ event_head: "41", kind: "user", login: "alice" });
    // Only the stored shell is seeded; conditional reads establish their own HTTP caches.
    for (const key of [
      inboxQuery().queryKey,
      agentsQuery().queryKey,
      agentStatesQuery(["session:s1"]).queryKey,
      asksWaitingCountQuery().queryKey,
      credentialPendingQuery().queryKey,
    ]) {
      expect(client.getQueryData(key)).toBeUndefined();
    }
    // The project list, out of which the header's repository control also takes its project's
    // default repository (`features/issue/RepoControl.tsx`).
    expect(await client.fetchQuery(projectsQuery())).toEqual(shell.projects ?? []);
    expect(await client.fetchQuery(pinnedIssuesQuery())).toEqual([]);
    expect(await client.fetchQuery(userAgentStateQuery())).toEqual({});
    expect(await client.fetchQuery(myRepliesCountQuery())).toBe(2);
    expect(await client.fetchQuery(prioritySummaryQuery())).toEqual(prioritySummary);
    // The issue's own page.
    expect(await client.fetchQuery(issueQuery("CORE-1"))).toEqual(issue);
    expect(await client.fetchQuery(userStateQuery())).toEqual({});
    expect(await client.fetchQuery(ownerCommentsQuery({ issue: "CORE-1" }))).toEqual([comment]);
    // The issue's message threads, which the new page's outline waits on before it reads the
    // names its nodes cite (`features/issue-page/useIssueTree.ts`).
    expect(await client.fetchQuery(issueMessagesQuery("CORE-1"))).toEqual([]);
    expect(await client.fetchQuery(ownerAsksQuery({ issue: "CORE-1" }))).toEqual([]);
    // The issue's open asks, which the new page's Dashboard, its header count and its Details
    // read (`features/dashboard/useWaitingItems.ts`).
    expect(await client.fetchQuery(openAsksQuery("CORE-1"))).toEqual(openAsks);
    // The comments of each document the issue's decisions stand in, which hold their Changes,
    // each under its own document: Dashboard draws a decision that waits for review once every
    // one of them has answered.
    expect(await client.fetchQuery(decisionChangesQuery("CORE-1", specArtifact.id))).toEqual([
      comment,
    ]);
    expect(await client.fetchQuery(decisionChangesQuery("CORE-1", "artifact-choices"))).toEqual([]);
    // The checks with their results, which the new page's outline names in its first names read.
    expect(await client.fetchQuery(issueResultsQuery("CORE-1"))).toEqual(results);
    // The plan's blocks, which the new page's outline waits on before its names read.
    expect(await client.fetchQuery(artifactBlocksQuery("artifact-plan"))).toEqual(planBlocks);
    expect(await client.fetchQuery(ownerSubscribersQuery({ issue: "CORE-1" }))).toEqual([]);
    // The reader's unread threads of the issue, which the new page's Dashboard reads each thread
    // of by its own route as it mounts (`features/dashboard/DashboardTab.tsx`).
    expect(await client.fetchQuery(dashboardRepliesQuery("CORE-1"))).toEqual(unreadThreads);
    expect(await client.fetchQuery(issueDecisionsQuery("CORE-1"))).toEqual({
      decisions: [],
      document: null,
      entries: [],
      open_questions: [],
    });
    // What the Spec tab draws in each requirement's block (`SpecDocument` in
    // `features/issue/IssuePage.tsx`).
    expect(await client.fetchQuery(issueCoverageQuery("CORE-1"))).toEqual(coverage);
    // The sources of the issue's own project, which the components line reads
    // (`features/issue/IssueComponentsLine.tsx`): the issue this landing carries names CORE.
    expect(await client.fetchQuery(projectArchitectureSourcesQuery("CORE"))).toEqual(
      architectureSources
    );
    // The document the page opens on, under the keys its editor, its text and its marks read.
    expect(await client.fetchQuery(artifactQueryOptions(specArtifact.id))).toEqual(specArtifact);
    expect(await client.fetchQuery(liveTextQueryOptions(specArtifact.id))).toEqual({
      markdown: "# Spec\n",
      token: "t-1",
      unsettled: false,
      version: 1,
    });
    expect(await client.fetchQuery(artifactBlocksQuery(specArtifact.id))).toEqual([]);
    expect(await client.fetchQuery(documentReadQuery(specArtifact.id))).toEqual({
      artifact_id: specArtifact.id,
      read_at: "2026-09-09T00:00:00Z",
      version: 1,
    });

    expect(reads.whatWentOut()).toEqual([]);
    expect(whoAmI).not.toHaveBeenCalled();
  } finally {
    window.history.pushState({}, "", "/");
    getLanding.mockRestore();
    whoAmI.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("a document landing seeds the document its page gates on and everything that names it", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      document: {
        artifact: projectDocument,
        asks: [],
        blocks: [],
        comments: [],
        references: projectDocumentReferences,
        subscribers: [],
        text: { markdown: "# Rollout\n", token: "t-3", unsettled: false, version: 1 },
      },
    })
  );
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/projects/CORE/documents/rollout-md"),
    });

    expect(getLanding).toHaveBeenCalledWith(
      { page: "document", project: "CORE", slug: "rollout-md" },
      { signal: undefined }
    );
    for (const key of [
      inboxQuery().queryKey,
      agentsQuery().queryKey,
      agentStatesQuery(["session:s1"]).queryKey,
      asksWaitingCountQuery().queryKey,
      credentialPendingQuery().queryKey,
    ]) {
      expect(client.getQueryData(key)).toBeUndefined();
    }
    // The read the page holds everything else behind: `project/slug` names the document's id.
    expect(
      await client.fetchQuery(projectArtifactQuery({ project: "CORE", slug: "rollout-md" }))
    ).toEqual(projectDocument);
    expect(await client.fetchQuery(liveTextQueryOptions(projectDocument.id))).toEqual({
      markdown: "# Rollout\n",
      token: "t-3",
      unsettled: false,
      version: 1,
    });
    expect(await client.fetchQuery(artifactBlocksQuery(projectDocument.id))).toEqual([]);
    // The document's own asks, subscribers and comments, each under its owner's key.
    const owner = { artifact: projectDocument.id };
    expect(await client.fetchQuery(ownerAsksQuery(owner))).toEqual([]);
    expect(await client.fetchQuery(ownerSubscribersQuery(owner))).toEqual([]);
    expect(await client.fetchQuery(ownerCommentsQuery(owner))).toEqual([]);
    // The page's Referenced by panel, under the address the page writes for the document
    // (`documentRoute` in `features/refs/routes.ts`).
    expect(await client.fetchQuery(referencesQuery("dispatch://CORE/artifact/rollout-md"))).toEqual(
      projectDocumentReferences
    );
    expect(reads.whatWentOut()).toEqual([]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("a board landing seeds the project's open issues, its sources and the reader's state without a project Inbox", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      board: {
        architecture_sources: architectureSources,
        issues: [],
        user_state: {},
      },
    })
  );
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/projects/CORE/issues"),
    });

    expect(getLanding).toHaveBeenCalledWith(
      { page: "board", project: "CORE" },
      { signal: undefined }
    );
    expect(await client.fetchQuery(projectIssuesQuery("CORE", [], true))).toEqual([]);
    expect(client.getQueriesData({ queryKey: inboxQuery().queryKey })).toEqual([]);
    for (const key of [
      agentsQuery().queryKey,
      agentStatesQuery(["session:s1"]).queryKey,
      asksWaitingCountQuery().queryKey,
      credentialPendingQuery().queryKey,
    ]) {
      expect(client.getQueryData(key)).toBeUndefined();
    }
    expect(await client.fetchQuery(userStateQuery())).toEqual({});
    // The sources the project page reads to decide which tab it opens on
    // (`features/project/ProjectPage.tsx`).
    expect(await client.fetchQuery(projectArchitectureSourcesQuery("CORE"))).toEqual(
      architectureSources
    );
    expect(reads.whatWentOut()).toEqual([]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("an inbox landing seeds the threads the Inbox lists", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      inbox: {
        inbox: [],
        answers: null,
        dismissed: null,
        opened: null,
        opened_reads: null,
        threads,
      },
    })
  );
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/"),
    });

    expect(getLanding).toHaveBeenCalledWith({ page: "inbox" }, { signal: undefined });
    expect(await client.fetchQuery(inboxQuery())).toEqual([]);
    expect(await client.fetchQuery(inboxThreadsQuery())).toEqual(threads);
    expect(client.getQueryData(dismissedThreadsQuery().queryKey)).toBeUndefined();
    for (const key of [
      agentsQuery().queryKey,
      agentStatesQuery(["session:s1"]).queryKey,
      asksWaitingCountQuery().queryKey,
    ]) {
      expect(client.getQueryData(key)).toBeUndefined();
    }
    expect(reads.whatWentOut()).toEqual([]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

test.each(["/settings", "/agents", "/machines"])(
  "a cold %s landing seeds no Inbox or conditional keys and starts no Inbox read",
  async (path) => {
    const getLanding = spyOn(api, "getLanding").mockResolvedValue(landing());
    const reads = readsBehindTheLanding();
    const client = dashboardClient();
    window.history.pushState({}, "", path);
    try {
      expect(client.getQueryData(whoAmIQuery().queryKey)).toBeUndefined();
      expect(await client.fetchQuery(whoAmIQuery())).toEqual({
        event_head: "41",
        kind: "user",
        login: "alice",
      });
      expect(getLanding).toHaveBeenCalledTimes(1);
      expect(getLanding).toHaveBeenCalledWith(
        { page: "shell" },
        { signal: expect.any(AbortSignal) }
      );
      for (const key of [
        inboxQuery().queryKey,
        agentsQuery().queryKey,
        agentStatesQuery(["session:s1"]).queryKey,
        asksWaitingCountQuery().queryKey,
        credentialPendingQuery().queryKey,
      ]) {
        expect(client.getQueryData(key)).toBeUndefined();
      }
      expect(await client.fetchQuery(projectsQuery())).toEqual(shell.projects ?? []);
      expect(reads.getInbox).not.toHaveBeenCalled();
      expect(reads.whatWentOut()).toEqual([]);
    } finally {
      window.history.pushState({}, "", "/");
      getLanding.mockRestore();
      reads.restore();
      client.clear();
    }
  }
);

const credentialPart = {
  pending: [
    {
      approve_url: "https://secrets.example/approve/inbox",
      dispatch_scopes: null,
      identifiers: ["INBOX_KEY"],
      kind: "agent_secret",
      reason: "Inbox seed",
      record_id: "inbox-credential",
      requested_at: "2026-12-01T00:00:00Z",
      session: { enrollment: "credential-enrollment", request: "credential-request" },
    },
  ],
} satisfies CredentialPendingResponse;

test("only an Inbox landing seeds the credential factory and suppresses its initial direct read", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      credential_requests: credentialPart,
      inbox: {
        inbox: [],
        answers: null,
        dismissed: null,
        opened: null,
        opened_reads: null,
        threads,
      },
    })
  );
  const direct = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const client = dashboardClient();
  try {
    await readLanding(client, "/");
    expect(await client.fetchQuery(credentialPendingQuery())).toEqual(credentialPart);
    expect(direct).not.toHaveBeenCalled();
  } finally {
    getLanding.mockRestore();
    direct.mockRestore();
    client.clear();
  }
});

test.each([
  ["issue", "/issues/CORE-1"],
  ["board", "/projects/CORE/issues"],
  ["document", "/projects/CORE/documents/notes"],
  ["shell", "/settings"],
])(
  "a %s landing never seeds credentials, even if its answer incorrectly carries them",
  async (_kind, path) => {
    const getLanding = spyOn(api, "getLanding").mockResolvedValue(
      landing({ credential_requests: credentialPart })
    );
    const direct = spyOn(api, "getCredentialPending").mockResolvedValue(null);
    const client = dashboardClient();
    try {
      await readLanding(client, path);
      expect(client.getQueryData(credentialPendingQuery().queryKey)).toBeUndefined();
      expect(await client.fetchQuery(credentialPendingQuery())).toBeNull();
      expect(direct).toHaveBeenCalledTimes(1);
    } finally {
      getLanding.mockRestore();
      direct.mockRestore();
      client.clear();
    }
  }
);

test("an Inbox landing with a null credential part uses the ordinary direct fallback", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({ credential_requests: null })
  );
  const direct = spyOn(api, "getCredentialPending").mockResolvedValue(credentialPart);
  const client = dashboardClient();
  try {
    await readLanding(client, "/");
    expect(client.getQueryData(credentialPendingQuery().queryKey)).toBeUndefined();
    expect(await client.fetchQuery(credentialPendingQuery())).toEqual(credentialPart);
    expect(direct).toHaveBeenCalledTimes(1);
  } finally {
    getLanding.mockRestore();
    direct.mockRestore();
    client.clear();
  }
});

/** The part of an Inbox landing that reads nothing, over which each row below sets its reads. */
function openedReads(reads: Partial<LandingInboxOpenedReads>): LandingInboxOpenedReads {
  return {
    agent_messages: null,
    artifact: null,
    artifact_id: null,
    ask_thread: null,
    asks: null,
    blocks: null,
    comments: null,
    document_asks: null,
    issue: null,
    issue_key: null,
    messages: null,
    session_id: null,
    text: null,
    ...reads,
  };
}

// The landing names the row the Inbox's reading column opens and carries what the column reads
// of it (`page.inbox.opened_reads`), so the column draws the row from the landing and its own
// reads - the live editor's admission read, the names a body cites - go out with the page's
// first. Each kind of row is a landing of its own here, read into a client of its own, and every
// read is made through the factory the column's own reader mounts: none of them goes out.
test("an inbox landing seeds what the reading column reads of the row it opens", async () => {
  const reads = readsBehindTheLanding();
  const clients: QueryClient[] = [];
  const landed = async (opened: string, part: LandingInboxOpenedReads): Promise<QueryClient> => {
    const getLanding = spyOn(api, "getLanding").mockResolvedValue(
      landing({
        inbox: { inbox: [], answers: null, dismissed: null, opened, opened_reads: part, threads },
      })
    );
    const client = dashboardClient();
    clients.push(client);
    try {
      await client.fetchQuery({
        ...whoAmIQuery(),
        queryFn: ({ client: on }) => readLanding(on, "/"),
      });
    } finally {
      getLanding.mockRestore();
    }
    return client;
  };
  const text = { markdown: "# Spec\n", token: "t-1", unsettled: false, version: 1 };
  try {
    // A question written as a decision block of the issue's spec: the issue, the spec under the
    // keys the column and the live document read it by, and the issue's asks, which the
    // document's decision blocks are drawn from (`features/inbox/PaneDocument.tsx`,
    // `features/doc/ProofDocument.tsx`).
    const decision = await landed(
      "ask-a",
      openedReads({
        artifact: specArtifact,
        artifact_id: specArtifact.id,
        asks: openAsks,
        blocks: planBlocks,
        issue,
        issue_key: "CORE-1",
        text,
      })
    );
    const decidedIssue = await decision.fetchQuery(issueQuery("CORE-1"));
    const decidedArtifact = await decision.fetchQuery(artifactQueryOptions(specArtifact.id));
    const decidedText = await decision.fetchQuery(liveTextQueryOptions(specArtifact.id));
    const decidedBlocks = await decision.fetchQuery(artifactBlocksQuery(specArtifact.id));
    const decidedAsks = await decision.fetchQuery(ownerAsksQuery({ issue: "CORE-1" }));
    // A key of the issue or of its asks that the landing left unseeded is filled by a read: the
    // row fails naming each one sent, by the route the api client sends it to (`api.getIssue`,
    // `api.listIssueAsks`).
    expect([
      ...reads.getIssue.mock.calls.map(([key]) => `GET /api/v1/issues/${key}`),
      ...reads.listIssueAsks.mock.calls.map(
        ([key, state]) => `GET /api/v1/issues/${key}/asks?state=${state ?? "all"}`
      ),
    ]).toEqual([]);
    expect(decidedIssue).toEqual(issue);
    expect(decidedArtifact).toEqual(specArtifact);
    expect(decidedText).toEqual(text);
    expect(decidedBlocks).toEqual(planBlocks);
    expect(decidedAsks).toEqual(openAsks);

    // A comment thread on the issue: the issue and its whole comment list
    // (`features/inbox/ThreadBody.tsx`).
    const commented = await landed(
      "reply:comment-root",
      openedReads({ comments: [comment], issue, issue_key: "CORE-1" })
    );
    expect(await commented.fetchQuery(issueQuery("CORE-1"))).toEqual(issue);
    expect(await commented.fetchQuery(ownerCommentsQuery({ issue: "CORE-1" }))).toEqual([comment]);

    // An issue message thread: the issue and its message threads.
    const messaged = await landed(
      "reply:message-1",
      openedReads({ issue, issue_key: "CORE-1", messages: [conversation("CORE-1")] })
    );
    expect(await messaged.fetchQuery(issueMessagesQuery("CORE-1"))).toEqual([
      conversation("CORE-1"),
    ]);

    // An ask's thread, under the ask's own id (`features/inbox/ThreadPane.tsx`).
    const asked = await landed("reply:ask-thread", openedReads({ ask_thread: askThread }));
    expect(await asked.fetchQuery(askThreadQuery("ask-thread"))).toEqual(askThread);

    // An Agent row: its session's conversations.
    const sent = await landed(
      "agent:message-1",
      openedReads({ agent_messages: [conversation(null)], session_id: "s1" })
    );
    expect(await sent.fetchQuery(agentMessagesQuery("s1"))).toEqual([conversation(null)]);

    // A comment thread in a project document that names no anchor: the document by its address,
    // which the thread finds its id by (`useProjectArtifact`), and the document's own comments.
    const inDocument = await landed(
      "reply:document-root",
      openedReads({ artifact: projectDocument, artifact_id: projectDocument.id, comments: [] })
    );
    expect(
      await inDocument.fetchQuery(projectArtifactQuery({ project: "CORE", slug: "rollout-md" }))
    ).toEqual(projectDocument);
    expect(
      await inDocument.fetchQuery(ownerCommentsQuery({ artifact: projectDocument.id }))
    ).toEqual([]);

    // A comment anchored in a project document the column opens: the document and its own asks.
    const anchored = await landed(
      "reply:anchored-root",
      openedReads({
        artifact: projectDocument,
        artifact_id: projectDocument.id,
        blocks: [],
        comments: [],
        document_asks: [],
        text,
      })
    );
    expect(await anchored.fetchQuery(liveTextQueryOptions(projectDocument.id))).toEqual(text);
    expect(await anchored.fetchQuery(ownerAsksQuery({ artifact: projectDocument.id }))).toEqual([]);

    expect(reads.whatWentOut()).toEqual([]);
  } finally {
    reads.restore();
    for (const client of clients) client.clear();
  }
});

// An Inbox landing writes the opened thread's comment list after the rest of its answer, a line
// break and a flush (`writeLanding` in `landing_write.go`), so the page draws before the list
// arrives. The column's first read of that list takes it from the landing's body and sends none
// of its own; a key an event invalidated before that read reads its route, since the list in the
// body is older than the event.
test("an inbox landing's later comment list answers the column's first read of it", async () => {
  const reads = readsBehindTheLanding();
  const { page, ...viewerAndShell } = landing();
  const { inbox: _inbox, ...otherPages } = page;
  const { comments: _comments, ...opened_reads } = openedReads({ issue, issue_key: "CORE-1" });
  const written = JSON.stringify({
    ...viewerAndShell,
    page: {
      ...otherPages,
      inbox: {
        answers: null,
        dismissed: null,
        inbox: [],
        opened: "reply:comment-root",
        threads,
        opened_reads,
      },
    },
  });
  const body = `${written.slice(0, -4)}\n,"comments":${JSON.stringify([comment])}}}}}\n`;
  const fetched = spyOn(globalThis, "fetch").mockImplementation(
    (async () => new Response(body)) as typeof fetch
  );
  const owner = { issue: "CORE-1" };
  const landed = async (): Promise<QueryClient> => {
    const client = dashboardClient();
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/"),
    });
    return client;
  };
  const clients: QueryClient[] = [];
  try {
    const first = await landed();
    clients.push(first);
    expect(await first.fetchQuery(ownerCommentsQuery(owner))).toEqual([comment]);
    expect(reads.whatWentOut()).toEqual([]);

    const evented = await landed();
    clients.push(evented);
    await evented.invalidateQueries({ queryKey: ownerCommentsQuery(owner).queryKey });
    expect(await evented.fetchQuery(ownerCommentsQuery(owner))).toEqual([]);
    expect(reads.listComments.mock.calls.map(([key]) => key)).toEqual(["CORE-1"]);
  } finally {
    fetched.mockRestore();
    reads.restore();
    for (const client of clients) client.clear();
  }
});

test("a part the landing leaves out is read from its own route", async () => {
  // Failed database and service parts remain null and read from their own routes.
  const answer = issueLanding();
  const getLanding = spyOn(api, "getLanding").mockResolvedValue({
    ...answer,
    page: {
      ...answer.page,
      issue:
        answer.page.issue === null
          ? null
          : { ...answer.page.issue, coverage: null, issue: null, results: null },
    },
    shell: { ...shell, priority_summary: null },
  });
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/issues/CORE-1"),
    });

    expect(await client.fetchQuery(issueQuery("CORE-1"))).toEqual({
      ...issue,
      title: "Read again",
    });
    expect(await client.fetchQuery(credentialPendingQuery())).toBeNull();
    expect(await client.fetchQuery(prioritySummaryQuery())).toEqual({
      ...prioritySummary,
      work_under_no_priority: { by_project: {}, count: 9, issues: [] },
    });
    expect(await client.fetchQuery(issueCoverageQuery("CORE-1"))).toEqual({
      ...coverage,
      gaps: ["read again"],
    });
    // The results, which a landing leaves out where GitHub did not answer within its bound.
    expect(await client.fetchQuery(issueResultsQuery("CORE-1"))).toEqual({
      checks: [],
      issue: "CORE-1",
      verification_artifact_id: "",
    });
    // An answer that carries no issue carries no project to put its sources under, so that key
    // is unseeded however full the answer's own `architecture_sources` was, and the components
    // line reads it for itself.
    expect(await client.fetchQuery(projectArchitectureSourcesQuery("CORE"))).toEqual([]);
    expect(reads.whatWentOut()).toEqual([
      "getCredentialPending",
      "getIssue",
      "getIssueCoverage",
      "getIssueResults",
      "listPriorities",
      "listProjectArchitectureSources",
    ]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("a landing a server cannot answer leaves every read where it was", async () => {
  // The 404 of a Dispatch older than the landing route, which a rolling deploy puts in front of a
  // browser - the answer its router gives a path no route serves (`writeNoRoute` in
  // `packages/envoy/internal/dispatch/routes/router.go`) - and a server that failed some other
  // way: both leave the page falling back to its per-resource routes.
  for (const failure of [
    new ApiError(404, {
      code: "NOT_FOUND",
      error: `${NO_ROUTE_MESSAGE_PREFIX}GET /api/v1/landing`,
    }),
    new ApiError(500, { error: "boom" }),
  ]) {
    const getLanding = spyOn(api, "getLanding").mockRejectedValue(failure);
    const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "41",
      kind: "user",
      login: "alice",
    });
    const reads = readsBehindTheLanding();
    const client = dashboardClient();
    try {
      const viewer: AuthenticatedUser = await client.fetchQuery({
        ...whoAmIQuery(),
        queryFn: ({ client: on }) => readLanding(on, "/issues/CORE-1"),
      });

      expect(viewer).toEqual({ event_head: "41", kind: "user", login: "alice" });
      expect(whoAmI).toHaveBeenCalledTimes(1);
      // Nothing is seeded, so each read runs and answers what its own route answers.
      expect(await client.fetchQuery(issueQuery("CORE-1"))).toEqual({
        ...issue,
        title: "Read again",
      });
      expect(await client.fetchQuery(inboxQuery())).toEqual([]);
      expect(await client.fetchQuery(myRepliesCountQuery())).toBe(9);
      expect(reads.whatWentOut()).toEqual(["getInbox", "getIssue", "listMyReplies"]);
    } finally {
      getLanding.mockRestore();
      whoAmI.mockRestore();
      reads.restore();
      client.clear();
    }
  }
});

test("the refusals the page is drawn from reach it rather than a fallback read", async () => {
  // The 401 `AuthGate` draws its sign-in page from, and the two 503s about the event log's head,
  // which the query client asks again - `EVENT_HEAD_UNAVAILABLE` by its code, and
  // `EVENT_HEAD_READ_FAILED` as any 5xx (`queryRetry`, `api/query-client.ts`): each is the answer
  // about this page, so no second read may stand in for it.
  for (const refusal of [
    new ApiError(401, { code: "NO_IDENTITY", error: "no identity" }),
    new ApiError(503, { code: "EVENT_HEAD_UNAVAILABLE", error: "ask again" }),
    new ApiError(503, { code: "EVENT_HEAD_READ_FAILED", error: "unreadable" }),
  ]) {
    const getLanding = spyOn(api, "getLanding").mockRejectedValue(refusal);
    const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "41",
      kind: "user",
      login: "alice",
    });
    const client = dashboardClient();
    try {
      const refused = await client
        .fetchQuery({
          ...whoAmIQuery(),
          queryFn: ({ client: on }) => readLanding(on, "/issues/CORE-1"),
        })
        .catch((error: unknown) => error);

      expect(refused).toBe(refusal);
      expect(whoAmI).not.toHaveBeenCalled();
    } finally {
      getLanding.mockRestore();
      whoAmI.mockRestore();
      client.clear();
    }
  }
});

test("the landing is read for the page the address is on", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(landing());
  const client = dashboardClient();
  try {
    for (const [pathname, read] of [
      ["/issues/CORE-1", { key: "CORE-1", page: "issue" }],
      // The three tabs whose own reads the landing carries name themselves, an ask's, a
      // comment's, a message's and a handoff's address naming the Conversation, where today's
      // page opens them; every other tab and a document's address name none.
      ["/issues/CORE-1/plan", { key: "CORE-1", page: "issue", tab: "plan" }],
      ["/issues/CORE-1/verification", { key: "CORE-1", page: "issue", tab: "verification" }],
      ["/issues/CORE-1/conversation", { key: "CORE-1", page: "issue", tab: "conversation" }],
      ["/issues/CORE-1/asks/ask-1", { key: "CORE-1", page: "issue", tab: "conversation" }],
      ["/issues/CORE-1/comments/c-1", { key: "CORE-1", page: "issue", tab: "conversation" }],
      ["/issues/CORE-1/messages/m-1", { key: "CORE-1", page: "issue", tab: "conversation" }],
      ["/issues/CORE-1/handoffs/h-1", { key: "CORE-1", page: "issue", tab: "conversation" }],
      ["/issues/CORE-1/spec", { key: "CORE-1", page: "issue" }],
      ["/issues/CORE-1/steps", { key: "CORE-1", page: "issue" }],
      ["/issues/CORE-1/decisions", { key: "CORE-1", page: "issue" }],
      ["/issues/CORE-1/artifacts/plan-md", { key: "CORE-1", page: "issue" }],
      [
        "/projects/CORE/documents/rollout-md",
        { page: "document", project: "CORE", slug: "rollout-md" },
      ],
      ["/projects/CORE", { page: "board", project: "CORE" }],
      ["/projects/CORE/issues", { page: "board", project: "CORE" }],
      ["/projects/CORE/architecture", { page: "board", project: "CORE" }],
      ["/", { page: "inbox" }],
      // An address that names neither issue nor project asks for the one page that needs no name
      // of its own; the shell is what such a page is drawn from.
      ["/agents", { page: "shell" }],
      ["/settings", { page: "shell" }],
      ["/machines", { page: "shell" }],
      ["/credentials/machine", { page: "shell" }],
      ["/credentials/old-request", { page: "inbox" }],
    ] as const) {
      getLanding.mockClear();
      await readLanding(client, pathname);
      // The address rides in the comparison, so a failure says which one asked wrongly.
      expect([pathname, getLanding.mock.calls[0]?.[0]]).toEqual([pathname, read]);
    }
  } finally {
    getLanding.mockRestore();
    client.clear();
  }
});

// `["whoami"]` is not only the cold read: `AuthGate` and the callers the `whoAmIQuery` doc names
// (`api/queries.ts`) ask it again to learn whether the session still stands, which is one
// `GET /auth/whoami`. So the landing is the read a page with no viewer makes, and nothing else
// makes it.
test("the landing is the cold read alone: a refetch that holds a viewer reads whoami", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(issueLanding());
  // A viewer of its own, so a read answered by this one cannot pass as the landing's.
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "42",
    kind: "user",
    login: "alice",
  });
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  window.history.pushState({}, "", "/issues/CORE-1");
  try {
    // Cold: the client holds no viewer, so this is the one read that draws the page.
    const first = await client.fetchQuery(whoAmIQuery());

    expect(first).toEqual({ event_head: "41", kind: "user", login: "alice" });
    expect(getLanding).toHaveBeenCalledTimes(1);
    expect(whoAmI).not.toHaveBeenCalled();
    expect(client.getQueryData<IssueDetails>(issueQuery("CORE-1").queryKey)).toEqual(issue);

    // Warm: the page has moved on from what that landing seeded - a write landed, an event came
    // in - and then something asks whether the session still stands. The invalidation is what
    // each of those callers makes; `AuthGate`'s observer is what refetches on it, and this read
    // stands in for that observer.
    client.setQueryData(issueQuery("CORE-1").queryKey, { ...issue, title: "Moved on" });
    await client.invalidateQueries({ queryKey: whoAmIQuery().queryKey });
    const again = await client.fetchQuery(whoAmIQuery());

    expect(again).toEqual({ event_head: "42", kind: "user", login: "alice" });
    expect(whoAmI).toHaveBeenCalledTimes(1);
    expect(getLanding).toHaveBeenCalledTimes(1);
    // Nothing was seeded: the issue the page holds is the one the page put there, not the one
    // the landing's answer carries, and no other key was written either.
    expect(client.getQueryData<IssueDetails>(issueQuery("CORE-1").queryKey)).toEqual({
      ...issue,
      title: "Moved on",
    });
    expect(reads.whatWentOut()).toEqual([]);

    // A sign-out resets this key rather than invalidating it (`app.tsx`), which drops the viewer
    // with it, so the next person to sign in here lands on a cold read and gets their own page
    // seeded.
    await client.resetQueries({ queryKey: whoAmIQuery().queryKey });
    const afterSignOut = await client.fetchQuery(whoAmIQuery());

    expect(afterSignOut).toEqual({ event_head: "41", kind: "user", login: "alice" });
    expect(getLanding).toHaveBeenCalledTimes(2);
    expect(whoAmI).toHaveBeenCalledTimes(1);
    expect(client.getQueryData<IssueDetails>(issueQuery("CORE-1").queryKey)).toEqual(issue);
  } finally {
    window.history.pushState({}, "", "/");
    getLanding.mockRestore();
    whoAmI.mockRestore();
    reads.restore();
    client.clear();
  }
});
