import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { cleanup, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactElement, type ReactNode, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import {
  type IntersectionControl,
  installIntersectionObserver,
} from "../../__tests__/intersection-observer";
import { api } from "../../api/client";
import { issueAskThreadsQuery, issueCoverageQuery, issueResultsQuery } from "../../api/queries";
import type {
  Agent,
  CheckBlock,
  Comment,
  DisplayTree,
  IssueChild,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
} from "../../api/types";
import { DESKTOP_WIDTH, stubViewport } from "../margin/margin-fixture";
import { createAgentTitleSelector } from "../refs/agent-registry";
import { AgentTitleScope } from "../refs/agent-title-scope";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { parseIssuePath } from "../refs/routes";
import { useKeymapScope } from "../shell/keymap";
import { measureNearWords } from "./clamp-fixtures";
import { ChangeDraftsProvider } from "./DecisionActions";
import { DecisionsFilterBody } from "./decisions-filter/DecisionsFilterBody";
import {
  decision,
  decisionNode,
  decisionsRead,
  issueDetails,
  KEY,
  type MadeDecision,
  node,
  openAsk,
  SPEC_DOCUMENT,
  shaped,
  specRef,
  statement,
} from "./decisions-filter/decisions-fixtures";
import { DocumentStages } from "./document-stage";
import type { RowSlices } from "./drawn-in-slices";
import { FocusedNodeProvider } from "./focused-node";
import { HeldChipLinesProvider } from "./held-chip-lines";
import { presetPath } from "./issue-address";
import { artifactsBySlug } from "./issue-artifacts";
import type { TreeNode } from "./issue-tree";
import { IssueTreeOwnerProvider } from "./issue-tree-owner";
import { NoTooltips } from "./NoTooltips";
import { readComment, waitInAct } from "./outline-fixtures";
import { NO_FAILED_READS } from "./outline-reads";
import { OutlineRequestProvider } from "./outline-request";
import type { ThreadMark } from "./outline-thread-read";
import { CONTROL_LABELS, EMPTY_STATE_LINES } from "./page-words";
import { PlanFilterBody } from "./plan-filter/PlanFilterBody";
import { presetView } from "./presets";
import { Publisher, publishedTree } from "./projection-fixture";
import { treeOfComments } from "./row-draw-fixtures";
import { ProvidersSlot } from "./slots/providers";
import { StageSlot } from "./slots/stage";
import { AppProviders, stubReads, treeOf } from "./slots/stage-fixtures";
import { SpecFilterBody } from "./spec-filter/SpecFilterBody";
import {
  decision as specDecision,
  decisionNode as specDecisionNode,
  decisionsRead as specDecisionsRead,
  issueDetails as specIssueDetails,
  shaped as specShaped,
  statement as specStatement,
  statementRef,
} from "./spec-filter/spec-fixtures";
import { TreeRows } from "./TreeRows";
import { blockNodeId } from "./tree-drafts";
import type { DrawnRow } from "./tree-fold";
import { treeAnswer } from "./tree-read/tree-fixtures";
import { outlineQuery } from "./tree-read/tree-read";
import { VerificationFilterBody } from "./verification-filter/VerificationFilterBody";
import {
  check,
  checkNode,
  result,
  statementNode,
} from "./verification-filter/verification-fixtures";

/**
 * One owner per view (the architect's ruling on the leave's split, plan v96's "One owner per
 * view"): the reads that are the same for every row of a view - the agent registry, the projects
 * list and the one observer of the tree's tab order - are held once by the view, where it draws
 * its rows (`row-reads.tsx`'s `RowReadsOwner`, `tree-tab-order.ts`), and no row holds one of its
 * own. A thread's read mark reads for itself, as the architect ruled, and so do the readers that
 * would need a line of today's files changed (ruling B): each is named below as a reader outside
 * the owner.
 *
 * Each case draws a view twice, once with more of a face than the other, and counts what each
 * drawing registered that stands while it stands: each listener it subscribed to one of
 * TanStack Query's stores (`Subscribable`, which every query observer, the query cache and the
 * managers are) that the store still holds, those of them on a query observer of the agent
 * registry (`["agents"]`) and of the projects list (`["projects"]`), and each `MutationObserver`
 * it made that observes something. A store is read by the listeners it holds, since a query
 * observer that a `QueriesObserver` lets go of is destroyed, which empties its listeners and
 * calls no unsubscribe. What the view holds once, whatever its rows, cancels out between the two
 * drawings; what grows with them, divided by the faces added, is what each face holds.
 *
 * The faces are the inventory of what a row draws that reaches one of those reads, each drawn in
 * every view where it can appear, with an owner - the view under the page's title scope, as the
 * page draws every view (`issue-tree-owner.tsx`) - and without one, where each row reads for
 * itself, as at the head. With an owner a face holds only the reads of the readers named outside
 * it; without one, those and every reader the owner holds for it. So a reader reached by a path
 * no face names, or one that reads for itself under an owner, fails its face's count.
 */

/** What a drawing registered that stands at one moment (`watchRegistrations`). */
interface Registrations {
  /** Live subscriptions of a query observer of the agent registry (`["agents"]`). */
  readonly registry: number;
  /** Live subscriptions of a query observer of the projects list (`["projects"]`). */
  readonly projects: number;
  /** `MutationObserver`s observing an element. */
  readonly watchers: number;
  /** Live subscriptions of any of TanStack Query's stores, those above among them. */
  readonly subscriptions: number;
}

/** No registration at all. */
const NONE: Registrations = { projects: 0, registry: 0, subscriptions: 0, watchers: 0 };

/** One of TanStack Query's stores, as `Subscribable` makes it. */
interface Store {
  readonly listeners: ReadonlySet<() => void>;
  subscribe(listener: () => void): () => void;
}

/** The base class of TanStack Query's stores, whose `subscribe` every store binds to itself as
 *  it is made: wrapped before a case makes its client, every store the case makes is counted. */
const SUBSCRIBABLE = Object.getPrototypeOf(QueryObserver.prototype) as Store;

/** What a case reads registrations by (`watchRegistrations`): `begin` starts a drawing's count,
 *  `now` reads what that drawing registered that stands, and `restore` ends the count. */
interface RegistrationWatch {
  begin(): void;
  now(): Registrations;
  restore(): void;
}

/** The first part of the key of the query `store` observes, where it is a query observer. */
function readOf(store: Store): unknown {
  return store instanceof QueryObserver ? store.getCurrentQuery().queryKey[0] : undefined;
}

/** Counts, from now until `restore`, what each drawing registers (`Registrations`). */
function watchRegistrations(): RegistrationWatch {
  const subscribe = SUBSCRIBABLE.subscribe;
  let subscribed: { readonly listener: () => void; readonly store: Store }[] = [];
  const spy = spyOn(SUBSCRIBABLE, "subscribe").mockImplementation(function (
    this: Store,
    listener: () => void
  ) {
    subscribed.push({ listener, store: this });
    return subscribe.call(this, listener);
  });
  const Original = globalThis.MutationObserver;
  let made: Counted[] = [];
  class Counted extends Original {
    watching = false;
    constructor(callback: MutationCallback) {
      super(callback);
      made.push(this);
    }
    override observe(target: Node, options?: MutationObserverInit): void {
      this.watching = true;
      super.observe(target, options);
    }
    override disconnect(): void {
      this.watching = false;
      super.disconnect();
    }
  }
  globalThis.MutationObserver = Counted;
  return {
    begin: () => {
      subscribed = [];
      made = [];
    },
    now: () => {
      const live = subscribed.filter(({ listener, store }) => store.listeners.has(listener));
      return {
        projects: live.filter(({ store }) => readOf(store) === "projects").length,
        registry: live.filter(({ store }) => readOf(store) === "agents").length,
        subscriptions: live.length,
        watchers: made.filter((observer) => observer.watching).length,
      };
    },
    restore: () => {
      spy.mockRestore();
      globalThis.MutationObserver = Original;
    },
  };
}

/** The server's reading of each text the cases hold, read once for each text. */
const READINGS = new Map<string, DisplayTree | undefined>();

/** The server's reading of `text`, read once (`READINGS`). */
function readingOf(text: string): DisplayTree | undefined {
  if (!READINGS.has(text)) READINGS.set(text, displayTree(text));
  return READINGS.get(text);
}

// The rows draw their words through the shared renderer, whose engine loads lazily: loaded first,
// every row draws its words in the commit that mounts it.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

let registrations: RegistrationWatch | undefined;
let restoreViewport: () => void = () => {};
beforeEach(() => {
  restoreViewport = stubViewport(DESKTOP_WIDTH);
});
afterEach(() => {
  cleanup();
  registrations?.restore();
  registrations = undefined;
  restoreViewport();
});

/** `threads` threads of the issue, each a head and `replies` replies by the reader (alice), the
 *  last reply the thread's newest write, which carries the thread's read mark. */
function threadsOf(threads: number, replies: number): readonly Comment[] {
  let minute = 0;
  return Array.from({ length: threads }, (_, thread) => [
    readComment(`head-${thread}`, minute++),
    ...Array.from({ length: replies }, (_unused, reply) =>
      readComment(`reply-${thread}-${reply}`, minute++, `head-${thread}`)
    ),
  ]).flat();
}

/** Draws Conversation as the page's root draws it (`IssueOutlinePage.tsx`): the stage under the
 *  page's providers and the owner of the issue's tree, whose title scope every view is drawn
 *  under. It waits until the stage draws a row of each of `comments` and no read is out, then for
 *  the work the page does of its own after that, and answers what it registered that stands
 *  while it does. */
async function heldByConversation(comments: readonly Comment[]): Promise<Registrations> {
  const stubs = stubReads();
  stubs.push(
    spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) =>
      query.view === undefined ? treeOfComments(comments, READINGS) : treeOf([])
    ),
    spyOn(api, "listMyReplies").mockResolvedValue({ rows: [], total: 0 } as never)
  );
  const path = presetPath(KEY, "conversation");
  const route = parseIssuePath(path);
  if (route === undefined) throw new Error("the fixture names no issue");
  const issue = issueDetails();
  registrations?.begin();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <AppProviders client={client}>
        <ProvidersSlot issue={issue} route={route}>
          <IssueTreeOwnerProvider issue={issue}>
            <StageSlot issue={issue} route={route} />
          </IssueTreeOwnerProvider>
        </ProvidersSlot>
      </AppProviders>
    </MemoryRouter>
  );
  try {
    await waitFor(() => {
      expect(client.isFetching(), "a read the page sent is still out").toBe(0);
      expect(
        view.container.querySelectorAll("[data-issue-body] [data-node-row]").length,
        "Conversation drew fewer rows than the issue holds comments"
      ).toBe(comments.length);
    });
    await waitInAct(100);
    return registrations?.now() ?? NONE;
  } finally {
    view.unmount();
    for (const stub of stubs) stub.mockRestore();
  }
}

