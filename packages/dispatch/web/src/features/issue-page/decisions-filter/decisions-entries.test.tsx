import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { commentDeliveryFields } from "../../../__tests__/comment-fixture";
import { api } from "../../../api/client";
import type { Actor, ArtifactBlock, Comment, Decision, IssueDecisions } from "../../../api/types";
import { decision, KEY } from "../../decision-card/decision-fixture";
import type { TreeNode } from "../issue-tree";
import { presetView } from "../presets";
import { useDecisionsEntries } from "./decisions-entries";
import {
  answeredAsk,
  closing,
  decisionNode,
  decisionsRead,
  issueDetails,
  issueTree,
  openAsk,
  READER,
  READER_ACTOR,
  SPEC_DOCUMENT,
  shaped,
  specRef,
  statement,
} from "./decisions-fixtures";
import type { DecisionsAsk, DecisionsParts } from "./decisions-parts";

const BOB: Actor = { id: "bob", kind: "user" };

async function mountEntries(
  children: readonly TreeNode[],
  decisions: IssueDecisions | null,
  asks: readonly DecisionsAsk[] | null = [],
  comments: readonly Comment[] | null = [],
  blocks: readonly ArtifactBlock[] | null = [],
  {
    answeredAt,
    staleTime = Number.POSITIVE_INFINITY,
  }: { answeredAt?: number; staleTime?: number } = {}
) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime } } });
  const given = { updatedAt: answeredAt };
  if (decisions !== null) client.setQueryData(["decisions", KEY], decisions, given);
  if (asks !== null) client.setQueryData(["asks", KEY], asks, given);
  if (comments !== null) client.setQueryData(["comments", KEY], comments, given);
  if (blocks !== null) {
    client.setQueryData(["artifact", SPEC_DOCUMENT.id, "blocks"], blocks, given);
  }
  const issue = issueDetails();
  const root = issueTree(children);
  const view = presetView(root, "decisions", "").root;
  const wrapper = ({ children: inside }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{inside}</QueryClientProvider>
  );
  const hook = renderHook(() => useDecisionsEntries({ issue, reader: READER, root, view }), {
    wrapper,
  });
  await act(() => Promise.resolve());
  return { client, hook };
}

async function entriesOf(
  ...reads: Parameters<typeof mountEntries>
): Promise<ReturnType<typeof useDecisionsEntries>> {
  const { hook } = await mountEntries(...reads);
  const entries = hook.result.current;
  hook.unmount();
  return entries;
}

function specBlocks(made: readonly Decision[]): ArtifactBlock[] {
  const blocks: ArtifactBlock[] = [];
  const block = (id: string, type: string, from: number, to: number): ArtifactBlock => ({
    attributes: [],
    from,
    id,
    references: { asks: 0, comments: 0 },
    to,
    token: id,
    type,
  });
  let at = 0;
  for (const one of made) {
    const from = at;
    at += `:::decision{#${one.block_id}}\n`.length;
    const held = one.text.split("\n\n").map((paragraph, index) => {
      const inner = block(`${one.block_id}-${index + 1}`, "paragraph", at, at + paragraph.length);
      at += paragraph.length + 2;
      return inner;
    });
    const to = at - 2 + "\n:::".length;
    blocks.push(block(one.block_id, "decision", from, to), ...held);
    at = to + 2;
  }
  return blocks;
}

function idsOf(parts: DecisionsParts): Record<keyof DecisionsParts, string[]> {
  const ids = (entries: readonly { readonly node: TreeNode }[]) =>
    entries.map((entry) => entry.node.id);
  return {
    agents: ids(parts.agents),
    named: ids(parts.named),
    open_questions: ids(parts.open_questions),
    others: ids(parts.others),
    review: ids(parts.review),
    yours: ids(parts.yours),
  };
}

const D = (block: string) => decisionNode(block).id;

