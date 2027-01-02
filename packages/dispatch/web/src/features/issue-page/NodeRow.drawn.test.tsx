import { beforeAll, expect, spyOn, test } from "bun:test";
import type {
  Actor,
  Agent,
  Decision,
  DisplayTree,
  IssueChild,
  ReferenceTarget,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  type RenderResult,
  render,
  renderHook,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";
import { MemoryRouter, useLocation, useNavigationType } from "react-router-dom";
import { stubFailedCopy } from "../../__tests__/clipboard";
import { displayTree } from "../../__tests__/display-trees";
import { graphNodeFields } from "../../__tests__/graph-fixture";
import { enterPresses, ONCE } from "../../__tests__/held-enter";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { answerStatesRequests, seedChunk } from "../../__tests__/registry-states";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { api } from "../../api/client";
import { KEPT_SCROLLER } from "../../components/scroll-box-names";
import { SCROLLER_LABELS } from "../../components/scroller-labels";
import { pageKindBullet, pageKindTag } from "../../theme/classes";
import type { ReplyTarget } from "../conversation/composer-model";
import { heldSends } from "../conversation/held-sends";
import type { SentRequest } from "../conversation/send-request";
import { decision, KEY } from "../decision-card/decision-fixture";
import { actorLabelText, useAgentText } from "../refs/AgentName";
import { namesValues } from "../refs/agent-registry";
import { MarkdownBody } from "../refs/MarkdownBody";
import * as markdownEngine from "../refs/markdown-engine";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  NOTHING_PUBLISHED,
  PublishedReferenceNames,
  type PublishedReferences,
  ReferenceNamesProvider,
  usePublishReferenceNames,
} from "../refs/reference-names";
import { WHOLE_TEXT } from "../refs/task-comments";
import { measureNearWords } from "./clamp-fixtures";
import {
  AGENT,
  artifact,
  decisionsRead,
  issueDetails,
  SPEC_SLUG,
  shaped,
} from "./decisions-filter/decisions-fixtures";
import { FIRST_LINE_LIMIT } from "./first-line";
import {
  buildIssueTree,
  type IssueTreeReads,
  type NodeChip,
  type ParentLine,
  type TreeNode,
} from "./issue-tree";
import { NodeGlyph } from "./NodeGlyph";
import { KeepOpen, NodeOptions, NodeRow, useRowOnScreen } from "./NodeRow";
import { NoTooltips } from "./NoTooltips";
import * as nodeRowChip from "./node-row-chip";
import { type OutlineWriter, OutlineWriterProvider, useOutlineWriter } from "./outline-writer";
import { AUTHOR_TEXT_ATTRIBUTE, PAGE_CHROME_ATTRIBUTE } from "./page-structure";
import {
  ANSWER_LINES,
  type AuthorKind,
  authorKind,
  BLOCK_TYPE_NAMES,
  CONTROL_LABELS,
  DECLARED_WORDS,
  type GapKind,
  GLYPH_NAMES,
  GLYPH_TOKENS,
  isReader,
  NODE_TYPE_NAMES,
  type NodeType,
  PRESET_NAMES,
  wordsIn,
} from "./page-words";
import { publishedChips, publishedNames } from "./projection-fixture";
import { RowText } from "./RowText";
import { ProvidersSlot } from "./slots/providers";
import { blockNodeId } from "./statement-rules";
import { targetNaming, treeContext } from "./target-naming";
import { nodesInOrder } from "./tree-keys";
import { treeDocumentIds, useIssueTree } from "./useIssueTree";
import { overflowing, wordsScrollSheet } from "./words-scroll-fixtures";

function node(partial: Partial<TreeNode> & { id: string; type: NodeType }): TreeNode {
  return {
    alsoUnder: [],
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    question: false,
    replaced: false,
    text: partial.id,
    transcluded: false,
    waiting: false,
    ...partial,
  };
}

type Author = { kind: AuthorKind; name: string; reader: boolean };

const NOBODY_RECORDED: Author = {
  kind: authorKind(undefined),
  name: CONTROL_LABELS.unknown_author,
  reader: false,
};

interface Parties {
  readonly login?: string;
  readonly role?: string;
  readonly session?: Agent;
}

function knowParties(queryClient: QueryClient, { login, role, session }: Parties): void {
  const agents = [
    ...(session === undefined ? [] : [session]),
    ...(role === undefined
      ? []
      : [{ roles: [role], session_id: "role-holder", title: "Holder" } as unknown as Agent]),
  ];
  seedChunk(queryClient, namesValues({ roles: [role], sessions: [session?.session_id] }), agents);
  answerStatesRequests(agents);
  if (login !== undefined) queryClient.setQueryData(["users"], [{ login }]);
}

function Named({
  children,
  published,
}: {
  children: ReactNode;
  published: PublishedReferences | undefined;
}): ReactNode {
  usePublishReferenceNames(published);
  return (
    <PublishedReferenceNames published={published ?? NOTHING_PUBLISHED}>
      {children}
    </PublishedReferenceNames>
  );
}

function renderRow(
  drawn: TreeNode,
  {
    answerer,
    author = NOBODY_RECORDED,
    body = true,
    expanded,
    focused = false,
    folded,
    parties,
    published,
  }: {
    answerer?: string;
    author?: Author;
    body?: boolean;
    expanded?: boolean;
    focused?: boolean;
    folded?: number;
    parties?: Parties;
    published?: PublishedReferences;
  } = {}
) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (parties !== undefined) knowParties(queryClient, parties);
  const row = (node: TreeNode, names: PublishedReferences | undefined) => (
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <ReferenceNamesProvider>
          <Named published={names}>
            <NoTooltips>
              <NodeRow
                {...(answerer === undefined ? {} : { answerer })}
                author={author}
                body={body}
                context={false}
                {...(expanded === undefined ? {} : { expanded })}
                {...(folded === undefined ? {} : { folded })}
                focused={focused}
                isClosed={false}
                level={1}
                node={node}
                onFocus={() => {}}
                onPin={() => {}}
                onToggle={() => {}}
                ownAnswer={false}
                pinned={false}
                rowKey="row"
                tabStop={false}
              />
            </NoTooltips>
          </Named>
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  let shown = drawn;
  let publishedNow = published;
  const view = render(row(drawn, published));
  return Object.assign(view, {
    publish: (next: PublishedReferences) => {
      publishedNow = next;
      view.rerender(row(shown, publishedNow));
    },
    queryClient,
    redraw: (next: TreeNode) => {
      shown = next;
      view.rerender(row(shown, publishedNow));
    },
  });
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test("an author is drawn by a name and a shape of its own kind", () => {
  const drawn = (author: Author, body = true) => {
    const view = renderRow(node({ id: "comment-1", type: "comment" }), { author, body });
    try {
      const shown = view.container.querySelector("[data-node-author]");
      const shape = shown?.querySelector("svg[data-glyph]");
      return {
        body: shown === null ? null : shown.closest("[data-node-body]") !== null,
        chrome: shown === null ? null : shown.querySelector("[data-page-chrome]") !== null,
        margin: shown === null ? null : shown.closest("[data-node-margin]") !== null,
        name: shape?.getAttribute("aria-label") ?? null,
        role: shape?.getAttribute("role") ?? null,
        text: shown?.textContent ?? null,
        title: view.container.querySelector("[data-node-author-title]")?.textContent ?? null,
        token: shape?.getAttribute("data-glyph") ?? null,
      };
    } finally {
      view.unmount();
    }
  };
  expect(drawn({ kind: "person", name: "alice", reader: false })).toEqual({
    body: false,
    chrome: false,
    margin: true,
    name: "Written by a person",
    role: "img",
    text: "alice",
    title: null,
    token: "author-person",
  });
  expect(drawn({ kind: "agent", name: "Planner", reader: false })).toEqual({
    body: false,
    chrome: false,
    margin: true,
    name: "Written by an agent",
    role: "img",
    text: "Planner",
    title: null,
    token: "author-agent",
  });
  const architect: Author = {
    kind: "agent",
    name: "Legion architect · CORE-1",
    reader: false,
  };
  expect(drawn(architect)).toMatchObject({
    margin: true,
    text: "architect",
    title: "Legion architect · CORE-1",
  });
  expect(drawn(architect, false)).toMatchObject({ margin: true, text: "architect", title: null });
  expect(drawn(NOBODY_RECORDED, false)).toMatchObject({ margin: null, text: null });
  expect(drawn(NOBODY_RECORDED)).toEqual({
    body: true,
    chrome: true,
    margin: false,
    name: "Written by an author nobody recorded",
    role: "img",
    text: "Author unknown",
    title: null,
    token: "author-unknown",
  });
});

function TreeRow({ node: drawn }: { node: TreeNode }): ReactNode {
  const agentText = useAgentText(drawn.author);
  return (
    <NodeRow
      author={{
        kind: authorKind(drawn.author),
        name: agentText.author(drawn.author),
        reader: isReader(drawn.author, undefined),
      }}
      body
      context={false}
      focused={false}
      isClosed={false}
      level={1}
      node={drawn}
      onFocus={() => {}}
      onPin={() => {}}
      onToggle={() => {}}
      ownAnswer={false}
      pinned={false}
      rowKey="row"
      tabStop={false}
    />
  );
}

test("an agent's decision draws the session its entry names as its decider, by the title it stamped where no registry lists it, and Author unknown where it names none", () => {
  const title = "Legion architect · CORE-1";
  const storedTitle = "Legion planner · CORE-1";
  const named = decision("d-named");
  const unnamed = decision("d-unnamed");
  const stored = decision("d-stored");
  const read = decisionsRead([named, unnamed, stored]);
  const root = buildIssueTree({
    decisions: {
      ...read,
      entries: (read.entries ?? []).map((entry) => {
        if (entry.ref === unnamed.ref) return { ...entry, decided_by: null };
        if (entry.ref !== stored.ref) return entry;
        return {
          ...entry,
          decided_by: { id: "session-gone", kind: "session", title: storedTitle },
        };
      }),
    },
    issue: issueDetails(),
  });
  const registered: Agent = {
    capabilities: [],
    dir: "/w",
    host: "host",
    last_activity: null,
    last_seen: Date.now(),
    machine_id: "host",
    open_asks: 0,
    roles: [],
    session_id: AGENT.id,
    state: "live",
    title,
  };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  seedChunk(queryClient, namesValues({ sessions: [AGENT.id] }), [registered]);
  const drawn = (made: Decision) => {
    const id = blockNodeId(SPEC_SLUG, made.block_id);
    const shown = root.children.find((child) => child.id === id);
    if (shown === undefined) throw new Error(`the tree draws no decision ${id}`);
    const view = render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <NoTooltips>
            <TreeRow node={shown} />
          </NoTooltips>
        </MemoryRouter>
      </QueryClientProvider>
    );
    try {
      const text = (selector: string) =>
        view.container.querySelector(selector)?.textContent ?? null;
      return {
        body: text("[data-node-body] [data-node-author]"),
        kind: view.container.querySelector("[data-author-kind]")?.getAttribute("data-author-kind"),
        row: text("[data-node-margin] [data-node-author]"),
        title: text("[data-node-author-title]"),
        type: view.container.querySelector("[data-node-row]")?.getAttribute("data-node-type"),
      };
    } finally {
      view.unmount();
    }
  };
  expect(drawn(named)).toEqual({
    body: null,
    kind: "agent",
    row: "architect",
    title,
    type: "decision",
  });
  expect(drawn(unnamed)).toEqual({
    body: CONTROL_LABELS.unknown_author,
    kind: "unknown",
    row: null,
    title: null,
    type: "decision",
  });
  expect(drawn(stored)).toEqual({
    body: null,
    kind: "agent",
    row: "planner",
    title: storedTitle,
    type: "decision",
  });
});

const UNTITLED: Actor = { id: "0f8e2c4a-1111-4222-8333-444455556666", kind: "session" };

const DELETERS: readonly (readonly [Actor, string])[] = [
  [UNTITLED, CONTROL_LABELS.unnamed_author],
  [
    {
      id: "1a2b3c4d-1111-4222-8333-444455556666",
      kind: "session",
      origin: { session_title: "Planner" },
    },
    "Planner",
  ],
  [{ id: "alice", kind: "user" }, "alice"],
  [{ act: { session: UNTITLED.id }, id: "alice", kind: "user" }, "alice, acting through an agent"],
];

const DELETED_AT = "2026-11-05T12:00:00Z";

function deletedTurn(by: Actor, more: Partial<TreeNode> = {}): TreeNode {
  return node({
    author: { id: "bob", kind: "user" },
    deletedAt: DELETED_AT,
    deletedBy: by,
    id: "comment-1",
    reference: "dispatch://CORE-1/comment/comment-1",
    text: `Deleted by ${actorLabelText(by)} · ${DELETED_AT}`,
    type: "comment",
    ...more,
  });
}

test("a deleted comment's row draws the deleted line, its actor named as the page names an author", () => {
  for (const [by, name] of DELETERS) {
    for (const folded of [false, true]) {
      const where = `${name}${folded ? ", folded" : ""}`;
      const view = renderRow(
        deletedTurn(by, folded ? { held: 1 } : {}),
        folded ? { body: false, expanded: false, folded: 1 } : { body: false }
      );
      try {
        const words = view.container.querySelector(
          folded ? "[data-node-first-line]" : "[data-node-words]"
        );
        const line = words?.querySelector("[data-post-deleted]");
        const opening = `Deleted by ${name} · `;
        expect(line?.textContent?.slice(0, opening.length), where).toBe(opening);
        expect(line?.textContent?.length ?? 0, where).toBeGreaterThan(opening.length);
        expect(line?.className, where).toContain("italic");
        expect(words?.textContent, where).not.toContain("session:");
        expect(words?.textContent, where).not.toContain(DELETED_AT);
      } finally {
        view.unmount();
      }
    }
  }
});

