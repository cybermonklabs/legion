// INFRA-6706 R2 and R3. Every label kind and every label surface names its target from the page's
// one batched names read (`referenceNameQuery`, `GET /api/v1/reference-targets?leading_blocks=true`)
// and reads no record of its own, drawing the exact words, marks and thumbnail the base drew.
import { afterEach, beforeAll, describe, expect, jest, spyOn, test } from "bun:test";
import type { EditorReferences } from "@legion/proof-editor";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  // biome-ignore lint/style/noRestrictedImports: hover-intent check in L2 needs a mouse pointerType that user-event cannot send.
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import {
  answerReferenceNames,
  blockNameMember,
  documentNameMember,
  issueNameMember,
  postNameMember,
} from "../../__tests__/ask-names";
import { correction, DELETION, EDITED_AT } from "../../__tests__/correction-feed";
import { displayTree } from "../../__tests__/display-trees";
import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
import { markCorrectedPost } from "../../api/corrected-post";
import { NAME_GATHER_QUIET_MS, projectsQuery, referenceNameQuery } from "../../api/queries";
import type {
  Agent,
  Artifact,
  CommentRead,
  DispatchUser,
  IssueReferenceSummary,
  MessageRead,
  ReferenceTarget,
} from "../../api/types";
import { DocumentReferences } from "../doc/document-references";
import type { EditorHandle } from "../doc/editor";
import { PlanTab } from "../plan/PlanTab";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { PlainText } from "./plain-text";
import { deletedLineText } from "./post-marks";
import { RefLink } from "./RefLink";
import { closeRefPreview, RefPreviewHost } from "./RefPreview";
import { REF_PREVIEW_OPEN_DELAY_MS } from "./ref-preview-timing";
import { useReferenceTarget } from "./reference-target";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  type ProjectRoute,
  parseDispatchReference,
  referenceRouteFromHref,
} from "./routes";
import { Unfurl } from "./Unfurl";

const ORIGIN = "https://dispatch.example";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: Array<() => void> = [];
afterEach(() => {
  while (restores.length > 0) {
    restores.pop()?.();
  }
  closeRefPreview();
});
function keep<T extends { mockRestore: () => void }>(spy: T): T {
  restores.push(() => spy.mockRestore());
  return spy;
}

function words(element: HTMLElement): string {
  return (element.textContent ?? "").replace(/\s+/g, " ").trim();
}

function draw(node: ReactNode, client: QueryClient) {
  return render(
    createElement(QueryClientProvider, { client }, createElement(MemoryRouter, null, node))
  );
}

/** Spies on every per-record read a label must never make, returning the list of reads called. */
function forbidRecordReads(options: { readonly allowSpecSlugSummary?: boolean } = {}) {
  const called: string[] = [];
  const forbid = (name: string) => () => {
    called.push(name);
    return Promise.reject(new Error(`label must not call ${name}`));
  };
  if (options.allowSpecSlugSummary) {
    const summary: IssueReferenceSummary = {
      documents: [
        {
          id: "art-spec",
          kind: "doc",
          latest_version: 2,
          name: "spec.md",
          primary: true,
          slug: "spec-md",
        },
      ],
      key: "CORE-1",
      project: "CORE",
      status: "in_progress",
      title: "Ship the redrawn header",
    };
    keep(spyOn(api, "getIssueSummary").mockResolvedValue(summary));
  } else {
    keep(spyOn(api, "getIssueSummary").mockImplementation(forbid("getIssueSummary")));
  }
  keep(
    spyOn(api, "getProjectDocumentSummary").mockImplementation(forbid("getProjectDocumentSummary"))
  );
  keep(spyOn(api, "getAgentArtifact").mockImplementation(forbid("getAgentArtifact")));
  keep(spyOn(api, "getReferences").mockImplementation(forbid("getReferences")));
  keep(spyOn(api, "getAsk").mockImplementation(forbid("getAsk")));
  keep(spyOn(api, "getComment").mockImplementation(forbid("getComment")));
  keep(spyOn(api, "getMessage").mockImplementation(forbid("getMessage")));
  keep(spyOn(api, "getArchitecture").mockImplementation(forbid("getArchitecture")));
  return called;
}

type NamedRow = {
  readonly allowSpecSlugSummary?: boolean;
  readonly expectedRefs?: readonly string[];
  readonly kind: "named";
  readonly member: () => ReferenceTarget;
  readonly members?: () => readonly ReferenceTarget[];
  readonly noDispatchRef?: string;
  readonly pageHref?: string;
  readonly route: DispatchReferenceRoute;
  readonly want: string;
};

type PartyRow = {
  readonly kind: "party";
  readonly route: DispatchReferenceRoute;
  readonly setup: () => { readonly used: () => number };
  readonly want: string;
};

type UnreferencedRow = {
  readonly dispatchText: string;
  readonly kind: "unreferenced";
  readonly pageUrl: string;
};

type InventoryRow = NamedRow | PartyRow | UnreferencedRow;

const issueMember = (): ReferenceTarget => ({
  gone: false,
  kind: "issue",
  name: "Ship the redrawn header",
  ref: "dispatch://CORE-1",
});

const issueTabRow = (
  kind:
    | "verification"
    | "plan"
    | "steps"
    | "conversation"
    | "activity"
    | "children"
    | "artifacts"
    | "collaborators"
): NamedRow => ({
  kind: "named",
  member: issueMember,
  route: { key: "CORE-1", kind },
  want: "Ship the redrawn header",
});