// What the row owner proved before: a row of Conversation drawn by the page itself holds no
// read and no observer, whatever it reads. Both drawings hold the same three threads, and so the
// same three read marks, each of which reads for itself (the architect's ruling): what grows with
// the rows is the rows' alone.
test("a row of Conversation holds no read and no observer of its own: what the view holds does not grow with its rows", async () => {
  registrations = watchRegistrations();
  const fewer = threadsOf(3, 1);
  const more = threadsOf(3, 3);
  const held = { fewer: await heldByConversation(fewer), more: await heldByConversation(more) };
  const added = more.length - fewer.length;
  expect(
    {
      projects: (held.more.projects - held.fewer.projects) / added,
      registry: (held.more.registry - held.fewer.registry) / added,
      subscriptions: (held.more.subscriptions - held.fewer.subscriptions) / added,
      watchers: (held.more.watchers - held.fewer.watchers) / added,
    },
    "what each of Conversation's rows holds"
  ).toEqual(NONE);
});

/** The parties Dispatch knows: a session the registry lists, and a role a listed session holds. */
const SESSION = "7c0f3a52-5d0e-4b8e-9a51-2f4d6c8e1b90";
const AGENTS = [
  { roles: [], session_id: SESSION, title: "Planner" },
  { roles: ["reviewer"], session_id: "role-holder", title: "Holder" },
] as unknown as Agent[];

