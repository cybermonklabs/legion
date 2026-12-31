import { expect, test } from "bun:test";
import type { QueryKey } from "@tanstack/react-query";

import { issueDecisionsQuery } from "../features/doc/spec-marks";
import { projectArtifactQuery } from "../features/document/useProjectArtifact";
import { issueAsk } from "../features/inbox/inbox-fixture";
import { artifactQueryOptions } from "../features/inbox/PaneDocument";
import { artifact } from "../features/issue-page/decisions-filter/decisions-fixtures";
import { ReadsTogether } from "../features/refs/reference-reads-together";
import {
  askQuery,
  documentSummaryQuery,
  issueSummaryQuery,
  readTogetherOptions,
} from "../features/refs/reference-target";
import { ApiError } from "./client";
import { readState } from "./page-error";
import {
  askThreadQuery,
  inboxQuery,
  inboxThreadsQuery,
  issueListingQuery,
  issueQuery,
  listingFirstPageQuery,
  membersQuery,
  myInboxCountQuery,
  prioritiesQuery,
  prioritySummaryQuery,
} from "./queries";
import { DispatchQueryClient } from "./query-client";
import type { AskRead } from "./types";

const document = { project: "CORE", slug: "notes" };
const notes = {
  ...artifact("artifact-1", document.slug),
  ...document,
  issue_key: null,
  name: "Planning notes",
};

function answer(client: DispatchQueryClient, queryKey: QueryKey, result: unknown) {
  return client.fetchQuery({ queryKey, queryFn: async () => result, retry: false });
}

async function deny(client: DispatchQueryClient, queryKey: QueryKey) {
  const denial = new ApiError(403, { error: "access removed" });
  await expect(
    client.fetchQuery({ queryKey, queryFn: () => Promise.reject(denial), retry: false })
  ).rejects.toBe(denial);
}