// L1: keyed by every kind of DispatchReferenceRoute so TypeScript holds the inventory complete.
const ROUTE_KIND_INVENTORY: Record<DispatchReferenceRoute["kind"], InventoryRow> = {
  activity: issueTabRow("activity"),
  "agent-artifact": {
    kind: "named",
    member: () => ({
      artifact_kind: "image",
      gone: false,
      kind: "artifact",
      latest_version: 1,
      name: "shot.png",
      ref: "dispatch://agent/session-1/artifact/shot-png",
    }),
    route: { kind: "agent-artifact", session: "session-1", slug: "shot-png" },
    want: "shot.png",
  },
  "agent-session": {
    kind: "party",
    route: { kind: "agent-session", session: "session-unlisted" },
    setup: () => {
      const listed: Agent = {
        capabilities: ["aside"],
        dir: "/repo",
        host: "m1",
        last_activity: null,
        last_seen: 1_700_000_000,
        machine_id: "m1",
        open_asks: 0,
        roles: ["reviewer"],
        session_id: "session-listed",
        state: "running",
        title: "Reviewer",
      };
      const agents = keep(spyOn(api, "listAgents").mockResolvedValue([listed]));
      const known = keep(
        spyOn(api, "getKnownSessions").mockResolvedValue({
          sessions: [{ session_id: "session-unlisted", title: "Ended planner" }],
        })
      );
      return { used: () => agents.mock.calls.length + known.mock.calls.length };
    },
    want: "Ended planner",
  },
  artifact: {
    kind: "named",
    member: () => ({
      artifact_kind: "doc",
      gone: false,
      kind: "artifact",
      latest_version: 2,
      name: "notes.md",
      ref: "dispatch://CORE-1/artifact/notes-md",
    }),
    route: { key: "CORE-1", kind: "artifact", slug: "notes-md" },
    want: "notes.md",
  },
  artifacts: issueTabRow("artifacts"),
  ask: {
    kind: "named",
    member: () => ({
      gone: false,
      kind: "ask",
      name: "Ship it on Friday?",
      ref: "dispatch://CORE-1/ask/ask-1",
      text_tree: displayTree("Ship it on Friday?"),
    }),
    route: { id: "ask-1", key: "CORE-1", kind: "ask" },
    want: "Ship it on Friday?",
  },
  children: issueTabRow("children"),
  collaborators: issueTabRow("collaborators"),
  comment: {
    kind: "named",
    member: () => ({
      gone: false,
      kind: "comment",
      name: "A comment's words.",
      ref: "dispatch://CORE-1/comment/comment-1",
      text_tree: displayTree("A comment's words."),
    }),
    route: { id: "comment-1", key: "CORE-1", kind: "comment" },
    want: "A comment's words.",
  },
  component: {
    kind: "named",
    member: () => ({
      gone: false,
      kind: "component",
      name: "Web client",
      ref: "dispatch://CORE/component/web",
    }),
    route: { id: "web", kind: "component", project: "CORE" },
    want: "Web client",
  },
  conversation: issueTabRow("conversation"),
  dashboard: {
    dispatchText: "dispatch://CORE-1/dashboard",
    kind: "unreferenced",
    pageUrl: `${ORIGIN}/issues/CORE-1/dashboard`,
  },
  decisions: {
    kind: "named",
    member: () => ({
      artifact_kind: "doc",
      gone: false,
      kind: "artifact",
      latest_version: 2,
      name: "decisions.md",
      ref: "dispatch://CORE-1/artifact/decisions-md",
    }),
    noDispatchRef: "dispatch://CORE-1/decisions",
    pageHref: `${ORIGIN}/issues/CORE-1/decisions`,
    route: { key: "CORE-1", kind: "artifact", slug: "decisions-md" },
    want: "decisions.md",
  },
  document: {
    kind: "named",
    member: () => ({
      artifact_kind: "doc",
      gone: false,
      kind: "artifact",
      latest_version: 2,
      name: "Guide",
      ref: "dispatch://CORE/artifact/guide",
    }),
    route: { kind: "document", project: "CORE", slug: "guide" },
    want: "Guide",
  },
  handoff: {
    dispatchText: "dispatch://CORE-1/handoffs/h1",
    kind: "unreferenced",
    pageUrl: `${ORIGIN}/issues/CORE-1/handoffs/h1`,
  },
  issue: {
    kind: "named",
    member: issueMember,
    route: { key: "CORE-1", kind: "issue" },
    want: "CORE-1 Ship the redrawn header",
  },
  message: {
    kind: "named",
    member: () => ({
      gone: false,
      kind: "message",
      name: "A message's words.",
      ref: "dispatch://CORE-1/message/message-1",
      text_tree: displayTree("A message's words."),
    }),
    route: { id: "message-1", key: "CORE-1", kind: "message" },
    want: "A message's words.",
  },
  person: {
    kind: "party",
    route: { kind: "person", login: "alice@example.com" },
    setup: () => {
      const user: DispatchUser = { login: "alice@example.com" };
      const users = keep(spyOn(api, "listUsers").mockResolvedValue([user]));
      return { used: () => users.mock.calls.length };
    },
    want: "alice@example.com",
  },
  plan: issueTabRow("plan"),
  role: {
    kind: "party",
    route: { kind: "role", role: "reviewer" },
    setup: () => {
      const listed: Agent = {
        capabilities: ["aside"],
        dir: "/repo",
        host: "m1",
        last_activity: null,
        last_seen: 1_700_000_000,
        machine_id: "m1",
        open_asks: 0,
        roles: ["reviewer"],
        session_id: "session-listed",
        state: "running",
        title: "Reviewer",
      };
      const agents = keep(spyOn(api, "listAgents").mockResolvedValue([listed]));
      return { used: () => agents.mock.calls.length };
    },
    want: "reviewer",
  },
  spec: {
    kind: "named",
    member: issueMember,
    route: { key: "CORE-1", kind: "spec" },
    want: "Ship the redrawn header",
  },
  steps: issueTabRow("steps"),
  threads: {
    dispatchText: "dispatch://CORE-1/threads",
    kind: "unreferenced",
    pageUrl: `${ORIGIN}/issues/CORE-1/threads`,
  },
  verification: issueTabRow("verification"),
};

// The four project-page kinds outside DispatchReferenceRoute: no text names them.
const PROJECT_ROUTE_UNREFERENCED: Record<
  Exclude<ProjectRoute["kind"], DispatchReferenceRoute["kind"]>,
  UnreferencedRow