test("an edited message's row says edited after its time, whole or folded, outside its words", () => {
  const at = `${new Date().getFullYear()}-11-05T12:00:00Z`;
  const planner: Author = { kind: "agent", name: "Planner", reader: false };
  const drawn = (editedAt: string | undefined, folded: boolean) =>
    renderRow(
      node({
        at,
        ...(editedAt === undefined ? {} : { editedAt }),
        held: folded ? 1 : 0,
        id: "message-1",
        text: "Ship it.",
        type: "message",
      }),
      { author: planner, body: false, ...(folded ? { expanded: false, folded: 1 } : {}) }
    );
  for (const folded of [false, true]) {
    const view = drawn("2026-11-05T13:00:00Z", folded);
    try {
      const where = folded ? "folded" : "whole";
      expect(view.container.querySelector("[data-node-byline]")?.textContent, where).toMatch(
        /^Planner · \S.* · edited$/u
      );
      const mark = view.container.querySelector("[data-node-edited]");
      expect(mark?.closest("[data-node-margin]"), where).not.toBeNull();
      expect(mark?.closest("[data-node-words], [data-node-first-line]"), where).toBeNull();
    } finally {
      view.unmount();
    }
  }
  const unedited = drawn(undefined, false);
  try {
    expect(unedited.container.querySelector("[data-node-byline]")?.textContent).not.toContain(
      "edited"
    );
    expect(unedited.container.querySelector("[data-node-edited]")).toBeNull();
  } finally {
    unedited.unmount();
  }
});

test("a parent line draws a deleted parent as its deleted line, and an edited one with its mark", () => {
  const under = (line: ParentLine) =>
    renderRow(
      node({
        id: "plan-md#b-t1",
        parentLine: line,
        text: "Stand the harness up.",
        type: "plan_task",
      }),
      { body: false }
    );
  const deleted = under({
    deletedAt: DELETED_AT,
    deletedBy: UNTITLED,
    id: "comment-1",
    reference: "dispatch://CORE-1/comment/comment-1",
    text: `Deleted by ${actorLabelText(UNTITLED)} · ${DELETED_AT}`,
    type: "comment",
  });
  try {
    const parent = deleted.container.querySelector("[data-node-parent-line]");
    const opening = `Deleted by ${CONTROL_LABELS.unnamed_author} · `;
    const line = parent?.querySelector("a [data-post-deleted]");
    expect(line?.textContent?.slice(0, opening.length)).toBe(opening);
    expect(parent?.textContent).not.toContain("session:");
    expect(parent?.textContent).not.toContain(DELETED_AT);
  } finally {
    deleted.unmount();
  }
  const edited = under({
    editedAt: "2026-11-05T13:00:00Z",
    id: "message-1",
    reference: "dispatch://CORE-1/message/message-1",
    text: "Ship it.",
    type: "message",
  });
  try {
    expect(edited.container.querySelector("[data-node-parent-line] a")?.textContent).toBe(
      "Ship it. · edited"
    );
  } finally {
    edited.unmount();
  }
});

function wordsByMark(region: Element | null | undefined) {
  const marked = { author: [] as string[], chrome: [] as string[], unmarked: [] as string[] };
  if (region === null || region === undefined) return marked;
  const walker = document.createTreeWalker(region, NodeFilter.SHOW_TEXT);
  for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
    const holder = text.parentElement?.closest(
      `[${PAGE_CHROME_ATTRIBUTE}], [${AUTHOR_TEXT_ATTRIBUTE}]`
    );
    const words = wordsIn(text.textContent ?? "");
    if (holder === null || holder === undefined) marked.unmarked.push(...words);
    else if (holder.hasAttribute(PAGE_CHROME_ATTRIBUTE)) marked.chrome.push(...words);
    else marked.author.push(...words);
  }
  return marked;
}

test("a row's deleted line and edited mark are the page's own words, and the actor's name stays the author's", () => {
  const chrome = (region: Element | null | undefined) => {
    const { author, chrome: own, unmarked } = wordsByMark(region);
    return {
      author: author.filter((word) => ["alice", "bo", "ship", "it"].includes(word)),
      chrome: own,
      undeclared: own.filter((word) => !DECLARED_WORDS.includes(word)),
      unmarked,
    };
  };
  const deletedLine = {
    author: ["alice"],
    chrome: ["deleted", "by"],
    undeclared: [],
    unmarked: [],
  };
  const alice: Actor = { id: "alice", kind: "user" };
  const shown: Record<string, unknown> = {};

  for (const folded of [false, true]) {
    const view = renderRow(
      deletedTurn(alice, folded ? { held: 1 } : {}),
      folded ? { body: false, expanded: false, folded: 1 } : { body: false }
    );
    try {
      const words = view.container.querySelector(
        folded ? "[data-node-first-line]" : "[data-node-words]"
      );
      shown[folded ? "folded" : "whole"] = chrome(words?.querySelector("[data-post-deleted]"));
    } finally {
      view.unmount();
    }
  }
  const edited = renderRow(
    node({
      at: "2026-11-05T12:00:00Z",
      editedAt: "2026-11-05T13:00:00Z",
      id: "m-1",
      type: "message",
    }),
    { author: { kind: "person", name: "alice", reader: false }, body: false }
  );
  try {
    shown.edited = chrome(edited.container.querySelector("[data-node-edited]"));
  } finally {
    edited.unmount();
  }
  const under = (line: ParentLine) =>
    renderRow(
      node({ id: "plan-md#b-t1", parentLine: line, text: "Stand it up.", type: "plan_task" }),
      {
        body: false,
      }
    );
  const deletedParent = under({
    deletedAt: DELETED_AT,
    deletedBy: alice,
    id: "comment-1",
    reference: "dispatch://CORE-1/comment/comment-1",
    text: `Deleted by alice · ${DELETED_AT}`,
    type: "comment",
  });
  try {
    shown.deletedParent = chrome(
      deletedParent.container.querySelector("[data-node-parent-line] [data-post-deleted]")
    );
  } finally {
    deletedParent.unmount();
  }
  const editedParent = under({
    editedAt: "2026-11-05T13:00:00Z",
    id: "message-1",
    reference: "dispatch://CORE-1/message/message-1",
    text: "Ship it.",
    type: "message",
  });
  try {
    shown.editedParent = chrome(editedParent.container.querySelector("[data-node-parent-line] a"));
  } finally {
    editedParent.unmount();
  }
  const bo: Actor = { id: "bo", kind: "user" };
  const markedChips: NodeChip[] = [
    {
      answered: true,
      deletedAt: DELETED_AT,
      deletedBy: bo,
      gone: false,
      reading: { words: "Deleted by bo" },
      ref: "dispatch://CORE-1/comment/c-deleted",
    },
    {
      answered: true,
      editedAt: "2026-11-05T13:00:00Z",
      gone: false,
      reading: { cited: { author: alice }, words: "Ship it." },
      ref: "dispatch://CORE-1/message/m-edited",
    },
  ];
  const chips = renderRow(
    node({ chips: markedChips, id: "comment-9", text: "Read these.", type: "comment" }),
    { body: false, published: publishedChips(markedChips) }
  );
  try {
    const [deletedChip, editedChip] = [...chips.container.querySelectorAll("[data-chip-name]")];
    shown.deletedChip = chrome(deletedChip);
    shown.editedChip = chrome(editedChip);
  } finally {
    chips.unmount();
  }

  expect(shown).toEqual({
    deletedChip: {
      author: ["bo"],
      chrome: ["deleted", "by"],
      undeclared: [],
      unmarked: [],
    },
    deletedParent: deletedLine,
    edited: { author: [], chrome: ["edited"], undeclared: [], unmarked: [] },
    editedChip: { author: ["alice"], chrome: ["edited"], undeclared: [], unmarked: [] },
    editedParent: { author: ["ship", "it"], chrome: ["edited"], undeclared: [], unmarked: [] },
    folded: deletedLine,
    whole: deletedLine,
  });
});

test("a typed node draws its kind as one tag at the right, and a turn draws none", () => {
  const at = `${new Date().getFullYear()}-11-05T12:00:00Z`;
  const drawn = (type: NodeType, more: Partial<TreeNode> = {}) => {
    const view = renderRow(
      node({ at, id: `${type}-1`, text: "Words of the node.", type, ...more })
    );
    try {
      const tag = view.container.querySelector("[data-node-tag]");
      return {
        afterWords: tag === null || tag.closest("[data-node-margin]") !== null,
        tag: tag?.textContent ?? null,
        token: tag?.querySelector("svg")?.getAttribute("data-glyph") ?? null,
        time: view.container.querySelector("[data-node-time]")?.textContent ?? null,
      };
    } finally {
      view.unmount();
    }
  };
  expect(drawn("requirement", { statement: true })).toEqual({
    afterWords: true,
    tag: NODE_TYPE_NAMES.requirement,
    time: "5 Nov",
    token: "requirement",
  });
  expect(drawn("check")).toMatchObject({ tag: NODE_TYPE_NAMES.check, token: "check" });
  expect(drawn("comment")).toMatchObject({ tag: null, time: "5 Nov" });
  expect(drawn("message")).toMatchObject({ tag: null });
});

test("a plan's requirement row reads requirement with no statement mark, and a spec's reads as a statement", () => {
  const drawn = (id: string, more: Partial<TreeNode>) => {
    const view = renderRow(
      node({ id, text: "The page draws no raw source.", type: "requirement", ...more })
    );
    try {
      const tag = view.container.querySelector("[data-node-margin] [data-node-tag]");
      const dot = view.container.querySelector("[data-node-bullet] i");
      return {
        bullet: dot?.classList.contains(pageKindBullet.statement) ?? null,
        colour: tag?.classList.contains(pageKindTag.statement) ?? null,
        tag: tag?.textContent ?? null,
        token: tag?.querySelector("svg")?.getAttribute("data-glyph") ?? null,
      };
    } finally {
      view.unmount();
    }
  };
  expect(drawn("plan-md#b-r1", {}), "a plan's requirement row drew a statement's mark").toEqual({
    bullet: false,
    colour: false,
    tag: BLOCK_TYPE_NAMES.requirement,
    token: null,
  });
  expect(
    drawn("spec-md#b-r1", { statement: true }),
    "a spec's requirement row did not draw a statement"
  ).toEqual({
    bullet: true,
    colour: true,
    tag: NODE_TYPE_NAMES.requirement,
    token: "requirement",
  });
});

test("a reading row draws its own word and shape, in an agent's grey", () => {
  const drawn = (type: NodeType) => {
    const view = renderRow(node({ id: `spec#b-${type}`, text: "Keep the rail.", type }));
    try {
      const tag = view.container.querySelector("[data-node-margin] [data-node-tag]");
      const dot = view.container.querySelector("[data-node-bullet] i");
      return {
        agentBullet: dot?.classList.contains(pageKindBullet.agent) ?? null,
        agentTag: tag?.classList.contains(pageKindTag.agent) ?? null,
        shape: tag?.querySelector("svg path")?.getAttribute("d") ?? null,
        tag: tag?.textContent ?? null,
        token: tag?.querySelector("svg")?.getAttribute("data-glyph") ?? null,
      };
    } finally {
      view.unmount();
    }
  };
  const reading = drawn("reading");
  expect(reading).toMatchObject({
    agentBullet: true,
    agentTag: true,
    tag: NODE_TYPE_NAMES.reading,
    token: "reading",
  });
  for (const type of ["ask", "decision"] as const) {
    expect(drawn(type), `the ${type} drew an agent's grey`).toMatchObject({
      agentBullet: false,
      agentTag: false,
    });
  }
  const shapes = Object.keys(GLYPH_NAMES)
    .filter((token) => token !== GLYPH_TOKENS.types.reading)
    .map((token) => {
      const view = render(<NodeGlyph token={token} />);
      try {
        return view.container.querySelector("path")?.getAttribute("d") ?? null;
      } finally {
        view.unmount();
      }
    });
  expect(shapes.length).toBeGreaterThan(0);
  expect(shapes, "another shape the page draws is a reading's").not.toContain(reading.shape);
});

test("a folded branch draws its first line and its count, and its focus its words", () => {
  const text = "The page draws the whole issue in one reading. Nothing is lost on the way.";
  const folded = node({ held: 3, id: "comment-1", text, type: "comment" });
  const shut = renderRow(folded, { body: false, expanded: false, folded: 3 });
  try {
    expect(shut.container.querySelector("[data-node-first-line]")?.textContent).toBe(
      "The page draws the whole issue in one reading."
    );
    expect(shut.container.querySelector("[data-node-count]")?.textContent).toBe(
      `3 ${CONTROL_LABELS.folded_rows}`
    );
    expect(shut.container.querySelector("[data-node-words]")).toBeNull();
    expect(shut.getByRole("button", { name: CONTROL_LABELS.unfold })).toBeDefined();
  } finally {
    shut.unmount();
  }
  const focused = renderRow(folded, { body: true, expanded: false, folded: 3 });
  try {
    expect(focused.container.querySelector("[data-node-first-line]")).toBeNull();
    expect(
      focused.container.querySelector("[data-node-words] [data-author-text]")?.textContent
    ).toBe(text);
    expect(
      focused.container.querySelector("[data-node-words] [data-node-count]")?.textContent,
      "a focused folded branch no longer says how many rows it hides"
    ).toBe(`3 ${CONTROL_LABELS.folded_rows}`);
  } finally {
    focused.unmount();
  }
});

function readingOf(markdown: string): DisplayTree {
  const tree = displayTree(markdown);
  if (tree === undefined) throw new Error(`the engine read no tree of "${markdown}"`);
  return tree;
}

function readsOf(view: { queryClient: QueryClient }, reference: string): unknown[] {
  const id = reference.replace("dispatch://", "");
  return view.queryClient
    .getQueryCache()
    .getAll()
    .map((query) => query.queryKey)
    .filter((key) => JSON.stringify(key).includes(id.split("/")[0] ?? id));
}

