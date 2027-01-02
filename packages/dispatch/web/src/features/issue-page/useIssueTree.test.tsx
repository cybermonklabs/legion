import { afterEach, beforeAll, expect, type Mock, setSystemTime, spyOn, test } from "bun:test";
import type {
  Artifact,
  ArtifactBlock,
  AuthenticatedUser,
  Comment,
  DispatchEvent,
  DisplayTree,
  EventType,
  IssueAskRow,
  IssueDetails,
  ReferenceTarget,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { api } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { eventRefreshTargets } from "../../api/event-refresh";
import { liveSocketFor } from "../../api/live-socket";
import type { IssueDecisions } from "../../api/node-list";
import { referenceTargetsQuery } from "../../api/queries";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../api/query-refresh";
import { decision } from "../decision-card/decision-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { PostDeletion } from "../refs/post-marks";
import {
  ReferenceNamesProvider,
  useKnownDeletedReferences,
  useKnownEditedReferences,
  useKnownReferences,
} from "../refs/reference-names";
import { entryOf } from "./decisions-filter/decisions-fixtures";
import type { TreeNode } from "./issue-tree";
import { NODE_TYPE_NAMES, PRESET_NAMES } from "./page-words";
import { Publisher, publishedNames } from "./projection-fixture";
import { nodesInOrder } from "./tree-keys";
import { useIssueTree } from "./useIssueTree";

function useKnownReferenceName(reference: string): string | undefined {
  return useKnownReferences().names.get(reference);
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  setSystemTime();
});

const KEY = "CORE-1";
const PLAN = "plan-md";
const TASK_REF = `dispatch://${KEY}/artifact/${PLAN}#b-t1`;
const TASK_WORDS = "Draw the tree's names from one read.";

const plan: Artifact = {
  created_at: "2026-11-05T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-plan",
  issue_key: KEY,
  kind: "doc",
  name: "Plan",
  primary: false,
  project: "CORE",
  ref_key: "artifact:artifact-plan",
  role: "plan",
  session_id: null,
  slug: PLAN,
  versions: [],
};

const task: ArtifactBlock = {
  attributes: [],
  from: 0,
  id: "t1",
  references: { asks: 0, comments: 0 },
  to: 1,
  token: "t1",
  type: "plan_task",
};

const issue: IssueDetails = {
  advances: [],
  advances_revision: 0,
  artifacts: [plan],
  assignee: null,
  blocked_by: [],
  needs: [],
  children: [],
  claim: null,
  closed_at: null,
  components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
  created_at: "2026-11-05T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  decisions_artifact_id: "",
  design_gates: [],
  due_date: null,
  external_links: [],
  holder_state: null,
  key: KEY,
  labels: [],
  last_seen: null,
  last_seq: 1,
  number: 1,
  open_asks: [],
  parent: null,
  plan_artifact_id: plan.id,
  primary_artifact_id: "",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  progress: { children: null, tasks: null },
  project: "CORE",
  rank: "U",
  referenced_by_count: null,
  repo: null,
  resolved_repo: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: "todo",
  takeable_at: null,
  title: "The issue page draws one ordered body",
  updated_at: "2026-11-05T00:00:00Z",
  verification_artifact_id: "",
};

const comment: Comment = {
  anchor: null,
  answers: null,
  artifact_id: null,
  direct_session_id: null,
  broadcast_id: null,
  ask_id: null,
  author: { id: "alice", kind: "user" },
  body: "One more turn of the conversation.",
  created_at: "2026-11-05T01:00:00Z",
  deleted_at: null,
  deleted_by: null,
  deliveries: [],
  edited_at: null,
  id: "comment-1",
  issue_key: KEY,
  mentions: [],
  reply_block: null,
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
};

type TreeRead = "asks" | "blocks" | "comments" | "coverage" | "decisions" | "login" | "results";

function stubTreeReads(
  answerNames: (refs: readonly string[]) => Promise<{
    targets: ReferenceTarget[];
  }>,
  {
    asks = [],
    blocks = [task],
    comments = [],
    decisions = [],
    held,
  }: {
    readonly asks?: readonly IssueAskRow[] | Error;
    readonly blocks?: readonly ArtifactBlock[];
    readonly comments?: readonly Comment[];
    readonly decisions?: IssueDecisions["entries"];
    readonly held?: { readonly read: TreeRead; readonly until: Promise<void> };
  } = {}
) {
  const answered = (read: TreeRead): Promise<void> =>
    read === held?.read ? held.until : Promise.resolve();
  return [
    spyOn(api, "getIssueCoverage").mockImplementation(async () => {
      await answered("coverage");
      return { gaps: [], has_plan: true, issue: KEY, requirements: [], spec_artifact_id: "" };
    }),
    spyOn(api, "getIssueDecisions").mockImplementation(async () => {
      await answered("decisions");
      return { entries: decisions };
    }),
    spyOn(api, "getIssueResults").mockImplementation(async () => {
      await answered("results");
      return { checks: [], issue: KEY, verification_artifact_id: "" };
    }),
    spyOn(api, "getIssueReferences").mockResolvedValue({
      linked_from: [],
      links: [],
      members: [],
      truncated: false,
    }),
    spyOn(api, "listIssueAsks").mockImplementation(async () => {
      await answered("asks");
      if (asks instanceof Error) throw asks;
      return [...asks];
    }),
    spyOn(api, "listComments").mockImplementation(async () => {
      await answered("comments");
      return [...comments];
    }),
    spyOn(api, "getArtifactBlocks").mockImplementation(async () => {
      await answered("blocks");
      return [...blocks];
    }),
    spyOn(api, "whoAmI").mockImplementation(async () => {
      await answered("login");
      return { event_head: "0", kind: "user", login: "alice" };
    }),
    spyOn(api, "getReferenceTargets").mockImplementation(answerNames),
  ];
}

function taskWords(root: TreeNode): string | undefined {
  return nodesInOrder(root).find((node) => node.id === `${PLAN}#b-t1`)?.text;
}