> = {
  architecture: {
    dispatchText: "dispatch://CORE/architecture",
    kind: "unreferenced",
    pageUrl: `${ORIGIN}/projects/CORE/architecture`,
  },
  documents: {
    dispatchText: "dispatch://CORE/documents",
    kind: "unreferenced",
    pageUrl: `${ORIGIN}/projects/CORE/documents`,
  },
  issues: {
    dispatchText: "dispatch://CORE/issues",
    kind: "unreferenced",
    pageUrl: `${ORIGIN}/projects/CORE/issues`,
  },
  project: {
    dispatchText: "dispatch://CORE",
    kind: "unreferenced",
    pageUrl: `${ORIGIN}/projects/CORE`,
  },
};

const VARIANT_INVENTORY: Readonly<Record<string, NamedRow>> = {
  "ask on a project document": {
    kind: "named",
    member: () => ({
      gone: false,
      kind: "ask",
      name: "Ship the guide?",
      ref: "dispatch://CORE/artifact/guide/ask/doc-ask-1",
      text_tree: displayTree("Ship the guide?"),
    }),
    route: {
      item: { id: "doc-ask-1", kind: "ask" },
      kind: "document",
      project: "CORE",
      slug: "guide",
    },
    want: "Ship the guide?",
  },
  "block of a comment": {
    expectedRefs: [
      "dispatch://CORE-1/comment/comment-1",
      "dispatch://CORE-1/comment/comment-1#b-b1",
    ],
    kind: "named",
    member: () => ({
      gone: false,
      kind: "block",
      name: "Part of a comment.",
      ref: "dispatch://CORE-1/comment/comment-1#b-b1",
      text_tree: displayTree("Part of a comment."),
    }),
    members: () => [
      {
        gone: false,
        kind: "comment",
        name: "Part of a comment.",
        ref: "dispatch://CORE-1/comment/comment-1",
        text_tree: displayTree("Part of a comment."),
      },
    ],
    route: { block: { id: "b1" }, id: "comment-1", key: "CORE-1", kind: "comment" },
    want: "Part of a comment.",
  },
  "block of a message": {
    expectedRefs: [
      "dispatch://CORE-1/message/message-1",
      "dispatch://CORE-1/message/message-1#b-b1",
    ],
    kind: "named",
    member: () => ({
      gone: false,
      kind: "block",
      name: "Part of a message.",
      ref: "dispatch://CORE-1/message/message-1#b-b1",
      text_tree: displayTree("Part of a message."),
    }),
    members: () => [
      {
        gone: false,
        kind: "message",
        name: "Part of a message.",
        ref: "dispatch://CORE-1/message/message-1",
        text_tree: displayTree("Part of a message."),
      },
    ],
    route: { block: { id: "b1" }, id: "message-1", key: "CORE-1", kind: "message" },
    want: "Part of a message.",
  },
  "block of a project document": {
    kind: "named",
    member: () => ({
      gone: false,
      kind: "block",
      name: "A guide paragraph.",
      ref: "dispatch://CORE/artifact/guide#b-b-guide",
      text_tree: displayTree("A guide paragraph."),
    }),
    route: { block: { id: "b-guide" }, kind: "document", project: "CORE", slug: "guide" },
    want: "A guide paragraph.",
  },
  "block of a spec": {
    kind: "named",
    member: () => ({
      gone: false,
      kind: "block",
      name: "First paragraph.",
      ref: "dispatch://CORE-1/spec#b-b-spec",
      text_tree: displayTree("First paragraph."),
    }),
    route: { block: { id: "b-spec" }, key: "CORE-1", kind: "spec" },
    want: "First paragraph.",
  },
  "block of a spec pinned to a version": {
    allowSpecSlugSummary: true,
    kind: "named",
    member: () => ({
      gone: false,
      kind: "block",
      name: "A pinned paragraph, as first written.",
      ref: "dispatch://CORE-1/spec#b-b-pinned@v1",
      text_tree: displayTree("A pinned paragraph, as first written."),
    }),
    route: { block: { id: "b-pinned", pin: "1" }, key: "CORE-1", kind: "spec" },
    want: "A pinned paragraph, as first written.",
  },
  "block of an ask": {
    kind: "named",
    member: () => ({
      gone: false,
      kind: "block",
      name: "Part of an ask.",
      ref: "dispatch://CORE-1/ask/ask-1#b-b1",
      text_tree: displayTree("Part of an ask."),
    }),
    route: { block: { id: "b1" }, id: "ask-1", key: "CORE-1", kind: "ask" },
    want: "Part of an ask.",
  },
  "block of an issue document": {
    kind: "named",
    member: () => ({
      gone: false,
      kind: "block",
      name: "A note.",
      ref: "dispatch://CORE-1/artifact/notes-md#b-b-note",
      text_tree: displayTree("A note."),
    }),
    route: { block: { id: "b-note" }, key: "CORE-1", kind: "artifact", slug: "notes-md" },
    want: "A note.",
  },
  "comment on a project document": {
    kind: "named",
    member: () => ({
      gone: false,
      kind: "comment",
      name: "The guide reads right.",
      ref: "dispatch://CORE/artifact/guide/comment/doc-comment-1",
      text_tree: displayTree("The guide reads right."),
    }),
    route: {
      item: { id: "doc-comment-1", kind: "comment" },
      kind: "document",
      project: "CORE",
      slug: "guide",
    },
    want: "The guide reads right.",
  },
  "issue document pinned to a version": {
    kind: "named",
    member: () => ({
      artifact_kind: "doc",
      gone: false,
      kind: "artifact",
      latest_version: 2,
      name: "notes.md",
      ref: "dispatch://CORE-1/artifact/notes-md@v1",
    }),
    route: { key: "CORE-1", kind: "artifact", slug: "notes-md", version: 1 },
    want: "notes.md",
  },
  "project document pinned to a version": {
    kind: "named",
    member: () => ({
      artifact_kind: "doc",
      gone: false,
      kind: "artifact",
      latest_version: 2,
      name: "Guide",
      ref: "dispatch://CORE/artifact/guide@v1",
    }),
    route: { kind: "document", project: "CORE", slug: "guide", version: 1 },
    want: "Guide",
  },
};