/** The issue every view but Spec is drawn for, and its documents by slug. */
const ISSUE = issueDetails();
const ARTIFACTS = artifactsBySlug(ISSUE);

/** The page's own `issue` scope, which a view's keys are registered in. */
function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

/** What a view is drawn over: its rows' nodes, the decisions read's decisions, the outline's
 *  thread marks and the results read's checks. */
interface Drawn {
  readonly checks: readonly CheckBlock[];
  readonly made: readonly MadeDecision[];
  readonly marks: readonly (readonly [string, ThreadMark])[];
  readonly nodes: readonly TreeNode[];
}

/** One reader a face reaches, and what of the owner's reads it holds of its own where no owner
 *  stands above: a reader the owner holds for every row reads nothing of its own under one, and
 *  one `outside` the owner reads for itself either way. */
interface Reader {
  readonly name: string;
  readonly outside?: true;
  readonly projects?: number;
  readonly registry?: number;
}

/** One face of a row: what it adds to a view for its `copy`th copy, the rows it adds, and the
 *  readers it reaches. `press` acts on what is drawn before it is counted. */
interface Face {
  readonly add: (copy: number) => Partial<Drawn>;
  readonly name: string;
  readonly press?: (container: HTMLElement) => Promise<void>;
  readonly readers: readonly Reader[];
  readonly rows?: number;
}

/** One view of the page, drawn over what its faces add. */
interface View {
  /** Lays the page out for the view's drawings, and answers what puts it back. */
  readonly around?: () => () => void;
  /** What every drawing of the view holds, whatever its faces. */
  readonly base: Partial<Drawn>;
  readonly decisions?: (made: readonly MadeDecision[]) => IssueDecisions;
  readonly draw: (drawn: Drawn, owned: boolean, client: QueryClient) => ReactElement;
  readonly name: string;
  /** What the view holds of the owner's reads once for all its rows, with an owner (`owned`)
   *  and without one, and the readers it holds outside the owner by name. */
  readonly once: {
    readonly owned: Omit<Registrations, "subscriptions">;
    readonly outside: readonly string[];
  };
  /** Waits for the work the view does once its rows are drawn. */
  readonly settle?: () => Promise<void>;
}

// The readers a face reaches, each by the line that reads. Each reads the registry or the
// projects list once a row; the owner holds it for every row of a view under it.
const MARGIN: Reader = { name: "the row's margin (`NodeRow.tsx`'s `RowMargin`)", registry: 1 };
const WORDS: Reader = {
  name: "the names of the row's words (`RowText`'s `useRowNames`)",
  registry: 1,
};
const DECISIONS_ROW: Reader = {
  name: "the people a Decisions row names (`DecisionsRow.tsx`)",
  registry: 1,
};
const CHIP: Reader = { name: "a chip's deleted line (`NodeRow.tsx`'s `Chip`)", registry: 1 };
const CHIP_LINE: Reader = { name: "a chip's line (`useRowHeadline` in `Chip`)", projects: 1 };
const HELD_LINE: Reader = { name: "a held chip's line (`HeldChipName`)", projects: 1 };
const LABEL: Reader = {
  name: "an own name read's or a reference link's label (`reference-target.ts`'s `useReferenceLabel`)",
  registry: 1,
};
const DELETED: Reader = { name: "a deleted line (`node-line.tsx`'s `DeletedLine`)", registry: 1 };
const HEADING: Reader = {
  name: "a decision's heading (`DecisionActions.tsx`'s `DecisionControls`)",
  projects: 1,
};
const QUOTE: Reader = {
  name: "the quote of the Change form (`DecisionActions.tsx`'s `ChangeComposer`)",
  projects: 1,
};
const TASK_LINE: Reader = { name: "a task's line (`node-line.tsx`'s `useNodeLine`)", projects: 1 };
const SPEC_AUTHOR: Reader = { name: "a Spec decision's author (Spec's `Author`)", registry: 1 };
const RESULT_AUTHOR: Reader = {
  name: "a result's author (Verification's `Author`)",
  registry: 1,
};
// The readers outside the owner (ruling B), each its own read under an owner as without one.
const PARTY: Reader = {
  name: "a party's own read of the registry (`reference-target.ts:771-775`)",
  outside: true,
  registry: 1,
};
const CLAIM: Reader = {
  name: "a claimed child's session (`AgentName.tsx:318`'s `SessionAgentName`)",
  outside: true,
  registry: 1,
};
const PICKER: Reader = {
  name: "the Change form's picker (`useRefPicker.ts:342-343`)",
  outside: true,
  registry: 2,
};
const OPTION_KEYS: Reader = {
  name: "an option's body that names a key (`useTextReferences.ts:81`)",
  outside: true,
  projects: 1,
};
// The thread's read mark reads who is reading and their unread set for itself (the architect's
// ruling), none of which is the registry or the projects list.
const MARK: Reader = { name: "a thread's read mark (`ThreadReadMark`)", outside: true };

/** What `readers` hold of the owner's reads: with an owner, those outside it; without one, all. */
function heldOf(readers: readonly Reader[], owned: boolean): Omit<Registrations, "subscriptions"> {
  const held = readers.filter((reader) => !owned || reader.outside === true);
  return {
    projects: held.reduce((sum, reader) => sum + (reader.projects ?? 0), 0),
    registry: held.reduce((sum, reader) => sum + (reader.registry ?? 0), 0),
    watchers: 0,
  };
}

