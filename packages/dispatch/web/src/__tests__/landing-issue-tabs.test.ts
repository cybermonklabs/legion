/**
 * What the landing read seeds of the names a page's texts cite, of the threads the issue page's
 * Dashboard reads, and of the reads of the issue page's Plan and Conversation tabs. The head of
 * `landing.test.ts` says how these rows read a key and what that proves.
 */

import { expect, spyOn, test } from "bun:test";

import { api } from "../api/client";
import {
  artifactBlocksQuery,
  artifactQueryOptions,
  askThreadQuery,
  commentQuery,
  documentReadQuery,
  documentSummaryQuery,
  handoffsQuery,
  issueAskThreadsQuery,
  issueSummaryQuery,
  liveTextQueryOptions,
  messageQuery,
  readLanding,
  referenceTargetsQuery,
  whoAmIQuery,
} from "../api/queries";
import type {
  Artifact,
  CommentRead,
  DocumentReferenceSummary,
  HandoffSummary,
  IssueAskThreadRow,
  IssueReferenceSummary,
  LandingCited,
  LandingResponse,
} from "../api/types";
import { issueAsk } from "../features/inbox/inbox-fixture";
import { askRecord } from "../features/issue-page/composer-fixture";
import { comment, specArtifact } from "../features/margin/margin-fixture";
import {
  askThread,
  conversation,
  dashboardClient,
  issuePage,
  landing,
  planBlocks,
  projectDocument,
  projectDocumentReferences,
  readsBehindTheLanding,
  threads,
} from "./landing-fixtures";

/** What the issue's texts cite, as a landing carries it: CORE-2, which a comment cites by its
 *  key, and rollout.md, which the spec cites. */
const citedIssue: IssueReferenceSummary = {
  documents: [],
  key: "CORE-2",
  project: "CORE",
  status: "todo",
  title: "Draw the outline",
};
const citedDocument: DocumentReferenceSummary = {
  id: projectDocument.id,
  kind: "doc",
  latest_version: 1,
  name: "rollout.md",
  project: "CORE",
  slug: "rollout-md",
};
const cited: LandingCited = {
  documents: [{ project: "CORE", slug: "rollout-md", summary: citedDocument }],
  issues: [{ key: "CORE-2", summary: citedIssue }],
};

/** The plan task the new page's outline names, as `GET /api/v1/reference-targets?ref=…&cites=1`
 *  answers it: its words, and the spec they cite. */
const TASK = "dispatch://CORE-1/artifact/plan-md#b-t1";
const taskTargets = [
  { gone: false, kind: "block", name: "Draw it as dispatch://CORE-1/spec asks.", ref: TASK },
  { gone: false, kind: "artifact", name: "spec.md", ref: "dispatch://CORE-1/spec" },
];

/** The unread comment thread `unreadThreads` lists, as `GET /api/v1/comments/{id}` answers it. */
const commentThread: CommentRead = { comment: { ...comment, id: "comment-root" }, replies: [] };

// What the issue page names by reference and the threads its Dashboard reads ride in the landing
// (`page.issue.cited`, `reference_targets`, `thread_reads`, and each of `messages` as its own
// thread's read), each seeded under its own route's key: the page reads none of them, and its
// names read of what the landing carried sends no request (`heldReferenceTargets`).
test("an issue landing seeds what its page names and the threads its Dashboard reads", async () => {
  const message = conversation("CORE-1");
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      issue: {
        ...issuePage,
        cited,
        messages: [message],
        reference_targets: [{ ref: TASK, targets: taskTargets }],
        thread_reads: { asks: [askThread], comments: [commentThread] },
      },
    })
  );
  const reads = [
    spyOn(api, "getAsk"),
    spyOn(api, "getComment"),
    spyOn(api, "getMessage"),
    spyOn(api, "getIssueSummary"),
    spyOn(api, "getProjectDocumentSummary"),
    spyOn(api, "getReferenceTargets"),
  ];
  const client = dashboardClient();
  window.history.pushState({}, "", "/issues/CORE-1");
  try {
    await client.fetchQuery(whoAmIQuery());
    expect(await client.fetchQuery(messageQuery("CORE-1", message.message.id))).toEqual(message);
    expect(await client.fetchQuery(askThreadQuery("ask-thread"))).toEqual(askThread);
    expect(await client.fetchQuery(commentQuery("comment-root"))).toEqual(commentThread);
    expect(await client.fetchQuery(issueSummaryQuery("CORE-2"))).toEqual(citedIssue);
    expect(await client.fetchQuery(documentSummaryQuery("CORE", "rollout-md"))).toEqual(
      citedDocument
    );
    const names = await client.fetchQuery(
      referenceTargetsQuery([TASK, "dispatch://CORE-2", "dispatch://CORE/artifact/rollout-md"], {
        cites: true,
      })
    );
    expect(names.targets.map((target) => target.ref)).toEqual([
      TASK,
      "dispatch://CORE-2",
      "dispatch://CORE/artifact/rollout-md",
      "dispatch://CORE-1/spec",
    ]);
    expect(reads.filter((read) => read.mock.calls.length > 0)).toEqual([]);
  } finally {
    window.history.pushState({}, "", "/");
    getLanding.mockRestore();
    for (const read of reads) read.mockRestore();
    client.clear();
  }
});