const ALL_INVENTORY_ROWS: ReadonlyArray<readonly [string, InventoryRow]> = [
  ...Object.entries(ROUTE_KIND_INVENTORY),
  ...Object.entries(PROJECT_ROUTE_UNREFERENCED),
  ...Object.entries(VARIANT_INVENTORY),
];

describe("each label kind is named by the page's one names read, reads no record of its own, and draws the words its record's own read draws", () => {
  for (const [label, row] of ALL_INVENTORY_ROWS) {
    test(label, async () => {
      if (row.kind === "unreferenced") {
        const recordCalls = forbidRecordReads();
        const names = keep(spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] }));
        expect(parseDispatchReference(row.dispatchText)).toBeUndefined();
        expect(referenceRouteFromHref(row.pageUrl, [ORIGIN])).toBeUndefined();
        expect(recordCalls).toEqual([]);
        expect(names).not.toHaveBeenCalled();
        return;
      }

      if (row.kind === "party") {
        const recordCalls = forbidRecordReads();
        const names = keep(spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] }));
        const { used } = row.setup();
        const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
        const written = buildDispatchReference(row.route);
        const view = draw(
          createElement(RefLink, { reads: "name", route: row.route, text: written }),
          client
        );
        try {
          await waitFor(() => {
            expect(words(view.container)).toBe(row.want);
          });
          expect(recordCalls).toEqual([]);
          expect(names).not.toHaveBeenCalled();
          expect(used()).toBeGreaterThan(0);
        } finally {
          view.unmount();
        }
        return;
      }

      if (row.noDispatchRef !== undefined) {
        expect(parseDispatchReference(row.noDispatchRef)).toBeUndefined();
      }
      const route =
        row.pageHref === undefined ? row.route : referenceRouteFromHref(row.pageHref, [ORIGIN]);
      expect(route).toEqual(row.route);
      if (route === undefined) return;

      const recordCalls = forbidRecordReads({
        allowSpecSlugSummary: row.allowSpecSlugSummary,
      });
      const primary = row.member();
      const byRef = new Map<string, ReferenceTarget>([
        [primary.ref, primary],
        ...(row.members?.() ?? []).map((member): [string, ReferenceTarget] => [member.ref, member]),
      ]);
      const names = keep(
        spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
          targets: refs.map(
            (ref): ReferenceTarget => byRef.get(ref) ?? { gone: true, kind: "", name: "", ref }
          ),
        }))
      );
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const written = buildDispatchReference(route);
      const view = draw(createElement(RefLink, { reads: "name", route, text: written }), client);
      try {
        await waitFor(() => {
          expect(recordCalls.length > 0 || words(view.container) === row.want).toBe(true);
        });
        expect(recordCalls).toEqual([]);
        expect(names).toHaveBeenCalledTimes(1);
        const expectedRefs = [...(row.expectedRefs ?? [primary.ref])].sort();
        expect([...(names.mock.calls[0]?.[0] ?? [])].sort()).toEqual(expectedRefs);
        expect(names.mock.calls[0]?.[1]).toEqual({ leadingBlocks: true });
        expect(words(view.container)).toBe(row.want);
      } finally {
        view.unmount();
      }
    });
  }
});