function askRead(ask: AskRead["ask"]): AskRead {
  return {
    answers: [],
    ask,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

test("an unopened document address can refuse the copy already read by ID", async () => {
  const client = new DispatchQueryClient();
  const byId = artifactQueryOptions(notes.id).queryKey;
  const byAddress = projectArtifactQuery({ kind: "document", ...document }).queryKey;
  const agentDocument = {
    ...notes,
    id: "agent-artifact-1",
    name: "Agent notes",
    session_id: "agent-session",
  };
  const agentById = artifactQueryOptions(agentDocument.id).queryKey;
  try {
    await answer(client, byId, notes);
    await answer(client, agentById, agentDocument);
    expect(client.getQueryState(byAddress)).toBeUndefined();
    await deny(client, byAddress);
    expect(readState(client, byId).kind).toBe("refused");
    expect(readState(client, agentById).kind).toBe("current");
    expect(client.getQueryData(byId)?.name).toBe(notes.name);

    await answer(client, byAddress, notes);
    expect(readState(client, byId).kind).toBe("current");
  } finally {
    client.clear();
  }
});

test("an ID refusal reaches a document already read by address and a new summary restores access", async () => {
  const client = new DispatchQueryClient();
  const byId = artifactQueryOptions(notes.id).queryKey;
  const byAddress = projectArtifactQuery({ kind: "document", ...document }).queryKey;
  const summary = documentSummaryQuery(document.project, document.slug).queryKey;
  try {
    await answer(client, byAddress, notes);
    expect(client.getQueryState(byId)).toBeUndefined();
    await deny(client, byId);
    expect(readState(client, byAddress).kind).toBe("refused");
    expect(readState(client, summary).kind).toBe("refused");

    await answer(client, summary, notes);
    expect(readState(client, byAddress).kind).toBe("current");
  } finally {
    client.clear();
  }
});

test("an issue document’s ID refusal also hides its issue-address copy", async () => {
  const client = new DispatchQueryClient();
  const byId = artifactQueryOptions(notes.id).queryKey;
  const issueDocument = { ...notes, issue_key: "CORE-1" };
  const byAddress = ["artifacts", issueDocument.issue_key, issueDocument.slug];
  try {
    await answer(client, byAddress, issueDocument);
    await answer(client, byId, issueDocument);
    await deny(client, byId);
    expect(readState(client, byAddress).kind).toBe("refused");
    await answer(client, byAddress, issueDocument);
    expect(readState(client, byId).kind).toBe("current");
  } finally {
    client.clear();
  }
});

test.each(["inbox", "filtered inbox", "ask", "ask-thread"] as const)(
  "a secondary document's %s address refuses its ID through the next signed response",
  async (source) => {
    const client = new DispatchQueryClient();
    const issue = source === "ask-thread" ? null : "CORE-2";
    const item = { ...notes, issue_key: issue };
    const lead = { artifact_id: "lead", name: "spec.md", requested_version: 1, version: 1 };
    const secondary = { artifact_id: item.id, name: item.name, requested_version: 1, version: 1 };
    const address = issue === null ? document : { issue_key: issue, slug: notes.slug };
    const addressed = { ...secondary, address };
    const ask = (document: typeof secondary) =>
      issueAsk({
        approval: { ...lead, documents: [lead, document] },
        id: "approval-1",
        kind: "approval",
      });
    const save = (document: typeof secondary) => {
      const row = ask(document);
      if (source === "inbox") return answer(client, inboxQuery().queryKey, [row]);
      if (source === "filtered inbox") return answer(client, inboxQuery("anyone").queryKey, [row]);
      const read = source === "ask" ? askQuery(row.id) : askThreadQuery(row.id);
      return answer(client, read.queryKey, askRead(row));
    };
    const byId = artifactQueryOptions(item.id).queryKey;
    const byAddress =
      issue === null
        ? documentSummaryQuery(document.project, notes.slug).queryKey
        : ["artifacts", issue, notes.slug];
    const otherAddress =
      issue === null ? ["doc-summary", "OTHER", notes.slug] : ["artifacts", "CORE-1", notes.slug];
    const earlier = Promise.withResolvers<typeof item>();
    const pending = client.fetchQuery({ queryKey: byId, queryFn: () => earlier.promise });
    try {
      await save(addressed);
      expect(client.getQueryData(byId)).toBeUndefined();
      await deny(client, otherAddress);
      expect(readState(client, byId).kind).not.toBe("refused");

      await deny(client, byAddress);
      expect(readState(client, byId).kind).toBe("refused");
      expect(readState(client, ["artifact", lead.artifact_id]).kind).not.toBe("refused");
      await save(secondary);
      client.setQueryData(byId, item);
      expect(readState(client, byId).kind).toBe("refused");
      earlier.resolve(item);
      await pending;
      expect(readState(client, byId).kind).toBe("refused");

      await answer(client, byAddress, item);
      expect(readState(client, byId).kind).toBe("current");
    } finally {
      earlier.resolve(item);
      await pending.catch(() => undefined);
      client.clear();
    }
  }
);

test("conflicting signed document IDs leave the refusal at the exact address", async () => {
  const client = new DispatchQueryClient();
  const request = (id: string) => {
    const document = { artifact_id: id, name: "Notes", requested_version: 1, version: 1 };
    const addressed = { ...document, address: { project: "CORE", slug: "notes" } };
    return issueAsk({
      approval: { ...document, documents: [addressed] },
      id: `approval-${id}`,
      kind: "approval",
    });
  };
  const byAddress = documentSummaryQuery("CORE", "notes").queryKey;
  try {
    await answer(client, inboxQuery().queryKey, [request("older"), request("newer")]);
    await deny(client, byAddress);
    expect(readState(client, byAddress).kind).toBe("refused");
    expect(readState(client, ["artifact", "older"]).kind).not.toBe("refused");
    expect(readState(client, ["artifact", "newer"]).kind).not.toBe("refused");

    await answer(client, byAddress, notes);
    await deny(client, byAddress);
    expect(readState(client, ["artifact", notes.id]).kind).toBe("refused");
    expect(readState(client, ["artifact", "older"]).kind).not.toBe("refused");
    expect(readState(client, ["artifact", "newer"]).kind).not.toBe("refused");
  } finally {
    client.clear();
  }
});

async function otherPageCannotRestoreRefusedRead(refused: QueryKey, other: QueryKey) {
  const client = new DispatchQueryClient();
  try {
    await answer(client, refused, { rows: ["earlier page"] });
    await answer(client, other, { rows: ["other page"] });
    await deny(client, refused);
    expect(readState(client, refused).kind).toBe("refused");
    expect(readState(client, other).kind).toBe("refused");

    await answer(client, other, { rows: ["readable other page"] });
    expect(readState(client, other).kind).toBe("current");
    expect(readState(client, refused).kind).toBe("refused");
    await answer(client, refused, { rows: ["readable original page"] });
    expect(readState(client, refused).kind).toBe("current");
  } finally {
    client.clear();
  }
}

test("the second page of members cannot restore the refused first page", async () => {
  await otherPageCannotRestoreRefusedRead(
    membersQuery(100).queryKey,
    membersQuery(100, 100).queryKey
  );
});

test.each([
  { advances: "ship-it", open: true },
  { advances: "pages", open: false },
])(
  "priority work and its first page recover separately for $advances (open=$open)",
  async ({ advances, open }) => {
    const listing = issueListingQuery({ advances }, open).queryKey;
    const page = listingFirstPageQuery({ advances }, open).queryKey;
    await otherPageCannotRestoreRefusedRead(listing, page);
    await otherPageCannotRestoreRefusedRead(page, listing);
  }
);

test("the priority summary cannot restore the refused full view", async () => {
  await otherPageCannotRestoreRefusedRead(
    prioritiesQuery().queryKey,
    prioritySummaryQuery().queryKey
  );
});

test("the spec's markings cannot restore the refused decisions list", async () => {
  await otherPageCannotRestoreRefusedRead(
    issueDecisionsQuery("CORE-1", true).queryKey,
    issueDecisionsQuery("CORE-1", true, "spec-marks").queryKey
  );
});

test("a cold coalesced ask read asks Dispatch when the warm sibling was refused", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const ask = askQuery("ask-1");
  const sibling = askThreadQuery("ask-1");
  const refusal = new ApiError(403, { error: "no" });
  const answer = (question: string) => askRead(issueAsk({ id: "ask-1", question }));
  const cached = answer("words read before the refusal");
  const fresh = answer("a new answer reached Dispatch");
  const together = new ReadsTogether(async (reads) => ({
    items: reads.map((read) => ({ body: fresh, read, status: 200 })),
  }));
  try {
    await client.fetchQuery({
      ...sibling,
      meta: { ...ask.meta, referenceReadAnswersSiblings: true },
      queryFn: async () => cached,
    });
    await expect(
      client.fetchQuery({
        ...ask,
        queryFn: async () => {
          throw refusal;
        },
      })
    ).rejects.toBe(refusal);
    client.removeQueries({ exact: true, queryKey: ask.queryKey });
    expect(client.getQueryState(ask.queryKey)).toBeUndefined();
    expect(client.getQueryState(sibling.queryKey)?.status).toBe("success");
    expect(readState(client, sibling.queryKey).kind).toBe("refused");
    together.open();
    expect(await client.fetchQuery(readTogetherOptions(ask, together))).toEqual(fresh);
    expect(readState(client, sibling.queryKey).kind).toBe("current");
  } finally {
    together.close();
    client.clear();
  }
});

test("a queued reference becomes a fresh answer when it is sent after the refusal", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const summary = issueSummaryQuery("CORE-1");
  const full = issueQuery("CORE-1", true);
  const refusal = new ApiError(403, { error: "access removed" });
  const requested: string[] = [];
  const visible = { title: "The returned issue" };
  const together = new ReadsTogether(async (reads) => {
    requested.push(...reads);
    return { items: reads.map((read) => ({ body: visible, read, status: 200 })) };
  });
  try {
    const answer = client.fetchQuery(readTogetherOptions(summary, together));
    await expect(
      client.fetchQuery({ ...full, queryFn: () => Promise.reject(refusal) })
    ).rejects.toBe(refusal);
    expect(readState(client, summary.queryKey).kind).toBe("refused");
    expect(requested).toHaveLength(0);

    together.open();
    expect(await answer).toMatchObject(visible);
    expect(requested).toHaveLength(1);
    expect(readState(client, summary.queryKey).kind).toBe("current");
  } finally {
    together.close();
    client.clear();
  }
});