test("the names already in hand stand while a tree that grew reads the new set", async () => {
  const held: (() => void)[] = [];
  let reads = 0;
  const stubs = stubTreeReads(async (refs) => {
    reads += 1;
    if (reads > 1) {
      const gate = Promise.withResolvers<void>();
      held.push(gate.resolve);
      await gate.promise;
    }
    return {
      targets: [...refs].map(
        (ref): ReferenceTarget => ({
          gone: false,
          kind: "block",
          name: ref === TASK_REF ? TASK_WORDS : `words of ${ref}`,
          ref,
        })
      ),
    };
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  try {
    const view = renderHook(() => useIssueTree(issue).root, { wrapper });
    await waitFor(() => expect(taskWords(view.result.current)).toBe(TASK_WORDS));

    await act(async () => {
      client.setQueryData(["comments", KEY], [comment]);
      await Promise.resolve();
    });
    await waitFor(() =>
      expect(nodesInOrder(view.result.current).some((node) => node.id === comment.id)).toBe(true)
    );
    expect(taskWords(view.result.current)).toBe(TASK_WORDS);
    view.unmount();
  } finally {
    for (const release of held) release();
    for (const stub of stubs) stub.mockRestore();
  }
});

test("a names read that fails for a tree that grew keeps the names in hand, and says it failed", async () => {
  const cited = "dispatch://CORE-7";
  const citing: Comment = { ...comment, body: `Read ${cited} first.` };
  let title = "The cited issue";
  let failing = false;
  let out: Promise<void> | undefined;
  const stubs = stubTreeReads(
    async (refs) => {
      await out;
      if (failing) throw new Error("the names read failed");
      return {
        targets: namedTargets(refs).targets.map((target) =>
          target.ref === cited ? { ...target, kind: "issue", name: title } : target
        ),
      };
    },
    { comments: [citing] }
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        const tree = useIssueTree(issue);
        return { name: useKnownReferenceName(cited), tree };
      },
      { wrapper }
    );
    await waitFor(() => expect(view.result.current.name).toBe("The cited issue"));
    expect(taskWords(view.result.current.tree.root)).toBe(TASK_WORDS);
    expect(view.result.current.tree.namesFailure).toBeUndefined();

    failing = true;
    const second: Comment = { ...comment, body: "A second turn.", id: "comment-2" };
    await act(async () => {
      client.setQueryData(["comments", KEY], [citing, second]);
      await Promise.resolve();
    });
    await waitFor(() => expect(view.result.current.tree.namesFailure).toBeDefined());
    const grown = view.result.current.tree.root;
    expect(nodesInOrder(grown).some((node) => node.id === second.id)).toBe(true);
    expect(taskWords(grown)).toBe(TASK_WORDS);
    expect(view.result.current.name).toBe("The cited issue");

    const again = Promise.withResolvers<void>();
    out = again.promise;
    await act(async () => view.result.current.tree.namesFailure?.retry());
    await waitFor(() => expect(view.result.current.tree.namesFailure?.retrying).toBe(true));
    expect(view.result.current.tree.namesFailure?.failure).toBe(1);
    out = undefined;
    await act(async () => again.resolve());
    await waitFor(() => expect(view.result.current.tree.namesFailure?.retrying).toBe(false));
    expect(view.result.current.tree.namesFailure?.failure).toBe(2);
    expect(view.result.current.name).toBe("The cited issue");

    failing = false;
    title = "The cited issue, renamed";
    await act(async () => {
      await client.refetchQueries({ predicate: (query) => query.state.status === "error" });
    });
    await waitFor(() => expect(view.result.current.name).toBe("The cited issue, renamed"));
    expect(view.result.current.tree.namesFailure).toBeUndefined();
    expect(taskWords(view.result.current.tree.root)).toBe(TASK_WORDS);
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("a names read back on a set of addresses whose failure the line counted stands busy with its failure unchanged", async () => {
  let out: Promise<void> | undefined;
  const stubs = stubTreeReads(async () => {
    await out;
    throw new Error("the names read failed");
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const held = Promise.withResolvers<void>();
  try {
    const view = renderHook(() => useIssueTree(issue).namesFailure, { wrapper });
    await waitFor(() => expect(view.result.current?.failure).toBe(1));
    expect(view.result.current?.speaks, "the line's first failure was not said").toBe(true);
    await act(async () => client.setQueryData(["comments", KEY], [comment]));
    await waitFor(() => expect(view.result.current?.failure).toBe(2));
    await act(async () => client.setQueriesData({ type: "active" }, (d) => d ?? { targets: [] }));
    await waitFor(() => expect(view.result.current).toBeUndefined());
    out = held.promise;
    await act(async () => client.setQueryData(["comments", KEY], []));
    await waitFor(() => expect(view.result.current?.retrying).toBe(true));
    expect(view.result.current?.failure, "the first set's failure was said again").toBe(2);
    expect(view.result.current?.speaks, "the line said again a failure it had said").toBe(false);
    view.unmount();
  } finally {
    held.resolve();
    for (const stub of stubs) stub.mockRestore();
  }
});

function namedTargets(refs: readonly string[]): { targets: ReferenceTarget[] } {
  return {
    targets: refs.map(
      (ref): ReferenceTarget => ({
        gone: false,
        kind: "block",
        name: ref === TASK_REF ? TASK_WORDS : `words of ${ref}`,
        ref,
      })
    ),
  };
}

function issueDocument(id: string, slug: string, extra: Partial<Artifact> = {}): Artifact {
  return {
    created_at: "2026-11-05T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id,
    issue_key: KEY,
    kind: "doc",
    name: slug,
    primary: false,
    project: "CORE",
    ref_key: `artifact:${id}`,
    session_id: null,
    slug,
    versions: [],
    ...extra,
  };
}

const TREE_READS: readonly TreeRead[] = [
  "comments",
  "asks",
  "coverage",
  "decisions",
  "results",
  "blocks",
  "login",
];

test("The names are read in one batched request, after every other read has answered", async () => {
  const cited = "dispatch://CORE-7";
  for (const read of TREE_READS) {
    const asked: string[][] = [];
    const out = Promise.withResolvers<void>();
    const stubs = stubTreeReads(
      async (refs) => {
        asked.push([...refs]);
        return namedTargets(refs);
      },
      {
        comments: [{ ...comment, body: `Read ${cited} first.` }],
        held: { read, until: out.promise },
      }
    );
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>
        <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
      </QueryClientProvider>
    );
    try {
      const view = renderHook(
        () => ({
          fetching: client.isFetching(),
          name: useKnownReferenceName(TASK_REF),
          root: useIssueTree(issue).root,
        }),
        { wrapper }
      );
      await waitFor(() => expect(view.result.current.fetching).toBe(1));
      expect(asked, `no names read while the ${read} read is out`).toEqual([]);

      await act(async () => {
        out.resolve();
        await out.promise;
      });
      await waitFor(() => expect(view.result.current.name).toBe(NODE_TYPE_NAMES.plan_task));
      expect(asked, `one names read after the ${read} read answers`).toHaveLength(1);
      expect(asked[0]).toContain(TASK_REF);
      expect(asked[0]).toContain(cited);
      view.unmount();
    } finally {
      out.resolve();
      for (const stub of stubs) stub.mockRestore();
    }
  }
});

test("a short address a comment cites is read as written and named from that answer", async () => {
  const cited = `dispatch://${KEY}/comment/c0b271c7`;
  const asked: string[][] = [];
  const stubs = stubTreeReads(
    async (refs) => {
      asked.push([...refs]);
      return {
        targets: namedTargets(refs).targets.map((target) =>
          target.ref === cited
            ? {
                ...target,
                author: { id: "bob", kind: "user" },
                kind: "comment",
                name: "The comment its short id names",
              }
            : target
        ),
      };
    },
    { comments: [{ ...comment, body: `Read ${cited} first.` }] }
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        useIssueTree(issue);
        return useKnownReferenceName(cited);
      },
      { wrapper }
    );
    await waitFor(() => expect(view.result.current).toBe(`${KEY} · comment by bob`));
    expect(asked[0]).toContain(cited);
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("the page publishes an ambiguous reference a comment cites as ambiguous, a gone one not", async () => {
  const ambiguous = `dispatch://${KEY}/comment/c0b271c7`;
  const gone = `dispatch://${KEY}/comment/c0ffee00`;
  const stubs = stubTreeReads(
    async (refs) => ({
      targets: namedTargets(refs).targets.map((target): ReferenceTarget => {
        if (target.ref === ambiguous) {
          return { ...target, ambiguous: true, gone: true, kind: "comment", name: "" };
        }
        return target.ref === gone ? { ...target, gone: true, kind: "comment", name: "" } : target;
      }),
    }),
    { comments: [{ ...comment, body: `Read ${ambiguous} and ${gone} first.` }] }
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        useIssueTree(issue);
        return {
          ambiguous: useKnownReferences().ambiguous,
          names: [useKnownReferenceName(ambiguous), useKnownReferenceName(gone)],
          task: useKnownReferenceName(TASK_REF),
        };
      },
      { wrapper }
    );
    await waitFor(() => expect([...view.result.current.ambiguous]).toEqual([ambiguous]));
    expect(view.result.current.task).toBe(NODE_TYPE_NAMES.plan_task);
    expect(view.result.current.names).toEqual([undefined, undefined]);
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("the page publishes an edited post a comment cites by its words, among the edited references", async () => {
  const cited = `dispatch://${KEY}/comment/c0ffee00`;
  const stubs = stubTreeReads(
    async (refs) => ({
      targets: namedTargets(refs).targets.map(
        (target): ReferenceTarget =>
          target.ref === cited
            ? {
                ...target,
                author: { id: "alice", kind: "user" },
                edited_at: "2026-11-05T02:00:00Z",
                kind: "comment",
                name: "Hold it.",
              }
            : target
      ),
    }),
    { comments: [{ ...comment, body: `Read ${cited} first.` }] }
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        useIssueTree(issue);
        return {
          edited: useKnownEditedReferences(),
          name: useKnownReferenceName(cited),
          task: useKnownReferenceName(TASK_REF),
        };
      },
      { wrapper }
    );
    await waitFor(() => expect([...view.result.current.edited]).toEqual([cited]));
    expect(view.result.current.name).toBe(`${KEY} · comment by alice`);
    expect(view.result.current.task).toBe(NODE_TYPE_NAMES.plan_task);
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("the page publishes a deleted post a comment cites by its deleted line, among the deleted references", async () => {
  const cited = `dispatch://${KEY}/comment/c0ffee00`;
  const deletion = { at: "2026-11-05T02:00:00Z", by: { id: "alice", kind: "user" } };
  const stubs = stubTreeReads(
    async (refs) => ({
      targets: namedTargets(refs).targets.map(
        (target): ReferenceTarget =>
          target.ref === cited
            ? {
                ...target,
                author: { id: "bob", kind: "user" },
                deleted_at: deletion.at,
                deleted_by: deletion.by,
                kind: "comment",
                name: "",
              }
            : target
      ),
    }),
    { comments: [{ ...comment, body: `Read ${cited} first.` }] }
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        useIssueTree(issue);
        return {
          deleted: useKnownDeletedReferences(),
          name: useKnownReferenceName(cited),
          task: useKnownReferenceName(TASK_REF),
        };
      },
      { wrapper }
    );
    await waitFor(() => expect([...view.result.current.deleted]).toEqual([[cited, deletion]]));
    expect(view.result.current.name).toBe(`${KEY} · comment by bob · Deleted by alice`);
    expect(view.result.current.task).toBe(NODE_TYPE_NAMES.plan_task);
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});
interface Seen {
  ambiguous?: ReadonlySet<string>;
  deleted?: ReadonlyMap<string, PostDeletion>;
  edited?: ReadonlySet<string>;
  names?: ReadonlyMap<string, string>;
}

function Reader({ seen }: { readonly seen: Seen }): ReactNode {
  const known = useKnownReferences();
  seen.ambiguous = known.ambiguous;
  seen.deleted = known.deleted;
  seen.edited = known.edited;
  seen.names = known.names;
  return null;
}

test("one publisher leaving keeps the names and ambiguous references another published", () => {
  const shared = `dispatch://${KEY}/comment/c0ffee00`;
  const other = "dispatch://CORE-7";
  const pageAmbiguous = `dispatch://${KEY}/comment/c0b271c7`;
  const sheetAmbiguous = `dispatch://${KEY}/ask/a5`;
  const page = {
    ambiguous: new Set([pageAmbiguous]),
    cited: new Map([[shared, { author: { id: "alice", kind: "user" } }]]),
    names: new Map([
      [TASK_REF, TASK_WORDS],
      [shared, "Hold the deploy."],
    ]),
  };
  const sheet = {
    ambiguous: new Set([sheetAmbiguous]),
    cited: new Map([[shared, { author: { id: "bob", kind: "user" } }]]),
    names: new Map([
      [other, "Another issue"],
      [shared, "Hold the deploy until Friday."],
    ]),
  };
  const published = {
    page: publishedNames(page.names, { ambiguous: page.ambiguous, cited: page.cited }),
    sheet: publishedNames(sheet.names, { ambiguous: sheet.ambiguous, cited: sheet.cited }),
  };
  const seen: Seen = {};
  const surfaces = (mounted: { readonly page: boolean; readonly sheet: boolean }) => (
    <ReferenceNamesProvider>
      {mounted.page && <Publisher published={published.page} />}
      {mounted.sheet && <Publisher published={published.sheet} />}
      <Reader seen={seen} />
    </ReferenceNamesProvider>
  );

  const view = render(surfaces({ page: true, sheet: true }));
  expect(seen.names).toEqual(
    new Map([
      [TASK_REF, TASK_WORDS],
      [shared, `${KEY} · comment by bob`],
      [other, "Another issue"],
    ])
  );
  expect(seen.ambiguous).toEqual(new Set([pageAmbiguous, sheetAmbiguous]));
  const { ambiguous, names } = seen;
  view.rerender(surfaces({ page: true, sheet: true }));
  expect(seen.names).toBe(names);
  expect(seen.ambiguous).toBe(ambiguous);

  view.rerender(surfaces({ page: true, sheet: false }));
  expect(seen.names).toEqual(
    new Map([
      [TASK_REF, TASK_WORDS],
      [shared, `${KEY} · comment by alice`],
    ])
  );
  expect(seen.ambiguous).toEqual(page.ambiguous);

  view.rerender(surfaces({ page: false, sheet: false }));
  expect(seen.names).toEqual(new Map());
  expect(seen.ambiguous).toEqual(new Set());
  view.unmount();
});

test("the edited mark a link reads is the one of the publisher whose name stands", () => {
  const deleted = `dispatch://${KEY}/comment/c0ffee00`;
  const edited = `dispatch://${KEY}/comment/c0ffee01`;
  const deletion = { at: "2026-11-05T02:00:00Z", by: { id: "alice", kind: "user" } };
  const page = publishedNames(
    new Map([
      [deleted, "Hold the deploy."],
      [edited, "Ship it."],
    ]),
    { edited: new Set([deleted, edited]) }
  );
  const sheet = publishedNames(new Map([[deleted, ""]]), {
    deleted: new Map([[deleted, deletion]]),
  });
  const seen: Seen = {};
  const surfaces = (mounted: { readonly page: boolean; readonly sheet: boolean }) => (
    <ReferenceNamesProvider>
      {mounted.page && <Publisher published={page} />}
      {mounted.sheet && <Publisher published={sheet} />}
      <Reader seen={seen} />
    </ReferenceNamesProvider>
  );

  const view = render(surfaces({ page: true, sheet: true }));
  expect(seen.names?.get(deleted)).toBe(`${KEY} · comment · Deleted by alice`);
  expect(seen.edited).toEqual(new Set([edited]));

  view.rerender(surfaces({ page: true, sheet: false }));
  expect(seen.names?.get(deleted)).toBe(`${KEY} · comment`);
  expect(seen.edited).toBe(page.edited);

  view.rerender(surfaces({ page: false, sheet: false }));
  expect(seen.edited).toEqual(new Set());
  view.unmount();
});

test("the delete a link reads is the one of the publisher whose name stands", () => {
  const deleted = `dispatch://${KEY}/comment/c0ffee00`;
  const restored = `dispatch://${KEY}/comment/c0ffee01`;
  const deletion = { at: "2026-11-05T02:00:00Z", by: { id: "alice", kind: "user" } };
  const page = publishedNames(
    new Map([
      [deleted, "Hold the deploy."],
      [restored, ""],
    ]),
    { deleted: new Map([[restored, deletion]]) }
  );
  const sheet = publishedNames(
    new Map([
      [deleted, ""],
      [restored, "Ship it."],
    ]),
    { deleted: new Map([[deleted, deletion]]) }
  );
  const seen: Seen = {};
  const surfaces = (mounted: { readonly page: boolean; readonly sheet: boolean }) => (
    <ReferenceNamesProvider>
      {mounted.page && <Publisher published={page} />}
      {mounted.sheet && <Publisher published={sheet} />}
      <Reader seen={seen} />
    </ReferenceNamesProvider>
  );

  const view = render(surfaces({ page: true, sheet: true }));
  expect(seen.names?.get(deleted)).toBe(`${KEY} · comment · Deleted by alice`);
  expect(seen.names?.get(restored)).toBe(`${KEY} · comment`);
  expect(seen.deleted).toEqual(new Map([[deleted, deletion]]));

  view.rerender(surfaces({ page: true, sheet: false }));
  expect(seen.names?.get(deleted)).toBe(`${KEY} · comment`);
  expect(seen.names?.get(restored)).toBe(`${KEY} · comment · Deleted by alice`);
  expect(seen.deleted).toBe(page.deleted);

  view.rerender(surfaces({ page: false, sheet: false }));
  expect(seen.deleted).toEqual(new Map());
  view.unmount();
});

test("a published name of an ask is its citation, never its question's markdown", async () => {
  const cited = `dispatch://${KEY}/ask/ask-9`;
  const stubs = stubTreeReads(
    async (refs) => ({
      targets: namedTargets(refs).targets.map((target) =>
        target.ref === cited
          ? {
              ...target,
              author: { id: "alice", kind: "user" },
              kind: "ask",
              name: "**Hold** the `deploy` until [the plan](https://example.com/plan) lands",
            }
          : target
      ),
    }),
    { comments: [{ ...comment, body: `Read ${cited} first.` }] }
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        useIssueTree(issue);
        return useKnownReferenceName(cited);
      },
      { wrapper }
    );
    await waitFor(() => expect(view.result.current).toBe(`${KEY} · question by alice`));
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("a need the server names nothing for costs the tree no other name", async () => {
  const needed = "dispatch://HIDE-1";
  const defaultTask = "dispatch://HIDE-1/tasks/default/change";
  const stubs = stubTreeReads(
    async (refs) => {
      if (refs.includes(defaultTask))
        throw new Error("the server holds no node for a default task");
      return namedTargets(refs);
    },
    {
      blocks: [
        {
          ...task,
          attributes: [
            { kind: "string", name: "role", value: "implementer" },
            { kind: "block[]", name: "needs", value: `${needed} ${defaultTask}` },
          ],
        },
      ],
    }
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(() => useIssueTree(issue).root, { wrapper });
    await waitFor(() => expect(taskWords(view.result.current)).toBe(TASK_WORDS));
    const drawn = nodesInOrder(view.result.current).find((node) => node.id === `${PLAN}#b-t1`);
    expect(drawn?.chips.map(({ answered, ref }) => ({ answered, ref }))).toEqual([
      { answered: true, ref: needed },
      { answered: false, ref: defaultTask },
    ]);
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("what a plan task's words cite is named by one more read", async () => {
  const cited = "dispatch://CORE-7";
  const words = `Draw the tree as ${cited} asks.`;
  const asked: string[][] = [];
  const stubs = stubTreeReads(async (refs) => {
    asked.push([...refs]);
    return {
      targets: namedTargets(refs).targets.map((target) => {
        if (target.ref === TASK_REF) {
          return {
            ...target,
            name: `:::plan_task{#t1}\n${words}\n:::`,
            text_tree: {
              content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
              type: "doc",
            },
          };
        }
        return target.ref === cited
          ? { ...target, kind: "issue", name: "The cited issue" }
          : target;
      }),
    };
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        useIssueTree(issue);
        return useKnownReferenceName(cited);
      },
      { wrapper }
    );
    await waitFor(() => expect(view.result.current).toBe("The cited issue"));
    expect(asked).toHaveLength(2);
    expect(asked[0]).toContain(TASK_REF);
    expect(asked[1]).toEqual([cited]);
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("once the second read has nothing left to name, the first read's newer names stand", async () => {
  const cited = "dispatch://CORE-7";
  const words = `Draw the tree as ${cited} asks.`;
  let title = "The cited issue";
  const asked: string[][] = [];
  const stubs = stubTreeReads(async (refs) => {
    asked.push([...refs]);
    return {
      targets: namedTargets(refs).targets.map((target) => {
        if (target.ref === TASK_REF) {
          return {
            ...target,
            name: `:::plan_task{#t1}\n${words}\n:::`,
            text_tree: {
              content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
              type: "doc",
            },
          };
        }
        return target.ref === cited ? { ...target, kind: "issue", name: title } : target;
      }),
    };
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        useIssueTree(issue);
        return useKnownReferenceName(cited);
      },
      { wrapper }
    );
    await waitFor(() => expect(view.result.current).toBe("The cited issue"));
    expect(asked[1]).toEqual([cited]);

    title = "The cited issue, renamed";
    await act(async () => {
      client.setQueryData(["comments", KEY], [{ ...comment, body: `Read ${cited} again.` }]);
      await Promise.resolve();
    });
    await waitFor(() => expect(view.result.current).toBe("The cited issue, renamed"));
    expect(asked).toHaveLength(3);
    expect(asked[2]).toContain(cited);
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("once a plan task's words stop citing an address, the page publishes no name for it", async () => {
  const cited = "dispatch://CORE-7";
  let words = `Draw the tree as ${cited} asks.`;
  const asked: string[][] = [];
  const stubs = stubTreeReads(async (refs) => {
    asked.push([...refs]);
    return {
      targets: namedTargets(refs).targets.map((target) => {
        if (target.ref === TASK_REF) {
          return {
            ...target,
            name: `:::plan_task{#t1}\n${words}\n:::`,
            text_tree: {
              content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
              type: "doc",
            },
          };
        }
        return target.ref === cited
          ? { ...target, kind: "issue", name: "The cited issue" }
          : target;
      }),
    };
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        useIssueTree(issue);
        return useKnownReferenceName(cited);
      },
      { wrapper }
    );
    await waitFor(() => expect(view.result.current).toBe("The cited issue"));
    expect(asked[1]).toEqual([cited]);

    words = "Draw the tree from one read.";
    await act(async () => {
      client.setQueryData(["comments", KEY], [comment]);
      await Promise.resolve();
    });
    await waitFor(() => expect(view.result.current).toBeUndefined());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(asked).toHaveLength(3);
    expect(asked[2]).toContain(TASK_REF);
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("one more read that fails for words that cite more keeps the names it gave, and says it failed", async () => {
  const cited = "dispatch://CORE-7";
  const added = "dispatch://CORE-8";
  let words = `Draw the tree as ${cited} asks.`;
  let failing = false;
  const asked: string[][] = [];
  const stubs = stubTreeReads(async (refs) => {
    asked.push([...refs]);
    if (failing && !refs.includes(TASK_REF)) throw new Error("the names read failed");
    return {
      targets: namedTargets(refs).targets.map((target) => {
        if (target.ref === TASK_REF) {
          return {
            ...target,
            name: `:::plan_task{#t1}\n${words}\n:::`,
            text_tree: {
              content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
              type: "doc",
            },
          };
        }
        if (target.ref === cited) return { ...target, kind: "issue", name: "The cited issue" };
        return target.ref === added
          ? { ...target, kind: "issue", name: "The added issue" }
          : target;
      }),
    };
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        const tree = useIssueTree(issue);
        return { names: [useKnownReferenceName(cited), useKnownReferenceName(added)], tree };
      },
      { wrapper }
    );
    await waitFor(() => expect(view.result.current.names).toEqual(["The cited issue", undefined]));
    expect(asked.at(-1)).toEqual([cited]);
    expect(view.result.current.tree.namesFailure).toBeUndefined();

    words = `Draw the tree as ${cited} and ${added} ask.`;
    failing = true;
    await act(async () => {
      client.setQueryData(["comments", KEY], [comment]);
      await Promise.resolve();
    });
    await waitFor(() => expect(view.result.current.tree.namesFailure).toBeDefined());
    expect(asked.at(-1)).toEqual([cited, added]);
    expect(view.result.current.names).toEqual(["The cited issue", undefined]);

    failing = false;
    await act(async () => {
      await client.refetchQueries({ predicate: (query) => query.state.status === "error" });
    });
    await waitFor(() =>
      expect(view.result.current.names).toEqual(["The cited issue", "The added issue"])
    );
    expect(view.result.current.tree.namesFailure).toBeUndefined();
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("one more read that fails while the first holds says so, and its Retry asks that read again", async () => {
  const cited = "dispatch://CORE-7";
  const words = `Draw the tree as ${cited} asks.`;
  let failing = true;
  let out: Promise<void> | undefined;
  const asked: string[][] = [];
  const stubs = stubTreeReads(async (refs) => {
    asked.push([...refs]);
    if (!refs.includes(TASK_REF)) {
      await out;
      if (failing) throw new Error("the names read failed");
    }
    return {
      targets: namedTargets(refs).targets.map((target) => {
        if (target.ref === TASK_REF) {
          return {
            ...target,
            name: `:::plan_task{#t1}\n${words}\n:::`,
            text_tree: {
              content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
              type: "doc",
            },
          };
        }
        return target.ref === cited
          ? { ...target, kind: "issue", name: "The cited issue" }
          : target;
      }),
    };
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        const tree = useIssueTree(issue);
        return { name: useKnownReferenceName(cited), tree };
      },
      { wrapper }
    );
    await waitFor(() => expect(view.result.current.tree.namesFailure).toBeDefined());
    expect(asked, "the first read was not read once, and the one more read after it").toHaveLength(
      2
    );
    expect(asked[1]).toEqual([cited]);
    expect(view.result.current.tree.namesFailure?.failure).toBe(1);
    expect(view.result.current.tree.namesFailure?.retrying).toBe(false);
    expect(view.result.current.name).toBeUndefined();

    failing = false;
    const again = Promise.withResolvers<void>();
    out = again.promise;
    await act(async () => view.result.current.tree.namesFailure?.retry());
    await waitFor(() => expect(view.result.current.tree.namesFailure?.retrying).toBe(true));
    expect(view.result.current.tree.namesFailure?.failure).toBe(1);
    expect(asked, "the Retry read other than the one more read again").toEqual([
      asked[0],
      [cited],
      [cited],
    ]);
    out = undefined;
    await act(async () => again.resolve());
    await waitFor(() => expect(view.result.current.tree.namesFailure).toBeUndefined());
    expect(view.result.current.name).toBe("The cited issue");
    expect(asked).toHaveLength(3);
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("a failed one more read's kept answer stands over no name the first read now gives", async () => {
  const cited = "dispatch://CORE-7";
  const added = "dispatch://CORE-8";
  const words = `Draw the tree as ${cited} and ${added} ask.`;
  let title = "The cited issue";
  let failing = false;
  const asked: string[][] = [];
  const stubs = stubTreeReads(async (refs) => {
    asked.push([...refs]);
    if (failing && !refs.includes(TASK_REF)) throw new Error("the names read failed");
    return {
      targets: namedTargets(refs).targets.map((target) => {
        if (target.ref === TASK_REF) {
          return {
            ...target,
            name: `:::plan_task{#t1}\n${words}\n:::`,
            text_tree: {
              content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
              type: "doc",
            },
          };
        }
        if (target.ref === cited) return { ...target, kind: "issue", name: title };
        return target.ref === added
          ? { ...target, kind: "issue", name: "The added issue" }
          : target;
      }),
    };
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        const tree = useIssueTree(issue);
        return { names: [useKnownReferenceName(cited), useKnownReferenceName(added)], tree };
      },
      { wrapper }
    );
    await waitFor(() =>
      expect(view.result.current.names).toEqual(["The cited issue", "The added issue"])
    );
    expect(asked.at(-1)).toEqual([cited, added]);

    title = "The cited issue, renamed";
    failing = true;
    await act(async () => {
      client.setQueryData(["comments", KEY], [{ ...comment, body: `Read ${cited} again.` }]);
      await Promise.resolve();
    });
    await waitFor(() => expect(view.result.current.tree.namesFailure).toBeDefined());
    expect(asked.some((refs) => refs.length === 1 && refs[0] === added)).toBe(true);
    await waitFor(() =>
      expect(view.result.current.names).toEqual(["The cited issue, renamed", "The added issue"])
    );
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("Only the spec and the plan and Verification documents have their blocks read", async () => {
  const notes = issueDocument("artifact-notes", "notes-md");
  const decisions = issueDocument("artifact-decisions", "decisions-md", { role: "decisions" });
  const read = [
    issueDocument("artifact-spec", "spec", { primary: true }),
    plan,
    issueDocument("artifact-verification", "verification-md", { role: "verification" }),
  ];
  const withDocuments: IssueDetails = {
    ...issue,
    artifacts: [...read, decisions, notes],
    decisions_artifact_id: decisions.id,
    plan_artifact_id: plan.id,
    primary_artifact_id: "artifact-spec",
    verification_artifact_id: "artifact-verification",
  };
  let named = 0;
  const stubs = stubTreeReads(async (refs) => {
    named += 1;
    return namedTargets(refs);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  try {
    const view = renderHook(() => useIssueTree(withDocuments).root, { wrapper });
    await waitFor(() => expect(named).toBe(1));
    expect(api.getArtifactBlocks).toHaveBeenCalledTimes(read.length);
    for (const one of read) {
      expect(api.getArtifactBlocks).toHaveBeenCalledWith(one.id);
    }
    expect(api.getArtifactBlocks).not.toHaveBeenCalledWith(decisions.id);
    expect(api.getArtifactBlocks).not.toHaveBeenCalledWith(notes.id);
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("A plan with no role that the issue names by its id has its blocks read and is named the plan", async () => {
  const roleless = issueDocument(plan.id, PLAN);
  const named: IssueDetails = { ...issue, artifacts: [roleless], plan_artifact_id: roleless.id };
  const cites = `dispatch://${KEY}/artifact/${PLAN}`;
  const stubs = stubTreeReads(async (refs) => namedTargets(refs), {
    comments: [{ ...comment, body: `The tasks are in ${cites}.` }],
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  try {
    const view = renderHook(() => useIssueTree(named).root, { wrapper });
    await waitFor(() => expect(taskWords(view.result.current)).toBe(TASK_WORDS));
    expect(api.getArtifactBlocks).toHaveBeenCalledWith(roleless.id);
    const chips = nodesInOrder(view.result.current).find((node) => node.id === comment.id)?.chips;
    expect(chips?.map((chip) => ({ name: chip.reading?.chipWord, ref: chip.ref }))).toEqual([
      { name: PRESET_NAMES.plan, ref: cites },
    ]);
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("another issue's spec a comment cites alone is read with its issue and published by the issue's title", async () => {
  const other = "dispatch://CORE-9";
  const cited = `${other}/spec`;
  const title = "Other issue title";
  const asked: string[][] = [];
  const stubs = stubTreeReads(
    async (refs) => {
      asked.push([...refs]);
      return {
        targets: namedTargets(refs).targets.map((target): ReferenceTarget => {
          if (target.ref === cited) return { ...target, kind: "artifact", name: "spec.md" };
          return target.ref === other ? { ...target, kind: "issue", name: title } : target;
        }),
      };
    },
    { comments: [{ ...comment, body: `Wait for ${cited} to be approved.` }] }
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        useIssueTree(issue);
        const known = useKnownReferences();
        return { line: known.lines.get(cited), name: known.names.get(cited) };
      },
      { wrapper }
    );
    await waitFor(() => expect(view.result.current.name).toBeDefined());
    expect(asked, "the names were read more than once").toHaveLength(1);
    expect(asked[0]).toContain(cited);
    expect(asked[0], "the names read was not asked for the spec's issue").toContain(other);
    expect(view.result.current).toEqual({ line: NODE_TYPE_NAMES.document, name: title });
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("the address of a document that an issue answers, since the document moved into it, is named by the issue's title and called a document", async () => {
  const cited = "dispatch://CORE-9/artifact/old-plan";
  const title = "Other issue title";
  const stubs = stubTreeReads(
    async (refs) => ({
      targets: namedTargets(refs).targets.map((target) =>
        target.ref === cited ? { ...target, kind: "issue", name: title } : target
      ),
    }),
    { comments: [{ ...comment, body: `See ${cited}.` }] }
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        useIssueTree(issue);
        const known = useKnownReferences();
        return { line: known.lines.get(cited), name: known.names.get(cited) };
      },
      { wrapper }
    );
    await waitFor(() =>
      expect(view.result.current).toEqual({ line: NODE_TYPE_NAMES.document, name: title })
    );
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

const DECLINED = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "session-1", kind: "session" },
  block_id: null,
  created_at: "2026-11-10T09:00:00Z",
  edited_at: null,
  id: "a-declined",
  issue_key: KEY,
  kind: "question",
  last_reply: null,
  multiple: false,
  options: null,
  question: "On a phone, where does the box sit?",
  resolution: {
    actor: { id: "alice", kind: "user" },
    at: "2026-11-13T09:00:00Z",
    kind: "declined",
    reason: "",
  },
  state: "resolved",
  urgency: "normal",
} satisfies IssueAskRow;

const TWO_LINES = "Which store?\n\nThe **cold** rows need one.";
const LONG_LINK = `https://example.com/${"x".repeat(195)}`;

test.each([
  [
    "its words past the first line, which is all a names read gives",
    { asks: [{ ...DECLINED, question: TWO_LINES }] },
    "Which store? The cold rows need one.",
  ],
  [
    "its words past the first line where the read of the questions failed",
    {
      asks: new Error("the questions are not read"),
      decisions: [
        {
          ...entryOf(decision("d1")),
          node: { id: DECLINED.id, kind: "ask" },
          question: TWO_LINES,
          ref: `dispatch://${KEY}/ask/${DECLINED.id}`,
        },
      ],
    },
    "Which store? The cold rows need one.",
  ],
  [
    "the 240 characters of it that the server gave, a link whole",
    {
      asks: [
        { ...DECLINED, question: `See [the design](${LONG_LINK}) first: which store do we keep?` },
      ],
    },
    "See the design first:",
  ],
])("a question of the issue is pointed to by %s", async (_name, reads, words) => {
  const reference = `dispatch://${KEY}/ask/${DECLINED.id}`;
  const stubs = stubTreeReads(
    async (refs) => ({
      targets: namedTargets(refs).targets.map((target) =>
        target.ref === reference ? { ...target, kind: "ask", name: "Which store?" } : target
      ),
    }),
    { ...reads, comments: [{ ...comment, body: `See ${reference}.` }] }
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        useIssueTree(issue);
        return useKnownReferences().pointers.get(reference);
      },
      { wrapper }
    );
    await waitFor(() => expect(view.result.current).toBe(words));
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("what a declined ask's note cites is asked for in the one names read", async () => {
  const cited = "dispatch://CORE-9";
  const asked: string[][] = [];
  const declined = {
    ...DECLINED,
    resolution: { ...DECLINED.resolution, reason: `Ask about ${cited} first.` },
  };
  const stubs = stubTreeReads(
    async (refs) => {
      asked.push([...refs]);
      return namedTargets(refs);
    },
    { asks: [declined] }
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(() => useIssueTree(issue), { wrapper });
    await waitFor(() => expect(asked).toHaveLength(1));
    expect(asked[0], "the names read was not asked for what the note cites").toContain(cited);
    view.unmount();
  } finally {
    for (const stub of stubs) stub.mockRestore();
  }
});

test("A published name of a typed block is never its directive line", async () => {
  const opener = `:::plan_task{#t1 serves="dispatch://${KEY}/spec#b-r1"}`;
  const reading: DisplayTree = {
    content: [
      {
        content: [{ marks: [{ type: "strong" }], text: TASK_WORDS, type: "text" }],
        type: "paragraph",
      },
    ],
    type: "doc",
  };
  for (const [sent, answer, published] of [
    ["a reading", { name: `${opener}\n**${TASK_WORDS}**\n:::`, text_tree: reading }, TASK_WORDS],
    ["no reading", { name: `${opener}\n${TASK_WORDS}\n:::` }, NODE_TYPE_NAMES.plan_task],
  ] as const) {
    const stubs = stubTreeReads(async (refs) => ({
      targets: namedTargets(refs).targets.map((target) =>
        target.ref === TASK_REF ? { ...target, ...answer } : target
      ),
    }));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>
        <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
      </QueryClientProvider>
    );
    try {
      const view = renderHook(
        () => {
          useIssueTree(issue);
          return useKnownReferenceName(TASK_REF);
        },
        { wrapper }
      );
      await waitFor(() => expect(view.result.current, `the read sent ${sent}`).toBe(published));
      view.unmount();
    } finally {
      for (const stub of stubs) stub.mockRestore();
    }
  }
});

test("blocks a failed refetch leaves in hand stay held while they stop counting as read", async () => {
  const blocksOut = Promise.withResolvers<void>();
  const stubs = stubTreeReads(async (refs) => namedTargets(refs), {
    held: { read: "blocks", until: blocksOut.promise },
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  try {
    const view = renderHook(() => useIssueTree(issue), { wrapper });
    expect(view.result.current.blocksHeld).toBe(false);
    expect(view.result.current.blocksRead).toBe(false);

    await act(async () => {
      blocksOut.resolve();
      await blocksOut.promise;
    });
    await waitFor(() => expect(view.result.current.blocksRead).toBe(true));
    expect(view.result.current.blocksHeld).toBe(true);

    (api.getArtifactBlocks as Mock<typeof api.getArtifactBlocks>).mockRejectedValue(
      new Error("the blocks read failed")
    );
    await act(async () => {
      await client.refetchQueries({ queryKey: ["artifact", plan.id, "blocks"] });
    });
    await waitFor(() => expect(view.result.current.blocksRead).toBe(false));
    expect(view.result.current.blocksHeld).toBe(true);
    expect(nodesInOrder(view.result.current.root).some((node) => node.id === `${PLAN}#b-t1`)).toBe(
      true
    );
    view.unmount();
  } finally {
    blocksOut.resolve();
    for (const stub of stubs) stub.mockRestore();
  }
});

function feedEvent(
  type: EventType,
  payload: Record<string, unknown>,
  owner: Record<string, unknown> = {}
): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-11-05T02:00:00Z",
    id: 2,
    issue_key: KEY,
    notify: true,
    payload,
    project: "CORE",
    seq: 2,
    type,
    ...owner,
  } as unknown as DispatchEvent;
}

function refreshedNames(event: DispatchEvent, held: readonly string[][]): string[][] {
  const client = new QueryClient();
  for (const refs of held) {
    client.setQueryData(referenceTargetsQuery(refs).queryKey, { targets: [] });
  }
  refreshQueries(client, eventRefreshTargets(event, "alice"));
  return held.filter(
    (refs) => client.getQueryState(referenceTargetsQuery(refs).queryKey)?.isInvalidated === true
  );
}

const NAMING_ISSUE = [[`dispatch://${KEY}/comment/comment-1`, "dispatch://ACME-2"], [TASK_REF]];

const NAMING_KEY = [[`dispatch://${KEY}`]];

const NAMING_ELSEWHERE = [
  ["dispatch://ACME-2", "dispatch://ACME-2/comment/comment-9"],
  ["dispatch://CORE/artifact/roadmap-md"],
];

test("an edit on an issue refreshes the names reads whose key names the issue and no other, a new comment none", () => {
  const editsWords = [
    feedEvent("comment.edited", { anchor: null, ask_id: null, id: "comment-1" }),
    feedEvent("comment.deleted", { anchor: null, ask_id: null, id: "comment-1" }),
    feedEvent("message.edited", { id: "message-1", in_reply_to: null }),
    feedEvent("message.deleted", { id: "message-1", in_reply_to: null }),
    feedEvent("ask.edited", { anchor: null, id: "ask-1" }),
    feedEvent("artifact.version", { artifact_id: plan.id, name: "Plan" }),
    feedEvent("artifact.renamed", { artifact: plan }),
    feedEvent("artifact.removed", { artifact: plan }),
  ];
  for (const event of editsWords) {
    expect(
      refreshedNames(event, [...NAMING_KEY, ...NAMING_ISSUE, ...NAMING_ELSEWHERE]),
      event.type
    ).toEqual(NAMING_ISSUE);
  }
  const renamesIssue = [
    ...[{ changed: ["title"] }, { changed: ["status"] }, { changed: ["closed_at"] }, {}].map(
      (payload) => feedEvent("issue.updated", payload)
    ),
    feedEvent("issue.closed", { changed: ["status", "closed_at"] }),
    feedEvent("issue.closed", {}),
  ];
  for (const event of renamesIssue) {
    expect(
      refreshedNames(event, [...NAMING_KEY, ...NAMING_ISSUE, ...NAMING_ELSEWHERE]),
      `${event.type} ${JSON.stringify(event.payload)}`
    ).toEqual(NAMING_KEY);
  }
  const editsNoWords = [
    feedEvent("comment.created", { anchor: null, ask_id: null, id: "comment-2" }),
    feedEvent("artifact.human_edited", { artifact_id: plan.id, from_version: 1, to_version: 2 }),
    feedEvent("issue.updated", { changed: ["priority"] }),
    feedEvent("ask.follower_added", { ask_id: "ask-1", session_id: "s1" }),
  ];
  for (const event of editsNoWords) {
    expect(refreshedNames(event, [...NAMING_KEY, ...NAMING_ISSUE]), event.type).toEqual([]);
  }
});

test("an event on CORE-1 leaves a names read naming only CORE-12 alone", () => {
  const other = [
    "dispatch://CORE-12",
    "dispatch://CORE-12/comment/comment-9",
    "dispatch://CORE-12/spec#b-s1",
  ];
  const own = [`dispatch://${KEY}`, `dispatch://${KEY}/spec#b-s1`];
  for (const event of [
    feedEvent("comment.edited", { anchor: null, ask_id: null, id: "comment-1" }),
    feedEvent("issue.updated", { changed: ["title"] }),
  ]) {
    expect(refreshedNames(event, [other, own]), event.type).toEqual([own]);
  }
});

const roadmap = issueDocument("artifact-roadmap", "roadmap-md", {
  issue_key: null,
  name: "Roadmap",
});

test("a project document's event refreshes the names reads naming that document, and none naming another", () => {
  const onDocument = { artifact_id: roadmap.id, issue_key: null };
  const naming = [
    ["dispatch://CORE/artifact/roadmap-md"],
    ["dispatch://CORE/artifact/roadmap-md@v2"],
    ["dispatch://CORE/artifact/roadmap-md#b-r1"],
    ["dispatch://ACME-2", "dispatch://CORE/artifact/roadmap-md/comment/comment-1"],
  ];
  const otherOwners = [["dispatch://ACME/artifact/roadmap-md"], [`dispatch://${KEY}`, TASK_REF]];
  const sameProject = [
    ["dispatch://CORE/artifact/roadmap-md-2"],
    ["dispatch://CORE/artifact/notes-md#b-n1"],
  ];
  const namingSlug = [
    feedEvent("artifact.renamed", { artifact: roadmap, previous_name: "Plans" }, onDocument),
    feedEvent("artifact.removed", { artifact: roadmap }, onDocument),
    feedEvent(
      "comment.edited",
      {
        anchor: null,
        artifact_slug: roadmap.slug,
        ask_id: null,
        id: "comment-1",
        project_key: "CORE",
      },
      onDocument
    ),
    feedEvent(
      "comment.deleted",
      {
        anchor: null,
        artifact_slug: roadmap.slug,
        ask_id: null,
        deleted_at: "2026-11-05T03:00:00Z",
        deleted_by: { id: "alice", kind: "user" },
        id: "comment-1",
        project_key: "CORE",
      },
      onDocument
    ),
    feedEvent(
      "ask.edited",
      {
        anchor: { artifact_id: roadmap.id, mark_id: "ask-2", quote: "Ship it." },
        anchor_artifact: {
          name: roadmap.name,
          primary: false,
          project: "CORE",
          slug: roadmap.slug,
        },
        artifact_id: roadmap.id,
        id: "ask-2",
      },
      onDocument
    ),
    feedEvent(
      "ask.edited",
      {
        anchor: null,
        artifact_id: roadmap.id,
        block_artifact: { id: roadmap.id, primary: false, slug: roadmap.slug },
        block_id: "q1",
        id: "ask-3",
      },
      onDocument
    ),
    feedEvent(
      "ask.edited",
      {
        anchor: null,
        approval: {
          artifact_id: roadmap.id,
          documents: [
            { artifact_id: roadmap.id, name: roadmap.name, requested_version: 1, version: 2 },
          ],
          name: roadmap.name,
          requested_version: 1,
          version: 2,
        },
        approval_artifact: {
          name: roadmap.name,
          primary: false,
          project: "CORE",
          slug: roadmap.slug,
        },
        artifact_id: roadmap.id,
        id: "ask-4",
        kind: "approval",
      },
      onDocument
    ),
  ];
  for (const event of namingSlug) {
    expect(refreshedNames(event, [...naming, ...otherOwners, ...sameProject]), event.type).toEqual(
      naming
    );
  }
  const namingId = [
    feedEvent("artifact.version", { artifact_id: roadmap.id, name: roadmap.name }, onDocument),
    feedEvent("ask.edited", { anchor: null, artifact_id: roadmap.id, id: "ask-1" }, onDocument),
  ];
  for (const event of namingId) {
    expect(refreshedNames(event, [...naming, ...otherOwners]), event.type).toEqual(naming);
  }
});

test("an artifact.created event refreshes the names read that cites that document", () => {
  const citesPlan = [[`dispatch://${KEY}/artifact/${PLAN}`]];
  expect(
    refreshedNames(feedEvent("artifact.created", { artifact: plan }), [
      ...citesPlan,
      ...NAMING_ELSEWHERE,
    ])
  ).toEqual(citesPlan);
  const citesRoadmap = [["dispatch://CORE/artifact/roadmap-md"]];
  expect(
    refreshedNames(
      feedEvent(
        "artifact.created",
        { artifact: roadmap },
        { artifact_id: roadmap.id, issue_key: null }
      ),
      [
        ...citesRoadmap,
        ["dispatch://ACME/artifact/roadmap-md"],
        ["dispatch://CORE/artifact/roadmap-md-2"],
        [`dispatch://${KEY}`],
      ]
    )
  ).toEqual(citesRoadmap);
});

test("a cited comment's edit reads the names once more, and the page publishes its new words", async () => {
  const cited: Comment = { ...comment, body: "Hold the deploy.", id: "comment-2" };
  const address = `dispatch://${KEY}/comment/${cited.id}`;
  const stored: Comment[] = [{ ...comment, body: `Read ${address} first.` }, cited];
  const asked: string[][] = [];
  const stubs = stubTreeReads(
    async (refs) => {
      asked.push([...refs]);
      return {
        targets: namedTargets(refs).targets.map((target) =>
          target.ref === address
            ? {
                ...target,
                author: stored[1]?.author,
                kind: "comment",
                name: stored[1]?.body ?? "",
                ...(stored[1]?.edited_at ? { edited_at: stored[1].edited_at } : {}),
              }
            : target
        ),
      };
    },
    { comments: stored }
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        useIssueTree(issue);
        return { edited: useKnownEditedReferences(), name: useKnownReferenceName(address) };
      },
      { wrapper }
    );
    await waitFor(() => expect(view.result.current.name).toBe(`${KEY} · comment by alice`));
    expect([...view.result.current.edited]).toEqual([]);
    await waitFor(() => expect(client.isFetching()).toBe(0));
    const named = asked.length;

    const edited: Comment = {
      ...cited,
      body: "Hold the deploy until Friday.",
      edited_at: "2026-11-05T02:00:00Z",
    };
    stored[1] = edited;
    setSystemTime(Date.now() + MIN_REFETCH_INTERVAL_MS);
    const event = feedEvent("comment.edited", { ...edited, artifact_name: "" });
    await act(async () => {
      refreshQueries(client, eventRefreshTargets(event, "alice"));
    });
    await waitFor(() => expect([...view.result.current.edited]).toEqual([address]));
    expect(view.result.current.name).toBe(`${KEY} · comment by alice`);
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(asked.length, "the edit sends one names read").toBe(named + 1);
    expect(asked.at(-1)).toContain(address);
    view.unmount();
  } finally {
    setSystemTime();
    for (const stub of stubs) stub.mockRestore();
  }
});

const CITED_ID = "11111111-2222-4333-8444-555555555555";
const CITED = `dispatch://${KEY}/comment/${CITED_ID}`;
const OLD_WORDS = "Hold the deploy.";

async function openCorrectedPage(stored: Comment[]) {
  let failing = false;
  let namesReads = 0;
  const sockets = installFakeLiveSockets();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const stubs = stubTreeReads(
    async (refs) => {
      namesReads += 1;
      if (failing) throw new Error("the names read failed");
      return {
        targets: namedTargets(refs).targets.map((target) => {
          const turn = stored.find((one) => target.ref.endsWith(`/comment/${one.id}`));
          return turn === undefined ? target : { ...target, kind: "comment", name: turn.body };
        }),
      };
    },
    { comments: stored }
  );
  let unmount: (() => void) | undefined;
  const restore = () => {
    unmount?.();
    liveSocketFor(client).close();
    client.clear();
    sockets.restore();
    setSystemTime();
    for (const stub of stubs) stub.mockRestore();
  };
  try {
    const signedIn: AuthenticatedUser = { event_head: "0", kind: "user", login: "alice" };
    client.setQueryData(["whoami"], signedIn);
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>
        <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
      </QueryClientProvider>
    );
    const view = renderHook(
      () => {
        useEventFeed();
        const { namesFailure } = useIssueTree(issue);
        return {
          edited: useKnownEditedReferences(),
          name: useKnownReferenceName(CITED),
          namesFailed: namesFailure !== undefined,
        };
      },
      { wrapper }
    );
    unmount = view.unmount;
    await waitFor(() => expect(view.result.current.name).toBe(`${KEY} · comment`));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    const socket = sockets.latest();
    act(() => socket.open());
    const { sub } = socket.subscribed("events");
    act(() => socket.receive({ type: "events_start", sub, since: "0", replay_complete: true }));
    return {
      cached: (): ReferenceTarget[] =>
        client
          .getQueryCache()
          .findAll({ queryKey: ["reference-targets"] })
          .flatMap(
            (query) =>
              (query.state.data as { targets: ReferenceTarget[] } | undefined)?.targets ?? []
          )
          .filter((target) => target.ref === CITED),
      deliver: async (event: DispatchEvent) => {
        failing = true;
        const before = namesReads;
        setSystemTime(Date.now() + MIN_REFETCH_INTERVAL_MS);
        act(() => socket.receive({ type: "event", sub, id: String(event.id), event }));
        await waitFor(() => expect(namesReads).toBeGreaterThan(before));
        await waitFor(() => expect(client.isFetching()).toBe(0));
        const states = client
          .getQueryCache()
          .findAll({ queryKey: ["reference-targets"] })
          .map((query) => query.state.status);
        expect(states, "the names read the event led to failed").toContain("error");
      },
      restore,
      view,
    };
  } catch (error) {
    restore();
    throw error;
  }
}

function deletionOf(cited: Comment) {
  const marks = { deleted_at: "2026-11-05T02:00:00Z", deleted_by: comment.author };
  const { body: _body, ...routing } = cited;
  return {
    marks,
    payload: { ...routing, ...marks, artifact_name: "" },
    stored: { ...cited, ...marks, body: "" },
  };
}

test("a deleted post's names read whose refetch fails names the deleted line, never the old words", async () => {
  const cited: Comment = { ...comment, body: OLD_WORDS, id: CITED_ID };
  const stored: Comment[] = [{ ...comment, body: `Read ${CITED} first.` }, cited];
  const page = await openCorrectedPage(stored);
  try {
    const deleted = deletionOf(cited);
    stored[1] = deleted.stored;
    await page.deliver(feedEvent("comment.deleted", deleted.payload));
    expect({
      cached: page.cached(),
      published: page.view.result.current.name,
    }).toEqual({
      cached: [{ ...deleted.marks, gone: false, kind: "comment", name: "", ref: CITED }],
      published: `${KEY} · comment · Deleted by alice`,
    });
  } finally {
    page.restore();
  }
});

test("an edited post's names read whose refetch fails marks the post edited", async () => {
  const cited: Comment = { ...comment, body: OLD_WORDS, id: CITED_ID };
  const stored: Comment[] = [{ ...comment, body: `Read ${CITED} first.` }, cited];
  const page = await openCorrectedPage(stored);
  try {
    const editedAt = "2026-11-05T02:00:00Z";
    const edited: Comment = {
      ...cited,
      body: "Hold the deploy until Friday.",
      edited_at: editedAt,
    };
    stored[1] = edited;
    await page.deliver(feedEvent("comment.edited", { ...edited, artifact_name: "" }));
    expect({
      cached: page.cached(),
      edited: [...page.view.result.current.edited],
    }).toEqual({
      cached: [{ edited_at: editedAt, gone: false, kind: "comment", name: OLD_WORDS, ref: CITED }],
      edited: [CITED],
    });
  } finally {
    page.restore();
  }
});

test("a delete after a grown tree's names read failed names the deleted line, never the old words", async () => {
  const cited: Comment = { ...comment, body: OLD_WORDS, id: CITED_ID };
  const stored: Comment[] = [{ ...comment, body: `Read ${CITED} first.` }, cited];
  const page = await openCorrectedPage(stored);
  try {
    const second: Comment = { ...comment, body: "A second turn.", id: "comment-3" };
    stored.push(second);
    await page.deliver(feedEvent("comment.created", { ...second, artifact_name: "" }));
    expect(page.view.result.current).toMatchObject({ name: `${KEY} · comment`, namesFailed: true });

    const deleted = deletionOf(cited);
    stored[1] = deleted.stored;
    await page.deliver(feedEvent("comment.deleted", deleted.payload, { id: 3, seq: 3 }));
    expect({
      cached: page.cached(),
      published: page.view.result.current.name,
    }).toEqual({
      cached: [{ ...deleted.marks, gone: false, kind: "comment", name: "", ref: CITED }],
      published: `${KEY} · comment · Deleted by alice`,
    });
  } finally {
    page.restore();
  }
});
