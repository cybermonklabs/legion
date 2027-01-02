import { spyOn } from "bun:test";
import type { Actor, CommentWithTrees, IssueAskRow } from "@legion/contracts";
import { Button } from "@legion/design/ui";
import { type QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, type RenderResult, render, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { stubKnownSessions } from "../../__tests__/known-sessions-stub";
import { answerRegistry, seedChunk } from "../../__tests__/registry-states";
import {
  architectureTree,
  issueCollaborators,
  plannerAgent,
  searchResponse,
} from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import { thread } from "../inbox/ask-card-fixture";
import { MarginProvider } from "../margin/margin-context";
import { namesValues } from "../refs/agent-registry";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import { KEY_HOURS } from "../writes/write-words";
import { useCurrentPoint } from "./current-point";
import { IssueComposer } from "./IssueComposer";
import { IssueTree } from "./IssueTree";
import { FOOT_BOX_TEST_ID } from "./identity-block";
import type { TreeNode } from "./issue-tree";
import { NoTooltips } from "./NoTooltips";
import {
  type OutlineWriter,
  OutlineWriterProvider,
  type ReplyItem,
  useOutlineWriter,
} from "./outline-writer";
import {
  ANSWER_LINES,
  COMPOSER_ANSWER_WORDS,
  CONTROL_LABELS,
  NODE_TYPE_NAMES,
  type NodeType,
} from "./page-words";
import { publishedTree } from "./projection-fixture";
import { issueCommentsQuery } from "./useIssueTree";

export const KEY = "CORE-1";

export const READER = "alice";
export const ALICE: Actor = { id: READER, kind: "user" };
export const BOB: Actor = { id: "bob", kind: "user" };

export const STATEMENT_WORDS = "The page draws **one** box.\n\nIt sits at the foot.";
export const STATEMENT_QUOTE = "The page draws one box. It sits at the foot.";
export const STATEMENT_REWRITTEN = "The page draws **one** box, at the foot.";

export const SPEC_SOURCE = {
  document: "artifact-spec",
  id: "artifact-spec",
  issue: KEY,
  kind: "artifact",
} as const;

export interface BoxReads {
  asks: IssueAskRow[];
  comments: CommentWithTrees[];
}

export function askRecord(id: string, fields: Partial<IssueAskRow> = {}): IssueAskRow {
  return {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "carol", kind: "user" },
    block_id: null,
    created_at: "2026-11-05T00:00:00Z",
    edited_at: null,
    id,
    issue_key: KEY,
    kind: "question",
    last_reply: null,
    multiple: false,
    opened_event_id: 1,
    options: [{ label: "Yes" }, { label: "No" }],
    question: `Question ${id}?`,
    state: "open",
    urgency: "med",
    ...fields,
  };
}

export function commentRecord(
  id: string,
  author: Actor,
  body: string,
  fields: Partial<CommentWithTrees> = {}
): CommentWithTrees {
  const tree = displayTree(body);
  return {
    anchor: null,
    ask_id: null,
    author,
    body,
    ...(tree === undefined ? {} : { body_tree: tree }),
    created_at: "2026-11-05T00:00:00Z",
    edited_at: null,
    id,
    issue_key: KEY,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...commentDeliveryFields(),
    ...fields,
  };
}