/** The page around a view: the app's providers, the names store with every chip of `root`
 *  published, the held chip lines, the page's words, and the page's title scope where `owned`
 *  holds, which every view of the page is drawn under (`issue-tree-owner.tsx`). */
function Page({
  children,
  client,
  owned,
  root,
}: {
  readonly children: ReactNode;
  readonly client: QueryClient;
  readonly owned: boolean;
  readonly root: TreeNode;
}): ReactNode {
  const [select] = useState(createAgentTitleSelector);
  const inner = (
    <NoTooltips>
      <HeldChipLinesProvider namesFailed={false} root={root}>
        {children}
      </HeldChipLinesProvider>
    </NoTooltips>
  );
  return (
    <MemoryRouter>
      <AppProviders client={client}>
        <OutlineRequestProvider>
          <FocusedNodeProvider>
            <DocumentStages>
              <IssueScope />
              <Publisher published={publishedTree(root)} />
              {owned ? <AgentTitleScope select={select}>{inner}</AgentTitleScope> : inner}
            </DocumentStages>
          </FocusedNodeProvider>
        </OutlineRequestProvider>
      </AppProviders>
    </MemoryRouter>
  );
}

/** A client holding every read a view is built from, answered, so no drawing asks for one: the
 *  registry, which lists the parties, and the decisions read `decisions` gives. */
function clientOf(decisions: IssueDecisions): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["agents"], AGENTS);
  client.setQueryData(["decisions", KEY], decisions);
  client.setQueryData(issueCoverageQuery(KEY).queryKey, {
    gaps: [],
    has_plan: false,
    issue: KEY,
    requirements: [],
    spec_artifact_id: SPEC_DOCUMENT.id,
  });
  client.setQueryData(issueResultsQuery(KEY).queryKey, {
    checks: [],
    issue: KEY,
    verification_artifact_id: "",
  });
  client.setQueryData(issueAskThreadsQuery(KEY).queryKey, []);
  client.setQueryData(["asks", KEY, "thread"], []);
  client.setQueryData(outlineQuery(KEY, "conversation").queryKey, treeAnswer([]));
  client.setQueryData(["artifact", SPEC_DOCUMENT.id, "blocks"], []);
  return client;
}

/** The reads a drawing may make of a target it names, each never answered: the reads the cases
 *  count are the observers they mount, not what they answer. */
function targetReads(): { mockRestore(): void }[] {
  const never = () => new Promise<never>(() => {});
  return [
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "listMyReplies").mockResolvedValue({ rows: [], total: 0 } as never),
    spyOn(api, "listAgents").mockImplementation(never),
    spyOn(api, "getIssueSummary").mockImplementation(never),
    spyOn(api, "getProjectDocumentSummary").mockImplementation(never),
    spyOn(api, "getComment").mockImplementation(never),
  ];
}

/** The issue as a tree, with `nodes` under it. */
function issueRoot(nodes: readonly TreeNode[], title = ISSUE.title): TreeNode {
  return node({ children: [...nodes], id: KEY, text: title, type: "issue" });
}

/** The outline's views - Conversation, Graph and Plan's steps - as the outline draws them: each
 *  node a row of one tree, drawn by `TreeRows`, under the tree's drafts of a Change. */
function Outline({
  nodes,
  threads,
}: {
  readonly nodes: readonly TreeNode[];
  readonly threads: ReadonlyMap<string, ThreadMark>;
}): ReactNode {
  const container = useRef<HTMLDivElement>(null);
  const slices = useRef<RowSlices | null>(null);
  const rows = nodes.map((each): DrawnRow => ({ kind: "node", level: 1, node: each, trail: [] }));
  return (
    <div aria-label={CONTROL_LABELS.tree} ref={container} role="tree">
      <ChangeDraftsProvider>
        <TreeRows
          anchor={undefined}
          artifacts={ARTIFACTS}
          container={container}
          context={new Set()}
          focused={undefined}
          isClosed={false}
          needed={[]}
          onFocus={() => {}}
          onPage={() => {}}
          onToggle={() => {}}
          rows={rows}
          slices={slices}
          tabStop={undefined}
          threads={threads}
          unplaced={undefined}
        />
      </ChangeDraftsProvider>
    </div>
  );
}

/** A comment by the reader, with its words read by the server. */
function comment(id: string, text: string, partial: Partial<TreeNode> = {}): TreeNode {
  return node({
    author: { id: "alice", kind: "user" },
    id,
    reference: `dispatch://${KEY}/comment/${id}`,
    text,
    tree: readingOf(text),
    type: "comment",
    ...partial,
  });
}

const OUTLINE: View = {
  base: { nodes: [comment("base-1", "Plain words."), comment("base-2", "More plain words.")] },
  draw: ({ marks, nodes }, owned, client) => (
    <Page client={client} owned={owned} root={issueRoot(nodes)}>
      <Outline nodes={nodes} threads={new Map(marks)} />
    </Page>
  ),
  name: "the outline",
  once: { outside: [], owned: { projects: 1, registry: 1, watchers: 1 } },
};

/** The issue the Spec view is drawn for: its spec and its decisions document. */
const SPEC_ISSUE: IssueDetails = specIssueDetails();

const SPEC: View = {
  base: { nodes: [specStatement("s1"), specStatement("s2")] },
  decisions: (made) => specDecisionsRead(made),
  draw: ({ nodes }, owned, client) => {
    const root = issueRoot(nodes, SPEC_ISSUE.title);
    return (
      <Page client={client} owned={owned} root={root}>
        <SpecFilterBody
          context={new Set()}
          counts={undefined}
          emptyLine={EMPTY_STATE_LINES.spec}
          holdsEscape={false}
          issue={SPEC_ISSUE}
          namesLine={NO_FAILED_READS}
          onEditing={() => {}}
          published={publishedTree(root)}
          reader="alice"
          readsSettled
          root={root}
          view={presetView(root, "spec", "", new Set()).root}
        />
      </Page>
    );
  },
  name: "Spec",
  // The names of the issue's records the view reads above where it draws its rows
  // (`one-line.ts`'s `useDeletedActorsAuthor`), outside any owner, as plan v96 has it.
  once: {
    outside: ["`useIssueNames`"],
    owned: { projects: 1, registry: 2, watchers: 1 },
  },
};