test("a refusal of one read of the Inbox stands for all of them: it stays on that read until its own answer, and any other answer lifts the rest and the number", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const asks = inboxQuery().queryKey;
  const everyone = inboxQuery("anyone").queryKey;
  const threads = inboxThreadsQuery().queryKey;
  const number = myInboxCountQuery().queryKey;
  const kinds = () =>
    [asks, everyone, threads, number].map((queryKey) => readState(client, queryKey).kind);
  const succeed = (queryKey: readonly unknown[]) =>
    client.fetchQuery({ queryFn: async () => [], queryKey });
  const fail = (queryKey: readonly unknown[], status: number) =>
    client
      .fetchQuery({
        queryFn: () => Promise.reject(new ApiError(status, { error: "no" })),
        queryKey,
      })
      .catch(() => undefined);
  const all = (kind: ReturnType<typeof kinds>[number]) => [kind, kind, kind, kind];
  for (const queryKey of [asks, everyone, threads, number]) await succeed(queryKey);
  expect(kinds()).toEqual(all("current"));

  const started = Promise.withResolvers<void>();
  const older = Promise.withResolvers<[]>();
  const olderAnswer = client.fetchQuery({
    queryFn: () => {
      started.resolve();
      return older.promise;
    },
    queryKey: asks,
    staleTime: 0,
  });
  await started.promise;
  await fail(threads, 403);
  expect(kinds()).toEqual(all("refused"));
  older.resolve([]);
  await olderAnswer;
  expect(kinds()).toEqual(all("refused"));
  await succeed(asks);
  expect(kinds()).toEqual(["current", "current", "refused", "current"]);
  await succeed(threads);
  expect(kinds()).toEqual(all("current"));

  await fail(number, 403);
  expect(kinds()).toEqual(all("refused"));
  client.setQueryData(
    number,
    { asks_waiting: 0, by_type: null, needs_you: 0, threads_unread: 0 },
    { updatedAt: Date.now() + 1 }
  );
  expect(kinds()).toEqual(all("refused"));
  await succeed(everyone);
  expect(kinds()).toEqual(all("current"));

  await fail(threads, 503);
  expect(kinds()).toEqual(["current", "current", "old", "current"]);
});