export function node(partial: Partial<TreeNode> & { id: string; type: NodeType }): TreeNode {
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

export function askNode(id: string, state: "answered" | "open"): TreeNode {
  return node({
    author: { id: "carol", kind: "user" },
    id,
    options: [{ label: "Yes" }, { label: "No" }],
    question: state === "open",
    reference: `dispatch://${KEY}/ask/${id}`,
    state,
    text: `Question ${id}?`,
    type: "ask",
  });
}

export function commentNode(id: string, author: Actor, text: string): TreeNode {
  return node({
    author,
    id,
    reference: `dispatch://${KEY}/comment/${id}`,
    text,
    type: "comment",
  });
}

export function statementNode(): TreeNode {
  const tree = displayTree(STATEMENT_WORDS);
  if (tree === undefined) throw new Error("the engine read no statement");
  return node({
    id: "spec#b-r1",
    reference: `dispatch://${KEY}/spec#b-r1`,
    source: SPEC_SOURCE,
    statement: true,
    text: STATEMENT_WORDS,
    tree,
    type: "requirement",
  });
}

export function outline(): TreeNode {
  return node({
    children: [
      commentNode("comment-1", BOB, "Earlier words"),
      commentNode("comment-2", ALICE, "My own words"),
      askNode("ask-1", "open"),
      askNode("ask-2", "answered"),
      statementNode(),
    ],
    id: KEY,
    type: "issue",
  });
}

export function messageNode(id: string, author: Actor, text: string): TreeNode {
  return node({
    author,
    id,
    reference: `dispatch://${KEY}/message/${id}`,
    text,
    type: "message",
  });
}

export function outlineWithout(nodeId: string, drawn: TreeNode = outline()): TreeNode {
  return { ...drawn, children: drawn.children.filter((child) => child.id !== nodeId) };
}

export function outlineRewritten(words: string, drawn: TreeNode = outline()): TreeNode {
  const tree = displayTree(words);
  if (tree === undefined) throw new Error("the engine read no statement");
  return {
    ...drawn,
    children: drawn.children.map((child) =>
      child.id === "spec#b-r1" ? { ...child, text: words, tree } : child
    ),
  };
}

export const BOBS_COMMENT: ReplyItem = {
  author: BOB,
  id: "comment-1",
  kind: "comment",
  text: "Earlier words",
};

export interface Place {
  readonly closed?: boolean;
  readonly documentOpen?: boolean;
  readonly viewOn?: boolean;
}

function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

function ViewRows(): ReactNode {
  const writer = useOutlineWriter();
  return (
    <div aria-label="Spec" role="tree">
      <div aria-selected="true" role="treeitem" tabIndex={0}>
        <Button onClick={() => writer?.replyTo(BOBS_COMMENT)}>Reply</Button>
        <Button onClick={() => writer?.answerNode(askNode("ask-1", "open"))}>Answer</Button>
      </div>
    </div>
  );
}

export type BoxTree = TreeNode | ((comments: readonly CommentWithTrees[]) => TreeNode);

function Page({
  held,
  place,
  root,
}: {
  held: { writer?: OutlineWriter };
  place: Place;
  root: BoxTree;
}): ReactNode {
  held.writer = useOutlineWriter();
  const comments = useQuery({ ...issueCommentsQuery(KEY), enabled: typeof root === "function" });
  const tree = typeof root === "function" ? root(comments.data ?? []) : root;
  const point = useCurrentPoint(tree);
  return (
    <div data-issue-page="">
      {place.viewOn === true ? (
        <ViewRows />
      ) : (
        <IssueTree
          artifacts={new Map()}
          context={new Set()}
          emptyLine="Nothing here."
          filtering={false}
          focusReveal={false}
          holdsEscape={false}
          isClosed={place.closed === true}
          onEditing={() => {}}
          point={point}
          published={publishedTree(tree)}
          reveal={undefined}
          root={tree}
          rootRow
        />
      )}
      <IssueComposer
        documentOpen={place.documentOpen === true}
        isClosed={place.closed === true}
        issueKey={KEY}
        tree={tree}
        viewOn={place.viewOn === true}
      />
    </div>
  );
}

export interface BoxPage {
  readonly press: (user: UserEvent, nodeId: string, key: string) => Promise<void>;
  readonly redraw: (at: Place) => void;
  readonly redrawOutline: (drawn: TreeNode) => void;
  readonly remountWriter: () => void;
  readonly view: RenderResult;
  readonly writer: () => OutlineWriter;
}

export function drawBoxPage(
  client: QueryClient,
  reads: BoxReads,
  place: Place = {},
  root: BoxTree = outline()
): BoxPage {
  client.setQueryData(["asks", KEY], reads.asks);
  client.setQueryData(["comments", KEY], reads.comments);
  client.setQueryData(["issue-messages", KEY], []);
  seedChunk(client, namesValues({ sessions: [plannerAgent().session_id] }), [plannerAgent()]);
  const held: { writer?: OutlineWriter } = {};
  let writerMount = 0;
  const draw = (at: Place, drawn = root) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <NoTooltips>
              <OutlineWriterProvider issueKey={KEY} key={writerMount} openAsks={[]}>
                <IssueScope />
                <Page held={held} place={at} root={drawn} />
              </OutlineWriterProvider>
            </NoTooltips>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw(place));
  return {
    press: async (user, nodeId, key) => {
      const row = rowOf(nodeId);
      await act(async () => row.focus());
      await user.keyboard(key);
    },
    redraw: (at) => view.rerender(draw(at)),
    redrawOutline: (drawn) => view.rerender(draw(place, drawn)),
    remountWriter: () => {
      writerMount += 1;
      view.rerender(draw(place));
    },
    view,
    writer: () => {
      if (held.writer === undefined) throw new Error("the page drew no writer");
      return held.writer;
    },
  };
}