/** The plan document, whose blocks are the plan's tasks. */
const PLAN_SLUG = "plan-md";

/** One task of the plan, with `text` as its words. */
function task(id: string, text: string): TreeNode {
  return node({
    id: blockNodeId(PLAN_SLUG, id),
    reference: `dispatch://${KEY}/artifact/${PLAN_SLUG}#b-${id}`,
    text,
    type: "plan_task",
  });
}

const PLAN: View = {
  base: { nodes: [task("t1", "Task one."), task("t2", "Task two.")] },
  draw: ({ nodes }, owned, client) => {
    const root = issueRoot(nodes);
    return (
      <Page client={client} owned={owned} root={root}>
        <PlanFilterBody
          artifacts={new Map()}
          context={new Set()}
          emptyLine={EMPTY_STATE_LINES.plan}
          focusReveal={false}
          holdsEscape={false}
          isClosed={false}
          namesLine={NO_FAILED_READS}
          onEditing={() => {}}
          plan={nodes}
          published={publishedTree(root)}
          reads={{ state: "answered" }}
          reveal={undefined}
          root={root}
          rootRow={false}
        />
      </Page>
    );
  },
  name: "Plan",
  once: { outside: [], owned: { projects: 1, registry: 1, watchers: 0 } },
};

/** The coverage read over `statements`, each served by the checks drawn under it. */
function coverageOf(statements: readonly TreeNode[]): IssueCoverage {
  return {
    gaps: [],
    has_plan: false,
    issue: KEY,
    requirements: statements.flatMap((one) =>
      one.reference === undefined
        ? []
        : [
            {
              block_id: one.reference.slice(one.reference.lastIndexOf("#b-") + "#b-".length),
              checks: one.children.length,
              gaps: [],
              plan_tasks: 0,
              ref: one.reference,
              text: one.text,
            },
          ]
    ),
    spec_artifact_id: SPEC_DOCUMENT.id,
  };
}

/** Lays every element out `height` px tall, as the Verification body's drawn test lays its rows
 *  out: a statement's cut reads the words' own boxes (`CutWords`). */
function layOut(height: number): () => void {
  const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
  Object.defineProperty(HTMLElement.prototype, "scrollHeight", {
    configurable: true,
    get: () => height,
  });
  // On Element, which owns the method: a spy on HTMLElement leaves an own property behind once
  // restored, which hides every later spy on Element (Margin.landing.test.tsx's `stubRects`).
  const box = spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue(
    new DOMRect(0, 0, 600, height)
  );
  return () => {
    if (own === undefined) Reflect.deleteProperty(HTMLElement.prototype, "scrollHeight");
    else Object.defineProperty(HTMLElement.prototype, "scrollHeight", own);
    box.mockRestore();
  };
}

/** The intersection observer the Verification view's drawings report through, which brings
 *  every row's words near so their cut is measured (`measureNearWords`). */
let near: IntersectionControl | undefined;

const VERIFICATION: View = {
  around: () => {
    const restore = layOut(9600);
    near = installIntersectionObserver();
    return () => {
      restore();
      near?.restore();
      near = undefined;
    };
  },
  base: {
    nodes: [statementNode("v1", "The page draws v1."), statementNode("v2", "The page draws v2.")],
  },
  draw: ({ checks, nodes }, owned, client) => {
    const root = node({ children: [...nodes], id: KEY, text: "An issue", type: "issue" });
    const view = presetView(root, "verification", "", new Set());
    return (
      <Page client={client} owned={owned} root={root}>
        <VerificationFilterBody
          checks={checks}
          context={view.context}
          coverage={coverageOf(nodes)}
          namesLine={NO_FAILED_READS}
          published={publishedTree(root)}
          reads={{ state: "answered" }}
          view={view.root}
          whole={undefined}
        />
      </Page>
    );
  },
  name: "Verification",
  once: { outside: [], owned: { projects: 1, registry: 1, watchers: 0 } },
  settle: async () => {
    if (near !== undefined) await measureNearWords(near);
  },
};

/** A decision of the agent's that rests on the issue's statement `s1`, which the Decisions view
 *  draws in its review list (a decision no statement rests on stands in its folded foot). */
const resting = (block: string): MadeDecision =>
  decision(block, { links: [shaped(specRef("s1"))] });

const DECISIONS: View = {
  base: {
    made: [resting("d-base-1"), resting("d-base-2")],
    nodes: [
      statement("s1"),
      decisionNode("d-base-1", { waiting: true }),
      decisionNode("d-base-2", { waiting: true }),
    ],
  },
  draw: ({ nodes }, owned, client) => {
    const root = issueRoot(nodes);
    return (
      <Page client={client} owned={owned} root={root}>
        <DecisionsFilterBody
          artifacts={ARTIFACTS}
          emptyLine={EMPTY_STATE_LINES.decisions}
          holdsEscape={false}
          isClosed={false}
          issue={ISSUE}
          namesLine={NO_FAILED_READS}
          published={publishedTree(root)}
          reader="alice"
          root={root}
          view={presetView(root, "decisions", "", new Set()).root}
        />
      </Page>
    );
  },
  name: "Decisions",
  once: { outside: [], owned: { projects: 1, registry: 1, watchers: 1 } },
};

/** The words a face's row holds, each read by the server. */
const PARTY_WORDS = `Ask dispatch://agent/${SESSION} and dispatch://role/reviewer to look.`;
const KEY_WORDS = "Read CORE-2 and CORE-3 first.";
const SHOT = `dispatch://${KEY}/artifact/shot-png`;
const PICTURE_WORDS = `![shot](${SHOT})`;
// Sixty words over 400 lines of 24 px: a statement whose words are cut (`CutWords`).
const LONG_WORDS = Array.from({ length: 60 }, (_unused, at) => `word${at + 1}`).join(" ");