test("a folded branch's line reads a reference as its target's name, and as its author's words until it resolves", async () => {
  const address = "dispatch://CORE-1/spec#b-r1";
  const text = `Read ${address} before the rows. Then the rest.`;
  const folded = node({ held: 1, id: "comment-1", text, tree: readingOf(text), type: "comment" });
  const shut = renderRow(folded, {
    body: false,
    expanded: false,
    folded: 1,
    published: publishedNames(new Map(), { asked: [address] }),
  });
  try {
    const line = () => shut.container.querySelector("[data-node-first-line]")?.textContent;
    await waitFor(() => expect(line()).toBe(`Read ${address} before the rows.`));
    expect(readsOf(shut, address), "the line read a target the page is reading").toEqual([]);
    act(() => shut.publish(publishedNames(new Map([[address, "Draw the rows"]]))));
    await waitFor(() => expect(line()).toBe("Read Draw the rows before the rows."));
    expect(readsOf(shut, address)).toEqual([]);
  } finally {
    shut.unmount();
  }
});

test("a folded branch's line is cut again over a name that lands after it is drawn", async () => {
  const address = "dispatch://CORE-1/spec#b-r1";
  const name = "Stand the harness up before rows";
  const sentence = (reference: string) =>
    `Read ${reference} and then keep every one of the rows on the page as it draws them.`;
  const text = `${sentence(address)} Then the rest.`;
  expect(sentence(address).length).toBeLessThanOrEqual(FIRST_LINE_LIMIT);
  expect(sentence(name).length).toBeGreaterThan(FIRST_LINE_LIMIT);
  const folded = node({ held: 1, id: "comment-1", text, tree: readingOf(text), type: "comment" });
  const shut = renderRow(folded, {
    body: false,
    expanded: false,
    folded: 1,
    published: publishedNames(new Map(), { asked: [address] }),
  });
  try {
    const line = () => shut.container.querySelector("[data-node-first-line]")?.textContent ?? "";
    await waitFor(() => expect(line()).toBe(sentence(address)));
    act(() => shut.publish(publishedNames(new Map([[address, name]]))));
    await waitFor(() => expect(line().endsWith("…")).toBe(true));
    const kept = line().slice(0, -1);
    expect(kept.startsWith(`Read ${name} `)).toBe(true);
    expect(kept.length).toBeLessThanOrEqual(FIRST_LINE_LIMIT);
    expect(sentence(name).startsWith(kept), "the line was not cut from the named words").toBe(true);
    expect(sentence(name).charAt(kept.length), "the line was cut through a word").toBe(" ");
  } finally {
    shut.unmount();
  }
});

test("a numbered step keeps its number in a chip and in a folded line", async () => {
  const chips: NodeChip[] = [
    {
      answered: true,
      gone: false,
      label: "Needs",
      reading: { taskComments: WHOLE_TEXT, tree: readingOf("1. Stand the harness up.") },
      ref: "dispatch://CORE-1/artifact/plan-md#b-t1",
    },
    {
      answered: true,
      gone: false,
      reading: {
        taskComments: WHOLE_TEXT,
        tree: readingOf("2. Stand the harness up and read the rows"),
      },
      ref: "dispatch://CORE-1/artifact/plan-md#b-t3",
    },
  ];
  const view = renderRow(
    node({ chips, id: "plan-md#b-t2", text: "Draw the rows.", type: "plan_task" }),
    { body: false, published: publishedChips(chips) }
  );
  try {
    await waitFor(() =>
      expect(
        [...view.container.querySelectorAll("[data-node-chip]")].map((chip) => chip.textContent)
      ).toEqual(["Needs 1. Stand the harness up.", "2. Stand the harness up and…"])
    );
  } finally {
    view.unmount();
  }
  const text = "1. Stand the harness up. Run it.";
  const shut = renderRow(
    node({ held: 1, id: "plan-md#b-t1", text, tree: readingOf(text), type: "plan_task" }),
    { body: false, expanded: false, folded: 1 }
  );
  try {
    await waitFor(() =>
      expect(shut.container.querySelector("[data-node-first-line]")?.textContent).toBe(
        "1. Stand the harness up."
      )
    );
  } finally {
    shut.unmount();
  }
});

test("a plain line beside a chip reads the chip's target by the name a link reads, not the chip's cut", async () => {
  const target = "dispatch://CORE-1/comment/c9";
  const whole = "Hold the deploy until the plan lands and the gate is green";
  const author: Actor = { id: "release-planner@example.test", kind: "user" };
  const citation = `CORE-1 · comment by ${author.id}`;
  const chip: NodeChip = {
    answered: true,
    gone: false,
    reading: { cited: { author }, taskComments: WHOLE_TEXT, tree: readingOf(whole) },
    ref: target,
  };
  const words = `Wait on ${target} first.`;
  const view = renderRow(
    node({
      chips: [chip],
      id: "plan-md#b-t1",
      parentLine: {
        id: "spec#b-r2",
        reference: "dispatch://CORE-1/spec#b-r2",
        text: words,
        tree: readingOf(words),
        type: "requirement",
      },
      text: "Draw the rows.",
      type: "plan_task",
    }),
    { body: false, published: publishedChips([chip]) }
  );
  try {
    await waitFor(() => {
      expect(view.container.querySelector("[data-node-parent-line] a")?.textContent).toBe(
        `Wait on ${citation} first.`
      );
      expect(view.container.querySelector("[data-chip-name]")?.textContent).toBe(
        nodeRowChip.chipWords(citation)
      );
    });
    expect(nodeRowChip.chipWords(citation)).not.toBe(citation);
  } finally {
    view.unmount();
  }
});

test("a two-paragraph block reads alike in a plain line and a link, and its chip reads its heading", async () => {
  const block = "dispatch://CORE-2/spec#b-r1";
  const text = "## Keep it\n\nKeep the model pure, and draw every row from the one tree it builds.";
  const title = "Keep it Keep the model pure, and draw every row from the one…";
  const reads = {
    issue: issueDetails(),
    targets: [{ gone: false, kind: "block", name: text, ref: block, text_tree: readingOf(text) }],
  } satisfies IssueTreeReads;
  const chip = treeContext(reads).chipOf(block);
  const words = `Serve ${block} first.`;
  const view = renderRow(
    node({
      chips: [chip],
      id: "plan-md#b-t1",
      parentLine: {
        id: "spec#b-r2",
        reference: "dispatch://CORE-1/spec#b-r2",
        text: words,
        tree: readingOf(words),
        type: "requirement",
      },
      text: "Draw the rows.",
      type: "plan_task",
    }),
    { body: false, published: { ...targetNaming(reads), asked: new Set([block]) } }
  );
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: {
      ...graphNodeFields(),
      block_id: "r1",
      document: "dispatch://CORE-2/spec",
      id: "CORE-2/spec#r1",
      issue_key: "CORE-2",
      kind: "block",
      project: "CORE",
      ref: block,
      text,
      text_tree: readingOf(text),
    },
  });
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-2",
    project: "CORE",
    status: "in_progress",
    title: "Drain the queue",
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const body = render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={words} />
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    await within(body.container).findByRole("link", { name: title });
    await waitFor(() => {
      expect(view.container.querySelector("[data-node-parent-line] a")?.textContent).toBe(
        `Serve ${title} first.`
      );
      expect(view.container.querySelector("[data-chip-name]")?.textContent).toBe("Keep it");
    });
  } finally {
    getReferences.mockRestore();
    getIssueSummary.mockRestore();
    body.unmount();
    view.unmount();
  }
});

test("a whole document reads alike in a plain line and a link, and by the page's word in every chip", async () => {
  const spec = `dispatch://${KEY}/spec`;
  const notes = `dispatch://${KEY}/artifact/notes-md`;
  const decisions = `dispatch://${KEY}/artifact/decisions-md`;
  const title = "Draw one ordered body";
  const notesFile = { ...artifact("artifact-notes", "notes-md"), name: "notes.md" };
  const decisionsFile = { ...artifact("artifact-decisions", "decisions-md"), name: "decisions.md" };
  const issue = issueDetails();
  const held = (issue.artifacts ?? []).filter((one) => one.id !== decisionsFile.id);
  const reads = {
    issue: { ...issue, artifacts: [...held, notesFile, decisionsFile], title },
    targets: [
      { gone: false, kind: "artifact", name: "spec.md", ref: spec },
      { gone: false, kind: "artifact", name: notesFile.name, ref: notes },
      { gone: false, kind: "artifact", name: decisionsFile.name, ref: decisions },
    ],
  } satisfies IssueTreeReads;
  const context = treeContext(reads);
  const words = `Read ${spec}, ${notes} and ${decisions} first.`;
  const view = renderRow(
    node({
      chips: [context.chipOf(spec), context.chipOf(notes), context.chipOf(decisions)],
      id: "plan-md#b-t1",
      parentLine: {
        id: "spec#b-r2",
        reference: `dispatch://${KEY}/spec#b-r2`,
        text: words,
        tree: readingOf(words),
        type: "requirement",
      },
      text: words,
      tree: readingOf(words),
      type: "plan_task",
    }),
    {
      body: false,
      published: { ...targetNaming(reads), asked: new Set([spec, notes, decisions]) },
    }
  );
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [notesFile, decisionsFile].map((file) => ({
      id: file.id,
      kind: "doc",
      latest_version: 1,
      name: file.name,
      primary: false,
      slug: file.slug,
    })),
    key: KEY,
    project: "CORE",
    status: "todo",
    title,
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const body = render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={words} />
      </MemoryRouter>
    </QueryClientProvider>
  );
  const pageWords = [PRESET_NAMES.spec, NODE_TYPE_NAMES.document, NODE_TYPE_NAMES.document];
  const inWords = (reference: string) =>
    view.container.querySelector(`[data-node-words] a[data-row-reference="${reference}"]`)
      ?.textContent;
  try {
    for (const name of [title, notesFile.name, decisionsFile.name]) {
      await within(body.container).findByRole("link", { name });
    }
    await waitFor(() => {
      expect(view.container.querySelector("[data-node-parent-line] a")?.textContent).toBe(
        `Read ${title}, ${notesFile.name} and ${decisionsFile.name} first.`
      );
      expect([inWords(spec), inWords(notes), inWords(decisions)]).toEqual(pageWords);
      expect(
        [...view.container.querySelectorAll("[data-chip-name]")].map((chip) => chip.textContent)
      ).toEqual(pageWords);
    });
  } finally {
    getIssueSummary.mockRestore();
    body.unmount();
    view.unmount();
  }
});

test("another issue's spec reads alike in a line the page feeds, a line's own read and a link, and by the page's word in every chip", async () => {
  const other = "dispatch://CORE-9";
  const spec = `${other}/spec`;
  const title = "Other issue title";
  const words = `Wait for ${spec} to be approved.`;
  const issue = issueDetails();
  const reads = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tie = shaped(spec);
  const made = decision("d1", {
    links: [{ ...tie, to: { ...tie.to, kind: "artifact" } }],
    text: words,
  });
  reads.setQueryData(["whoami"], { kind: "user", login: "alice" });
  reads.setQueryData(["issue", KEY, "coverage"], {
    gaps: [],
    has_plan: false,
    issue: KEY,
    requirements: [],
    spec_artifact_id: "",
  });
  reads.setQueryData(["issue", KEY, "results"], {
    checks: [],
    issue: KEY,
    verification_artifact_id: "",
  });
  reads.setQueryData(["decisions", KEY], decisionsRead([made]));
  for (const queryKey of [
    ["asks", KEY],
    ["comments", KEY],
    ["issue-messages", KEY],
  ]) {
    reads.setQueryData(queryKey, []);
  }
  for (const id of treeDocumentIds(issue)) reads.setQueryData(["artifact", id, "blocks"], []);
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockImplementation(
    async (refs) => ({
      targets: refs.flatMap((ref): ReferenceTarget[] => {
        if (ref === spec) return [{ gone: false, kind: "artifact", name: "spec.md", ref }];
        return ref === other ? [{ gone: false, kind: "issue", name: title, ref }] : [];
      }),
    })
  );
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-9",
    project: "CORE",
    status: "todo",
    title,
  });
  const page = renderHook(() => useIssueTree(issue), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={reads}>{children}</QueryClientProvider>
    ),
  });
  const drawn: RenderResult[] = [];
  try {
    await waitFor(() => expect(page.result.current.namesHeld).toBe(true));
    const { published, root } = page.result.current;
    const row = node({
      chips: nodesInOrder(root).find((one) => one.type === "decision")?.chips ?? [],
      id: "plan-md#b-t1",
      parentLine: {
        id: "spec#b-r2",
        reference: `dispatch://${KEY}/spec#b-r2`,
        text: words,
        tree: readingOf(words),
        type: "requirement",
      },
      text: words,
      tree: readingOf(words),
      type: "plan_task",
    });
    const fed = renderRow(row, { body: false, published });
    const own = renderRow(row, { body: false });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const body = render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <MarkdownBody taskComments={WHOLE_TEXT} markdown={words} />
        </MemoryRouter>
      </QueryClientProvider>
    );
    drawn.push(fed, own, body);
    await within(body.container).findByRole("link", { name: title });
    await waitFor(() => {
      expect(
        [fed, own].map(
          (view) => view.container.querySelector("[data-node-parent-line] a")?.textContent
        ),
        "the line the page's read feeds, then a line's own read"
      ).toEqual([`Wait for ${title} to be approved.`, `Wait for ${title} to be approved.`]);
      expect(
        fed.container.querySelector(`[data-node-words] a[data-row-reference="${spec}"]`)
          ?.textContent
      ).toBe(NODE_TYPE_NAMES.document);
      expect(
        [...fed.container.querySelectorAll("[data-chip-name]")].map((chip) => chip.textContent)
      ).toEqual([NODE_TYPE_NAMES.document]);
    });
  } finally {
    getReferenceTargets.mockRestore();
    getIssueSummary.mockRestore();
    for (const view of drawn) view.unmount();
    page.unmount();
  }
});