// L2: each label surface names from the names read, and each card reads its record whole at the
// act that opens it.
describe("each label surface names from the names read, and each card reads its record whole at the act that opens it", () => {
  const commentRef = "dispatch://CORE-1/comment/comment-1";
  const commentRoute: DispatchReferenceRoute = {
    id: "comment-1",
    key: "CORE-1",
    kind: "comment",
  };
  const commentBody = "Surface comment body.";
  const commentRead = (): CommentRead =>
    ({
      comment: {
        author: { id: "alice", kind: "user" },
        body: commentBody,
        body_tree: displayTree(commentBody),
        created_at: "2026-11-01T00:00:00Z",
        deleted_at: null,
        deleted_by: null,
        edited_at: null,
        id: "comment-1",
        issue_key: "CORE-1",
      },
      replies: [],
    }) as unknown as CommentRead;

  test("RefLink", async () => {
    const recordCalls = forbidRecordReads();
    const names = keep(
      answerReferenceNames((ref) =>
        ref === commentRef
          ? postNameMember("comment", ref, commentBody, { tree: displayTree(commentBody) })
          : undefined
      )
    );
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = draw(
      createElement(RefLink, { reads: "name", route: commentRoute, text: commentRef }),
      client
    );
    try {
      await waitFor(() => expect(words(view.container)).toBe(commentBody));
      expect(recordCalls).toEqual([]);
      expect(names).toHaveBeenCalledTimes(1);
      expect(names.mock.calls[0]?.[1]).toEqual({ leadingBlocks: true });
    } finally {
      view.unmount();
    }
  });

  test("OwnNameRead", async () => {
    const recordCalls = forbidRecordReads();
    const names = keep(
      answerReferenceNames((ref) =>
        ref === commentRef
          ? postNameMember("comment", ref, commentBody, { tree: displayTree(commentBody) })
          : undefined
      )
    );
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const plainProps: Parameters<typeof PlainText>[0] = {
      children: (text) => createElement("span", { "data-testid": "line" }, text ?? ""),
      markdown: `See ${commentRef} now.`,
    };
    const view = draw(createElement(PlainText, plainProps), client);
    try {
      await waitFor(() =>
        expect(view.getByTestId("line").textContent).toBe(`See ${commentBody} now.`)
      );
      expect(recordCalls).toEqual([]);
      expect(names).toHaveBeenCalledTimes(1);
      expect(names.mock.calls[0]?.[1]).toEqual({ leadingBlocks: true });
    } finally {
      view.unmount();
    }
  });

  test("ReferenceTitle", async () => {
    const recordCalls = forbidRecordReads();
    const names = keep(
      answerReferenceNames((ref) =>
        ref === commentRef
          ? postNameMember("comment", ref, commentBody, { tree: displayTree(commentBody) })
          : undefined
      )
    );
    let offered = false;
    let resolvedTitle: string | undefined;
    const editor = {
      setReferences(refs: EditorReferences | null) {
        if (refs === null) return;
        if (!offered) {
          offered = true;
          queueMicrotask(() => refs.onKeys([{ key: commentRef, mention: false }]));
        }
        resolvedTitle = refs.targets.get(commentRef)?.title;
      },
    } as unknown as EditorHandle;
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = draw(createElement(DocumentReferences, { editor, source: undefined }), client);
    try {
      await waitFor(() => expect(resolvedTitle).toBe(commentBody));
      expect(recordCalls).toEqual([]);
      expect(names).toHaveBeenCalledTimes(1);
      expect(names.mock.calls[0]?.[1]).toEqual({ leadingBlocks: true });
    } finally {
      view.unmount();
    }
  });

  test("the Plan tab's BlockLink", async () => {
    const taskRef = "dispatch://CORE-1/artifact/plan-md#b-t1";
    const reqRef = "dispatch://CORE-1/spec#b-r1";
    const recordCalls = forbidRecordReads();
    // `BlockReferences` inside each `Task` card reads incoming backlinks for the task itself,
    // never for a `BlockLink` pointer target; allow that panel read on `taskRef` alone and fail
    // if anything calls `getReferences` for `reqRef`.
    const getReferences = keep(
      spyOn(api, "getReferences").mockImplementation(async (ref) => {
        if (ref !== taskRef) recordCalls.push(`getReferences(${ref})`);
        return {
          edges: [],
          node: { id: "t1", kind: "block", ref: taskRef },
        } as unknown as Awaited<ReturnType<typeof api.getReferences>>;
      })
    );
    const names = keep(
      answerReferenceNames((ref) =>
        ref === reqRef
          ? blockNameMember(ref, "Requirement one.", { tree: displayTree("Requirement one.") })
          : ref === taskRef
            ? blockNameMember(ref, "Ship the feature", { tree: displayTree("Ship the feature") })
            : undefined
      )
    );
    keep(
      spyOn(api, "getArtifactBlocks").mockResolvedValue([
        {
          attributes: [{ name: "serves", value: reqRef }],
          id: "t1",
          text: "Ship the feature",
          type: "plan_task",
        } as unknown as Awaited<ReturnType<typeof api.getArtifactBlocks>>[number],
      ])
    );
    const planArtifact = {
      approval: undefined,
      created_at: "2026-11-01T00:00:00Z",
      id: "art-plan",
      issue_key: "CORE-1",
      kind: "doc",
      latest_version: 1,
      name: "plan.md",
      primary: false,
      project: "CORE",
      session_id: null,
      slug: "plan-md",
      versions: [],
    } as unknown as Artifact;
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = draw(
      createElement(PlanTab, { artifact: planArtifact, issueKey: "CORE-1" }),
      client
    );
    try {
      await waitFor(() => {
        expect(
          within(view.container).getByRole("link", { name: "Requirement one." })
        ).toBeInTheDocument();
        expect(
          within(view.container).getByRole("link", { name: "Ship the feature" })
        ).toBeInTheDocument();
      });
      expect(recordCalls).toEqual([]);
      expect(getReferences.mock.calls.some(([ref]) => ref === reqRef)).toBe(false);
      expect(names).toHaveBeenCalledTimes(1);
      expect([...(names.mock.calls[0]?.[0] ?? [])].sort()).toEqual([taskRef, reqRef].sort());
      expect(names.mock.calls[0]?.[1]).toEqual({ leadingBlocks: true });
    } finally {
      view.unmount();
    }
  });

  test("a bare issue key in text", async () => {
    const recordCalls = forbidRecordReads();
    const names = keep(
      answerReferenceNames((ref) =>
        ref === "dispatch://CORE-1" ? issueNameMember(ref, "Bare key title") : undefined
      )
    );
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(projectsQuery().queryKey, [
      {
        created_at: "2026-11-01T00:00:00Z",
        gated_steps: null,
        key: "CORE",
        name: "Core",
        open_asks: 0,
        proven_sessions: false,
      },
    ]);
    const view = draw(createElement(MarkdownBody, { markdown: "See CORE-1 here." }), client);
    try {
      const link = await within(view.container).findByRole("link", {
        name: "CORE-1 Bare key title",
      });
      expect(link).toHaveAttribute("href", "/issues/CORE-1");
      expect(recordCalls).toEqual([]);
      expect(names).toHaveBeenCalledTimes(1);
      expect(names.mock.calls[0]?.[0]).toEqual(["dispatch://CORE-1"]);
      expect(names.mock.calls[0]?.[1]).toEqual({ leadingBlocks: true });
    } finally {
      view.unmount();
    }
  });

  test("the hover card at the hover", async () => {
    const names = keep(
      answerReferenceNames((ref) =>
        ref === commentRef
          ? postNameMember("comment", ref, commentBody, { tree: displayTree(commentBody) })
          : undefined
      )
    );
    const getComment = keep(spyOn(api, "getComment").mockResolvedValue(commentRead()));

    await onFakeClock(async () => {
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const view = draw(
        createElement(
          "div",
          null,
          createElement(MarkdownBody, { markdown: `See ${commentRef} here.` }),
          createElement(RefPreviewHost)
        ),
        client
      );
      try {
        await act(async () => {
          jest.advanceTimersByTime(NAME_GATHER_QUIET_MS);
          await settle();
        });
        const link = within(view.container).getByRole("link", { name: commentBody });
        expect(names).toHaveBeenCalledTimes(1);
        expect(getComment).not.toHaveBeenCalled();

        // Hover the link: the hover card reads the comment whole.
        fireEvent.pointerOver(link, { pointerType: "mouse" });
        await act(async () => {
          jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
          await settle();
        });
        expect(getComment).toHaveBeenCalledWith("comment-1");
        expect(screen.getByRole("tooltip")).toBeInTheDocument();
      } finally {
        view.unmount();
      }
    });
  });

  test("Unfurl at its draw", async () => {
    const names = keep(spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] }));
    const getComment = keep(spyOn(api, "getComment").mockResolvedValue(commentRead()));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = draw(createElement(Unfurl, { body: commentRef }), client);
    try {
      await waitFor(() => expect(words(view.container)).toContain(commentBody));
      expect(getComment).toHaveBeenCalledWith("comment-1");
      expect(names).not.toHaveBeenCalled();
    } finally {
      view.unmount();
    }
  });
});

