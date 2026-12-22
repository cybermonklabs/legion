import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { ConnectionCallbacks } from "@legion/proof-editor/transport";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, type NavigateFunction, Route, Routes, useNavigate } from "react-router-dom";

import { commentDeliveryFields, commentThreadPage } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { elementPaint, elementTimingObserver } from "../../__tests__/first-screen-timing";
import { answerIssuePageReads } from "../../__tests__/issue-page-reads";
import { statesOf } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import type { Artifact, Comment, IssueAskThreadRow, IssueDetails } from "../../api/types";
import * as firstLoad from "../../lib/first-load";
import { PANEL_MARKS } from "../../lib/first-load";
import { beginRead, endRead } from "../../lib/read-observation";
import type { FirstLoadRecord } from "../../lib/timing-contract";
import { DocumentRuntime } from "../doc/runtime";
import { answeredAsk, thread } from "../inbox/ask-card-fixture";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ISSUE_TABS, type IssueTab } from "../refs/page-routes";
import { KeymapProvider } from "../shell/KeymapProvider";
import { IssuePage } from "./IssuePage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function document(id: string, slug: string, name: string, primary = false): Artifact {
  return {
    created_at: "2026-09-09T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id,
    issue_key: "CORE-1",
    kind: "doc",
    name,
    primary,
    project: "CORE",
    ref_key: `CORE-1/${slug}`,
    session_id: null,
    slug,
    versions: [],
  } as Artifact;
}

const SPEC = document("artifact-1", "spec", "spec.md", true);
const VERIFICATION = document("artifact-2", "verification-md", "verification.md");
const PLAN = document("artifact-3", "plan-md", "plan.md");

/** A comment of the issue, which the Conversation tab draws as its first card. */
const COMMENT = {
  ...commentDeliveryFields(),
  anchor: null,
  ask_id: null,
  author: { id: "alice", kind: "user" },
  body: "The first comment.",
  created_at: "2026-09-20T00:00:00Z",
  edited_at: null,
  id: "comment-1",
  issue_key: "CORE-1",
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
} satisfies Comment;

function issueWith(data: boolean): IssueDetails {
  return {
    advances: [],
    advances_revision: 0,
    artifacts: data ? [SPEC, VERIFICATION, PLAN] : [SPEC],
    assignee: null,
    blocked_by: [],
    children: data
      ? [
          {
            active_at: "2026-09-10T00:00:00Z",
            blockers: [],
            external_links: [],
            key: "CORE-2",
            needs: [],
            status: "todo",
            subtree_done: 0,
            subtree_total: 1,
            title: "A child issue",
          },
        ]
      : [],
    claim: null,
    closed_at: null,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: "2026-09-09T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    decisions_artifact_id: "",
    design_gates: [],
    due_date: null,
    external_links: [],
    holder_state: null,
    key: "CORE-1",
    labels: [],
    last_seen: null,
    last_seq: 250,
    needs: [],
    number: 1,
    open_asks: [],
    parent: null,
    plan_artifact_id: data ? PLAN.id : "",
    primary_artifact_id: SPEC.id,
    priority: null,
    priority_from: null,
    progress: { children: null, tasks: null },
    project: "CORE",
    rank: "U",
    referenced_by_count: 0,
    repo: null,
    resolved_priority: null,
    resolved_repo: null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    status: "todo",
    takeable_at: null,
    title: "Review the spec",
    updated_at: "2026-09-09T00:00:00Z",
    verification_artifact_id: data ? VERIFICATION.id : "",
  } as unknown as IssueDetails;
}

interface PanelReads {
  readonly asks?: IssueAskThreadRow[];
  readonly comments?: Comment[];
}

/** Answers every read today's page makes for `issue`, each tab's own read holding one row where
 *  `data` and none otherwise, and answers what puts them back. */