test("the seam gives four parts from today's reads and makes no request", async () => {
  const tie = "2026-11-11T09:00:00Z";
  const opening = "The rail stays 56 px wide.";
  const reviewWords = `${opening}\n\nThe outline needs the room.`;
  const askedWords = `${opening}\n\nA phone draws it over the body.`;
  const children = [
    statement("s1", {
      children: [answeredAsk("a-tie-bob", { at: tie, by: BOB, text: "Bob's, at that moment." })],
    }),
    openAsk("q-open"),
    answeredAsk("a-early", { at: "2026-11-12T09:00:00Z", text: "My first." }),
    answeredAsk("a-bob", { at: "2026-11-13T09:00:00Z", by: BOB, text: "Bob's." }),
    answeredAsk("a-late", { at: "2026-11-14T09:00:00Z", text: "My second." }),
    answeredAsk("a-tie-mine", { at: tie, text: "Mine, at that moment." }),
    decisionNode("review", { text: reviewWords }),
    decisionNode("asked", { text: askedWords }),
    decisionNode("minor"),
  ];
  const made = [
    decision("review", { links: [shaped(specRef("s1"))], text: reviewWords }),
    decision("asked", { links: [shaped(specRef("s1"))], text: askedWords }),
    decision("minor"),
  ];
  const change: Comment = {
    ...commentDeliveryFields(),
    anchor: {
      artifact_id: SPEC_DOCUMENT.id,
      block_id: "asked-1",
      mark_id: "mark-asked",
      orphaned: false,
      quote: opening,
      version: 1,
    },
    ask_id: null,
    author: READER_ACTOR,
    body: "Draw it under the body on a phone.",
    created_at: "2026-11-15T09:00:00Z",
    edited_at: null,
    id: "change-asked",
    issue_key: KEY,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
  const asks = [
    closing("a-tie-bob", { actor: BOB, at: tie, kind: "answered" }),
    closing("a-early", { at: "2026-11-12T09:00:00Z", kind: "answered" }),
    closing("a-bob", { actor: BOB, at: "2026-11-13T09:00:00Z", kind: "answered" }),
    closing("a-late", { at: "2026-11-14T09:00:00Z", kind: "answered" }),
    closing("a-tie-mine", { at: tie, kind: "answered" }),
  ];
  const getIssueDecisions = spyOn(api, "getIssueDecisions");
  const listIssueAsks = spyOn(api, "listIssueAsks");
  const listComments = spyOn(api, "listComments");
  const request = spyOn(globalThis, "fetch");
  try {
    const { parts } = await entriesOf(
      children,
      decisionsRead(made),
      asks,
      [change],
      specBlocks(made)
    );
    const ids = idsOf(parts);
    expect(ids.yours).toEqual([
      D("asked"),
      "a-late",
      "a-bob",
      "a-early",
      "a-tie-bob",
      "a-tie-mine",
    ]);
    expect(ids.others).toEqual([]);
    expect(ids.open_questions).toEqual(["q-open"]);
    expect(ids.review).toEqual([D("review")]);
    expect(ids.agents).toEqual([D("minor")]);
    expect(ids.named).toEqual([]);
    expect(parts.yours[0]).toMatchObject({
      change: { id: change.id },
      kind: "decision",
      standing: "change_requested",
    });
    expect(parts.review[0]).not.toHaveProperty("change");

    expect(getIssueDecisions).not.toHaveBeenCalled();
    expect(listIssueAsks).not.toHaveBeenCalled();
    expect(listComments).not.toHaveBeenCalled();
    expect(request).not.toHaveBeenCalled();
  } finally {
    getIssueDecisions.mockRestore();
    listIssueAsks.mockRestore();
    listComments.mockRestore();
    request.mockRestore();
  }
});

test("answers older than the app's staleTime are not read again as the seam mounts", async () => {
  const made = [decision("minor")];
  const names = [
    "getIssueDecisions",
    "listIssueAsks",
    "listComments",
    "getArtifactBlocks",
  ] as const;
  const reads = names.map((read) =>
    spyOn(api, read).mockReturnValue(Promise.withResolvers<never>().promise)
  );
  const request = spyOn(globalThis, "fetch");
  try {
    const { hook } = await mountEntries(
      [statement("s1"), openAsk("q-open"), decisionNode("minor")],
      decisionsRead(made),
      [],
      [],
      specBlocks(made),
      { answeredAt: Date.now() - 31_000, staleTime: 30_000 }
    );
    expect(hook.result.current.readsHeld).toBe(true);
    expect(
      Object.fromEntries(names.map((read, index) => [read, reads[index]?.mock.calls]))
    ).toEqual({
      getArtifactBlocks: [],
      getIssueDecisions: [],
      listComments: [],
      listIssueAsks: [],
    });
    expect(request).not.toHaveBeenCalled();
    hook.unmount();
  } finally {
    for (const read of reads) read.mockRestore();
    request.mockRestore();
  }
});

test("an empty decisions member gives the questions alone and no error", async () => {
  const children = [statement("s1"), openAsk("q-open")];
  const { decisions: none, document, open_questions } = decisionsRead([]);
  const missing = { decisions: none, document, open_questions } as unknown as IssueDecisions;
  for (const [read, decisions] of [
    ["an empty member", decisionsRead([])],
    ["no member", missing],
  ] as const) {
    const drawn = entriesOf(children, decisions);
    await expect(drawn).resolves.toBeDefined();
    const entries = await drawn;
    expect({ parts: idsOf(entries.parts), read, readsHeld: entries.readsHeld }).toEqual({
      parts: {
        agents: [],
        named: [],
        open_questions: ["q-open"],
        others: [],
        review: [],
        yours: [],
      },
      read,
      readsHeld: true,
    });
  }

  const noDecision = decisionsRead([]);
  const oneDecision = decisionsRead([decision("minor")]);
  const cold = [
    {
      answer: noDecision,
      heldWhileOut: false,
      queryKey: ["decisions", KEY],
      mount: () => mountEntries(children, null),
      read: "getIssueDecisions",
    },
    {
      answer: [],
      heldWhileOut: false,
      queryKey: ["asks", KEY],
      mount: () => mountEntries(children, noDecision, null),
      read: "listIssueAsks",
    },
    {
      answer: [],
      heldWhileOut: true,
      queryKey: ["comments", KEY],
      mount: () => mountEntries(children, noDecision, [], null),
      read: "listComments",
    },
    {
      answer: [],
      heldWhileOut: true,
      queryKey: ["artifact", SPEC_DOCUMENT.id, "blocks"],
      mount: () => mountEntries(children, oneDecision, [], [], null),
      read: "getArtifactBlocks",
    },
  ] as const;
  for (const { answer, heldWhileOut, mount, queryKey, read } of cold) {
    const started = spyOn(api, read).mockReturnValue(Promise.withResolvers<never>().promise);
    try {
      const { client, hook } = await mount();
      const reading = () => ({
        open_questions: idsOf(hook.result.current.parts).open_questions,
        read,
        readsHeld: hook.result.current.readsHeld,
      });
      expect(reading()).toEqual({ open_questions: ["q-open"], read, readsHeld: heldWhileOut });
      expect(started).toHaveBeenCalledTimes(1);
      await act(async () => client.setQueryData(queryKey, answer));
      expect(reading()).toEqual({ open_questions: ["q-open"], read, readsHeld: true });
      hook.unmount();
    } finally {
      started.mockRestore();
    }
  }

  const refused = [
    {
      mount: () => mountEntries(children, null),
      other: "listIssueAsks",
      read: "issue-decisions",
      request: "getIssueDecisions",
    },
    {
      mount: () => mountEntries(children, noDecision, null),
      other: "getIssueDecisions",
      read: "asks",
      request: "listIssueAsks",
    },
  ] as const;
  for (const { mount, other, read, request } of refused) {
    const asked = spyOn(api, request).mockRejectedValue(new Error("refused"));
    const notAsked = spyOn(api, other);
    try {
      const { hook } = await mount();
      const reading = () => ({
        read,
        readsHeld: hook.result.current.readsHeld,
        unreadable: hook.result.current.unreadable,
      });
      const unreadable = { read, readsHeld: false, unreadable: [read] };
      await waitFor(() => expect(reading()).toEqual(unreadable));
      expect(asked).toHaveBeenCalledTimes(1);
      const before = hook.result.current.parts;
      await act(async () => hook.result.current.retry(read));
      await waitFor(() => expect(asked).toHaveBeenCalledTimes(2));
      await waitFor(() => expect(reading()).toEqual(unreadable));
      expect(hook.result.current.parts).toBe(before);
      expect(notAsked).not.toHaveBeenCalled();
      hook.unmount();
    } finally {
      asked.mockRestore();
      notAsked.mockRestore();
    }
  }

  const refetched = [
    { queryKey: ["decisions", KEY], read: "issue-decisions", request: "getIssueDecisions" },
    { queryKey: ["asks", KEY], read: "asks", request: "listIssueAsks" },
  ] as const;
  for (const { queryKey, read, request } of refetched) {
    const answer = Promise.withResolvers<never>();
    const asked = spyOn(api, request).mockReturnValue(answer.promise);
    try {
      const { client, hook } = await mountEntries(children, noDecision);
      const reading = () => ({
        read,
        readsHeld: hook.result.current.readsHeld,
        retrying: hook.result.current.retrying,
        unreadable: hook.result.current.unreadable,
      });
      const held = { read, readsHeld: true, retrying: [], unreadable: [] };
      expect(reading()).toEqual(held);
      const before = hook.result.current.parts;
      await act(async () => hook.result.current.retry(read));
      await waitFor(() => expect(reading()).toEqual({ ...held, retrying: [read] }));
      expect(hook.result.current.parts).toBe(before);
      await act(async () => {
        answer.reject(new Error("refused"));
        await answer.promise.catch(() => undefined);
      });
      await waitFor(() => expect(hook.result.current.retrying).toEqual([]));
      expect(client.getQueryState(queryKey)?.status).toBe("error");
      expect(reading()).toEqual(held);
      expect(asked).toHaveBeenCalledTimes(1);
      hook.unmount();
    } finally {
      asked.mockRestore();
    }
  }
});