test("before the page's read answers, a chip names another issue's spec as a document and its own issue's as the Spec", async () => {
  const other = "dispatch://CORE-9/spec";
  const own = `dispatch://${KEY}/spec`;
  const words = `Wait for ${other} and ${own}.`;
  const view = renderRow(
    node({
      chips: [other, own].map((ref): NodeChip => ({ answered: false, gone: false, ref })),
      id: "plan-md#b-t1",
      source: { document: "artifact-plan", id: "artifact-plan", issue: KEY, kind: "artifact" },
      text: words,
      tree: readingOf(words),
      type: "plan_task",
    }),
    { body: false, published: publishedNames(new Map(), { asked: [other, own] }) }
  );
  try {
    await waitFor(() => {
      expect(
        [other, own].map(
          (ref) =>
            view.container.querySelector(`[data-node-words] a[data-row-reference="${ref}"]`)
              ?.textContent
        ),
        "a chip in place"
      ).toEqual([NODE_TYPE_NAMES.document, PRESET_NAMES.spec]);
      expect(
        [...view.container.querySelectorAll("[data-chip-name]")].map((chip) => chip.textContent),
        "a tie's chip"
      ).toEqual([NODE_TYPE_NAMES.document, PRESET_NAMES.spec]);
    });
  } finally {
    view.unmount();
  }
});

test("a parent line is its parent's projected first line, a reference in it read by its target's name", async () => {
  const address = "dispatch://CORE-1/spec#b-r1";
  const words = `Serve ${address} first. Then the rest.`;
  const view = renderRow(
    node({
      id: "plan-md#b-t1",
      parentLine: {
        id: "spec#b-r2",
        reference: "dispatch://CORE-1/spec#b-r2",
        text: words,
        tree: readingOf(words),
        type: "requirement",
      },
      text: "Draw the rows.",
      type: "plan_task",
    }),
    { body: false, published: publishedNames(new Map([[address, "The rows hold"]])) }
  );
  try {
    await waitFor(() =>
      expect(view.container.querySelector("[data-node-parent-line] a")?.textContent).toBe(
        "Serve The rows hold first."
      )
    );
  } finally {
    view.unmount();
  }
  const empty = renderRow(
    node({
      id: "comment-2",
      parentLine: { id: "ask-1", text: "", type: "ask" },
      text: "Keep one reading.",
      type: "comment",
    }),
    { body: false }
  );
  try {
    expect(
      empty.container.querySelector("[data-node-parent-line]")?.lastElementChild?.textContent
    ).toBe(NODE_TYPE_NAMES.ask);
  } finally {
    empty.unmount();
  }
});

test("an answered ask draws the answer in its own row, word for word", () => {
  const paragraphs = [
    "The preset row keeps its labels above that width.",
    "Below it, one control.",
  ];
  const text = paragraphs.join("\n\n");
  const asked = node({
    answer: {
      at: "2026-11-06T00:00:00Z",
      by: { id: "alice", kind: "user" },
      selected: ["1280 px"],
      text,
    },
    id: "ask-1",
    options: [{ description: "Where the rail fits.", label: "1280 px" }, { label: "1024 px" }],
    state: "answered",
    text: "At which width does the identity block condense?",
    type: "ask",
  });
  const planner: Author = { kind: "agent", name: "Planner", reader: false };
  const view = renderRow(asked, { answerer: "alice", author: planner });
  try {
    const rows = view.container.querySelectorAll("[data-node-row]");
    expect(rows.length).toBe(1);
    const line = view.container.querySelector("[data-node-answer]");
    expect(line?.querySelector("[data-page-chrome]")?.textContent).toBe("Answer");
    expect(line?.querySelector("[data-answer-author]")?.textContent).toBe("alice");
    expect(line?.querySelector("[data-answer-author] svg")?.getAttribute("data-glyph")).toBe(
      "author-person"
    );
    const words = line?.querySelector("[data-answer-text]");
    expect([...(words?.querySelectorAll("p") ?? [])].map((one) => one.textContent)).toEqual(
      paragraphs
    );
    expect(words?.textContent).toBe(paragraphs.join(""));
    expect(
      [...view.container.querySelectorAll("[data-node-option]")].map((one) => [
        one.getAttribute("data-node-option"),
        one.textContent,
      ])
    ).toEqual([
      ["chosen", "●1280 px — Where the rail fits."],
      ["", "○1024 px"],
    ]);
    expect(view.container.querySelector("[data-node-author]")?.textContent).toBe("Planner");
  } finally {
    view.unmount();
  }
});

test("an answer drawn through the renderer reads word for word, its text and its choices", async () => {
  const paragraphs = [
    "The preset row keeps its labels above that width.",
    "Below it, one control, and the rail folds.",
  ];
  const text = paragraphs.join("\n\n");
  const selected = ["1280 px, the rail fits", "Keep the labels"];
  const asked = node({
    answer: {
      at: "2026-11-06T00:00:00Z",
      by: { id: "alice", kind: "user" },
      selected,
      selectedTrees: selected.map((one) => {
        const tree = displayTree(one);
        if (tree === undefined) throw new Error("the warmed engine reads every option");
        return tree;
      }),
      text,
      textTree: displayTree(text),
    },
    id: "ask-1",
    state: "answered",
    text: "At which width does the identity block condense?",
    type: "ask",
  });
  const view = renderRow(asked, { answerer: "alice" });
  try {
    const answer = view.container.querySelector("[data-node-answer]");
    await waitFor(() => {
      const drawn = [...(answer?.querySelectorAll("[data-answer-text] p") ?? [])];
      expect(
        drawn.map((one) => one.textContent),
        "each paragraph of the answer is the paragraph stored"
      ).toEqual(paragraphs);
    });
    expect(
      [...(answer?.querySelectorAll("[data-answer-choice]") ?? [])].map((one) => one.textContent),
      "each chosen option is the name the answer took"
    ).toEqual(selected);
    expect(
      answer?.querySelector("[data-answer-choice] .dispatch-markdown"),
      "a choice is drawn by the renderer"
    ).not.toBeNull();
  } finally {
    view.unmount();
  }
});

test("a decision the model marks unsure says so in one word", () => {
  const unsure = (marked: boolean) => {
    const view = renderRow(
      node({ id: "spec#b-d3", type: "decision", ...(marked ? { unsure: true } : {}) })
    );
    try {
      return view.container.querySelector("[data-node-unsure]")?.textContent ?? null;
    } finally {
      view.unmount();
    }
  };
  expect(unsure(true)).toBe("Unsure");
  expect(unsure(false)).toBeNull();
});

function drawnGap(drawn: TreeNode): { chip: string | undefined; line: string | undefined } {
  const view = renderRow(drawn);
  try {
    return {
      chip: view.container.querySelector("[data-gap]")?.textContent ?? undefined,
      line: [...view.container.querySelectorAll("[data-node-body] p")]
        .map((paragraph) => paragraph.textContent ?? "")
        .find((text) => text.endsWith(".")),
    };
  } finally {
    view.unmount();
  }
}

test("a check whose citation names no statement says so, in words", () => {
  const gaps: GapKind[] = ["serves_not_requirement"];
  expect(drawnGap(node({ gaps, id: "verification-md#b-c1", type: "check" }))).toEqual({
    chip: "Not a statement",
    line: "What this says it serves is not a statement.",
  });
});

test("a plan task nobody asked for says so, in words", () => {
  const gaps: GapKind[] = ["nobody_asked"];
  expect(drawnGap(node({ gaps, id: "plan-md#b-t9", type: "plan_task" }))).toEqual({
    chip: "No reason given",
    line: "This task names no statement it serves and nothing a person asked for.",
  });
});

function FocusableRow({ drawn }: { drawn: TreeNode }): ReactNode {
  const [focused, setFocused] = useState(false);
  return (
    <NodeRow
      author={NOBODY_RECORDED}
      body
      context={false}
      focused={focused}
      isClosed={false}
      level={1}
      node={drawn}
      onFocus={() => setFocused(true)}
      onPin={() => {}}
      onToggle={() => {}}
      ownAnswer={false}
      pinned={false}
      rowKey="row"
      tabStop={false}
    />
  );
}

test("a press inside a row does not scroll the page under it, and a key's focus still does", async () => {
  const user = userEvent.setup();
  const scrollBy = spyOn(window, "scrollBy").mockImplementation(() => {});
  const box = spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue(
    new DOMRect(0, -24, 400, 300)
  );
  const drawn = node({ id: "comment-1", type: "comment" });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const draw = () =>
    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <FocusableRow drawn={drawn} />
        </MemoryRouter>
      </QueryClientProvider>
    );
  const pressed = draw();
  try {
    const words = pressed.container.querySelector("[data-node-words]");
    if (words === null) throw new Error("the row draws no words");
    await user.pointer({ keys: "[MouseLeft>]", target: words });
    expect(
      pressed.container.querySelector("[data-node-row]")?.contains(document.activeElement)
    ).toBe(true);
    expect(scrollBy, "the press scrolled the page under the pointer").not.toHaveBeenCalled();
    await user.pointer({ keys: "[/MouseLeft]" });
  } finally {
    pressed.unmount();
  }
  const keyed = draw();
  try {
    const row = keyed.container.querySelector<HTMLElement>("[data-node-row]");
    act(() => row?.focus());
    expect(scrollBy, "a key's focus no longer brings the row on screen").toHaveBeenCalledTimes(1);
  } finally {
    keyed.unmount();
    box.mockRestore();
    scrollBy.mockRestore();
  }
});

const MARKED = "## Store the notices\n\nA **decided** thing.\n\n- one `code` item";

function drawnWords(view: RenderResult) {
  const words = view.container.querySelector("[data-node-words]");
  return {
    bold: words?.querySelector("strong")?.textContent,
    code: words?.querySelector("code")?.textContent,
    item: words?.querySelector("li")?.textContent,
    symbols: /\*\*|##|`/u.test(view.container.querySelector("[data-node-row]")?.textContent ?? ""),
  };
}

const MARKED_DRAWN = {
  bold: "decided",
  code: "code",
  item: "one code item",
  symbols: false,
};

test("a decision whose text holds bold draws no literal asterisks", () => {
  const decision = node({
    id: "spec#b-d1",
    text: MARKED,
    tree: displayTree(MARKED),
    type: "decision",
  });
  const view = renderRow(decision);
  try {
    expect(drawnWords(view)).toEqual(MARKED_DRAWN);
  } finally {
    view.unmount();
  }
  const folded = renderRow({ ...decision, held: 1 }, { body: false, expanded: false, folded: 1 });
  try {
    expect(folded.container.querySelector("[data-node-first-line]")?.textContent).toBe(
      "Store the notices"
    );
  } finally {
    folded.unmount();
  }
});

test("an ask, a comment and a message draw the server's reading of their text", () => {
  for (const [type, id] of [
    ["ask", "ask-1"],
    ["comment", "comment-1"],
    ["message", "message-1"],
  ] as const) {
    const view = renderRow(node({ id, text: MARKED, tree: displayTree(MARKED), type }));
    try {
      expect({ type, ...drawnWords(view) }).toEqual({ type, ...MARKED_DRAWN });
    } finally {
      view.unmount();
    }
  }
});

test("a node whose read sends no reading of its text draws its bold words in a strong, with no asterisks", () => {
  const view = renderRow(
    node({ id: "spec#b-r1", text: "Ship the **bold** words.", type: "requirement" })
  );
  try {
    const words = view.container.querySelector("[data-node-words]");
    expect(words?.querySelector("strong")?.textContent).toBe("bold");
    expect(words?.textContent).toBe("Ship the bold words.");
  } finally {
    view.unmount();
  }
});

test("a node whose read sends no reading of its text draws a worded link as its words, with none of its markdown", async () => {
  const view = renderRow(
    node({ id: "comment-1", text: "[my words](dispatch://role/reviewer)", type: "comment" }),
    { parties: { role: "reviewer" } }
  );
  try {
    const words = view.container.querySelector("[data-node-words]");
    const link = await waitFor(() => {
      const found = words?.querySelector("a");
      expect(found?.textContent).toBe("my words");
      return found;
    });
    expect(link?.getAttribute("href")).toBe("/agents?role=reviewer");
    expect(words?.textContent).toBe("my words");
  } finally {
    view.unmount();
  }
});

test("a node whose read sends no reading of its text draws nothing while the engine loads, and its characters once the load fails", async () => {
  const load = Promise.withResolvers<void>();
  const loaded = spyOn(markdownEngine, "loadedEngine").mockReturnValue(undefined);
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer").mockReturnValue(load.promise);
  try {
    const text = "Ship the **bold** words.";
    const view = renderRow(node({ id: "spec#b-r1", text, type: "requirement" }));
    try {
      const words = () => view.container.querySelector("[data-node-words]")?.textContent;
      expect(words(), "the row drew its words while the engine was loading").toBe("");
      await act(async () => {
        load.reject(new Error("the engine's chunk did not load"));
      });
      await waitFor(() => expect(words()).toBe(text));
    } finally {
      view.unmount();
    }
  } finally {
    loaded.mockRestore();
    warm.mockRestore();
  }
});