function answerReads(issue: IssueDetails, data: boolean, reads: PanelReads): () => void {
  const comments = reads.comments ?? (data ? [COMMENT] : []);
  const spies = [
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getMyState").mockResolvedValue({
      "CORE-1": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
    }),
    spyOn(api, "getIssueEvents").mockResolvedValue(
      (data
        ? [
            {
              actor: { id: "alice", kind: "user" },
              created_at: "2026-09-10T00:00:00Z",
              id: 7,
              issue_key: "CORE-1",
              notify: true,
              payload: { key: "CORE-1", status: "todo", title: "Review the spec" },
              project: "CORE",
              seq: 7,
              type: "issue.created",
            },
          ]
        : []) as never
    ),
    spyOn(api, "listIssueAsks").mockResolvedValue(reads.asks ?? []),
    spyOn(api, "listIssueAskThreads").mockResolvedValue(reads.asks ?? []),
    spyOn(api, "listComments").mockResolvedValue(comments),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage(comments)),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "listAgentStates").mockImplementation(statesOf([])),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getIssueResults").mockResolvedValue({ checks: [] } as never),
    spyOn(api, "listSteps").mockResolvedValue({
      issue: "CORE-1",
      tasks: data ? [{ needs: null, steps: [], task: "default" }] : [],
    } as never),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      legion_registry: "ok",
      people: data ? [{ last_at: null, login: "alice", reasons: ["assignee"] }] : [],
    } as never),
    spyOn(api, "listArtifacts").mockResolvedValue(data ? [SPEC] : []),
    spyOn(api, "getIssueDecisions").mockResolvedValue({
      decisions: [],
      document: null,
      entries: data ? [decisionEntry()] : [],
      open_questions: [],
    } as never),
    // Dashboard names what it draws through one read of their names; none is under test here.
    spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never),
  ];
  return () => {
    for (const spy of spies) spy.mockRestore();
  };
}

function decisionEntry() {
  const text = "Keep the cache.";
  return {
    answer: null,
    answer_state: null,
    answered_at: null,
    answered_by: null,
    changed_at: "2026-11-01T00:00:00Z",
    changed_version: 3,
    decided_by: { id: "session-1", kind: "session" },
    declined: false,
    declined_note: null,
    document: {
      artifact_id: SPEC.id,
      block: "CORE-1/spec#cache",
      block_id: "cache",
      ref: "dispatch://CORE-1/spec",
    },
    from_ask: [],
    kept: null,
    kept_by: null,
    kept_text_sum: null,
    kind: "agent",
    multiple: null,
    node: { id: "CORE-1/spec#cache", kind: "block" },
    options: null,
    question: null,
    readings: [],
    ref: "dispatch://CORE-1/spec#b-cache",
    replaced: false,
    resolution: null,
    selected: null,
    shaped: [],
    text,
    text_sha256: "sum-cache",
    text_tree: displayTree(text),
    uncertainty: null,
    uncertainty_reason: null,
    urgency: null,
    waiting_review: false,
  };
}

let restore: (() => void) | undefined;
beforeEach(() =>
  answerIssuePageReads((id) => [SPEC, VERIFICATION, PLAN].find((each) => each.id === id))
);
afterEach(() => {
  restore?.();
  restore = undefined;
});

/** Keeps the router's `navigate` where a case can reach it. */
function Navigator({ into }: { into: { current?: NavigateFunction } }) {
  into.current = useNavigate();
  return null;
}