// L3
test("a label draws the marks its record's read drew: missing for each kind's gone target, the edited mark, the deleted line, and a block of a deleted post marked deleted and not missing", async () => {
  const deletedCommentRef = "dispatch://CORE-1/comment/c-del";
  const deletedCommentBlockRef = `${deletedCommentRef}#b-b1`;
  const deletedMessageRef = "dispatch://CORE-1/message/m-del";
  const deletedMessageBlockRef = `${deletedMessageRef}#b-b1`;
  const editedCommentRef = "dispatch://CORE-1/comment/c-edit";
  const editedCommentBlockRef = `${editedCommentRef}#b-b1`;
  const editedMessageRef = "dispatch://CORE-1/message/m-edit";
  const standingCommentRef = "dispatch://CORE-1/comment/c-live";
  const standingCommentMissingBlockRef = `${standingCommentRef}#b-gone`;

  const members = new Map<string, ReferenceTarget>([
    [
      editedCommentRef,
      postNameMember("comment", editedCommentRef, "Edited comment", {
        editedAt: EDITED_AT,
        tree: displayTree("Edited comment"),
      }),
    ],
    [
      editedCommentBlockRef,
      blockNameMember(editedCommentBlockRef, "Edited comment block", {
        editedAt: EDITED_AT,
        tree: displayTree("Edited comment block"),
      }),
    ],
    [
      editedMessageRef,
      postNameMember("message", editedMessageRef, "Edited message", {
        editedAt: EDITED_AT,
        tree: displayTree("Edited message"),
      }),
    ],
    [
      deletedCommentRef,
      postNameMember("comment", deletedCommentRef, "", {
        deletedAt: DELETION.deleted_at,
        deletedBy: DELETION.deleted_by,
      }),
    ],
    // Deliberately leave deleted_at off the block member so the label must read the post's own
    // member in the same gathered read to mark the block deleted rather than missing (L3 control).
    [deletedCommentBlockRef, { gone: true, kind: "block", name: "", ref: deletedCommentBlockRef }],
    [
      deletedMessageRef,
      postNameMember("message", deletedMessageRef, "", {
        deletedAt: DELETION.deleted_at,
        deletedBy: DELETION.deleted_by,
      }),
    ],
    [deletedMessageBlockRef, { gone: true, kind: "block", name: "", ref: deletedMessageBlockRef }],
    [
      standingCommentRef,
      postNameMember("comment", standingCommentRef, "Standing comment", {
        tree: displayTree("Standing comment"),
      }),
    ],
    [
      standingCommentMissingBlockRef,
      { gone: true, kind: "block", name: "", ref: standingCommentMissingBlockRef },
    ],
  ]);

  const recordCalls = forbidRecordReads();
  const names = keep(answerReferenceNames((ref) => members.get(ref)));

  const missingRoutes: readonly DispatchReferenceRoute[] = [
    { key: "CORE-999", kind: "issue" },
    { key: "CORE-999", kind: "spec" },
    { key: "CORE-1", kind: "artifact", slug: "absent-md" },
    { kind: "document", project: "CORE", slug: "absent-md" },
    { kind: "agent-artifact", session: "session-1", slug: "absent-png" },
    { id: "absent", kind: "component", project: "CORE" },
    { block: { id: "absent" }, key: "CORE-1", kind: "spec" },
    { id: "ask-absent", key: "CORE-1", kind: "ask" },
    { id: "c-absent", key: "CORE-1", kind: "comment" },
    { id: "m-absent", key: "CORE-1", kind: "message" },
    { block: { id: "gone" }, id: "c-live", key: "CORE-1", kind: "comment" },
  ];

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const hook = renderHook(
    () => ({
      deletedComment: useReferenceTarget(
        { id: "c-del", key: "CORE-1", kind: "comment" },
        { read: "name", text: false }
      ),
      deletedCommentBlock: useReferenceTarget(
        { block: { id: "b1" }, id: "c-del", key: "CORE-1", kind: "comment" },
        { read: "name", text: false }
      ),
      deletedMessage: useReferenceTarget(
        { id: "m-del", key: "CORE-1", kind: "message" },
        { read: "name", text: false }
      ),
      deletedMessageBlock: useReferenceTarget(
        { block: { id: "b1" }, id: "m-del", key: "CORE-1", kind: "message" },
        { read: "name", text: false }
      ),
      editedComment: useReferenceTarget(
        { id: "c-edit", key: "CORE-1", kind: "comment" },
        { read: "name", text: false }
      ),
      editedCommentBlock: useReferenceTarget(
        { block: { id: "b1" }, id: "c-edit", key: "CORE-1", kind: "comment" },
        { read: "name", text: false }
      ),
      editedMessage: useReferenceTarget(
        { id: "m-edit", key: "CORE-1", kind: "message" },
        { read: "name", text: false }
      ),
      missing: missingRoutes.map((route) =>
        useReferenceTarget(route, { read: "name", text: false })
      ),
    }),
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, createElement(MemoryRouter, null, children)),
    }
  );
  try {
    await waitFor(() => {
      expect(hook.result.current.missing.every((target) => target.missing)).toBe(true);
      expect(hook.result.current.deletedCommentBlock.deleted).not.toBeNull();
      expect(hook.result.current.deletedMessageBlock.deleted).not.toBeNull();
    });
    expect(recordCalls).toEqual([]);
    expect(names).toHaveBeenCalledTimes(1);

    // Missing targets draw no title and are marked missing.
    for (const target of hook.result.current.missing) {
      expect(target.missing).toBe(true);
      expect(target.title).toBeUndefined();
    }
    // Edited posts and edited post blocks carry edited_at.
    expect(hook.result.current.editedComment.edited).toBe(EDITED_AT);
    expect(hook.result.current.editedCommentBlock.edited).toBe(EDITED_AT);
    expect(hook.result.current.editedMessage.edited).toBe(EDITED_AT);
    // Deleted posts carry deleted mark and are not missing.
    expect(hook.result.current.deletedComment.deleted).toEqual({
      at: DELETION.deleted_at,
      by: DELETION.deleted_by,
    });
    expect(hook.result.current.deletedComment.missing).toBe(false);
    expect(hook.result.current.deletedMessage.deleted).toEqual({
      at: DELETION.deleted_at,
      by: DELETION.deleted_by,
    });
    expect(hook.result.current.deletedMessage.missing).toBe(false);
    // Blocks of deleted posts are marked deleted and NOT missing.
    expect(hook.result.current.deletedCommentBlock.deleted).toEqual({
      at: DELETION.deleted_at,
      by: DELETION.deleted_by,
    });
    expect(hook.result.current.deletedCommentBlock.missing).toBe(false);
    expect(hook.result.current.deletedMessageBlock.deleted).toEqual({
      at: DELETION.deleted_at,
      by: DELETION.deleted_by,
    });
    expect(hook.result.current.deletedMessageBlock.missing).toBe(false);
  } finally {
    hook.unmount();
  }

  // Rendered labels draw ` · edited` and the deleted line, and keep a deleted post's block linked.
  const view = draw(
    createElement(
      "div",
      null,
      createElement(
        "span",
        { "data-testid": "edited-comment" },
        createElement(RefLink, {
          reads: "name",
          route: { id: "c-edit", key: "CORE-1", kind: "comment" },
          text: editedCommentRef,
        })
      ),
      createElement(
        "span",
        { "data-testid": "deleted-comment" },
        createElement(RefLink, {
          reads: "name",
          route: { id: "c-del", key: "CORE-1", kind: "comment" },
          text: deletedCommentRef,
        })
      ),
      createElement(
        "span",
        { "data-testid": "deleted-block" },
        createElement(RefLink, {
          reads: "name",
          route: { block: { id: "b1" }, id: "c-del", key: "CORE-1", kind: "comment" },
          text: deletedCommentBlockRef,
        })
      )
    ),
    client
  );
  try {
    const wantDeleted = deletedLineText(
      { at: DELETION.deleted_at, by: DELETION.deleted_by },
      { label: (actor) => actor.id }
    );
    expect(words(view.getByTestId("edited-comment"))).toBe("Edited comment · edited");
    expect(words(view.getByTestId("deleted-comment"))).toBe(wantDeleted);
    expect(words(view.getByTestId("deleted-block"))).toBe(deletedCommentBlockRef);
  } finally {
    view.unmount();
  }
});