/** Presses Change on every decision drawn, which opens its form. */
async function pressChange(container: HTMLElement): Promise<void> {
  const user = userEvent.setup();
  for (const control of container.querySelectorAll<HTMLElement>('[data-row-action="change"]')) {
    await user.click(control);
  }
}

/** A face whose row is one node holding `text`, made by `make`. */
function wordsFace(
  name: string,
  text: string,
  readers: readonly Reader[],
  make: (id: string, text: string) => TreeNode
): Face {
  const id = name.replaceAll(" ", "-");
  return { add: (copy) => ({ nodes: [make(`${id}-${copy}`, text)] }), name, readers };
}

/** An open question offering one option whose label is `label`. */
function askOffering(id: string, label: string): TreeNode {
  return openAsk(id, true, {
    options: [{ label, labelTree: readingOf(label) }],
    text: `Which way for ${id}?`,
    tree: readingOf(`Which way for ${id}?`),
  });
}

/** Each view, with every face of the inventory that can appear in it. */
const INVENTORY: readonly (readonly [View, readonly Face[]])[] = [
  [
    OUTLINE,
    [
      {
        add: (copy) => ({
          nodes: [
            decisionNode(`chip-${copy}`, {
              chips: [{ answered: false, gone: false, ref: "dispatch://CORE-7" }],
              tree: readingOf(`The decision chip-${copy}.`),
            }),
          ],
        }),
        name: "a chip",
        readers: [MARGIN, WORDS, CHIP, CHIP_LINE],
      },
      {
        add: (copy) => ({
          nodes: [
            decisionNode(`party-chip-${copy}`, {
              chips: [{ answered: true, gone: false, ref: `dispatch://agent/${SESSION}` }],
              tree: readingOf(`The decision party-chip-${copy}.`),
            }),
          ],
        }),
        name: "a chip naming a party",
        readers: [MARGIN, WORDS, CHIP, CHIP_LINE, LABEL, PARTY],
      },
      {
        // A chip whose target's name has not come: it holds its place with the line the tree
        // holds for the block (`HeldChipName`), which names a session and a role.
        add: (copy) => ({
          nodes: [
            decisionNode(`held-${copy}`, {
              children: [
                statement(`held-target-${copy}`, {
                  text: PARTY_WORDS,
                  tree: readingOf(PARTY_WORDS),
                }),
              ],
              chips: [{ answered: false, gone: false, ref: specRef(`held-target-${copy}`) }],
              tree: readingOf(`The decision held-${copy}.`),
            }),
          ],
        }),
        name: "a held chip whose line names a session and a role",
        readers: [MARGIN, WORDS, CHIP, CHIP_LINE, HELD_LINE, LABEL, LABEL, PARTY, PARTY],
      },
      wordsFace("words naming keys", KEY_WORDS, [MARGIN, WORDS], comment),
      wordsFace(
        "words naming a session and a role",
        PARTY_WORDS,
        [MARGIN, WORDS, LABEL, LABEL, PARTY, PARTY],
        comment
      ),
      wordsFace("a picture in words", PICTURE_WORDS, [MARGIN, WORDS, LABEL], comment),
      {
        add: (copy) => ({ nodes: [askOffering(`ask-keys-${copy}`, "Take CORE-2")] }),
        name: "an option naming a key",
        readers: [MARGIN, WORDS, OPTION_KEYS],
      },
      {
        add: (copy) => ({
          nodes: [askOffering(`ask-link-${copy}`, `See dispatch://${KEY}/comment/c-${copy}.`)],
        }),
        name: "an option naming a comment (`RefLink`)",
        readers: [MARGIN, WORDS, LABEL],
      },
      {
        add: (copy) => ({
          made: [decision(`wait-${copy}`)],
          nodes: [decisionNode(`wait-${copy}`, { waiting: true })],
        }),
        name: "a decision that waits for review",
        readers: [MARGIN, WORDS, HEADING],
      },
      {
        add: (copy) => ({
          made: [decision(`change-${copy}`)],
          nodes: [decisionNode(`change-${copy}`, { waiting: true })],
        }),
        name: "an open Change form, with its picker",
        press: pressChange,
        readers: [MARGIN, WORDS, HEADING, QUOTE, PICKER],
      },
      {
        add: (copy) => {
          const child: IssueChild = {
            active_at: "2026-11-05T12:00:00Z",
            claim: { actor: { id: SESSION, kind: "session" }, at: "2026-11-05T12:00:00Z" },
            external_links: null,
            key: `CORE-${10 + copy}`,
            status: "in_progress",
            subtree_done: 0,
            subtree_total: 0,
            title: `Child ${copy}`,
          };
          return {
            nodes: [node({ child, id: child.key, text: child.title, type: "child_issue" })],
          };
        },
        name: "a claimed child issue (`ChildIssueFacts`)",
        readers: [MARGIN, CLAIM],
      },
      {
        add: (copy) => ({
          marks: [
            [
              `deleted-${copy}`,
              { at: "2026-11-05T12:00:00Z", issueKey: KEY, threadId: `deleted-${copy}` },
            ],
          ],
          nodes: [
            comment(`deleted-${copy}`, "", {
              deletedAt: "2026-11-05T12:00:00Z",
              deletedBy: { id: "alice", kind: "user" },
            }),
          ],
        }),
        name: "a deleted line with a thread's read mark",
        readers: [MARGIN, DELETED, MARK],
      },
      {
        add: (copy) => ({
          nodes: [
            comment(`shot-${copy}`, `Result ${copy}.`, {
              facts: [{ draw: "picture", name: "screenshot", value: SHOT }],
            }),
          ],
        }),
        name: "a screenshot fact",
        readers: [MARGIN, WORDS, LABEL],
      },
    ],
  ],
  [
    SPEC,
    [
      {
        add: (copy) => ({
          nodes: [
            specStatement(`chip-${copy}`, {
              chips: [{ answered: false, gone: false, ref: "dispatch://CORE-7" }],
            }),
          ],
        }),
        name: "a chip",
        readers: [WORDS, CHIP, CHIP_LINE],
      },
      {
        add: (copy) => ({
          nodes: [
            specStatement(`party-chip-${copy}`, {
              chips: [{ answered: true, gone: false, ref: `dispatch://agent/${SESSION}` }],
            }),
          ],
        }),
        name: "a chip naming a party",
        readers: [WORDS, CHIP, CHIP_LINE, LABEL, PARTY],
      },
      wordsFace("words naming keys", KEY_WORDS, [WORDS], (id, text) =>
        specStatement(id, { text, tree: readingOf(text) })
      ),
      wordsFace(
        "words naming a session and a role",
        PARTY_WORDS,
        [WORDS, LABEL, LABEL, PARTY, PARTY],
        (id, text) => specStatement(id, { text, tree: readingOf(text) })
      ),
      wordsFace("a picture in words", PICTURE_WORDS, [WORDS, LABEL], (id, text) =>
        specStatement(id, { text, tree: readingOf(text) })
      ),
      {
        // A statement an agent's decision rests on: the decision's cell beside it draws the
        // decision's words and names its author (Spec's `Author`), and the statement's line of
        // what decided it names that author again (`Because`).
        add: (copy) => ({
          made: [
            specDecision({
              block_id: `decided-${copy}`,
              kind: "agent",
              links: [specShaped(statementRef(`decided-on-${copy}`))],
            }),
          ],
          nodes: [specStatement(`decided-on-${copy}`), specDecisionNode(`decided-${copy}`)],
        }),
        name: "a decision beside a statement",
        readers: [WORDS, WORDS, SPEC_AUTHOR, SPEC_AUTHOR],
      },
    ],
  ],
  [
    PLAN,
    [
      wordsFace("a task's line naming keys", KEY_WORDS, [TASK_LINE, LABEL, LABEL], task),
      wordsFace(
        "a task's line naming a session and a role",
        PARTY_WORDS,
        [TASK_LINE, LABEL, LABEL, PARTY, PARTY],
        task
      ),
    ],
  ],
  [
    VERIFICATION,
    [
      wordsFace("words naming keys", KEY_WORDS, [WORDS], (id, text) => statementNode(id, text)),
      wordsFace(
        "words naming a session and a role",
        PARTY_WORDS,
        [WORDS, LABEL, LABEL, PARTY, PARTY],
        (id, text) => statementNode(id, text)
      ),
      wordsFace("a picture in words", PICTURE_WORDS, [WORDS, LABEL], (id, text) =>
        statementNode(id, text)
      ),
      wordsFace("cut words (`CutWords`)", LONG_WORDS, [WORDS], (id, text) =>
        statementNode(id, text)
      ),
      {
        // A statement and the check under it, whose latest result recorded a screenshot, drawn
        // once the check is pressed open.
        add: (copy) => {
          const block = check({
            block_id: `c-shot-${copy}`,
            results: [
              result({
                check_block_id: `c-shot-${copy}`,
                id: `r-shot-${copy}`,
                screenshots: [SHOT],
              }),
            ],
          });
          return {
            checks: [block],
            nodes: [
              statementNode(`shot-${copy}`, `The page draws shot ${copy}.`, [checkNode(block)]),
            ],
          };
        },
        name: "a screenshot fact",
        // The check's facts, the screenshot among them, are drawn once its words are pressed.
        press: async (container) => {
          const user = userEvent.setup();
          for (const words of container.querySelectorAll<HTMLElement>(
            "[data-verification-check] [data-verification-check-words]"
          )) {
            await user.click(words);
          }
        },
        readers: [WORDS, WORDS, WORDS, RESULT_AUTHOR, LABEL],
        rows: 2,
      },
    ],
  ],
  [
    DECISIONS,
    [
      {
        add: (copy) => ({
          made: [resting(`wait-${copy}`)],
          nodes: [decisionNode(`wait-${copy}`, { waiting: true })],
        }),
        name: "a decision that waits for review",
        readers: [DECISIONS_ROW, MARGIN, WORDS, HEADING],
      },
      {
        add: (copy) => ({
          made: [resting(`change-${copy}`)],
          nodes: [decisionNode(`change-${copy}`, { waiting: true })],
        }),
        name: "an open Change form, with its picker",
        press: pressChange,
        readers: [DECISIONS_ROW, MARGIN, WORDS, HEADING, QUOTE, PICKER],
      },
      wordsFace("words naming keys", KEY_WORDS, [DECISIONS_ROW, MARGIN, WORDS], (id, text) =>
        openAsk(id, true, { text, tree: readingOf(text) })
      ),
      wordsFace(
        "words naming a session and a role",
        PARTY_WORDS,
        [DECISIONS_ROW, MARGIN, WORDS, LABEL, LABEL, PARTY, PARTY],
        (id, text) => openAsk(id, true, { text, tree: readingOf(text) })
      ),
      wordsFace(
        "a picture in words",
        PICTURE_WORDS,
        [DECISIONS_ROW, MARGIN, WORDS, LABEL],
        (id, text) => openAsk(id, true, { text, tree: readingOf(text) })
      ),
      {
        add: (copy) => ({ nodes: [askOffering(`ask-keys-${copy}`, "Take CORE-2")] }),
        name: "an option naming a key",
        readers: [DECISIONS_ROW, MARGIN, WORDS, OPTION_KEYS],
      },
      {
        add: (copy) => ({
          nodes: [askOffering(`ask-link-${copy}`, `See dispatch://${KEY}/comment/c-${copy}.`)],
        }),
        name: "an option naming a comment (`RefLink`)",
        readers: [DECISIONS_ROW, MARGIN, WORDS, LABEL],
      },
    ],
  ],
];