test("a table and a code block in a row's words each scroll sideways on their own", () => {
  const text = "| One | Two |\n| --- | --- |\n| 1 | 2 |\n\n```\nconst wide = true;\n```";
  const sheet = wordsScrollSheet();
  try {
    document.head.append(sheet);
    const view = renderRow(
      node({ id: "notes-md#b-n1", text, tree: displayTree(text), type: "callout" })
    );
    try {
      const words = view.container.querySelector("[data-node-words]");
      const pre = words?.querySelector("pre");
      const scrollBox = words?.querySelector("[data-markdown-table-scroll]");
      const table = scrollBox?.querySelector("table");
      if (pre == null || scrollBox == null || table == null)
        throw new Error("the row's words draw no code block or framed table");
      const codeStyle = getComputedStyle(pre);
      expect([codeStyle.display, codeStyle.maxWidth, codeStyle.overflowX]).toEqual([
        "block",
        "100%",
        "auto",
      ]);
      const scrollStyle = getComputedStyle(scrollBox);
      expect([scrollStyle.maxWidth, scrollStyle.overflowX]).toEqual(["100%", "auto"]);
      const tableStyle = getComputedStyle(table);
      expect([tableStyle.display, tableStyle.overflow]).toEqual(["table", "visible"]);
    } finally {
      view.unmount();
    }
  } finally {
    sheet.remove();
  }
});

test("out of the tab order, a focused row's code block and table keep their tab stop, named, and an unfocused row's do not", () => {
  const text = "| One | Two |\n| --- | --- |\n| 1 | 2 |\n\n```\nconst wide = true;\n```";
  const sheet = wordsScrollSheet();
  document.head.append(sheet);
  const sizes = installResizeObserver();
  const restore = overflowing(
    "[data-node-words] pre, [data-node-words] [data-markdown-table-scroll]"
  );
  const drawn = (focused: boolean) => {
    const view = renderRow(
      node({ id: "notes-md#b-n1", text, tree: displayTree(text), type: "callout" }),
      { body: false, focused }
    );
    try {
      const words = view.container.querySelector("[data-node-words]");
      const pre = words?.querySelector("pre");
      const scrollBox = words?.querySelector("[data-markdown-table-scroll]");
      const table = scrollBox?.querySelector("table");
      if (pre == null || scrollBox == null || table == null)
        throw new Error("the row's words draw no code block or framed table");
      sizes.resize(scrollBox);
      expect(view.container.querySelectorAll(`[${KEPT_SCROLLER}]`)).toHaveLength(focused ? 2 : 0);
      expect(table.hasAttribute("tabindex")).toBe(false);
      expect(table.hasAttribute("aria-label")).toBe(false);
      return [pre, scrollBox].map((scroller) => ({
        kept: scroller.hasAttribute(KEPT_SCROLLER),
        label: scroller.getAttribute("aria-label"),
        role: scroller.getAttribute("role"),
        tabIndex: scroller.getAttribute("tabindex"),
      }));
    } finally {
      view.unmount();
    }
  };
  try {
    expect(drawn(true)).toEqual([
      { kept: true, label: SCROLLER_LABELS.code, role: "region", tabIndex: "0" },
      { kept: true, label: SCROLLER_LABELS.table, role: "region", tabIndex: "0" },
    ]);
    expect(drawn(false)).toEqual([
      { kept: false, label: null, role: null, tabIndex: "-1" },
      { kept: false, label: null, role: null, tabIndex: "-1" },
    ]);
  } finally {
    restore();
    sizes.restore();
    sheet.remove();
  }
});

test("a decision whose text quotes a typed block draws none of its source lines", async () => {
  const text = "It names the statement.\n\n:::requirement{#r1}\nThe page draws no raw source.\n:::";
  for (const tree of [undefined, displayTree(text)]) {
    const view = renderRow(
      node({
        id: "spec#b-d1",
        text,
        type: "decision",
        ...(tree === undefined ? {} : { tree }),
      })
    );
    try {
      await waitFor(() => {
        const words = view.container.querySelector("[data-node-words]")?.textContent ?? "";
        expect(words).toContain("The page draws no raw source.");
        expect(words).not.toContain(":::");
      });
    } finally {
      view.unmount();
    }
  }
});

test("the links a row's words draw are out of the tab order", async () => {
  const text =
    "Read [the notes](https://example.com/notes) and [the plan](https://example.com/plan).";
  const view = renderRow(node({ id: "comment-1", text, tree: displayTree(text), type: "comment" }));
  try {
    await waitFor(() => {
      const links = [...view.container.querySelectorAll<HTMLElement>("[data-node-words] a[href]")];
      expect(links.length).toBe(2);
      expect(links.map((link) => link.tabIndex)).toEqual([-1, -1]);
    });
  } finally {
    view.unmount();
  }
});

test("a chip names its target by its first words and never by an address", async () => {
  const chips: NodeChip[] = [
    {
      answered: true,
      gone: false,
      reading: { words: "The page draws the whole issue in one reading and nothing is lost." },
      ref: "dispatch://CORE-1/spec#b-r2",
    },
    { answered: false, gone: false, ref: "dispatch://CORE-1/artifact/plan-md#b-t4" },
    { answered: true, gone: true, ref: "dispatch://CORE-1/spec#b-r9" },
    {
      answered: true,
      gone: false,
      label: "Needs",
      reading: { words: "Add the routes." },
      ref: "dispatch://CORE-1/artifact/plan-md#b-t1",
    },
  ];
  const view = renderRow(
    node({ chips, id: "spec#b-d1", text: "Keep one reading.", type: "decision" }),
    { body: false, published: publishedChips(chips) }
  );
  try {
    const drawn = () => [...view.container.querySelectorAll("[data-node-chip]")];
    await waitFor(() =>
      expect(drawn().map((chip) => chip.textContent)).toEqual([
        "The page draws the whole issue…",
        CONTROL_LABELS.target_gone,
        "Needs Add the routes.",
      ])
    );
    for (const chip of drawn()) {
      const name = chip.querySelector("[data-chip-name]")?.textContent ?? "";
      expect(name.length, `"${name}" is longer than a chip's 32 characters`).toBeLessThanOrEqual(
        32
      );
    }
    const row = view.container.querySelector("[data-node-row]")?.textContent ?? "";
    expect(row).not.toContain("dispatch://");
    expect(row).not.toMatch(/CORE-1 (spec|plan-md)/u);
    const trail = view.container.querySelector("[data-node-trail]");
    expect(trail?.parentElement?.hasAttribute("data-node-words")).toBe(true);
    expect(trail?.previousElementSibling?.textContent).toBe("Keep one reading.");
    expect(drawn()[0]?.querySelector("a")?.getAttribute("href")).toBe("/issues/CORE-1/spec#b-r2");
  } finally {
    view.unmount();
  }
});