// The document page and the Inbox carry the summaries of what their texts cite too
// (`page.document.cited`, `page.inbox.cited`), each under its own route's key, so a reference in
// their texts reads none of them.
test("a document and an inbox landing seed the summaries of what their texts cite", async () => {
  const summaries = [spyOn(api, "getIssueSummary"), spyOn(api, "getProjectDocumentSummary")];
  const pages: [string, Partial<LandingResponse["page"]>][] = [
    [
      "/projects/CORE/documents/rollout-md",
      {
        document: {
          artifact: projectDocument,
          asks: [],
          blocks: [],
          cited,
          comments: [],
          references: projectDocumentReferences,
          subscribers: [],
          text: { markdown: "# Rollout\n", token: "t-3", unsettled: false, version: 1 },
        },
      },
    ],
    [
      "/",
      {
        inbox: {
          inbox: [],
          answers: null,
          cited,
          dismissed: null,
          opened: null,
          opened_reads: null,
          threads,
        },
      },
    ],
  ];
  try {
    for (const [address, page] of pages) {
      const getLanding = spyOn(api, "getLanding").mockResolvedValue(landing(page));
      const client = dashboardClient();
      try {
        await client.fetchQuery({
          ...whoAmIQuery(),
          queryFn: ({ client: on }) => readLanding(on, address),
        });
        expect(await client.fetchQuery(issueSummaryQuery("CORE-2"))).toEqual(citedIssue);
        expect(await client.fetchQuery(documentSummaryQuery("CORE", "rollout-md"))).toEqual(
          citedDocument
        );
        expect(summaries.filter((read) => read.mock.calls.length > 0)).toEqual([]);
      } finally {
        getLanding.mockRestore();
        client.clear();
      }
    }
  } finally {
    for (const read of summaries) read.mockRestore();
  }
});

/** The issue's plan, which a landing at its Plan tab carries as the tab's document. */
const planArtifact: Artifact = {
  ...specArtifact,
  id: "artifact-plan",
  name: "plan.md",
  primary: false,
  slug: "plan-md",
};

/** A thread with nothing in it yet, as an ask read with its thread carries one. */
const emptyThread: IssueAskThreadRow["thread"] = issueAsk().thread;

test("a landing at the Plan tab seeds the plan as the issue landing seeds the spec", async () => {
  const planText = {
    markdown: "- Write the plan.\n",
    token: "t-plan",
    unsettled: false,
    version: 3,
  };
  const planRead = { artifact_id: planArtifact.id, read_at: null, version: null };
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      issue: {
        ...issuePage,
        tab_document: {
          artifact: planArtifact,
          blocks: planBlocks,
          read: planRead,
          text: planText,
        },
      },
    })
  );
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/issues/CORE-1/plan"),
    });

    expect(getLanding.mock.calls[0]?.[0]).toEqual({ key: "CORE-1", page: "issue", tab: "plan" });
    // The plan under the keys the Plan tab's document, its text, its task list and its marks
    // read, beside the spec the page's Spec tab reads.
    expect(await client.fetchQuery(artifactQueryOptions(planArtifact.id))).toEqual(planArtifact);
    expect(await client.fetchQuery(liveTextQueryOptions(planArtifact.id))).toEqual(planText);
    expect(await client.fetchQuery(artifactBlocksQuery(planArtifact.id))).toEqual(planBlocks);
    expect(await client.fetchQuery(documentReadQuery(planArtifact.id))).toEqual(planRead);
    expect(await client.fetchQuery(artifactQueryOptions(specArtifact.id))).toEqual(specArtifact);
    expect(reads.whatWentOut()).toEqual([]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("a landing at the Conversation seeds its asks with their threads and its handoffs", async () => {
  const askThreads: IssueAskThreadRow[] = [{ ...askRecord("ask-open"), thread: emptyThread }];
  const handoffs: HandoffSummary[] = [
    {
      author: { id: "session-1", kind: "session" },
      created_at: "2026-09-09T00:00:00Z",
      id: "handoff-1",
      issue_key: "CORE-1",
      phase: "plan",
      version: 1,
    },
  ];
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({ issue: { ...issuePage, ask_threads: askThreads, handoffs } })
  );
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/issues/CORE-1/conversation"),
    });

    expect(getLanding.mock.calls[0]?.[0]).toEqual({
      key: "CORE-1",
      page: "issue",
      tab: "conversation",
    });
    expect(await client.fetchQuery(issueAskThreadsQuery("CORE-1"))).toEqual(askThreads);
    expect(await client.fetchQuery(handoffsQuery("CORE-1"))).toEqual(handoffs);
    expect(reads.whatWentOut()).toEqual([]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

test("an asks part holding a row without its thread is read from the asks route", async () => {
  // A row of the asks read with their threads always carries its thread, so a part that holds
  // one without it is not that read's answer, and the Conversation reads its own.
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      issue: {
        ...issuePage,
        ask_threads: [{ ...askRecord("ask-open"), thread: emptyThread }, askRecord("ask-bare")],
      },
    })
  );
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/issues/CORE-1/conversation"),
    });

    expect(await client.fetchQuery(issueAskThreadsQuery("CORE-1"))).toEqual([]);
    expect(reads.whatWentOut()).toEqual(["listIssueAskThreads"]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});