export function answerBoxReads(reads: BoxReads) {
  const commentsRead = spyOn(api, "listComments").mockImplementation(async () => reads.comments);
  const searchRead = spyOn(api, "search").mockResolvedValue(searchResponse([]));
  const registry = answerRegistry([plannerAgent()]);
  const others = [
    spyOn(api, "getAsk").mockImplementation(async (id) => {
      const ask = reads.asks.find((row) => row.id === id);
      if (ask === undefined) throw new Error(`no question ${id} in the reads`);
      return thread(ask);
    }),
    spyOn(api, "listIssueAsks").mockImplementation(async () => reads.asks),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
    registry.listAgents,
    registry.listAgentStates,
    spyOn(api, "getIssueCollaborators").mockResolvedValue(issueCollaborators()),
    spyOn(api, "listUsers").mockResolvedValue([]),
    spyOn(api, "getArchitecture").mockResolvedValue(architectureTree()),
    stubKnownSessions(),
    spyOn(api, "getCommentBody").mockImplementation(async (id) => {
      const comment = reads.comments.find((row) => row.id === id);
      if (comment === undefined) throw new Error(`no comment ${id} in the reads`);
      return { answer: { blocks: [], body: comment.body, id, indexed: false }, etag: '"0"' };
    }),
  ];
  return {
    commentsRead,
    restore: () => {
      for (const spy of [commentsRead, searchRead, ...others]) spy.mockRestore();
    },
    searchRead,
  };
}

export function composerBox(): HTMLElement {
  const found = document.querySelector<HTMLElement>(`[data-testid="${FOOT_BOX_TEST_ID}"]`);
  if (found === null) throw new Error("the page drew no box");
  return found;
}

export function writeField(): HTMLTextAreaElement {
  const found = composerBox().querySelector<HTMLTextAreaElement>("[data-composer-write] textarea");
  if (found === null) throw new Error("the box drew no write line");
  return found;
}

export function targetWords(): string | null {
  const line = [...composerBox().querySelectorAll<HTMLElement>("[data-composer-target]")].find(
    (one) => one.closest("[hidden]") === null
  );
  return line?.firstElementChild?.textContent ?? null;
}

export function targetNamed(doing: string, author: string | undefined, kind: NodeType): string {
  const named = author === undefined ? [] : [author, "·"];
  return [doing, ...named, NODE_TYPE_NAMES[kind]].join(" ");
}

export function replyingTo(author: string | undefined, kind: NodeType): string {
  return targetNamed(CONTROL_LABELS.replying_to, author, kind);
}

export function keptLines(): string[] {
  return within(composerBox())
    .queryAllByRole("status")
    .filter((line) => line.querySelector("blockquote") === null)
    .map((line) => line.textContent ?? "")
    .filter((text) => text.includes(" is kept"));
}

export function goneDrafts(): { draft: string; lead: string; presses: string[] }[] {
  return within(composerBox())
    .queryAllByRole("button", { name: "Discard my draft" })
    .map((discard) => {
      const offer = discard.parentElement?.parentElement?.parentElement;
      return {
        draft: offer?.querySelector("blockquote")?.textContent ?? "",
        lead: offer?.querySelector("p")?.textContent ?? "",
        presses: [...(offer?.querySelectorAll("button") ?? [])].map(
          (press) => press.textContent ?? ""
        ),
      };
    });
}

export const KEPT_FOR_ISSUE = ANSWER_LINES.kept_on_issue;
export const KEPT_FOR_STATEMENT = ANSWER_LINES.kept_on_statement;

export function keptReplyLine(
  author: string,
  kind: keyof typeof COMPOSER_ANSWER_WORDS.kept_reply = "comment"
): string {
  const { after, before } = COMPOSER_ANSWER_WORDS.kept_reply[kind];
  return `${before}${author}${after}`;
}

export const STOPPED_IN_BOX = `${COMPOSER_ANSWER_WORDS.stopped.unconfirmed.before}${KEY_HOURS}${COMPOSER_ANSWER_WORDS.stopped.unconfirmed.after}`;

export function rowOf(nodeId: string): HTMLElement {
  const row = document.querySelector<HTMLElement>(`[data-node-row][data-node-id="${nodeId}"]`);
  if (row === null) throw new Error(`the outline drew no row for ${nodeId}`);
  return row;
}