test("a needs chip of a default task, which no page draws, draws the reference as written", () => {
  const needed: NodeChip = {
    answered: false,
    gone: false,
    label: "needs",
    ref: "dispatch://CORE-1/tasks/default/change",
  };
  const view = renderRow(
    node({ chips: [needed], id: "plan#b-t1", text: "Draw the panel.", type: "plan_task" }),
    { body: false, published: publishedChips([needed]) }
  );
  try {
    const chip = view.container.querySelector("[data-node-chip]");
    expect(chip?.textContent).toBe("needs dispatch://CORE-1/tasks/default/change");
    expect(chip?.querySelector("a")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a chip of an ambiguous short reference draws the reference as written, not as deleted", () => {
  const ambiguous: NodeChip = {
    ambiguous: true,
    answered: true,
    gone: true,
    ref: "dispatch://CORE-1/comment/c1",
  };
  const view = renderRow(
    node({
      chips: [ambiguous],
      id: "spec#b-d1",
      text: "Keep one reading.",
      type: "decision",
    }),
    { body: false, published: publishedChips([ambiguous]) }
  );
  try {
    const chip = view.container.querySelector("[data-node-chip]");
    expect(chip?.textContent).toBe("dispatch://CORE-1/comment/c1");
    expect(chip?.querySelector("a"), "an ambiguous reference is a link to one target").toBeNull();
  } finally {
    view.unmount();
  }
});

test("a chip names a deleted post by its citation then its deleted line, and an edited one by its citation then edited", async () => {
  await warmMarkdownRenderer();
  const words = "Hold the deploy until the plan lands and the reviewer signs off";
  const chips: NodeChip[] = [
    {
      answered: true,
      deletedAt: DELETED_AT,
      deletedBy: UNTITLED,
      gone: false,
      reading: {
        cited: { author: { id: "alice", kind: "user" } },
        words: `Deleted by ${actorLabelText(UNTITLED)}`,
      },
      ref: "dispatch://CORE-1/comment/c-deleted",
    },
    {
      answered: true,
      editedAt: "2026-11-05T13:00:00Z",
      gone: false,
      reading: { cited: { author: { id: "alice", kind: "user" } }, words },
      ref: "dispatch://CORE-1/message/m-edited",
    },
  ];
  const view = renderRow(node({ chips, id: "comment-9", text: "Read these.", type: "comment" }), {
    body: false,
    published: publishedChips(chips),
  });
  try {
    const drawn = () =>
      [...view.container.querySelectorAll("[data-node-chip]")].map((chip) => chip.textContent);
    await waitFor(() =>
      expect(drawn()).toEqual([
        `CORE-1 · comment by alice · Deleted by ${CONTROL_LABELS.unnamed_author}`,
        "CORE-1 · message by alice · edited",
      ])
    );
    const drawnChips = [...view.container.querySelectorAll("[data-node-chip]")];
    expect(drawnChips[0]?.querySelector("a [data-post-deleted]")?.className).toContain("italic");
    expect(drawnChips[1]?.querySelector("[data-post-deleted]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a chip naming a deleted document draws the deleted line, not the word for a document", async () => {
  await warmMarkdownRenderer();
  const notes = `dispatch://${KEY}/artifact/notes-md`;
  const standing = `dispatch://${KEY}/artifact/release-md`;
  const reads = {
    issue: issueDetails(),
    targets: [
      {
        deleted_at: DELETED_AT,
        deleted_by: UNTITLED,
        gone: false,
        kind: "artifact",
        name: "notes.md",
        ref: notes,
      },
      { gone: false, kind: "artifact", name: "release.md", ref: standing },
    ],
  } satisfies IssueTreeReads;
  const context = treeContext(reads);
  const chips = [context.chipOf(notes), context.chipOf(standing)];
  expect(chips[0]?.deletedAt).toBe(DELETED_AT);
  const view = renderRow(node({ chips, id: "comment-9", text: "Read these.", type: "comment" }), {
    body: false,
    published: { ...targetNaming(reads), asked: new Set([notes, standing]) },
  });
  try {
    const drawn = () =>
      [...view.container.querySelectorAll("[data-node-chip]")].map((chip) => chip.textContent);
    await waitFor(() =>
      expect(drawn()).toEqual([
        `Deleted by ${CONTROL_LABELS.unnamed_author}`,
        NODE_TYPE_NAMES.document,
      ])
    );
    const drawnChips = [...view.container.querySelectorAll("[data-node-chip]")];
    expect(drawnChips[0]?.querySelector("a [data-post-deleted]")?.className).toContain("italic");
    expect(drawnChips[1]?.querySelector("[data-post-deleted]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a deleted post's chip cut inside the name after Deleted by keeps the deleted line's italic and its page-chrome mark", async () => {
  await warmMarkdownRenderer();
  const title = "legion-infra-1523-implementer";
  const by: Actor = {
    id: "2b3c4d5e-1111-4222-8333-444455556666",
    kind: "session",
    origin: { session_title: title },
  };
  expect(nodeRowChip.chipWords(`Deleted by ${title}`)).toBe("Deleted by legion-infra-1523-im…");
  const chips: NodeChip[] = [
    {
      answered: true,
      deletedAt: DELETED_AT,
      deletedBy: by,
      gone: false,
      reading: {
        cited: { author: { id: "alice", kind: "user" } },
        words: `Deleted by ${actorLabelText(by)}`,
      },
      ref: "dispatch://CORE-1/comment/c-deleted",
    },
  ];
  const view = renderRow(node({ chips, id: "comment-9", text: "Read these.", type: "comment" }), {
    body: false,
    published: publishedChips(chips),
  });
  try {
    await waitFor(() =>
      expect(view.container.querySelector("[data-chip-name] [data-post-deleted]")).not.toBeNull()
    );
    const name = view.container.querySelector("[data-chip-name]");
    const line = name?.querySelector("[data-post-deleted]");
    expect({
      italic: line?.classList.contains("italic"),
      line: line?.textContent,
      words: wordsByMark(name),
    }).toEqual({
      italic: true,
      line: "CORE-1 · comment by alice · Deleted by legion-infra-1523-im…",
      words: {
        author: ["core", "1", "comment", "by", "alice", "legion", "infra", "1523", "im"],
        chrome: ["deleted", "by"],
        unmarked: [],
      },
    });
  } finally {
    view.unmount();
  }
});

const TITLED_SESSION = "5d6e7f8a-1111-4222-8333-444455556666";
const TITLED_AGENT = {
  roles: [],
  session_id: TITLED_SESSION,
  title: "Bo",
} as unknown as Agent;

test("a chip names a cited post's author by the title the registry gives them", async () => {
  const author: Actor = { id: TITLED_SESSION, kind: "session" };
  const chips: NodeChip[] = [
    {
      answered: true,
      gone: false,
      reading: { cited: { author }, words: "Hold the deploy." },
      ref: "dispatch://CORE-1/comment/c-9",
    },
  ];
  const view = renderRow(node({ chips, id: "comment-9", text: "Read these.", type: "comment" }), {
    body: false,
    parties: { session: TITLED_AGENT },
    published: publishedChips(chips),
  });
  try {
    await waitFor(() =>
      expect(view.container.querySelector("[data-chip-name]")?.textContent).toBe(
        "CORE-1 · comment by Bo"
      )
    );
  } finally {
    view.unmount();
  }
});

test("a deleted post's chip reads its citation then its deleted line, its actor named as the page names one", async () => {
  const by: Actor = { id: TITLED_SESSION, kind: "session" };
  const chips: NodeChip[] = [
    {
      answered: true,
      deletedAt: DELETED_AT,
      deletedBy: by,
      gone: false,
      reading: {
        cited: { author: { id: "alice", kind: "user" } },
        words: `Deleted by ${actorLabelText(by)}`,
      },
      ref: "dispatch://CORE-1/comment/c-deleted",
    },
  ];
  const view = renderRow(node({ chips, id: "comment-9", text: "Read these.", type: "comment" }), {
    body: false,
    parties: { session: TITLED_AGENT },
    published: publishedChips(chips),
  });
  try {
    await waitFor(() =>
      expect(view.container.querySelector("[data-chip-name]")?.textContent).toBe(
        "CORE-1 · comment by alice · Deleted by Bo"
      )
    );
    const line = view.container.querySelector("[data-chip-name] [data-post-deleted]");
    expect(line?.textContent).toBe("CORE-1 · comment by alice · Deleted by Bo");
    expect(line?.classList.contains("italic")).toBe(true);
  } finally {
    view.unmount();
  }
});

const AGENT_SESSION = "7c0f3a52-5d0e-4b8e-9a51-2f4d6c8e1b90";
const AGENT_CHIP: NodeChip = {
  answered: true,
  gone: false,
  ref: `dispatch://agent/${AGENT_SESSION}`,
};

const PLANNER = { roles: [], session_id: AGENT_SESSION, title: "Planner" } as unknown as Agent;

const PERSON_REFERENCE = "dispatch://person/alice@example.com";

test("a chip naming a person draws its words with no link, beside an agent's chip that links", async () => {
  const view = renderRow(
    node({
      chips: [{ answered: true, gone: false, ref: PERSON_REFERENCE }, AGENT_CHIP],
      id: "decisions-md#b-d1",
      text: "Keep one reading.",
      type: "decision",
    }),
    { body: false, parties: { login: "alice@example.com", session: PLANNER } }
  );
  try {
    await waitFor(() =>
      expect(view.container.querySelectorAll("[data-node-chip]")).toHaveLength(2)
    );
    const [person, agent] = view.container.querySelectorAll("[data-node-chip]");
    expect(person?.textContent).toBe("alice@example.com");
    expect(person?.querySelector("a"), "a person's chip links to a page no one shows").toBeNull();
    expect(agent?.textContent).toBe("Planner");
    expect(agent?.querySelector("a")?.getAttribute("href")).toBe(`/agents/${AGENT_SESSION}/live`);
  } finally {
    view.unmount();
  }
});

test("a parent line naming a person draws its words with no link, beside an agent's chip that links", async () => {
  const view = renderRow(
    node({
      chips: [AGENT_CHIP],
      id: "comment-1",
      parentLine: {
        id: "person-alice",
        reference: PERSON_REFERENCE,
        text: "alice@example.com",
        type: "comment",
      },
      text: "Keep one reading.",
      type: "comment",
    }),
    { body: false, parties: { session: PLANNER } }
  );
  try {
    const parent = view.container.querySelector("[data-node-parent-line]");
    await waitFor(() => expect(parent?.textContent).toContain("alice@example.com"));
    expect(parent?.querySelector("a"), "a person's parent line is a link").toBeNull();
    await waitFor(() =>
      expect(
        view.container.querySelector("[data-node-chip] a")?.getAttribute("href"),
        "the agent's chip on the same row is no link to its live view"
      ).toBe(`/agents/${AGENT_SESSION}/live`)
    );
  } finally {
    view.unmount();
  }
});

test("a chip in a node's words draws its target's plain words, a numbered step's number kept", async () => {
  const target = "dispatch://CORE-1/artifact/plan-md#b-t1";
  const text = `It follows ${target}.`;
  const published: PublishedReferences = {
    ambiguous: new Set(),
    asked: new Set([target]),
    deleted: new Map(),
    edited: new Set(),
    gone: new Set(),
    readings: new Map([
      [
        target,
        { taskComments: WHOLE_TEXT, tree: readingOf("1. Stand the harness up and read the rows") },
      ],
    ]),
    statuses: new Map(),
    unnamed: new Set(),
  };
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  for (const key of [
    ["asks", KEY],
    ["comments", KEY],
    ["issue-messages", KEY],
  ]) {
    queryClient.setQueryData(key, []);
  }
  const view = render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <ReferenceNamesProvider>
          <Named published={published}>
            <ProvidersSlot issue={issueDetails()} route={{ key: KEY, kind: "issue" }}>
              <RowText markdown={text} tree={readingOf(text)} />
            </ProvidersSlot>
          </Named>
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    await waitFor(() => {
      const chip = view.container.querySelector(`a[data-row-reference="${target}"]`);
      expect(chip?.textContent).toBe("1. Stand the harness up and…");
    });
  } finally {
    view.unmount();
  }
});

test("an ambiguous short reference in a node's words is drawn as written with no link, and a gone one keeps its link", async () => {
  const written = "dispatch://CORE-1/spec#b-1a2b3c4d";
  const gone = "dispatch://CORE-1/spec#b-9f8e7d6c";
  const text = `It follows ${written} and ${gone}.`;
  const published = publishedNames(new Map(), {
    ambiguous: new Set([written]),
    gone: new Set([gone]),
  });
  for (const tree of [readingOf(text), undefined]) {
    const drawn = tree === undefined ? "from the page's parse" : "from their reading";
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <ReferenceNamesProvider>
            <Named published={published}>
              <RowText markdown={text} {...(tree === undefined ? {} : { tree })} />
            </Named>
          </ReferenceNamesProvider>
        </MemoryRouter>
      </QueryClientProvider>
    );
    try {
      await waitFor(() =>
        expect(
          view.container.querySelector(`a[data-row-reference="${gone}"]`)?.textContent,
          `the gone reference drawn ${drawn} lost its link or its author's words`
        ).toBe(gone)
      );
      expect(
        view.container.querySelector(`a[data-row-reference="${written}"]`),
        `the ambiguous reference drawn ${drawn} is a link`
      ).toBeNull();
      expect(view.container.textContent).toContain(`It follows ${written} and ${gone}.`);
    } finally {
      view.unmount();
    }
  }
});

test("a node's words name an edited post with its mark, and a deleted one by its deleted line", async () => {
  const edited = "dispatch://CORE-1/comment/c-edited";
  const deleted = "dispatch://CORE-1/message/m-deleted";
  const text = `See ${edited} and ${deleted}.`;
  const editedWords = "Hold the deploy until the plan lands and the reviewer signs off";
  const names = new Map([
    [edited, editedWords],
    [deleted, ""],
  ]);
  const cited = new Map([
    [edited, { author: UNTITLED }],
    [deleted, { author: UNTITLED }],
  ]);
  const deletions = new Map([[deleted, { at: DELETED_AT, by: UNTITLED }]]);
  const marked = new Set([edited]);
  const unnamed = CONTROL_LABELS.unnamed_author;
  for (const tree of [displayTree(text), undefined]) {
    const drawn = tree === undefined ? "as stored" : "from their reading";
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <NoTooltips>
            <ReferenceNamesProvider>
              <Named
                published={publishedNames(names, { cited, deleted: deletions, edited: marked })}
              >
                <RowText markdown={text} {...(tree === undefined ? {} : { tree })} />
              </Named>
            </ReferenceNamesProvider>
          </NoTooltips>
        </MemoryRouter>
      </QueryClientProvider>
    );
    try {
      const link = (reference: string) =>
        view.container.querySelector(`a[data-row-reference="${reference}"]`);
      await waitFor(() =>
        expect(link(edited)?.textContent, drawn).toBe(`CORE-1 · comment by ${unnamed} · edited`)
      );
      const gone = link(deleted);
      expect(gone?.textContent, drawn).toBe(
        `CORE-1 · message by ${unnamed} · Deleted by ${unnamed}`
      );
      expect(
        gone?.matches("[data-post-deleted]") === true ||
          gone?.querySelector("[data-post-deleted]") !== null,
        `the deleted post drawn ${drawn} is not in the deleted line's italic`
      ).toBe(true);
      expect(link(edited)?.querySelector("[data-post-deleted]"), drawn).toBeNull();
    } finally {
      view.unmount();
    }
  }
});

function Where(): ReactNode {
  const at = useLocation();
  const how = useNavigationType();
  return <output data-how={how} data-where="">{`${at.pathname}${at.hash}`}</output>;
}

function drawWordsAt(
  at: string,
  text: string,
  tree: DisplayTree | undefined,
  names: ReadonlyMap<string, string>,
  parties: Parties = {}
) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  knowParties(queryClient, parties);
  const published = publishedNames(names);
  const view = render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[at]}>
        <ReferenceNamesProvider>
          <Named published={published}>
            <RowText markdown={text} {...(tree === undefined ? {} : { tree })} />
            <Where />
          </Named>
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const place = () => view.container.querySelector("[data-where]");
  return {
    click(link: Element | null, init: MouseEventInit = {}): boolean {
      let left = false;
      const stop = (event: Event) => {
        left = !event.defaultPrevented;
        event.preventDefault();
      };
      document.addEventListener("click", stop);
      try {
        act(() => {
          link?.dispatchEvent(
            new MouseEvent("click", { bubbles: true, cancelable: true, ...init })
          );
        });
      } finally {
        document.removeEventListener("click", stop);
      }
      return left;
    },
    how: () => place()?.getAttribute("data-how"),
    view,
    where: () => place()?.textContent,
  };
}

test("a reference in a row's words is followed in place on a plain click", async () => {
  const target = "dispatch://CORE-1/spec#b-r1";
  const text = `It follows ${target}.`;
  const names = new Map([[target, "Draw the rows."]]);
  for (const tree of [undefined, displayTree(text)]) {
    const drawn = drawWordsAt("/issues/CORE-1", text, tree, names);
    try {
      const link = await waitFor(() => {
        const found = drawn.view.container.querySelector(`a[data-row-reference="${target}"]`);
        expect(found?.textContent).toBe("Draw the rows.");
        return found;
      });
      expect(drawn.click(link, { ctrlKey: true }), "a click with a key held was stopped").toBe(
        true
      );
      expect(drawn.where(), "a click with a key held was followed in place").toBe("/issues/CORE-1");
      expect(drawn.click(link), "a plain click was left to load the page").toBe(false);
      expect(drawn.where()).toBe("/issues/CORE-1/spec#b-r1");
      expect(drawn.how()).toBe("PUSH");
    } finally {
      drawn.view.unmount();
    }
  }
});

test("a link in a row's words to a path the server answers is left to the browser", async () => {
  const text = "Read [the issue](/api/v1/issues/CORE-1) as JSON.";
  const drawn = drawWordsAt("/issues/CORE-1", text, displayTree(text), new Map());
  try {
    const link = await waitFor(() => {
      const found = drawn.view.container.querySelector('a[href="/api/v1/issues/CORE-1"]');
      expect(found).not.toBeNull();
      return found;
    });
    expect(drawn.click(link), "the router followed a path the server answers").toBe(true);
    expect(drawn.where()).toBe("/issues/CORE-1");
  } finally {
    drawn.view.unmount();
  }
});

test("a link in a row's words to the address the reader is at replaces it", async () => {
  const target = "dispatch://CORE-1/spec#b-r1";
  const text = `It follows ${target}.`;
  const drawn = drawWordsAt(
    "/issues/CORE-1/spec#b-r1",
    text,
    undefined,
    new Map([[target, "Draw the rows."]])
  );
  try {
    const link = await waitFor(() => {
      const found = drawn.view.container.querySelector(`a[data-row-reference="${target}"]`);
      expect(found).not.toBeNull();
      return found;
    });
    expect(drawn.click(link)).toBe(false);
    expect(drawn.where()).toBe("/issues/CORE-1/spec#b-r1");
    expect(drawn.how(), "a link to the reader's own place pushed a second entry").toBe("REPLACE");
  } finally {
    drawn.view.unmount();
  }
});

test("a role in words whose read sent no reading reads as its token and links to its agents", async () => {
  const role = "dispatch://role/reviewer";
  const drawn = drawWordsAt("/issues/CORE-1", `Ask ${role} to look.`, undefined, new Map(), {
    role: "reviewer",
  });
  try {
    const link = await waitFor(() => {
      const found = drawn.view.container.querySelector(`a[data-row-reference="${role}"]`);
      expect(found?.textContent, "the role is not drawn by its token").toBe("reviewer");
      return found;
    });
    expect(link?.getAttribute("href")).toBe("/agents?role=reviewer");
    expect(drawn.view.container.textContent).not.toContain("dispatch://");
  } finally {
    drawn.view.unmount();
  }
});

function layOut(
  height: number,
  words: (element: HTMLElement) => number = () => height
): () => void {
  const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
  Object.defineProperty(HTMLElement.prototype, "scrollHeight", {
    configurable: true,
    get(this: HTMLElement) {
      return words(this);
    },
  });
  const box = spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue(
    new DOMRect(0, 0, 600, height)
  );
  return () => {
    if (own === undefined) Reflect.deleteProperty(HTMLElement.prototype, "scrollHeight");
    else Object.defineProperty(HTMLElement.prototype, "scrollHeight", own);
    box.mockRestore();
  };
}

test("more is drawn on a cut row and never beside words a body draws whole", async () => {
  const text = Array.from({ length: 3000 }, (_unused, at) => `word${at + 1}`).join(" ");
  const long = node({ id: "message-1", text, type: "message" });
  const planner: Author = { kind: "agent", name: "Planner", reader: false };
  const restore = layOut(9600);
  const near = installIntersectionObserver();
  try {
    const cut = renderRow(long, { author: planner, body: false });
    try {
      await measureNearWords(near);
      expect(cut.container.querySelector("[data-node-more]")?.textContent).toBe(
        `${CONTROL_LABELS.read_more} · 2,955 ${CONTROL_LABELS.read_more_words}`
      );
      expect(cut.container.querySelector<HTMLElement>("[data-node-words]")?.style.maxHeight).toBe(
        "144px"
      );
    } finally {
      cut.unmount();
    }
    const open = renderRow(long, { author: planner, body: true });
    try {
      await measureNearWords(near);
      expect(
        open.container.querySelector("[data-node-more]"),
        "a row whose body is open still draws more"
      ).toBeNull();
      expect(open.container.querySelector<HTMLElement>("[data-node-words]")?.style.maxHeight).toBe(
        ""
      );
    } finally {
      open.unmount();
    }
    const statement = renderRow(node({ id: "spec#b-r1", text, type: "requirement" }), {
      body: false,
    });
    try {
      await measureNearWords(near);
      expect(statement.container.querySelector("[data-node-more]")).not.toBeNull();
    } finally {
      statement.unmount();
    }
    const person = renderRow(node({ id: "comment-1", text, type: "comment" }), {
      author: { kind: "person", name: "bob", reader: false },
      body: false,
    });
    try {
      await measureNearWords(near);
      expect(person.container.querySelector("[data-node-more]")).toBeNull();
    } finally {
      person.unmount();
    }
  } finally {
    near.restore();
    restore();
  }
});

const LONG_WORDS = Array.from({ length: 3000 }, (_unused, at) => `word${at + 1}`).join(" ");

async function redrawnInView({
  first,
  next,
  relaidOut,
  words,
}: {
  readonly first: TreeNode;
  readonly next: TreeNode;
  readonly relaidOut?: () => void;
  readonly words: (element: HTMLElement) => number;
}): Promise<{ cutBefore: boolean; maxHeight: string | undefined; more: string | undefined }> {
  const restore = layOut(9600, words);
  const near = installIntersectionObserver();
  try {
    const row = renderRow(first, { body: false });
    try {
      await measureNearWords(near);
      if (relaidOut !== undefined) {
        relaidOut();
        await measureNearWords(near);
      }
      const cutBefore = row.container.querySelector("[data-node-more]") !== null;
      const frames: FrameRequestCallback[] = [];
      const frame = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
        frames.push(callback);
        return frames.length;
      });
      try {
        await act(async () => {
          row.redraw(next);
        });
        return {
          cutBefore,
          maxHeight: row.container.querySelector<HTMLElement>("[data-node-words]")?.style.maxHeight,
          more: row.container.querySelector("[data-node-more]")?.textContent ?? undefined,
        };
      } finally {
        frame.mockRestore();
      }
    } finally {
      row.unmount();
    }
  } finally {
    near.restore();
    restore();
  }
}

test("a row in view whose words arrive after it is drawn cut before the page is painted", async () => {
  const statement = { id: "spec#b-r1", type: "requirement" } as const;
  const drawn = await redrawnInView({
    first: node({ ...statement, text: "" }),
    next: node({ ...statement, text: LONG_WORDS, tree: displayTree(LONG_WORDS) }),
    words: (element) => ((element.textContent ?? "").trim() === "" ? 0 : 9600),
  });
  expect(drawn.cutBefore, "a row with no words was cut").toBe(false);
  expect(drawn.more, "the words that arrived were drawn whole in view").toBe(
    `${CONTROL_LABELS.read_more} · 2,955 ${CONTROL_LABELS.read_more_words}`
  );
  expect(drawn.maxHeight).toBe("144px");
});

test("a row held whole in view stays whole when a later read draws the same words anew", async () => {
  const statement = { id: "spec#b-r1", text: LONG_WORDS, type: "requirement" } as const;
  const reading = displayTree(LONG_WORDS);
  let run = 120;
  const drawn = await redrawnInView({
    first: node({ ...statement, tree: reading }),
    next: node({ ...statement, tree: structuredClone(reading) }),
    relaidOut: () => {
      run = 9600;
    },
    words: () => run,
  });
  expect(drawn.cutBefore, "the batch cut a row in view").toBe(false);
  expect(drawn.more, "a new reading of the same words cut the row held whole in view").toBe(
    undefined
  );
  expect(drawn.maxHeight).toBe("");
});

test("a row whose reference takes its name after it is measured is measured again", async () => {
  const address = "dispatch://CORE-1/spec#b-r1";
  const text = `${LONG_WORDS} Read ${address} first.`;
  const said = node({ id: "message-1", text, tree: readingOf(text), type: "message" });
  const planner: Author = { kind: "agent", name: "Planner", reader: false };
  const restore = layOut(9600, (element) =>
    (element.textContent ?? "").includes("Draw the rows") ? 9600 : 120
  );
  const near = installIntersectionObserver();
  try {
    const row = renderRow(said, {
      author: planner,
      body: false,
      published: publishedNames(new Map(), { asked: [address] }),
    });
    try {
      await measureNearWords(near);
      const words = () => row.container.querySelector<HTMLElement>("[data-node-words]");
      expect(words()?.textContent).toContain(`Read ${NODE_TYPE_NAMES.document} first.`);
      expect(
        row.container.querySelector("[data-node-more]"),
        "the words were cut before the name came"
      ).toBeNull();
      const frames: FrameRequestCallback[] = [];
      const frame = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
        frames.push(callback);
        return frames.length;
      });
      try {
        await act(async () => {
          row.publish(publishedNames(new Map([[address, "Draw the rows"]])));
        });
        expect(words()?.textContent).toContain("Read Draw the rows first.");
        expect(
          row.container.querySelector("[data-node-more]")?.textContent,
          "the row was not measured again when the name ran its words past six lines"
        ).toContain(CONTROL_LABELS.read_more);
        expect(words()?.style.maxHeight).toBe("144px");
      } finally {
        frame.mockRestore();
      }
    } finally {
      row.unmount();
    }
  } finally {
    near.restore();
    restore();
  }
});

test("an option's press keeps the focus, and only a waiting question's are in the waiting colour", async () => {
  const user = userEvent.setup();
  const picked: string[] = [];
  const writer = {
    answer: undefined,
    pick: (_node: TreeNode, label: string) => picked.push(label),
  } as unknown as OutlineWriter;
  const asked = (waiting: boolean) =>
    node({
      id: "ask-1",
      options: [{ description: "Where the rail fits.", label: "1280 px" }, { label: "1024 px" }],
      reference: "dispatch://CORE-1/ask/ask-1",
      state: "open",
      text: "At which width does the identity block condense?",
      type: "ask",
      waiting,
    });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const drawOptions = (waiting: boolean) =>
    render(
      <QueryClientProvider client={queryClient}>
        <NodeOptions body={false} node={asked(waiting)} writer={writer} />
      </QueryClientProvider>
    );
  const view = drawOptions(true);
  try {
    const option = view.container.querySelector<HTMLElement>('[data-pick-option="1024 px"]');
    expect(option).not.toBeNull();
    if (option === null) return;
    await user.pointer({ keys: "[MouseLeft>]", target: option });
    expect(
      view.container.contains(document.activeElement),
      "the press moved the focus into the row"
    ).toBe(false);
    await user.pointer({ keys: "[/MouseLeft]" });
    expect(picked).toEqual(["1024 px"]);
    expect(enterPresses(option), "Enter held on an option").toEqual(ONCE);
    expect(option.parentElement?.className).toContain("text-page-waiting-text");
  } finally {
    view.unmount();
  }
  const other = drawOptions(false);
  try {
    const option = other.container.querySelector<HTMLElement>('[data-pick-option="1024 px"]');
    expect(option?.parentElement?.className).toContain("text-page-quiet");
    expect(option?.parentElement?.className).not.toContain("text-page-waiting-text");
  } finally {
    other.unmount();
  }
});

test("a reference in an option draws no link inside its press, and elsewhere a link in the tab order only with tabStops", async () => {
  const label = "Follow dispatch://CORE-7";
  const asked = node({
    id: "ask-1",
    options: [{ label, labelTree: displayTree(label) }],
    reference: "dispatch://CORE-1/ask/ask-1",
    state: "open",
    text: "Which way does the header go?",
    type: "ask",
    waiting: true,
  });
  const writer = { answer: undefined, pick: () => {} } as unknown as OutlineWriter;
  const drawOptions = (answering: OutlineWriter | undefined, tabStops: boolean) => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(["issue-summary", "CORE-7"], {
      documents: [],
      key: "CORE-7",
      project: "CORE",
      status: "in_progress",
      title: "Draw the header",
    });
    return render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <NodeOptions body={false} node={asked} tabStops={tabStops} writer={answering} />
        </MemoryRouter>
      </QueryClientProvider>
    );
  };
  const name = "CORE-7, In progress, Draw the header";
  const pressable = drawOptions(writer, false);
  try {
    const option = pressable.container.querySelector(`[data-pick-option="${label}"]`);
    if (option === null) throw new Error("the open question draws no option to press");
    const reference = await waitFor(() => {
      const found = option.querySelector('[data-dispatch-ref="dispatch://CORE-7"]');
      expect(found?.getAttribute("aria-label")).toBe(name);
      return found;
    });
    expect(reference?.querySelector('svg[data-status-glyph="in_progress"]')).not.toBeNull();
    expect(reference?.textContent).toBe(" CORE-7");
    expect(option.textContent).not.toContain("Draw the header");
    expect(option.querySelector("a"), "a reference inside the option's press is a link").toBeNull();
  } finally {
    pressable.unmount();
  }
  for (const tabStops of [false, true]) {
    const view = drawOptions(undefined, tabStops);
    try {
      const link = await waitFor(() => {
        const found = view.container.querySelector('[data-node-option] a[href="/issues/CORE-7"]');
        expect(found?.getAttribute("aria-label")).toBe(name);
        expect(found?.textContent).toBe(" CORE-7");
        return found;
      });
      await waitFor(() =>
        expect(
          link?.getAttribute("tabindex"),
          tabStops ? "the link left the tab order" : "the link kept its tab stop"
        ).toBe(tabStops ? null : "-1")
      );
    } finally {
      view.unmount();
    }
  }
});