// L4
test("a formatted comment's and message's label draws from its leading blocks the title its whole body draws", async () => {
  // First block is over 240 runes so the server sends that first block alone as leading blocks;
  // the label must strip formatting (`**bold**`, link) and cut to 60 chars with ellipsis identically
  // to the whole body.
  const commentFirstBlock = `**Blocking:** see [the rollout guide](https://example.com/guide) before merging this change. ${"Detail ".repeat(35)}end.`;
  const formattedComment = `${commentFirstBlock}\n\nSecond paragraph that never appears in leading blocks.`;
  const messageFirstBlock = `**Heads up:** [the preview](https://example.com/preview) is live for review across all shards. ${"Note ".repeat(40)}end.`;
  const formattedMessage = `${messageFirstBlock}\n\nMore details after the leading block.`;
  const commentRef = "dispatch://CORE-1/comment/c-fmt";
  const messageRef = "dispatch://CORE-1/message/m-fmt";

  keep(
    answerReferenceNames((ref) => {
      if (ref === commentRef) {
        return postNameMember("comment", ref, formattedComment.slice(0, 240), {
          tree: displayTree(commentFirstBlock),
        });
      }
      if (ref === messageRef) {
        return postNameMember("message", ref, formattedMessage.slice(0, 240), {
          tree: displayTree(messageFirstBlock),
        });
      }
      return undefined;
    })
  );
  keep(
    spyOn(api, "getComment").mockResolvedValue({
      comment: {
        body: formattedComment,
        body_tree: displayTree(formattedComment),
        id: "c-fmt",
        issue_key: "CORE-1",
      },
      replies: [],
    } as unknown as CommentRead)
  );
  keep(
    spyOn(api, "getMessage").mockResolvedValue({
      message: {
        body: formattedMessage,
        body_tree: displayTree(formattedMessage),
        id: "m-fmt",
        issue_key: "CORE-1",
      },
      replies: [],
    } as unknown as MessageRead)
  );

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const commentRoute: DispatchReferenceRoute = { id: "c-fmt", key: "CORE-1", kind: "comment" };
  const messageRoute: DispatchReferenceRoute = { id: "m-fmt", key: "CORE-1", kind: "message" };
  const both = renderHook(
    () => ({
      commentLabel: useReferenceTarget(commentRoute, { read: "name", text: false }).title,
      commentWhole: useReferenceTarget(commentRoute, { read: "whole", text: false }).title,
      messageLabel: useReferenceTarget(messageRoute, { read: "name", text: false }).title,
      messageWhole: useReferenceTarget(messageRoute, { read: "whole", text: false }).title,
    }),
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    }
  );
  try {
    await waitFor(() => {
      expect(both.result.current.commentLabel).toBeDefined();
      expect(both.result.current.commentWhole).toBeDefined();
      expect(both.result.current.messageLabel).toBeDefined();
      expect(both.result.current.messageWhole).toBeDefined();
    });
    expect(both.result.current.commentLabel).toBe(both.result.current.commentWhole);
    expect(both.result.current.commentLabel).not.toContain("**");
    expect(both.result.current.commentLabel).not.toContain("https://example.com");
    expect(both.result.current.messageLabel).toBe(both.result.current.messageWhole);
    expect(both.result.current.messageLabel).not.toContain("**");
    expect(both.result.current.messageLabel).not.toContain("https://example.com");
  } finally {
    both.unmount();
  }
});