/** What `view` registered that stands, drawn with `copies` copies of `face` beside its own rows,
 *  with an owner where `owned` holds, once the work the rows do of their own after their first
 *  drawing is done; and how many rows it drew. */
async function heldBy(
  view: View,
  face: Face | undefined,
  copies: number,
  owned: boolean
): Promise<Registrations & { readonly rows: number }> {
  const checks = [...(view.base.checks ?? [])];
  const made = [...(view.base.made ?? [])];
  const marks = [...(view.base.marks ?? [])];
  const nodes = [...(view.base.nodes ?? [])];
  for (let copy = 0; copy < copies && face !== undefined; copy += 1) {
    const added = face.add(copy);
    checks.push(...(added.checks ?? []));
    made.push(...(added.made ?? []));
    marks.push(...(added.marks ?? []));
    nodes.push(...(added.nodes ?? []));
  }
  const reads = targetReads();
  const laidOut = view.around?.();
  registrations?.begin();
  const client = clientOf((view.decisions ?? decisionsRead)(made));
  const drawn = render(view.draw({ checks, made, marks, nodes }, owned, client));
  try {
    await waitInAct(50);
    await view.settle?.();
    await face?.press?.(drawn.container);
    await waitInAct(100);
    return {
      ...(registrations?.now() ?? NONE),
      rows: drawn.container.querySelectorAll("[data-node-row]").length,
    };
  } finally {
    drawn.unmount();
    laidOut?.();
    for (const read of reads) read.mockRestore();
  }
}