test("a worded link to an issue in a row's words keeps its words with no status mark, beside a bare address that draws one", async () => {
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Fix the thing",
  });
  const text = "It follows [the warm one](dispatch://CORE-1) and dispatch://CORE-1.";
  const view = renderRow(
    node({ id: "comment-1", text, tree: displayTree(text), type: "comment" }),
    {
      published: {
        ...publishedNames(new Map([["dispatch://CORE-1", "Fix the thing"]])),
        statuses: new Map([["dispatch://CORE-1", "in_progress"]]),
      },
    }
  );
  try {
    const words = () => view.container.querySelector("[data-node-words]");
    const bare = await waitFor(() => {
      const found = words()?.querySelector('a[data-row-reference="dispatch://CORE-1"]');
      expect(found?.getAttribute("aria-label")).toBe("CORE-1, In progress, Fix the thing");
      return found;
    });
    expect(bare?.querySelector('svg[data-status-glyph="in_progress"]')).not.toBeNull();
    expect(bare?.textContent).toBe(" CORE-1");
    await waitFor(() =>
      expect(view.queryClient.getQueryData(["issue-summary", "CORE-1"])).toBeDefined()
    );
    await act(async () => {});
    const worded = Array.from(words()?.querySelectorAll("a") ?? []).find(
      (link) => link.textContent === "the warm one"
    );
    expect(worded, "the row's words draw the worded link as written").toBeDefined();
    expect(worded?.querySelector("svg[data-status-glyph]")).toBeNull();
    expect(worded?.hasAttribute("aria-label")).toBe(false);
    expect(words()?.querySelectorAll("svg[data-status-glyph]")).toHaveLength(1);
  } finally {
    view.unmount();
    summary.mockRestore();
  }
});

function RowOpenedByFocus({ drawn }: { drawn: TreeNode }): ReactNode {
  const [focused, setFocused] = useState(false);
  return (
    <NodeRow
      author={{ kind: "agent", name: "Planner", reader: false }}
      body={focused}
      context={false}
      focused={focused}
      isClosed={false}
      level={1}
      node={drawn}
      onFocus={() => setFocused(true)}
      onPin={() => {}}
      onToggle={() => {}}
      ownAnswer={false}
      pinned={false}
      rowKey="row"
      tabStop
      tabStops
    />
  );
}

test("a press on an option of a closed row picks it and opens the row in one", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  for (const key of [
    ["asks", "CORE-1"],
    ["comments", "CORE-1"],
    ["issue-messages", "CORE-1"],
  ]) {
    queryClient.setQueryData(key, []);
  }
  const asked = node({
    id: "ask-1",
    options: [{ description: "Where the rail fits.", label: "1280 px" }, { label: "1024 px" }],
    reference: "dispatch://CORE-1/ask/ask-1",
    state: "open",
    text: "At which width does the identity block condense?",
    type: "ask",
    waiting: true,
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <NoTooltips>
          <OutlineWriterProvider issueKey="CORE-1" openAsks={[]}>
            <RowOpenedByFocus drawn={asked} />
          </OutlineWriterProvider>
        </NoTooltips>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    expect(view.container.querySelector("[data-node-body]")).toBeNull();
    const option = view.container.querySelector<HTMLElement>('[data-pick-option="1024 px"]');
    if (option === null) throw new Error("the closed row draws no option to press");
    await user.click(option);
    await waitFor(() => {
      expect(
        view.container.querySelector('[data-pick-option="1024 px"]')?.getAttribute("aria-pressed")
      ).toBe("true");
      expect(
        view.container.querySelector("[data-node-body]"),
        "the press picked the option and left the row closed"
      ).not.toBeNull();
    });
  } finally {
    view.unmount();
  }
});

test("a child issue's row draws its title, its facts and its key as the tag", () => {
  const child: IssueChild = {
    active_at: "2026-11-05T12:00:00Z",
    blockers: [],
    external_links: null,
    key: "CORE-2",
    needs: ["CORE-3"],
    status: "backlog",
    subtree_done: 0,
    subtree_total: 0,
    title: "Draw the children in the outline",
  };
  const view = renderRow(node({ child, id: "CORE-2", text: child.title, type: "child_issue" }), {
    body: false,
  });
  try {
    expect(view.container.querySelector("[data-node-words] [data-author-text]")?.textContent).toBe(
      child.title
    );
    expect(view.container.querySelector("[data-child-facts]")?.textContent).toContain("CORE-3");
    const tag = view.container.querySelector("[data-node-margin] [data-node-tag]");
    expect(tag?.textContent).toBe("CORE-2");
    expect(tag?.querySelector("a")?.getAttribute("href")).toBe("/issues/CORE-2");
    expect(view.container.querySelector("[data-node-author]")).toBeNull();
    expect(view.container.querySelector("[data-node-time]")).toBeNull();
  } finally {
    view.unmount();
  }
});