function renderTab(
  tab: IssueTab | `artifacts/${string}`,
  data: boolean,
  navigator: { current?: NavigateFunction } = {},
  reads: PanelReads = {}
) {
  const issue = issueWith(data);
  restore = answerReads(issue, data, reads);
  const runtime = fakeDocumentRuntime({ text: data ? "The document's first words." : "" });
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter initialEntries={[`/issues/CORE-1/${tab}`]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <DocumentRuntime.Provider value={runtime.runtime}>
            <MarginProvider>
              <Navigator into={navigator} />
              <Routes>
                <Route element={<IssuePage />} path="/issues/:key/*" />
              </Routes>
            </MarginProvider>
          </DocumentRuntime.Provider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  // A document's editor is built once its connection says it has synced.
  const told = new Set<ConnectionCallbacks>();
  const sync = () => {
    for (const callbacks of runtime.callbacks) {
      if (told.has(callbacks)) continue;
      told.add(callbacks);
      callbacks.onSynced();
    }
  };
  return { queryClient, sync, view };
}

const cases = ISSUE_TABS.flatMap((tab) => [
  [tab, "with data"],
  [tab, "with none"],
]) as [IssueTab, "with data" | "with none"][];

test.each(cases)(
  "each of today's eleven tabs, with data and with none, paints one panel identifier inside its panel: %s %s",
  async (tab, state) => {
    const { sync, view } = renderTab(tab, state === "with data");
    try {
      await waitFor(
        () => {
          sync();
          const panel = view.container.querySelector<HTMLElement>(`#issue-${tab}-panel`);
          expect(panel?.hidden).toBe(false);
          const marked = [...(panel?.querySelectorAll("[elementtiming]") ?? [])].filter(
            (element) =>
              PANEL_MARKS.includes(element.getAttribute("elementtiming") ?? "") &&
              (element.textContent ?? "").trim() !== ""
          );
          expect(marked.length).toBeGreaterThan(0);
        },
        { timeout: 10_000 }
      );
    } finally {
      view.unmount();
    }
  }
);

// The mark sits on content, never on a control the tab draws before its content: Conversation's
// on its first card, Spec's, Plan's and Verification's on the document's words alone, never on a
// requirement, task or check row below it.
const onCard = (element: Element) => element.closest("[data-turn]") !== null;
const onDocument = (element: Element) =>
  (element.textContent ?? "").includes("The document's first words.");
test.each([
  ["conversation", onCard],
  ["spec", onDocument],
  ["plan", onDocument],
  ["verification", onDocument],
] as const)("with data, %s marks its content alone", async (tab, holds) => {
  const { sync, view } = renderTab(tab, true);
  try {
    await waitFor(
      () => {
        sync();
        const panel = view.container.querySelector<HTMLElement>(`#issue-${tab}-panel`);
        const marked = [...(panel?.querySelectorAll("[elementtiming]") ?? [])];
        expect(marked.length).toBeGreaterThan(0);
        for (const element of marked) {
          expect(element.getAttribute("elementtiming")).toBe("issue-panel-content");
          // Not a control of the tab's own, such as Conversation's filters, which draw before
          // the cards do; a collapsed card's text is its own expand control, and counts.
          expect(element.closest("fieldset, [role=toolbar]")).toBeNull();
          expect(holds(element)).toBe(true);
        }
      },
      { timeout: 10_000 }
    );
  } finally {
    view.unmount();
  }
});

const ANSWERED_ASK = answeredAsk();
const OPEN_ASK = answeredAsk({ answer: null, state: "open" });
const SUGGESTION = {
  ...COMMENT,
  anchor: {
    artifact_id: SPEC.id,
    block_id: "block-1",
    mark_id: "mark-1",
    orphaned: false,
    quote: "The old line.",
    version: 1,
  },
  body: "Suggested replacement.",
  suggestion: { accepted: null, replace_with: "The replacement line." },
} satisfies Comment;

const previewCorpus = [
  ["prose is only an HTML comment", "<!-- no reader-visible words -->", false],
  ["prose is a thematic break", "---", false],
  ["prose is a reference definition", "[def]: https://example.com", false],
  ["prose is an image only", "![Diagram](/icon.svg)", false],
  ["prose is a fenced HTML comment", "```\n<!-- literal code -->\n```", true],
  ["prose follows an HTML comment", "<!-- private -->\n\nSome visible prose.", true],
  ["prose is an indented HTML comment", "    <!-- shown as code -->", true],
] as const;

type FirstConversationCase = [label: string, reads: PanelReads, id: string, content: string];

const firstConversationCases: FirstConversationCase[] = [
  [
    "an open ask",
    { asks: [{ ...OPEN_ASK, last_reply: null, thread: thread(OPEN_ASK) }] },
    "ask:ask-1",
    "[data-ask-byline]",
  ],
  [
    "an answered ask",
    { asks: [{ ...ANSWERED_ASK, last_reply: null, thread: thread(ANSWERED_ASK) }] },
    "ask:ask-1",
    "[data-ask-record-row]",
  ],
  [
    "a collapsed suggestion without a prose preview",
    { comments: [SUGGESTION] },
    "comment:comment-1",
    "del",
  ],
  [
    "a collapsed suggestion with empty prose",
    { comments: [{ ...SUGGESTION, body: "" }] },
    "comment:comment-1",
    "del",
  ],
  ...previewCorpus.flatMap(([label, body, readsAsText]) =>
    ([false, true] as const).map<FirstConversationCase>((suggestion) => [
      `a ${suggestion ? "suggestion" : "comment"} whose ${label}`,
      { comments: [{ ...(suggestion ? SUGGESTION : COMMENT), body }] },
      "comment:comment-1",
      readsAsText ? "[data-markdown-preview]" : suggestion ? "del" : "p",
    ])
  ),
  [
    "an unanchored suggestion with replacement text alone",
    { comments: [{ ...SUGGESTION, anchor: null, body: "" }] },
    "comment:comment-1",
    "ins",
  ],
  [
    "an unanchored suggestion without prose or replacement text",
    {
      comments: [
        {
          ...SUGGESTION,
          anchor: null,
          body: "",
          suggestion: { ...SUGGESTION.suggestion, replace_with: "" },
        },
      ],
    },
    "comment:comment-1",
    "p",
  ],
  [
    "a collapsed deleted comment",
    {
      comments: [
        {
          ...COMMENT,
          body: "",
          deleted_at: "2026-09-20T00:05:00Z",
          deleted_by: COMMENT.author,
        },
      ],
    },
    "comment:comment-1",
    "[data-post-deleted]",
  ],
];

test.each(firstConversationCases)(
  "Conversation records its first screen when its first card is %s",
  async (_label, reads, id, content) => {
    firstLoad.resetFirstLoads();
    // A synthetic page starts here, not at the test worker's navigation zero.
    const trigger = spyOn(firstLoad, "firstLoadTrigger").mockReturnValue({
      kind: "push",
      timeStamp: performance.now(),
    });
    const paints = elementTimingObserver();
    paints.install();
    const marks = spyOn(performance, "mark");
    const { view } = renderTab("conversation", true, {}, reads);
    try {
      const header = await waitFor(() => {
        const element = view.container.querySelector("[elementtiming=issue-page-content]");
        if (element === null) throw new Error("the issue has no painted headline");
        return element;
      });
      const card = await waitFor(() => {
        const element = view.container.querySelector("[data-turn]");
        if (element?.getAttribute("data-turn") !== id || !element.textContent?.trim()) {
          throw new Error(`the first Conversation card did not draw ${id}`);
        }
        return element;
      });
      const at = performance.now();
      const readable = [...card.querySelectorAll("[elementtiming]")].filter((node) =>
        node.textContent?.trim()
      );
      paints.emit([elementPaint(header, at), ...readable.map((node) => elementPaint(node, at))]);
      window.dispatchEvent(new Event("pagehide"));

      const sample = marks.mock.calls.find(([name]) => name === "dispatch.first-load")?.[1]
        ?.detail as FirstLoadRecord | undefined;
      expect(sample).toMatchObject({
        tab: "conversation",
        trigger: "push",
        first_screen_missing: false,
        first_screen_readable: true,
        first_screen_ms: expect.any(Number),
      });
      const panelMarks = [...card.querySelectorAll("[elementtiming=issue-panel-content]")];
      expect(panelMarks).toHaveLength(1);
      expect(panelMarks[0]?.closest(content)).not.toBeNull();
      if (_label.includes("an image only")) {
        expect(card.querySelector('img[alt="Diagram"]')).not.toBeNull();
      }
    } finally {
      view.unmount();
      trigger.mockRestore();
      marks.mockRestore();
      paints.restore();
      firstLoad.resetFirstLoads();
    }
  }
);

test("the first expanded comment marks its root byline, not its reply's byline", async () => {
  const user = userEvent.setup();
  const reply = {
    ...COMMENT,
    id: "reply-1",
    reply_to: COMMENT.id,
    body: "A reply to the first comment.",
    created_at: "2026-09-20T01:00:00Z",
  };
  const { view } = renderTab("conversation", true, {}, { comments: [COMMENT, reply] });
  try {
    await user.click(await screen.findByRole("button", { name: "Expand thread" }));
    await screen.findByText("A reply to the first comment.");
    const first = view.container.querySelector('[data-turn="comment:comment-1"]');
    const marks = [...(first?.querySelectorAll("[elementtiming=issue-panel-content]") ?? [])];
    expect(marks).toHaveLength(1);
    expect(marks[0]?.querySelector(`time[datetime="${COMMENT.created_at}"]`)).not.toBeNull();
    expect(marks[0]?.closest("[data-reply]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("the first comment keeps a readable byline while its root editor is open", async () => {
  const user = userEvent.setup();
  const body = spyOn(api, "getCommentBody").mockResolvedValue({
    answer: { id: COMMENT.id, blocks: [], body: COMMENT.body, indexed: false },
    etag: '"0"',
  });
  const { view } = renderTab("conversation", true);
  try {
    await user.click(await screen.findByRole("button", { name: "Expand thread" }));
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    await screen.findByRole("button", { name: "Save" });
    const first = view.container.querySelector('[data-turn="comment:comment-1"]');
    const marks = [...(first?.querySelectorAll("[elementtiming=issue-panel-content]") ?? [])];
    expect(marks).toHaveLength(1);
    expect(marks[0]?.querySelector(`time[datetime="${COMMENT.created_at}"]`)).not.toBeNull();
    expect(marks[0]?.textContent?.trim()).toBeTruthy();
  } finally {
    view.unmount();
    body.mockRestore();
  }
});

test("today's page starts the record of each tab's first load, and a replace onto another tab starts the next", async () => {
  const started = spyOn(firstLoad, "startFirstLoad");
  const navigator: { current?: NavigateFunction } = {};
  const { view } = renderTab("spec", true, navigator);
  try {
    await waitFor(() =>
      expect(started).toHaveBeenCalledWith(
        { issueKey: "CORE-1", kind: "issue", tab: "spec" },
        expect.anything()
      )
    );
    const before = started.mock.calls.length;
    // A replace, as an item landing that moves to its owning issue's tab makes.
    act(() => navigator.current?.("/issues/CORE-1/plan", { replace: true }));
    await waitFor(() =>
      expect(started).toHaveBeenLastCalledWith(
        { issueKey: "CORE-1", kind: "issue", tab: "plan" },
        expect.anything()
      )
    );
    expect(started.mock.calls.length).toBeGreaterThan(before);
  } finally {
    view.unmount();
    started.mockRestore();
  }
});

// A document's address names Spec or Artifacts by the issue's documents, so the record waits for
// the issue's read to name the tab: the spec's own address records Spec alone, never Artifacts
// first and Spec after.
test("the spec's own document address starts one record, of Spec", async () => {
  const started = spyOn(firstLoad, "startFirstLoad");
  const { sync, view } = renderTab(`artifacts/${SPEC.slug}`, true);
  try {
    await waitFor(
      () => {
        sync();
        expect(view.container.querySelector<HTMLElement>("#issue-spec-panel")?.hidden).toBe(false);
        expect(started).toHaveBeenCalled();
      },
      { timeout: 10_000 }
    );
    expect(started.mock.calls.map(([load]) => load)).toEqual([
      { issueKey: "CORE-1", kind: "issue", tab: "spec" },
    ]);
  } finally {
    view.unmount();
    started.mockRestore();
  }
});

// An address replaced on the same tab keeps the record, and spends the start read for it: a later
// change of tab with no change of address starts from that change, not from the replace.
test("a tab change with no address change, after a replace on the same tab, starts from the change", async () => {
  const started = spyOn(firstLoad, "startFirstLoad");
  // The clock is moved on by hand: a start taken again for the same address within 100 ms is
  // React's second run of an effect (`SAME_LOAD_MS` in `lib/first-load.ts`).
  const realNow = performance.now.bind(performance);
  let skipped = 0;
  const clock = spyOn(performance, "now").mockImplementation(() => realNow() + skipped);
  const navigator: { current?: NavigateFunction } = {};
  const { queryClient, sync, view } = renderTab("spec", true, navigator);
  const startsOf = (tab: string) =>
    started.mock.calls.filter(([load]) => load.kind === "issue" && load.tab === tab);
  try {
    await waitFor(() => expect(startsOf("spec")).toHaveLength(1));
    // The spec's own document address draws Spec too, so the record goes on.
    act(() => navigator.current?.(`/issues/CORE-1/artifacts/${SPEC.slug}`, { replace: true }));
    expect(startsOf("spec")).toHaveLength(1);
    skipped = 1_000;
    // The document at the address is no longer the spec: the same address draws Artifacts.
    const changed = performance.now();
    act(() =>
      queryClient.setQueryData<IssueDetails>(["issue", "CORE-1"], (issue) =>
        issue === undefined
          ? issue
          : {
              ...issue,
              artifacts: (issue.artifacts ?? []).map((artifact) =>
                artifact.id === SPEC.id ? { ...artifact, primary: false } : artifact
              ),
            }
      )
    );
    await waitFor(
      () => {
        sync();
        expect(startsOf("artifacts")).toHaveLength(1);
      },
      { timeout: 10_000 }
    );
    const trigger = startsOf("artifacts")[0]?.[1];
    expect(trigger?.kind).toBe("push");
    expect(trigger?.kind === "push" ? trigger.timeStamp : Number.NaN).toBeGreaterThanOrEqual(
      changed
    );
  } finally {
    view.unmount();
    started.mockRestore();
    clock.mockRestore();
  }
});

// A move of the query alone keeps the path, though it can change how the router got there (here a
// push): it takes no start, so a later change of tab at the same address starts from that change.
test("a query-only move leaves no start for a later tab change at the same address", async () => {
  const started = spyOn(firstLoad, "startFirstLoad");
  // The clock is moved on by hand, as in the test above.
  const realNow = performance.now.bind(performance);
  let skipped = 0;
  const clock = spyOn(performance, "now").mockImplementation(() => realNow() + skipped);
  const navigator: { current?: NavigateFunction } = {};
  const { queryClient, sync, view } = renderTab(`artifacts/${SPEC.slug}`, true, navigator);
  const startsOf = (tab: string) =>
    started.mock.calls.filter(([load]) => load.kind === "issue" && load.tab === tab);
  try {
    await waitFor(() => expect(startsOf("spec")).toHaveLength(1));
    skipped = 1_000;
    act(() => navigator.current?.(`/issues/CORE-1/artifacts/${SPEC.slug}?review=1`));
    expect(startsOf("spec")).toHaveLength(1);
    skipped = 2_000;
    // The document at the address is no longer the spec: the same address draws Artifacts.
    const changed = performance.now();
    act(() =>
      queryClient.setQueryData<IssueDetails>(["issue", "CORE-1"], (issue) =>
        issue === undefined
          ? issue
          : {
              ...issue,
              artifacts: (issue.artifacts ?? []).map((artifact) =>
                artifact.id === SPEC.id ? { ...artifact, primary: false } : artifact
              ),
            }
      )
    );
    await waitFor(
      () => {
        sync();
        expect(startsOf("artifacts")).toHaveLength(1);
      },
      { timeout: 10_000 }
    );
    const trigger = startsOf("artifacts")[0]?.[1];
    expect(trigger?.kind).toBe("push");
    expect(trigger?.kind === "push" ? trigger.timeStamp : Number.NaN).toBeGreaterThanOrEqual(
      changed
    );
  } finally {
    view.unmount();
    started.mockRestore();
    clock.mockRestore();
  }
});

// Where a load starts is read when the address changes, not when the issue's read answers: a load
// an address moved to with no press measures from that change, and counts the reads made between
// the change and the record's start, the issue's own read among them.
test("a load an address change with no press started measures from the change, and counts the reads made before the issue answered", async () => {
  const started = spyOn(firstLoad, "startFirstLoad");
  const marks = spyOn(performance, "mark");
  const navigator: { current?: NavigateFunction } = {};
  const { view } = renderTab("spec", true, navigator);
  // The other issue's read is held, and observed as the client observes it: a body far larger
  // than every other read of the page together.
  const held = Promise.withResolvers<void>();
  const other = { ...issueWith(true), id: "issue-2", key: "CORE-2" } as IssueDetails;
  (api.getIssue as unknown as Mock<typeof api.getIssue>).mockImplementation(async (key) => {
    if (key !== "CORE-2") return issueWith(true);
    const read = beginRead("/api/v1/issues/CORE-2");
    await held.promise;
    endRead(read, 4_321_000);
    return other;
  });
  const startOf = (key: string) =>
    started.mock.calls.find(([load]) => load.kind === "issue" && load.issueKey === key);
  const recordOf = (key: string) =>
    marks.mock.calls
      .map(([name, options]) => (name === "dispatch.first-load" ? options?.detail : undefined))
      .find((detail) => (detail as FirstLoadRecord | undefined)?.issue_key === key) as
      | FirstLoadRecord
      | undefined;
  try {
    await waitFor(() => expect(startOf("CORE-1")).toBeDefined());
    const moved = performance.now();
    act(() => navigator.current?.("/issues/CORE-2/spec"));
    const waited = Promise.withResolvers<void>();
    setTimeout(waited.resolve, 300);
    await waited.promise;
    const answered = performance.now();
    held.resolve();
    await waitFor(() => expect(recordOf("CORE-2")).toBeDefined(), { timeout: 10_000 });
    const trigger = startOf("CORE-2")?.[1];
    expect(trigger?.kind).toBe("push");
    const at = trigger?.kind === "push" ? trigger.timeStamp : Number.NaN;
    expect(at).toBeGreaterThanOrEqual(moved);
    expect(at).toBeLessThan(answered);
    expect(recordOf("CORE-2")?.json_bytes).toBeGreaterThanOrEqual(4_321_000);
  } finally {
    view.unmount();
    started.mockRestore();
    marks.mockRestore();
  }
});