/** What each copy of `face` holds in `view`: the difference between a drawing with three copies
 *  and one with one, over the two added, so what the view holds once cancels out. */
async function heldByFace(
  view: View,
  face: Face,
  owned: boolean
): Promise<Omit<Registrations, "subscriptions"> & { readonly rows: number }> {
  const one = await heldBy(view, face, 1, owned);
  const three = await heldBy(view, face, 3, owned);
  return {
    projects: (three.projects - one.projects) / 2,
    registry: (three.registry - one.registry) / 2,
    rows: (three.rows - one.rows) / 2,
    watchers: (three.watchers - one.watchers) / 2,
  };
}

for (const [view, faces] of INVENTORY) {
  for (const face of faces) {
    test(`${view.name}: ${face.name}, with an owner and without one, holds of the registry, the projects list and the tab order only what its readers outside the owner hold`, async () => {
      registrations = watchRegistrations();
      for (const owned of [true, false]) {
        const held = await heldByFace(view, face, owned);
        expect(
          held,
          `${face.name} in ${view.name}, ${owned ? "with" : "without"} an owner`
        ).toEqual({ ...heldOf(face.readers, owned), rows: face.rows ?? 1 });
      }
    });
  }
}

// What each view holds once for all its rows: with an owner, the owner's one read of the registry
// and of the projects list - the view's own readers of the agent text among the rows' (`TreeRows`,
// `DecisionsFilterBody`) - the readers it holds outside the owner by name, and one observer of
// the tab order for a tree whose rows take their controls out of it.
for (const [view] of INVENTORY) {
  test(`${view.name} holds the registry and the projects list once, in its owner, and one observer of its tree's tab order`, async () => {
    registrations = watchRegistrations();
    const held = await heldBy(view, undefined, 0, true);
    expect(
      { projects: held.projects, registry: held.registry, watchers: held.watchers },
      `what ${view.name} holds with its rows' faces, ${view.once.outside.join(", ") || "nothing"} outside its owner`
    ).toEqual(view.once.owned);
  });
}

// What the row owner proved before of rows whose words, options, answers and chips name nothing a
// read answers: a body or a chip's line that names nothing mounts no observer at all, so such a row
// holds no subscription of any store, not only none of the owner's reads.
test("a row with options, an answer and chips that name nothing holds no read and no observer of its own", async () => {
  registrations = watchRegistrations();
  const answered = { at: "2026-11-05T01:00:00Z", by: { id: "alice", kind: "user" } } as const;
  const face: Face = {
    add: (copy) => ({
      nodes: [
        node({
          answer: {
            ...answered,
            selected: ["Left"],
            text: `Left, since path ${copy} is shorter.`,
            textTree: readingOf(`Left, since path ${copy} is shorter.`),
          },
          id: `ask-options-${copy}`,
          options: [
            {
              description: "The short way.",
              descriptionTree: readingOf("The short way."),
              label: "Left",
              labelTree: readingOf("Left"),
            },
            { label: "Right", labelTree: readingOf("Right") },
          ],
          text: `Which way does path ${copy} take?`,
          tree: readingOf(`Which way does path ${copy} take?`),
          type: "ask",
        }),
        node({
          answer: {
            ...answered,
            selected: ["Left"],
            selectedTrees: [readingOf("Left")].filter(
              (tree): tree is DisplayTree => tree !== undefined
            ),
            text: "",
          },
          id: `ask-chosen-${copy}`,
          text: `Which way does road ${copy} take?`,
          tree: readingOf(`Which way does road ${copy} take?`),
          type: "ask",
        }),
        node({
          chips: [
            { answered: true, gone: true, ref: `dispatch://${KEY}/spec#b-r9` },
            { ambiguous: true, answered: true, gone: true, ref: `dispatch://${KEY}/comment/c1` },
          ],
          id: `decision-${copy}`,
          text: `Keep reading ${copy} as one.`,
          tree: readingOf(`Keep reading ${copy} as one.`),
          type: "decision",
        }),
      ],
    }),
    name: "an ask with options and an answer, one whose answer names its choice, and a decision with chips",
    readers: [],
  };
  const one = await heldBy(OUTLINE, face, 1, true);
  const three = await heldBy(OUTLINE, face, 3, true);
  expect(three.rows - one.rows, "fewer rows were drawn than nodes given").toBe(6);
  expect(
    {
      projects: (three.projects - one.projects) / 6,
      registry: (three.registry - one.registry) / 6,
      subscriptions: (three.subscriptions - one.subscriptions) / 6,
      watchers: (three.watchers - one.watchers) / 6,
    },
    "what each row with options, an answer or chips holds"
  ).toEqual(NONE);
});