// L6
test("a comment's delete takes the tree off its label's member, so a names read that then fails draws the deleted line", async () => {
  const commentId = "11111111-1111-4111-8111-111111111111";
  const commentRef = `dispatch://CORE-1/comment/${commentId}`;
  const commentRoute: DispatchReferenceRoute = { id: commentId, key: "CORE-1", kind: "comment" };
  let failReads = false;
  keep(
    spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => {
      if (failReads) {
        throw new ApiError(503, { code: "OVERLOADED", error: "overloaded" });
      }
      return {
        targets: refs.map((ref) =>
          postNameMember("comment", ref, "Words before deletion", {
            tree: displayTree("Words before deletion"),
          })
        ),
      };
    })
  );

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = draw(
    createElement(RefLink, { reads: "name", route: commentRoute, text: commentRef }),
    client
  );
  try {
    await waitFor(() => expect(words(view.container)).toBe("Words before deletion"));

    // Subsequent names reads fail (503), and the comment's delete event arrives.
    failReads = true;
    act(() => {
      markCorrectedPost(client, correction("comment", commentId, false));
    });
    const cached = client.getQueryData(referenceNameQuery(commentRef).queryKey);
    expect(cached?.targets[0]?.text_tree).toBeUndefined();
    expect(cached?.targets[0]?.name).toBe("");

    // Trigger a refetch that fails; the label must still draw the deleted line, never the old words.
    await act(async () => {
      await client.invalidateQueries({ queryKey: referenceNameQuery(commentRef).queryKey });
    });
    const wantDeleted = deletedLineText(
      { at: DELETION.deleted_at, by: DELETION.deleted_by },
      { label: (actor) => actor.id }
    );
    await waitFor(() => expect(words(view.container)).toBe(wantDeleted));
    expect(words(view.container)).not.toContain("Words before deletion");
  } finally {
    view.unmount();
  }
});

// L7
test("a label of an image document draws its thumbnail from the names read's artifact_kind and latest_version, at the version it pins or else the latest", async () => {
  const recordCalls = forbidRecordReads();
  const issueImageRef = "dispatch://CORE-1/artifact/diagram-png";
  const issueImagePinnedRef = "dispatch://CORE-1/artifact/diagram-png@v1";
  const projectImageRef = "dispatch://CORE/artifact/hero-png";
  const agentImageRef = "dispatch://agent/session-1/artifact/shot-png";
  const docRef = "dispatch://CORE-1/artifact/notes-md";

  const members = new Map<string, ReferenceTarget>([
    [
      issueImageRef,
      documentNameMember(issueImageRef, "diagram.png", { kind: "image", latestVersion: 3 }),
    ],
    [
      issueImagePinnedRef,
      documentNameMember(issueImagePinnedRef, "diagram.png", { kind: "image", latestVersion: 3 }),
    ],
    [
      projectImageRef,
      documentNameMember(projectImageRef, "hero.png", { kind: "image", latestVersion: 2 }),
    ],
    [
      agentImageRef,
      documentNameMember(agentImageRef, "shot.png", { kind: "image", latestVersion: 4 }),
    ],
    [docRef, documentNameMember(docRef, "notes.md", { kind: "doc", latestVersion: 2 })],
  ]);
  const names = keep(answerReferenceNames((ref) => members.get(ref)));

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = draw(
    createElement(
      "div",
      null,
      createElement(
        "span",
        { "data-testid": "issue-latest" },
        createElement(RefLink, {
          reads: "name",
          route: { key: "CORE-1", kind: "artifact", slug: "diagram-png" },
          text: issueImageRef,
        })
      ),
      createElement(
        "span",
        { "data-testid": "issue-pinned" },
        createElement(RefLink, {
          reads: "name",
          route: { key: "CORE-1", kind: "artifact", slug: "diagram-png", version: 1 },
          text: issueImagePinnedRef,
        })
      ),
      createElement(
        "span",
        { "data-testid": "project-latest" },
        createElement(RefLink, {
          reads: "name",
          route: { kind: "document", project: "CORE", slug: "hero-png" },
          text: projectImageRef,
        })
      ),
      createElement(
        "span",
        { "data-testid": "agent-latest" },
        createElement(RefLink, {
          reads: "name",
          route: { kind: "agent-artifact", session: "session-1", slug: "shot-png" },
          text: agentImageRef,
        })
      ),
      createElement(
        "span",
        { "data-testid": "doc-no-thumb" },
        createElement(RefLink, {
          reads: "name",
          route: { key: "CORE-1", kind: "artifact", slug: "notes-md" },
          text: docRef,
        })
      )
    ),
    client
  );
  try {
    await waitFor(() => {
      expect(words(view.getByTestId("issue-latest"))).toBe("diagram.png");
      expect(words(view.getByTestId("issue-pinned"))).toBe("diagram.png");
      expect(words(view.getByTestId("project-latest"))).toBe("hero.png");
      expect(words(view.getByTestId("agent-latest"))).toBe("shot.png");
      expect(words(view.getByTestId("doc-no-thumb"))).toBe("notes.md");
    });
    expect(recordCalls).toEqual([]);
    expect(names).toHaveBeenCalledTimes(1);
    expect(view.getByTestId("issue-latest").querySelector("img")).toHaveAttribute(
      "src",
      "/api/v1/issues/CORE-1/artifacts/diagram-png/versions/3"
    );
    expect(view.getByTestId("issue-pinned").querySelector("img")).toHaveAttribute(
      "src",
      "/api/v1/issues/CORE-1/artifacts/diagram-png/versions/1"
    );
    expect(view.getByTestId("project-latest").querySelector("img")).toHaveAttribute(
      "src",
      "/api/v1/projects/CORE/artifacts/hero-png/versions/2"
    );
    expect(view.getByTestId("agent-latest").querySelector("img")).toHaveAttribute(
      "src",
      "/api/v1/agents/session-1/artifacts/shot-png/versions/4"
    );
    expect(view.getByTestId("doc-no-thumb").querySelector("img")).toBeNull();
  } finally {
    view.unmount();
  }
});