function focusedControls(
  drawn: TreeNode,
  withWriter: boolean,
  ownAnswer = false
): { acts: string[]; copy: boolean } {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  for (const key of [
    ["asks", "CORE-1"],
    ["comments", "CORE-1"],
    ["issue-messages", "CORE-1"],
  ]) {
    queryClient.setQueryData(key, []);
  }
  const row = (
    <NodeRow
      author={{ kind: "person", name: "bob", reader: false }}
      body={false}
      context={false}
      focused
      isClosed={false}
      level={1}
      node={drawn}
      onFocus={() => {}}
      onPin={() => {}}
      onToggle={() => {}}
      ownAnswer={ownAnswer}
      pinned={false}
      rowKey="row"
      tabStop
    />
  );
  const view = render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <NoTooltips>
          {withWriter ? (
            <OutlineWriterProvider issueKey="CORE-1" openAsks={[]}>
              {row}
            </OutlineWriterProvider>
          ) : (
            row
          )}
        </NoTooltips>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    return {
      acts: [...view.container.querySelectorAll("[data-row-act]")].map(
        (act) => act.getAttribute("data-row-act") ?? ""
      ),
      copy: view.container.querySelector("[data-row-copy]") !== null,
    };
  } finally {
    view.unmount();
  }
}

function focusedActs(drawn: TreeNode, withWriter: boolean, ownAnswer = false): string[] {
  return focusedControls(drawn, withWriter, ownAnswer).acts;
}

test("Reply is drawn on each node that takes one, Answer on an open question, and no action without a writer", () => {
  const by = { id: "bob", kind: "user" };
  const turn = (type: "ask" | "comment", id: string, state?: TreeNode["state"]) =>
    node({
      author: by,
      id,
      reference: `dispatch://CORE-1/${type}/${id}`,
      ...(state === undefined ? {} : { state }),
      type,
    });
  expect(focusedActs(turn("comment", "comment-1"), true)).toEqual(["reply"]);
  expect(focusedActs(turn("comment", "message-1"), true)).toEqual(["reply"]);
  expect(focusedActs(turn("ask", "ask-1", "answered"), true)).toEqual(["reply"]);
  expect(focusedActs(turn("ask", "ask-2", "resolved"), true)).toEqual(["reply"]);
  expect(focusedActs(turn("ask", "ask-3", "open"), true)).toEqual(["answer", "reply"]);
  const block = (type: NodeType, id: string) =>
    node({ author: by, id, reference: `dispatch://CORE-1/spec#b-${id}`, type });
  const statement = node({
    id: "spec#b-r1",
    reference: "dispatch://CORE-1/spec#b-r1",
    statement: true,
    type: "requirement",
  });
  expect(focusedActs(statement, true)).toEqual(["reply"]);
  expect(focusedActs(block("check", "c1"), true)).toEqual([]);
  expect(focusedActs(block("decision", "d1"), true)).toEqual([]);
  expect(focusedActs(turn("ask", "ask-4", "open"), false)).toEqual([]);
  expect(focusedActs(turn("comment", "comment-2"), false)).toEqual([]);
});

test("Change answer is drawn on an answered question the reader answered, and on no other", () => {
  const answered = node({
    author: { id: "bob", kind: "user" },
    id: "ask-1",
    reference: "dispatch://CORE-1/ask/ask-1",
    state: "answered",
    type: "ask",
  });
  expect(focusedActs(answered, true, true)).toEqual(["change-answer", "reply"]);
  expect(focusedActs(answered, true, false)).toEqual(["reply"]);
  expect(focusedActs(answered, false, true)).toEqual([]);
});

test("Copy reference is drawn on a focused node with an address, and on none without", () => {
  const comment = (reference?: string) =>
    node({
      author: { id: "bob", kind: "user" },
      id: "comment-1",
      ...(reference === undefined ? {} : { reference }),
      type: "comment",
    });
  expect(focusedControls(comment("dispatch://CORE-1/comment/comment-1"), true).copy).toBe(true);
  expect(focusedControls(comment("dispatch://CORE-1/comment/comment-1"), false).copy).toBe(true);
  expect(focusedControls(comment(), true).copy).toBe(false);
});

test("a deleted comment's or message's focused row draws no Reply, and still Copy reference", () => {
  for (const type of ["comment", "message"] as const) {
    const deleted = deletedTurn(UNTITLED, {
      id: `${type}-1`,
      reference: `dispatch://CORE-1/${type}/${type}-1`,
      type,
    });
    expect(focusedControls(deleted, true), type).toEqual({ acts: [], copy: true });
  }
});

test("while the line's send is out, Answer, an option, Edit and the issue's Reply keep its reply", () => {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  for (const key of [
    ["asks", "CORE-1"],
    ["comments", "CORE-1"],
    ["issue-messages", "CORE-1"],
  ]) {
    queryClient.setQueryData(key, []);
  }
  const reply: ReplyTarget = {
    actor: { id: "bob", kind: "user" },
    excerpt: "Earlier comment",
    id: "comment-1",
    parentKind: "comment",
  };
  const request: SentRequest = {
    anchor: undefined,
    ask: { multiple: false, options: [], urgency: "med" },
    draft: { body: "A reply on its way", replacement: "" },
    edit: undefined,
    kind: "comment",
    owner: { issueKey: "CORE-1", kind: "issue" },
    plainDelivery: "steer",
    replyTo: reply,
    sendKey: "send-1",
  };
  const asked = node({
    id: "ask-1",
    options: [{ label: "1024 px" }],
    reference: "dispatch://CORE-1/ask/ask-1",
    state: "open",
    type: "ask",
  });
  const createComment = spyOn(api, "createComment").mockImplementation(
    () => new Promise<never>(() => {})
  );
  const seen: { writer?: OutlineWriter } = {};
  function Probe(): ReactNode {
    seen.writer = useOutlineWriter();
    return null;
  }
  try {
    act(() => {
      heldSends(queryClient).send(["issue-composer", "CORE-1"], request);
    });
    const view = render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <NoTooltips>
            <OutlineWriterProvider issueKey="CORE-1" openAsks={[]}>
              <Probe />
            </OutlineWriterProvider>
          </NoTooltips>
        </MemoryRouter>
      </QueryClientProvider>
    );
    try {
      expect(seen.writer?.sendKey).toEqual(["issue-composer", "CORE-1"]);
      expect(seen.writer?.reply).toEqual(reply);
      act(() => seen.writer?.pick(asked, "1024 px"));
      act(() => seen.writer?.answerNode(asked));
      act(() => seen.writer?.edit("comment-2", "My own words"));
      act(() => seen.writer?.writeOnIssue());
      act(() => seen.writer?.clear());
      expect(seen.writer?.reply).toEqual(reply);
      expect(seen.writer?.answer).toBeUndefined();
      expect(seen.writer?.editing).toBeUndefined();
    } finally {
      view.unmount();
    }
  } finally {
    createComment.mockRestore();
  }
});

function FocusedRowAt({ below, top }: { below?: number; top: number }): ReactNode {
  const row = useRef<HTMLDivElement | null>(null);
  useRowOnScreen(row, true, below);
  return (
    <div
      ref={(element) => {
        row.current = element;
        if (element !== null) element.getBoundingClientRect = () => new DOMRect(0, top, 320, 24);
      }}
    />
  );
}

test("a focused row under the view row that stays is placed below it, and one below it is left", () => {
  document.documentElement.style.setProperty("scroll-padding-top", "44px");
  const scrollBy = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    const under = render(<FocusedRowAt top={10} />);
    expect(
      scrollBy,
      "the focused row was left under the view row that stays"
    ).toHaveBeenCalledTimes(1);
    expect(scrollBy).toHaveBeenCalledWith(0, 10 - 44 - 8);
    under.unmount();
    scrollBy.mockClear();
    render(<FocusedRowAt top={60} />).unmount();
    expect(scrollBy, "a row already below the view row was scrolled").not.toHaveBeenCalled();
  } finally {
    scrollBy.mockRestore();
    document.documentElement.style.removeProperty("scroll-padding-top");
  }
});

test("a focused row under the view row that stays is placed the step it is given below it", () => {
  document.documentElement.style.setProperty("scroll-padding-top", "44px");
  const scrollBy = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    render(<FocusedRowAt below={20} top={10} />).unmount();
    expect(scrollBy).toHaveBeenCalledTimes(1);
    expect(scrollBy).toHaveBeenCalledWith(0, 10 - 44 - 20);
  } finally {
    scrollBy.mockRestore();
    document.documentElement.style.removeProperty("scroll-padding-top");
  }
});

test("a press on Keep open or Let close leaves the focus where it is", async () => {
  const user = userEvent.setup();
  for (const pinned of [true, false]) {
    const pressed: boolean[] = [];
    const view = render(
      <>
        <button type="button">Held</button>
        <KeepOpen onPin={() => pressed.push(true)} pinned={pinned} tabStops={false} />
      </>
    );
    try {
      const held = view.getByRole("button", { name: "Held" });
      act(() => held.focus());
      const control = view.getByRole("button", {
        name: pinned ? CONTROL_LABELS.let_close : CONTROL_LABELS.keep_open,
      });
      await user.pointer({ keys: "[MouseLeft>]", target: control });
      expect(document.activeElement, `a press on ${control.textContent} took the focus`).toBe(held);
      await user.pointer({ keys: "[/MouseLeft]", target: control });
      expect(pressed, `the press on ${control.textContent} did nothing`).toEqual([true]);
      expect(document.activeElement).toBe(held);
    } finally {
      view.unmount();
    }
  }
});

test("Keep open is the shared text button in the page's palette, and a held Enter presses it once", async () => {
  const user = userEvent.setup();
  const pressed: boolean[] = [];
  const view = render(<KeepOpen onPin={() => pressed.push(true)} pinned={false} tabStops={true} />);
  try {
    const control = view.getByRole("button", { name: CONTROL_LABELS.keep_open });
    expect(control.hasAttribute("data-design-focus")).toBe(true);
    expect(control.getAttribute("data-palette")).toBe("page");
    expect(control.textContent, "the row's keys read these words").toBe(CONTROL_LABELS.keep_open);
    await user.tab();
    expect(control).toHaveFocus();
    await user.keyboard("{Enter>3/}");
    expect(pressed, "a held Enter pinned the row and let it go again").toEqual([true]);
  } finally {
    view.unmount();
  }
});

test("a row's Copy reference is the shared text button in the page's palette, and a press leaves the focus on the row", async () => {
  const user = userEvent.setup();
  const view = renderRow(
    node({
      author: { id: "bob", kind: "user" },
      id: "comment-1",
      reference: "dispatch://CORE-1/comment/comment-1",
      type: "comment",
    }),
    { focused: true }
  );
  try {
    const copy = view.getByRole("button", { name: CONTROL_LABELS.copy_reference });
    expect(copy.hasAttribute("data-design-focus")).toBe(true);
    expect(copy.getAttribute("data-palette")).toBe("page");
    expect(copy.hasAttribute("data-row-copy")).toBe(true);
    expect(copy.tabIndex, "a row's act is a Tab stop where the page's keys reach it").toBe(-1);
    const row = view.container.querySelector<HTMLElement>("[data-node-row]");
    act(() => row?.focus());
    expect(document.activeElement).toBe(row);
    await user.pointer({ keys: "[MouseLeft>]", target: copy });
    expect(document.activeElement, "a press on Copy reference took the focus").toBe(row);
    await user.pointer({ keys: "[/MouseLeft]", target: copy });
    expect(await view.findByText(ANSWER_LINES.copied)).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("NodeFacts shows Copy failed and not Copied when copying a command fails", async () => {
  const user = userEvent.setup();
  const restoreCopy = stubFailedCopy();
  const view = renderRow(
    node({
      facts: [{ draw: "command", name: "run", value: "bun run test:web" }],
      id: "check-1",
      type: "check",
    })
  );
  try {
    await user.click(view.getByRole("button", { name: CONTROL_LABELS.copy_command }));
    expect(await view.findByText(ANSWER_LINES.copy_failed)).toBeInTheDocument();
    expect(view.queryByText(ANSWER_LINES.copied)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restoreCopy();
  }
});

test("the Copy beside a command is the shared button, drawn in the page's palette", () => {
  const view = renderRow(
    node({
      facts: [{ draw: "command", name: "run", value: "bun run test:web" }],
      id: "check-1",
      type: "check",
    })
  );
  try {
    const copy = view.getByRole("button", { name: CONTROL_LABELS.copy_command });
    expect(copy.getAttribute("data-palette")).toBe("page");
    expect(copy.hasAttribute("data-design-focus")).toBe(true);
    expect(copy.textContent).toBe(CONTROL_LABELS.copy);
  } finally {
    view.unmount();
  }
});

test("NodeRow Copy reference shows Copy failed and not Copied when copying fails", async () => {
  const user = userEvent.setup();
  const restoreCopy = stubFailedCopy();
  const view = renderRow(
    node({
      author: { id: "bob", kind: "user" },
      id: "comment-1",
      reference: "dispatch://CORE-1/comment/comment-1",
      type: "comment",
    }),
    { focused: true }
  );
  try {
    await user.click(view.getByRole("button", { name: CONTROL_LABELS.copy_reference }));
    expect(await view.findByText(ANSWER_LINES.copy_failed)).toBeInTheDocument();
    expect(view.queryByText(ANSWER_LINES.copied)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restoreCopy();
  }
});
