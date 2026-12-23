import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ComponentProps, type ReactNode, type RefObject, useEffect, useRef } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { displayTree } from "../../../__tests__/display-trees";
import { nextFrame } from "../../../__tests__/frames";
import { answerIssueComments } from "../../../__tests__/send-answers";
import { ApiError, api } from "../../../api/client";
import type {
  Actor,
  ArtifactText,
  AuthenticatedUser,
  Comment,
  Decision,
  DecisionKeep,
  IssueDecisions,
} from "../../../api/types";
import { abortOnReaderAct } from "../../../components/reader-acts";
import { SCROLLER_LABELS } from "../../../components/scroller-labels";
import { pageFocusedRow, pageOwnWordsRule, pageStateText } from "../../../theme/classes";
import { pageInkText } from "../../../theme/shell-classes";
import { decision, KEY } from "../../decision-card/decision-fixture";
import { actorLabelText } from "../../refs/AgentName";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import type { PublishedReferences } from "../../refs/reference-names";
import { useKeymapScope } from "../../shell/keymap";
import { focusPageMain } from "../../shell/roving";
import type { OutlineRequest } from "../IssueTree";
import { artifactsBySlug } from "../issue-artifacts";
import type { TreeNode } from "../issue-tree";
import { NoTooltips } from "../NoTooltips";
import { framesByHand, waitInAct } from "../outline-fixtures";
import { OutlineRequestProvider } from "../outline-request";
import { KEY_REPORTS, PAGE_CHROME_ATTRIBUTE } from "../page-structure";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  DECISIONS_WORDS,
  EMPTY_STATE_LINES,
  GLYPH_NAMES,
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
  PRESET_NAMES,
  STATE_LINES,
} from "../page-words";
import { presetView } from "../presets";
import { blockReads, Publisher, publishedNames } from "../projection-fixture";
import { useFollowingReaderActs } from "../reader-acts";
import { ViewStage } from "../slots/stage";
import { AppProviders } from "../slots/stage-fixtures";
import { targetNaming } from "../target-naming";
import { decisionBehind, nodesInOrder } from "../tree-keys";
import { NO_FAILED_READS } from "../tree-read-state";
import { overflowing, wordsScrollSheet } from "../words-scroll-fixtures";
import { DecisionsFilterBody } from "./DecisionsFilterBody";
import {
  AGENT,
  answeredAsk,
  ask,
  closing,
  decisionNode,
  decisionsRead,
  issueDetails,
  issueTree,
  node,
  openAsk,
  personDecision,
  READER,
  READER_ACTOR,
  SPEC_DOCUMENT,
  shaped,
  specRef,
  statement,
} from "./decisions-fixtures";
import type { DecisionsAsk } from "./decisions-parts";

const EMPTY_LINE = EMPTY_STATE_LINES.decisions;

const IN_CONVERSATION = `${DECISIONS_WORDS.in_conversation} ›`;

const FOOT_CONTROL = { name: (name: string) => name.endsWith(DECISIONS_WORDS.agents_many) };

const STORED = "Keep the rail.\n\n  It is 56 px wide -  no wider.\n";

const KEPT: DecisionKeep = {
  artifact_id: SPEC_DOCUMENT.id,
  block_id: "kept",
  changed_version: 1,
  kept_at: "2026-11-15T09:00:00Z",
  kept_by: READER,
};

const READING = node({
  author: AGENT,
  id: `${SPEC_DOCUMENT.slug}#b-reading`,
  reference: specRef("reading"),
  text: "The reader wants the rail kept.",
  type: "reading",
});

function wholeIssue(): {
  asks: DecisionsAsk[];
  children: TreeNode[];
  made: Decision[];
} {
  return {
    asks: [
      closing("a-declined", {
        at: "2026-11-13T09:00:00Z",
        kind: "declined",
        reason: "The release owner decides this one.",
      }),
    ],
    children: [
      statement("s1"),
      statement("s2"),
      statement("s3"),
      openAsk("q-open", true, {
        options: [{ description: "Where the rail fits.", label: "1280 px" }, { label: "1024 px" }],
        text: "At which width does the header condense?",
      }),
      answeredAsk(
        "a-answered",
        { at: "2026-11-14T09:00:00Z", selected: ["Changes needed"], text: STORED },
        {
          children: [READING],
          options: [{ label: "Works" }, { label: "Changes needed" }],
          text: "Does the built page work for you?",
        }
      ),
      ask("a-declined", { state: "declined", text: "On a phone, where does the box sit?" }),
      decisionNode("first", { at: "2026-11-10T12:00:00Z" }),
      decisionNode("second", { at: "2026-11-11T12:00:00Z", unsure: true }),
      decisionNode("kept"),
      decisionNode("minor"),
      decisionNode("replaced"),
    ],
    made: [
      personDecision("a-answered"),
      decision("first", {
        changed_at: "2026-11-10T12:00:00Z",
        links: [shaped(specRef("s1"))],
      }),
      decision("second", {
        changed_at: "2026-11-11T12:00:00Z",
        links: [shaped(specRef("s1")), shaped(specRef("s2")), shaped(specRef("s3"))],
        unsure: true,
      }),
      decision("kept", { kept: KEPT, links: [shaped(specRef("s2"))], waiting_review: false }),
      decision("minor"),
      decision("replaced", {
        links: [shaped(specRef("s1"))],
        replaced: true,
        waiting_review: false,
      }),
    ],
  };
}

const D = (block: string) => decisionNode(block).id;

function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

function Where(): ReactNode {
  const { hash, pathname } = useLocation();
  return <output data-testid="where">{`${pathname}${hash}`}</output>;
}

function PageChangeMain({ children }: { children: ReactNode }): ReactNode {
  const main = useRef<HTMLElement>(null);
  useEffect(() => {
    focusPageMain(main.current);
  }, []);
  return (
    <main ref={main} tabIndex={-1}>
      {children}
    </main>
  );
}

interface Drawn extends RenderResult {
  readonly client: QueryClient;
  readonly again: (props: BodyProps) => void;
}

interface BodyProps {
  readonly addressActs?: RefObject<AbortController | undefined>;
  readonly children?: readonly TreeNode[];
  readonly drawn?: boolean;
  readonly isClosed?: boolean;
  readonly published?: PublishedReferences;
  readonly request?: OutlineRequest;
  readonly reveal?: string;
  readonly view?: TreeNode;
}

function changeOf(block: string, at: string, body: string): Comment {
  return {
    anchor: {
      artifact_id: SPEC_DOCUMENT.id,
      block_id: null,
      mark_id: `mark-${block}`,
      orphaned: false,
      quote: `The decision ${block}.`,
      version: 1,
    },
    author: READER_ACTOR,
    body,
    created_at: at,
    edited_at: null,
    id: `change-${block}`,
  } as Comment;
}

function decisionsText(made: readonly Decision[]): string {
  return [
    `# Spec of ${KEY}`,
    "## Decisions",
    ...made.filter((row) => row.kind === "agent").map((row) => row.text.trimEnd()),
  ].join("\n\n");
}

function publishedStatements(root: TreeNode): PublishedReferences {
  const statements = nodesInOrder(root).flatMap((node) => {
    if (node.type !== "requirement") return [];
    const tree = node.tree ?? displayTree(node.text);
    return [tree === undefined ? node : { ...node, tree }];
  });
  return {
    ...targetNaming(blockReads(issueDetails(), statements)),
    asked: new Set(
      statements.flatMap(({ reference }) => (reference === undefined ? [] : [reference]))
    ),
  };
}

function FollowingBody({
  inPage,
  staged,
  ...props
}: ComponentProps<typeof DecisionsFilterBody> & {
  readonly inPage: boolean;
  readonly staged: boolean;
}): ReactNode {
  const following = useFollowingReaderActs();
  const addressActs = props.addressActs ?? following;
  const body = <DecisionsFilterBody {...props} {...(inPage ? { addressActs } : {})} />;
  return staged ? <ViewStage acts={addressActs}>{body}</ViewStage> : body;
}

function renderBody(
  {
    asks = [],
    children,
    comments = [],
    made = [],
  }: {
    asks?: DecisionsAsk[] | null;
    children: TreeNode[];
    comments?: Comment[];
    made?: Decision[] | null;
  },
  props: BodyProps = {},
  {
    answeredAgo,
    main = false,
    requests = false,
    stage = false,
  }: {
    answeredAgo?: number;
    main?: boolean;
    requests?: boolean;
    stage?: boolean;
  } = {}
): Drawn {
  const client = new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
        staleTime: answeredAgo === undefined ? Number.POSITIVE_INFINITY : 30_000,
      },
    },
  });
  const answered = answeredAgo === undefined ? undefined : { updatedAt: Date.now() - answeredAgo };
  if (made !== null) client.setQueryData(["decisions", KEY], decisionsRead(made), answered);
  if (asks !== null) client.setQueryData(["asks", KEY], asks, answered);
  client.setQueryData(["comments", KEY], comments, answered);
  client.setQueryData(["artifact", SPEC_DOCUMENT.id, "blocks"], [], answered);
  if (answered !== undefined) {
    client.setQueryData(
      ["whoami"],
      { event_head: "0", kind: "user", login: READER } satisfies AuthenticatedUser,
      answered
    );
  }
  const issue = issueDetails();
  const root = issueTree(children);
  const rootPublished = publishedStatements(root);
  const decisionsView = presetView(root, "decisions", "", new Set()).root;
  const body = ({
    addressActs,
    children: grown,
    drawn = true,
    isClosed = false,
    published: given,
    request,
    reveal,
    view,
  }: BodyProps) => {
    const tree = grown === undefined ? root : issueTree(grown);
    const published = given ?? (grown === undefined ? rootPublished : publishedStatements(tree));
    const shown =
      view ??
      (grown === undefined ? decisionsView : presetView(tree, "decisions", "", new Set()).root);
    const list = drawn ? (
      <FollowingBody
        {...(addressActs === undefined ? {} : { addressActs })}
        artifacts={artifactsBySlug(issue)}
        emptyLine={EMPTY_LINE}
        holdsEscape={false}
        inPage={main || stage}
        isClosed={isClosed}
        issue={issue}
        namesLine={NO_FAILED_READS}
        published={published}
        reader={READER}
        {...(request === undefined ? {} : { request })}
        {...(reveal === undefined ? {} : { reveal })}
        root={tree}
        staged={stage}
        view={shown}
      />
    ) : null;
    const held = main ? <PageChangeMain>{list}</PageChangeMain> : list;
    return (
      <MemoryRouter>
        <AppProviders client={client}>
          <Publisher published={published} />
          <IssueScope />
          <Where />
          {}
          <NoTooltips>
            {requests ? (
              <OutlineRequestProvider>
                <button type="button">Elsewhere</button>
                {held}
              </OutlineRequestProvider>
            ) : (
              held
            )}
          </NoTooltips>
        </AppProviders>
      </MemoryRouter>
    );
  };
  const view = render(body(props));
  return { ...view, again: (next) => view.rerender(body(next)), client };
}

function words(element: Element | null | undefined): string | null {
  return element == null ? null : (element.textContent ?? "").replace(/\s+/g, " ").trim();
}

const REFUSED_READ_WORDS = {
  asks: STATE_LINES.asks_unreadable,
  "issue-decisions": STATE_LINES.issue_decisions_unreadable,
} as const;

function failedLine(drawn: RenderResult, read: keyof typeof REFUSED_READ_WORDS): Element | null {
  return drawn.queryByText(REFUSED_READ_WORDS[read])?.closest("[data-failed-read]") ?? null;
}

function retryOf(drawn: RenderResult, read: keyof typeof REFUSED_READ_WORDS): HTMLElement | null {
  return failedLine(drawn, read)?.querySelector<HTMLElement>("button") ?? null;
}

function alertOf(drawn: RenderResult, read: keyof typeof REFUSED_READ_WORDS): Element | null {
  return failedLine(drawn, read)?.querySelector('[role="alert"]') ?? null;
}

async function retryRefusedAgain(
  drawn: RenderResult,
  read: keyof typeof REFUSED_READ_WORDS,
  hold: (run: Promise<never>) => void,
  user: UserEvent
): Promise<void> {
  const retry = retryOf(drawn, read);
  expect(retry).not.toBeNull();
  expect(document.activeElement).toBe(retry);
  const run = Promise.withResolvers<never>();
  hold(run.promise);
  await user.keyboard("{Enter}");
  await waitFor(() => expect(retry?.getAttribute("aria-busy")).toBe("true"));
  expect(retryOf(drawn, read)).toBe(retry);
  expect(document.activeElement).toBe(retry);
  await act(async () => {
    run.reject(new Error("refused"));
    await run.promise.catch(() => undefined);
  });
  await waitFor(() => expect(retry?.getAttribute("aria-busy")).toBeNull());
  expect(retryOf(drawn, read)).toBe(retry);
  expect(document.activeElement).toBe(retry);
}

function rowOf(view: RenderResult, id: string): HTMLElement {
  const row = view.container.querySelector<HTMLElement>(`[data-node-row][data-node-id="${id}"]`);
  if (row === null) throw new Error(`the body draws no row for ${id}`);
  return row;
}

function rowsOfPart(view: RenderResult, part: string): string[] {
  return [
    ...view.container.querySelectorAll(`[data-decisions-part="${part}"] [data-node-row]`),
  ].map((row) => row.getAttribute("data-node-id") ?? "");
}

function focusedRow(view: RenderResult): string | undefined {
  const active = document.activeElement;
  return [...view.container.querySelectorAll<HTMLElement>("[data-node-row]")]
    .find((row) => row === active || row.contains(active))
    ?.getAttribute("data-node-id") as string | undefined;
}

function chordFocus(tree: HTMLElement): void {
  (document.activeElement as HTMLElement | null)?.blur();
  tree.focus();
}

function chromeOf(scope: Element): string[] {
  return [...scope.querySelectorAll("[data-page-chrome]")]
    .map((element) => {
      const copy = element.cloneNode(true) as Element;
      for (const authored of copy.querySelectorAll("[data-author-text]")) authored.remove();
      return (copy.textContent ?? "").replace(/\s+/g, " ").trim();
    })
    .filter((text) => text !== "");
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test("the four parts are drawn under their headings, in order, and no sentence explains them", async () => {
  const user = userEvent.setup();
  const view = renderBody(wholeIssue());

  const parts = [...view.container.querySelectorAll("[data-decisions-part]")].map((part) => ({
    count: words(part.querySelector("[data-decisions-count]")),
    heading: words(part.querySelector("[data-decisions-heading] [data-page-chrome], button")),
    part: part.getAttribute("data-decisions-part"),
    rows: [...part.querySelectorAll("[data-node-row]")].map((row) =>
      row.getAttribute("data-node-id")
    ),
  }));
  expect(parts).toEqual([
    {
      count: "1",
      heading: DECISIONS_WORDS.parts.open_questions,
      part: "open_questions",
      rows: ["q-open"],
    },
    {
      count: "2",
      heading: DECISIONS_WORDS.parts.review,
      part: "review",
      rows: [D("second"), D("first")],
    },
    {
      count: "3",
      heading: DECISIONS_WORDS.parts.yours,
      part: "yours",
      rows: [D("kept"), "a-answered", "a-declined"],
    },
    {
      count: "2",
      heading: `2 ${DECISIONS_WORDS.agents_many}`,
      part: "agents",
      rows: [],
    },
  ]);

  const outside = view.container.querySelector("[data-decisions-body]")?.cloneNode(true) as Element;
  for (const row of outside.querySelectorAll("[data-node-row]")) row.remove();
  expect(chromeOf(outside)).toEqual([
    DECISIONS_WORDS.parts.open_questions,
    DECISIONS_WORDS.parts.review,
    DECISIONS_WORDS.parts.yours,
    DECISIONS_WORDS.agents_many,
  ]);
  expect(outside.querySelectorAll("p").length).toBe(0);

  expect(view.getByRole("region", { name: PRESET_NAMES.decisions })).toBe(
    view.container.querySelector("[data-decisions-body]") as HTMLElement
  );
  const tree = view.getByRole("tree", { name: CONTROL_LABELS.tree });
  expect(view.getAllByRole("tree").length).toBe(1);
  expect(
    [...tree.querySelectorAll('[role="group"]')].map((group) =>
      words(
        view.container.ownerDocument.getElementById(group.getAttribute("aria-labelledby") ?? "")
      )
    )
  ).toEqual([
    DECISIONS_WORDS.parts.open_questions,
    DECISIONS_WORDS.parts.review,
    DECISIONS_WORDS.parts.yours,
  ]);
  expect(
    [...tree.querySelectorAll("[data-node-row]")].every(
      (row) => row.getAttribute("role") === "treeitem"
    )
  ).toBe(true);

  await user.click(view.getByText(DECISIONS_WORDS.parts.review));
  expect(focusedRow(view)).toBeUndefined();
  const count = view.container.querySelector(
    '[data-decisions-part="yours"] [data-decisions-count]'
  );
  if (count === null) throw new Error("the reader's own decisions draw no count");
  await user.click(count);
  expect(focusedRow(view)).toBeUndefined();
  await act(async () => rowOf(view, D("first")).focus());
  await user.click(view.getByText(DECISIONS_WORDS.parts.open_questions));
  expect(focusedRow(view)).toBe(D("first"));
  const pressedRow = rowOf(view, D("kept"));
  const pressedLink = pressedRow.querySelector<HTMLElement>("a[data-entry-link]");
  if (pressedLink === null) throw new Error("the kept decision draws no link");
  await user.pointer({ keys: "[MouseLeft>]", target: pressedLink });
  expect(rowOf(view, D("first")).querySelector("[data-node-body]")).not.toBeNull();
  expect(pressedRow.querySelector("[data-node-body]")).toBeNull();
  await user.pointer({ keys: "[/MouseLeft]", target: pressedLink });
  await waitFor(() => expect(pressedRow.querySelector("[data-node-body]")).not.toBeNull());
  expect(focusedRow(view)).toBe(D("kept"));
  expect(rowOf(view, D("first")).querySelector("[data-node-body]")).toBeNull();
  expect(view.getByTestId("where").textContent).toBe(`/issues/${KEY}/conversation#b-kept`);

  const foot = view.getByRole("button", FOOT_CONTROL);
  const mark = () =>
    foot.querySelector('svg[aria-hidden="true"] path')?.getAttribute("d") ?? "no mark";
  const folded = mark();
  expect(folded).not.toBe("no mark");
  expect(foot.textContent).not.toMatch(/[▾▸]/u);
  expect(foot.getAttribute("aria-expanded")).toBe("false");
  expect(foot.hasAttribute("tabindex")).toBe(false);
  expect(tree.hasAttribute("aria-owns")).toBe(false);
  await user.click(foot);
  expect(rowsOfPart(view, "agents")).toEqual([D("minor"), D("replaced")]);
  expect(foot.getAttribute("aria-expanded")).toBe("true");
  expect(words(foot)).toBe(`2 ${DECISIONS_WORDS.agents_many}`);
  expect(mark()).not.toBe("no mark");
  expect(mark()).not.toBe(folded);
  expect(foot.textContent).not.toMatch(/[▾▸]/u);
  const footRows = view.container.querySelector('[data-decisions-part="agents"] [role="group"]');
  expect(tree.getAttribute("aria-owns")).toBe(footRows?.id ?? "no group");
  expect(footRows?.getAttribute("aria-labelledby")).toBe(foot.id);
  await user.click(foot);
  expect(rowsOfPart(view, "agents")).toEqual([]);
  expect(mark()).toBe(folded);

  const first = rowOf(view, D("first"));
  await act(async () => first.focus());
  expect(first.querySelector("[data-node-body]")).not.toBeNull();
  expect(first.querySelector("[data-node-card]")).toHaveClass(pageFocusedRow);
  await user.tab();
  expect(document.activeElement).toBe(foot);
  expect(first.querySelector("[data-node-body]")).toBeNull();
  expect(first.querySelector("[data-node-card]")).not.toHaveClass(pageFocusedRow);
});

const FOOT_ONLY = { children: [decisionNode("minor")], made: [decision("minor")] };

function footControlOf(drawn: RenderResult): HTMLElement | null {
  return drawn.container.querySelector<HTMLElement>('[data-decisions-part="agents"] button');
}

test("the foot's heading agrees with how many decisions it holds", () => {
  const view = renderBody(FOOT_ONLY);
  expect(words(footControlOf(view))).toBe(`1 ${DECISIONS_WORDS.agents_one}`);
});

test("a part that holds nothing is not drawn, and an empty issue says so once", async () => {
  const some = renderBody({ children: [openAsk("q-open")] });
  expect(
    [...some.container.querySelectorAll("[data-decisions-part]")].map((part) =>
      part.getAttribute("data-decisions-part")
    )
  ).toEqual(["open_questions"]);
  expect(some.queryByText(EMPTY_LINE)).toBeNull();
  some.unmount();

  const none = renderBody({ children: [statement("s1")] });
  expect(none.container.querySelectorAll("[data-decisions-part]").length).toBe(0);
  expect(none.getByText(EMPTY_LINE)).toBeTruthy();
  expect(none.getByRole("tree", { name: CONTROL_LABELS.tree })).toBeTruthy();
  none.unmount();

  const getIssueDecisions = spyOn(api, "getIssueDecisions").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  try {
    const cold = renderBody({ children: [statement("s1")], made: null });
    await act(() => Promise.resolve());
    expect(getIssueDecisions).toHaveBeenCalledTimes(1);
    expect(cold.queryByText(EMPTY_LINE)).toBeNull();
    await act(async () => cold.client.setQueryData(["decisions", KEY], decisionsRead([])));
    expect(cold.getByText(EMPTY_LINE)).toBeTruthy();
    cold.unmount();
  } finally {
    getIssueDecisions.mockRestore();
  }

  const user = userEvent.setup();

  const made = [decision("first", { links: [shaped(specRef("s1"))] })];
  const refused = spyOn(api, "getIssueDecisions").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "the store is not reachable" })
  );
  try {
    const failed = renderBody({ children: [statement("s1")], made: null }, {}, { stage: true });
    await waitFor(() => expect(failedLine(failed, "issue-decisions")).not.toBeNull());
    expect(words(retryOf(failed, "issue-decisions"))).toBe("Retry");
    expect(failedLine(failed, "asks")).toBeNull();
    expect(failed.container.querySelectorAll("[data-decisions-part]").length).toBe(0);
    expect(failed.queryByText(EMPTY_LINE)).toBeNull();
    const tree = failed.getByRole("tree", { name: CONTROL_LABELS.tree });
    expect(tree.contains(retryOf(failed, "issue-decisions"))).toBe(false);
    await act(async () => chordFocus(tree));
    expect(document.activeElement).toBe(retryOf(failed, "issue-decisions"));

    await retryRefusedAgain(failed, "issue-decisions", (run) => refused.mockReturnValue(run), user);
    refused.mockResolvedValue(decisionsRead(made));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(failedLine(failed, "issue-decisions")).toBeNull());
    expect(failed.client.getQueryData(["decisions", KEY])).toBeDefined();
    expect(refused).toHaveBeenCalledTimes(3);
    await waitFor(() => expect(document.activeElement).toBe(tree));
    failed.again({ children: [statement("s1"), decisionNode("first")] });
    await waitFor(() => expect(focusedRow(failed)).toBe(D("first")));
    failed.unmount();
  } finally {
    refused.mockRestore();
  }

  const refusedAsks = spyOn(api, "listIssueAsks").mockRejectedValue(new Error("refused"));
  try {
    const failed = renderBody({ asks: null, children: [statement("s1")] }, {}, { stage: true });
    await waitFor(() => expect(failedLine(failed, "asks")).not.toBeNull());
    expect(words(retryOf(failed, "asks"))).toBe("Retry");
    expect(failedLine(failed, "issue-decisions")).toBeNull();
    expect(failed.container.querySelectorAll("[data-decisions-part]").length).toBe(0);
    expect(failed.queryByText(EMPTY_LINE)).toBeNull();
    await act(async () => chordFocus(failed.getByRole("tree", { name: CONTROL_LABELS.tree })));
    expect(document.activeElement).toBe(retryOf(failed, "asks"));
    failed.unmount();

    const partial = renderBody({
      asks: null,
      children: [statement("s1"), decisionNode("first")],
      made,
    });
    await waitFor(() => expect(retryOf(partial, "asks")).not.toBeNull());
    await act(async () => chordFocus(partial.getByRole("tree", { name: CONTROL_LABELS.tree })));
    expect(focusedRow(partial)).toBe(D("first"));
    await act(async () => (document.activeElement as HTMLElement).blur());
    const row = rowOf(partial, D("first"));
    await act(async () => row.focus());
    expect(focusedRow(partial)).toBe(D("first"));
    expect(row.querySelector("[data-node-body]")).not.toBeNull();
    expect(row.querySelector("[data-node-card]")).toHaveClass(pageFocusedRow);
    await user.tab({ shift: true });
    expect(document.activeElement).toBe(retryOf(partial, "asks"));
    expect(row.querySelector("[data-node-body]")).toBeNull();
    expect(row.querySelector("[data-node-card]")).not.toHaveClass(pageFocusedRow);
    expect(focusedRow(partial)).toBeUndefined();
    partial.unmount();
  } finally {
    refusedAsks.mockRestore();
  }

  const asksOut = Promise.withResolvers<never>();
  const asksRead = spyOn(api, "listIssueAsks").mockReturnValue(asksOut.promise);
  try {
    const early = renderBody({ ...FOOT_ONLY, asks: null }, {}, { stage: true });
    expect(footControlOf(early)).not.toBeNull();
    const tree = early.getByRole("tree", { name: CONTROL_LABELS.tree });
    await act(async () => chordFocus(tree));
    expect(document.activeElement).toBe(tree);
    await act(async () => {
      asksOut.reject(new Error("refused"));
      await asksOut.promise.catch(() => undefined);
    });
    await waitFor(() => expect(document.activeElement).toBe(retryOf(early, "asks")));
    early.unmount();

    asksRead.mockRejectedValue(new Error("refused"));
    const opened = renderBody({ ...FOOT_ONLY, asks: null }, {}, { stage: true });
    await waitFor(() => expect(document.activeElement).toBe(retryOf(opened, "asks")));
    await retryRefusedAgain(opened, "asks", (run) => asksRead.mockReturnValue(run), user);

    asksRead.mockResolvedValue([]);
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(opened.client.getQueryData<readonly unknown[]>(["asks", KEY])).toEqual([])
    );
    await waitFor(() => expect(document.activeElement).toBe(footControlOf(opened)));
    opened.again({ children: [openAsk("q-open"), decisionNode("minor")] });
    await waitFor(() => expect(focusedRow(opened)).toBe("q-open"));
    opened.unmount();

    asksRead.mockRejectedValue(new Error("refused"));
    const answered = renderBody({ ...FOOT_ONLY, asks: null }, {}, { stage: true });
    await waitFor(() => expect(document.activeElement).toBe(retryOf(answered, "asks")));
    const answer = Promise.withResolvers<never[]>();
    asksRead.mockReturnValue(answer.promise);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(retryOf(answered, "asks")?.getAttribute("aria-busy")).toBe("true"));
    expect(document.activeElement).toBe(retryOf(answered, "asks"));
    const tookFocus: (EventTarget | null)[] = [];
    const recordFocus = (event: Event) => {
      tookFocus.push(event.target);
    };
    document.addEventListener("focusin", recordFocus);
    try {
      await act(async () => {
        answered.again({ children: [openAsk("q-open"), decisionNode("minor")] });
        answer.resolve([]);
        await answered.client.getQueryCache().find({ queryKey: ["asks", KEY] })?.promise;
      });
    } finally {
      document.removeEventListener("focusin", recordFocus);
    }
    expect(
      tookFocus.map((target) =>
        target === rowOf(answered, "q-open")
          ? "the question's row"
          : target === footControlOf(answered)
            ? "the foot's control"
            : "another element"
      )
    ).toEqual(["the question's row"]);
    await waitFor(() => expect(focusedRow(answered)).toBe("q-open"));
    answered.unmount();
  } finally {
    asksRead.mockRestore();
  }

  const decisionsRefused = spyOn(api, "getIssueDecisions").mockRejectedValue(new Error("refused"));
  const asksRefused = spyOn(api, "listIssueAsks").mockRejectedValue(new Error("refused"));
  try {
    const both = renderBody(
      { asks: null, children: [statement("s1")], made: null },
      {},
      { stage: true }
    );
    await waitFor(() => expect(retryOf(both, "issue-decisions")).not.toBeNull());
    await waitFor(() => expect(retryOf(both, "asks")).not.toBeNull());
    const retry = retryOf(both, "issue-decisions");
    await act(async () => retry?.focus());
    expect(document.activeElement).toBe(retry);
    const decisionsAnswer = Promise.withResolvers<IssueDecisions>();
    decisionsRefused.mockReturnValue(decisionsAnswer.promise);
    await act(async () => {
      void both.client.refetchQueries({ queryKey: ["decisions", KEY] });
    });
    await waitFor(() => expect(retry?.getAttribute("aria-busy")).toBe("true"));
    expect(retryOf(both, "issue-decisions")).toBe(retry);
    expect(document.activeElement).toBe(retry);
    await act(async () => decisionsAnswer.resolve(decisionsRead([])));
    await waitFor(() => expect(failedLine(both, "issue-decisions")).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(retryOf(both, "asks")));
    asksRefused.mockResolvedValue([]);
    await act(async () => {
      void both.client.refetchQueries({ queryKey: ["asks", KEY] });
    });
    await waitFor(() => expect(failedLine(both, "asks")).toBeNull());
    await waitFor(() =>
      expect(document.activeElement).toBe(both.getByRole("tree", { name: CONTROL_LABELS.tree }))
    );
    both.unmount();
  } finally {
    decisionsRefused.mockRestore();
    asksRefused.mockRestore();
  }
});

test("a read refused after the tree took the focus gives that focus to its Retry", async () => {
  for (const read of ["issue-decisions", "asks"] as const) {
    const answer = Promise.withResolvers<never>();
    const spy =
      read === "issue-decisions"
        ? spyOn(api, "getIssueDecisions").mockReturnValue(answer.promise)
        : spyOn(api, "listIssueAsks").mockReturnValue(answer.promise);
    try {
      const view =
        read === "issue-decisions"
          ? renderBody({ children: [statement("s1")], made: null }, {}, { stage: true })
          : renderBody({ asks: null, children: [statement("s1")] }, {}, { stage: true });
      const tree = view.getByRole("tree", { name: CONTROL_LABELS.tree });
      await act(async () => tree.focus());
      expect(document.activeElement).toBe(tree);
      await act(async () => {
        answer.reject(
          new ApiError(503, { code: "UNAVAILABLE", error: "the store is not reachable" })
        );
        await answer.promise.catch(() => undefined);
      });
      const focusIs = () => {
        const active = document.activeElement;
        const line = (["issue-decisions", "asks"] as const).find(
          (each) => active !== null && active === retryOf(view, each)
        );
        if (line !== undefined) return `the ${line} Retry`;
        return active === tree ? "the tree" : (active?.tagName ?? "nothing");
      };
      await waitFor(() => expect(failedLine(view, read)).not.toBeNull());
      await waitFor(() => expect(focusIs()).toBe(`the ${read} Retry`));
      view.unmount();
    } finally {
      spy.mockRestore();
    }
  }
});

test("a refused read's run that ends with no new refusal draws no new alert, and one refused again does", async () => {
  const user = userEvent.setup();
  for (const read of ["issue-decisions", "asks"] as const) {
    const spy =
      read === "issue-decisions"
        ? spyOn(api, "getIssueDecisions").mockRejectedValue(new Error("refused"))
        : spyOn(api, "listIssueAsks").mockRejectedValue(new Error("refused"));
    try {
      const view =
        read === "issue-decisions"
          ? renderBody({ children: [statement("s1")], made: null }, {}, { stage: true })
          : renderBody({ asks: null, children: [statement("s1")] }, {}, { stage: true });
      await waitFor(() => expect(retryOf(view, read)).not.toBeNull());
      const retry = retryOf(view, read);
      await act(async () => retry?.focus());
      expect(document.activeElement).toBe(retry);
      const alert = alertOf(view, read);
      expect(alert).not.toBeNull();

      const queryKey = read === "issue-decisions" ? ["decisions", KEY] : ["asks", KEY];
      spy.mockReturnValue(Promise.withResolvers<never>().promise);
      await user.keyboard("{Enter}");
      await waitFor(() => expect(retry?.getAttribute("aria-busy")).toBe("true"));
      await act(async () => view.client.cancelQueries({ queryKey }));
      await waitFor(() => expect(retry?.getAttribute("aria-busy")).toBeNull());
      expect(retryOf(view, read), "the cancelled run drew a new Retry").toBe(retry);
      expect(
        alertOf(view, read),
        "the cancelled run said the read's failure again, though nothing new failed"
      ).toBe(alert);
      expect(document.activeElement, "the cancelled run took the focus off the Retry").toBe(retry);

      await retryRefusedAgain(view, read, (run) => spy.mockReturnValue(run), user);
      const again = alertOf(view, read);
      expect(again, "the read refused again drew no alert").not.toBeNull();
      expect(again, "the read refused again kept the alert it drew before").not.toBe(alert);
      view.unmount();
    } finally {
      spy.mockRestore();
    }
  }
});

test("a decision reads how it stands in the three states the page names", async () => {
  const user = userEvent.setup();
  const view = renderBody(wholeIssue());
  await user.click(view.getByRole("button", FOOT_CONTROL));

  const state = (id: string) => {
    const row = rowOf(view, id);
    const word = row.querySelector("[data-node-margin] [data-node-state]");
    const box = word?.parentElement;
    return {
      colour: (["decision", "quiet"] as const).find((tone) =>
        box?.classList.contains(pageStateText[tone])
      ),
      shape: box?.querySelector("svg")?.getAttribute("aria-label") ?? null,
      token: row.getAttribute("data-node-state"),
      word: words(word),
    };
  };
  expect(state(D("second"))).toEqual({
    colour: "decision",
    shape: GLYPH_NAMES[GLYPH_TOKENS.states.decision.waiting_review],
    token: "waiting_review",
    word: NODE_STATE_WORDS.decision.waiting_review,
  });
  expect(state(D("kept"))).toEqual({
    colour: "decision",
    shape: GLYPH_NAMES[GLYPH_TOKENS.states.decision.kept],
    token: "kept",
    word: `${NODE_STATE_WORDS.decision.kept} alice`,
  });
  expect(
    rowOf(view, D("kept")).querySelector("[data-kept-by][data-author-text]")?.textContent
  ).toBe("alice");
  expect(state(D("replaced"))).toEqual({
    colour: "quiet",
    shape: GLYPH_NAMES[GLYPH_TOKENS.states.decision.replaced],
    token: "replaced",
    word: NODE_STATE_WORDS.decision.replaced,
  });
  expect(state(D("minor"))).toMatchObject({
    colour: "quiet",
    word: NODE_STATE_WORDS.decision.waiting_review,
  });
  expect(words(rowOf(view, D("second")).querySelector("[data-node-unsure]"))).toBe(
    CONTROL_LABELS.unsure
  );
  expect(rowOf(view, D("first")).querySelector("[data-node-unsure]")).toBeNull();
});

test("Keep and Change are drawn on the review list's rows and on no other", async () => {
  const user = userEvent.setup();
  const view = renderBody(wholeIssue());
  await user.click(view.getByRole("button", FOOT_CONTROL));

  const controls = (id: string) =>
    [...rowOf(view, id).querySelectorAll("button[data-row-action]")].map((button) => [
      button.getAttribute("data-row-action"),
      button.textContent,
    ]);
  expect(document.activeElement?.closest("[data-node-row]") ?? null).toBeNull();
  for (const id of [D("second"), D("first")]) {
    expect(controls(id)).toEqual([
      ["keep", CONTROL_LABELS.keep_decision],
      ["change", CONTROL_LABELS.change_decision],
    ]);
  }
  for (const id of [D("kept"), D("minor"), D("replaced"), "q-open", "a-answered", "a-declined"]) {
    expect(controls(id)).toEqual([]);
  }
  await act(async () => rowOf(view, D("minor")).focus());
  expect(controls(D("minor"))).toEqual([]);
  const reachable = [
    ...view.container.querySelectorAll<HTMLElement>(
      "[data-decisions-body] :is(button, a[href], input, textarea, select, [tabindex])"
    ),
  ].filter((element) => element.getAttribute("tabindex") !== "-1");
  expect(
    reachable
      .map((element) =>
        element.hasAttribute("data-node-row")
          ? "the row"
          : element.hasAttribute("data-decisions-heading")
            ? "the foot's control"
            : element.outerHTML
      )
      .sort()
  ).toEqual(["the foot's control", "the row"]);
});

test("a kept decision moves to the reader's own decisions and the focus to the next", async () => {
  const user = userEvent.setup();
  const kept = spyOn(api, "keepDecision").mockResolvedValue({
    ...KEPT,
    block_id: "second",
    kept_at: "2026-11-16T09:00:00Z",
  } as never);
  const view = renderBody(wholeIssue());
  try {
    const keep = rowOf(view, D("second")).querySelector('button[data-row-action="keep"]');
    if (keep === null) throw new Error("the review row draws no Keep");
    await user.click(keep);
    await waitFor(() => expect(kept).toHaveBeenCalled());
    expect(kept.mock.calls[0]?.slice(0, 3)).toEqual([SPEC_DOCUMENT.id, "second", "sha256:second"]);

    await waitFor(() => expect(rowsOfPart(view, "review")).toEqual([D("first")]));
    expect(rowsOfPart(view, "yours")).toEqual([D("second"), D("kept"), "a-answered", "a-declined"]);
    expect(
      words(rowOf(view, D("second")).querySelector("[data-node-margin] [data-node-state]"))
    ).toBe(`${NODE_STATE_WORDS.decision.kept} alice`);
    expect(rowOf(view, D("second")).querySelectorAll("button[data-row-action]").length).toBe(0);
    await waitFor(() => expect(focusedRow(view)).toBe(D("first")));
  } finally {
    kept.mockRestore();
  }
});

test("a decision that leaves the review list by no act of the reader keeps the focus", async () => {
  const changed = renderBody(wholeIssue(), { reveal: D("second") });
  await waitFor(() => expect(focusedRow(changed)).toBe(D("second")));
  await act(async () =>
    changed.client.setQueryData(
      ["comments", KEY],
      [changeOf("second", "2026-11-16T09:00:00Z", "Name the read, please.")]
    )
  );
  await waitFor(() => expect(rowsOfPart(changed, "review")).toEqual([D("first")]));
  expect(rowsOfPart(changed, "yours")[0]).toBe(D("second"));
  expect(rowOf(changed, D("second")).getAttribute("data-node-state")).toBe("change_requested");
  expect(focusedRow(changed)).toBe(D("second"));
  changed.unmount();

  const whole = wholeIssue();
  const keptByBob = decisionsRead(
    whole.made.map((made) =>
      made.block_id === "second"
        ? {
            ...made,
            kept: { ...KEPT, block_id: "second", kept_by: "bob" },
            waiting_review: false,
          }
        : made
    )
  );
  const kept = renderBody(whole);
  await act(async () => rowOf(kept, D("second")).focus());
  await act(async () => kept.client.setQueryData(["decisions", KEY], keptByBob));
  await waitFor(() => expect(rowsOfPart(kept, "review")).toEqual([D("first")]));
  expect(rowsOfPart(kept, "yours")).toContain(D("second"));
  expect(
    words(rowOf(kept, D("second")).querySelector("[data-node-margin] [data-node-state]"))
  ).toBe(`${NODE_STATE_WORDS.decision.kept} bob`);
  expect(focusedRow(kept)).toBe(D("second"));
  kept.unmount();

  const replaced = renderBody(whole);
  await act(async () => rowOf(replaced, D("second")).focus());
  await act(async () =>
    replaced.client.setQueryData(
      ["decisions", KEY],
      decisionsRead(
        whole.made.map((made) =>
          made.block_id === "second" ? { ...made, replaced: true, waiting_review: false } : made
        )
      )
    )
  );
  await waitFor(() => expect(rowsOfPart(replaced, "review")).toEqual([D("first")]));
  await waitFor(() => expect(rowsOfPart(replaced, "agents")).toContain(D("second")));
  expect(rowOf(replaced, D("second")).getAttribute("data-node-state")).toBe("replaced");
  await waitFor(() => expect(focusedRow(replaced)).toBe(D("second")));
  replaced.unmount();

  const user = userEvent.setup();
  const refusal = spyOn(api, "keepDecision").mockRejectedValue(
    new ApiError(409, {
      code: "DECISION_CHANGED",
      error: "The decision changed since you read it.",
    })
  );
  const refused = renderBody(whole);
  try {
    const keep = rowOf(refused, D("second")).querySelector<HTMLElement>(
      'button[data-row-action="keep"]'
    );
    if (keep === null) throw new Error("the review row draws no Keep");
    await user.click(keep);
    await waitFor(() =>
      expect(
        rowOf(refused, D("second")).querySelector('[data-entry-actions] [role="alert"]')
      ).not.toBeNull()
    );
    expect(focusedRow(refused)).toBe(D("second"));
    await act(async () => refused.client.setQueryData(["decisions", KEY], keptByBob));
    await waitFor(() => expect(rowsOfPart(refused, "review")).toEqual([D("first")]));
    await waitFor(() => expect(focusedRow(refused)).toBe(D("second")));
  } finally {
    refusal.mockRestore();
  }
});

test("an entry that moves to another part by no act of the reader keeps the focus", async () => {
  const whole = wholeIssue();
  const answered = renderBody(whole);
  await act(async () => rowOf(answered, "q-open").focus());
  expect(focusedRow(answered)).toBe("q-open");
  answered.again({
    children: whole.children.map((child) =>
      child.id === "q-open"
        ? answeredAsk(
            "q-open",
            { at: "2026-11-16T09:00:00Z", by: { id: "bob", kind: "user" }, text: "At 1280 px." },
            {
              options: [
                { description: "Where the rail fits.", label: "1280 px" },
                { label: "1024 px" },
              ],
              text: "At which width does the header condense?",
            }
          )
        : child
    ),
  });
  await waitFor(() => expect(rowsOfPart(answered, "yours")).toContain("q-open"));
  expect(rowsOfPart(answered, "open_questions")).toEqual([]);
  await waitFor(() => expect(focusedRow(answered)).toBe("q-open"));
  answered.unmount();

  const tied = renderBody(whole);
  await act(async () => tied.getByRole("button", FOOT_CONTROL).click());
  await waitFor(() => expect(rowsOfPart(tied, "agents")).toContain(D("minor")));
  await act(async () => rowOf(tied, D("minor")).focus());
  expect(focusedRow(tied)).toBe(D("minor"));
  await act(async () =>
    tied.client.setQueryData(
      ["decisions", KEY],
      decisionsRead(
        whole.made.map((made) =>
          made.block_id === "minor" ? { ...made, links: [shaped(specRef("s3"))] } : made
        )
      )
    )
  );
  await waitFor(() => expect(rowsOfPart(tied, "review")).toContain(D("minor")));
  await waitFor(() => expect(focusedRow(tied)).toBe(D("minor")));
});

test("the view opened after the app's staleTime asks no read again, its rows' Keep and Change included", async () => {
  const names = [
    "getIssueDecisions",
    "listIssueAsks",
    "listComments",
    "getArtifactBlocks",
  ] as const;
  const reads = names.map((read) =>
    spyOn(api, read).mockReturnValue(Promise.withResolvers<never>().promise)
  );
  try {
    const view = renderBody(wholeIssue(), {}, { answeredAgo: 31_000 });
    expect(rowOf(view, D("first")).querySelectorAll("button[data-row-action]").length).toBe(2);
    await act(() => nextFrame());
    expect(
      Object.fromEntries(names.map((read, index) => [read, reads[index]?.mock.calls.length]))
    ).toEqual({ getArtifactBlocks: 0, getIssueDecisions: 0, listComments: 0, listIssueAsks: 0 });
    view.unmount();
  } finally {
    for (const read of reads) read.mockRestore();
  }
});

test("the view opened after the app's staleTime asks who is reading no second time", async () => {
  const who = spyOn(api, "whoAmI").mockReturnValue(Promise.withResolvers<never>().promise);
  try {
    const view = renderBody(wholeIssue(), {}, { answeredAgo: 31_000 });
    expect(view.container.querySelectorAll("[data-thread-read]").length).toBeGreaterThan(0);
    await act(() => nextFrame());
    expect(who).not.toHaveBeenCalled();
    view.unmount();
  } finally {
    who.mockRestore();
  }
});

test("a closed issue draws the review list with no Keep and no Change", () => {
  const view = renderBody(wholeIssue(), { isClosed: true });
  expect(rowsOfPart(view, "review")).toEqual([D("second"), D("first")]);
  expect(view.container.querySelectorAll("button[data-row-action]").length).toBe(0);
});

test("a focused entry that another person deletes gives the focus to its neighbour", async () => {
  const deleted = async (
    view: Drawn,
    issue: { children: TreeNode[]; made: Decision[] },
    block: string
  ) => {
    await act(async () => {
      view.client.setQueryData(
        ["decisions", KEY],
        decisionsRead(issue.made.filter((made) => made.block_id !== block))
      );
      view.again({ children: issue.children.filter((child) => child.id !== D(block)) });
    });
  };
  const whole = wholeIssue();

  const next = renderBody(whole);
  await act(async () => rowOf(next, D("second")).focus());
  await deleted(next, whole, "second");
  expect(rowsOfPart(next, "review")).toEqual([D("first")]);
  await waitFor(() => expect(focusedRow(next)).toBe(D("first")));
  next.unmount();

  const last = renderBody(whole);
  await act(async () => rowOf(last, D("first")).focus());
  await deleted(last, whole, "first");
  expect(rowsOfPart(last, "review")).toEqual([D("second")]);
  await waitFor(() => expect(focusedRow(last)).toBe(D("second")));
  last.unmount();

  const own = {
    children: [statement("s1"), openAsk("q-open"), decisionNode("first"), decisionNode("kept")],
    made: [
      decision("first", { links: [shaped(specRef("s1"))] }),
      decision("kept", { kept: KEPT, links: [shaped(specRef("s1"))], waiting_review: false }),
    ],
  };
  const only = renderBody(own);
  expect(rowsOfPart(only, "yours")).toEqual([D("kept")]);
  await act(async () => rowOf(only, D("kept")).focus());
  await deleted(only, own, "kept");
  expect(only.container.querySelector('[data-decisions-part="yours"]')).toBeNull();
  await waitFor(() => expect(focusedRow(only)).toBe("q-open"));
  only.unmount();

  const lone = {
    children: [statement("s1"), decisionNode("first")],
    made: [decision("first", { links: [shaped(specRef("s1"))] })],
  };
  const alone = renderBody(lone);
  await act(async () => rowOf(alone, D("first")).focus());
  await deleted(alone, lone, "first");
  expect(alone.container.querySelector("[data-node-row]")).toBeNull();
  await waitFor(() => expect(document.activeElement).toBe(alone.getByRole("tree")));
  await act(async () => {
    alone.client.setQueryData(["decisions", KEY], decisionsRead(lone.made));
    alone.again({ children: lone.children });
  });
  await waitFor(() => expect(rowOf(alone, D("first"))).toBeTruthy());
  expect(rowOf(alone, D("first")).querySelector("[data-node-body]")).toBeNull();
});

test("an answered ask draws the person's answer as stored, and no reading", async () => {
  const view = renderBody(wholeIssue());
  const row = rowOf(view, "a-answered");

  expect(words(row.querySelector("[data-node-words]"))).toBe("Does the built page work for you?");
  expect(
    [...row.querySelectorAll("[data-node-option]")].map((option) => [
      option.getAttribute("data-node-option"),
      option.textContent,
    ])
  ).toEqual([
    ["", "○Works"],
    ["chosen", "●Changes needed"],
  ]);
  const stored = ["Keep the rail.", "It is 56 px wide -  no wider."];
  expect(
    [...row.querySelectorAll("[data-answer-text] p")].map((paragraph) => paragraph.textContent)
  ).toEqual(stored);
  expect(words(row.querySelector("[data-answer-author]"))).toBe("alice");
  const answer = row.querySelector("[data-node-answer]");
  const missing = pageOwnWordsRule.split(" ").filter((name) => !answer?.classList.contains(name));
  expect(missing).toEqual([]);

  await act(async () => row.focus());
  expect(
    [...row.querySelectorAll("[data-answer-text] p")].map((paragraph) => paragraph.textContent)
  ).toEqual(stored);
  expect(chromeOf(row).sort()).toEqual(
    [
      NODE_TYPE_NAMES.ask,
      "·",
      NODE_STATE_WORDS.ask.answered,
      "○",
      "●",
      CONTROL_LABELS.answer,
      IN_CONVERSATION,
      CONTROL_LABELS.keep_open,
    ].sort()
  );

  expect(view.container.querySelector(`[data-node-id="${READING.id}"]`)).toBeNull();
  expect(view.queryByText("The reader wants the rail kept.")).toBeNull();
});

test("a declined ask says who declined it and draws no answer", () => {
  const view = renderBody(wholeIssue());
  const row = rowOf(view, "a-declined");

  expect(row.getAttribute("data-node-state")).toBe("declined");
  expect(words(row.querySelector("[data-node-margin] [data-node-state]"))).toBe(
    NODE_STATE_WORDS.ask.declined
  );
  expect(words(row.querySelector("[data-ask-declined] p"))).toBe(
    `alice ${DECISIONS_WORDS.declined}`
  );
  expect(row.querySelector("[data-declined-by] svg")?.getAttribute("data-glyph")).toBe(
    GLYPH_TOKENS.authors.person
  );
  expect(row.querySelector("[data-declined-note]")?.textContent).toBe(
    "The release owner decides this one."
  );
  expect(row.querySelector("[data-node-answer]")).toBeNull();
  expect(row.querySelector("[data-answer-text]")).toBeNull();
});

test("a declined ask's note is drawn through the renderer, a reference in it read as its target", async () => {
  await warmMarkdownRenderer();
  const cited = "dispatch://CORE-2/spec#b-r1";
  const name = "the queue's drain";
  const getReferences = spyOn(api, "getReferences").mockImplementation(() => new Promise(() => {}));
  const view = renderBody(
    {
      ...wholeIssue(),
      asks: [
        closing("a-declined", {
          at: "2026-11-13T09:00:00Z",
          kind: "declined",
          reason: `Ask about ${cited} **first**.`,
        }),
      ],
    },
    { published: publishedNames(new Map([[cited, name]])) }
  );
  const note = () => rowOf(view, "a-declined").querySelector("[data-declined-note]");
  try {
    await waitFor(() => expect(note()?.textContent).toBe(`Ask about ${name} first.`));
    expect(note()?.querySelector("strong")?.textContent).toBe("first");
  } finally {
    getReferences.mockRestore();
    view.unmount();
  }
});

test("a declined ask's note is drawn from the reading the asks read sends", async () => {
  await warmMarkdownRenderer();
  const view = renderBody({
    ...wholeIssue(),
    asks: [
      closing("a-declined", {
        at: "2026-11-13T09:00:00Z",
        kind: "declined",
        reason: "the **old** words",
        reason_tree: displayTree("the **new** words, for now"),
      }),
    ],
  });
  const note = () => rowOf(view, "a-declined").querySelector("[data-declined-note]");
  try {
    await waitFor(() => expect(note()?.textContent).toBe("the new words, for now"));
    expect(note()?.querySelector("strong")?.textContent).toBe("new");
  } finally {
    view.unmount();
  }
});

test("a decision reaches each statement it shaped, and every entry links to its node", async () => {
  const user = userEvent.setup();
  const view = renderBody(wholeIssue());
  await user.click(view.getByRole("button", FOOT_CONTROL));

  expect(view.container.querySelectorAll(`[data-node-id="${D("second")}"]`).length).toBe(1);
  const informs = rowOf(view, D("second")).querySelector("[data-decision-informs]");
  expect(words(informs?.querySelector("[data-page-chrome]"))).toBe(DECISIONS_WORDS.informs);
  expect(
    [...(informs?.querySelectorAll("a") ?? [])].map((link) => [
      link.textContent,
      link.getAttribute("href"),
    ])
  ).toEqual([
    ["The page draws s1.", `/issues/${KEY}/conversation#b-s1`],
    ["The page draws s2.", `/issues/${KEY}/conversation#b-s2`],
    ["The page draws s3.", `/issues/${KEY}/conversation#b-s3`],
  ]);
  expect(rowOf(view, D("minor")).querySelector("[data-decision-informs]")).toBeNull();

  const link = (id: string) => {
    const found = rowOf(view, id).querySelector("a[data-entry-link]");
    return [words(found), found?.getAttribute("href") ?? null];
  };
  expect(link("q-open")).toEqual([IN_CONVERSATION, `/issues/${KEY}/asks/q-open`]);
  expect(link("a-answered")).toEqual([IN_CONVERSATION, `/issues/${KEY}/asks/a-answered`]);
  expect(link(D("first"))).toEqual([IN_CONVERSATION, `/issues/${KEY}/conversation#b-first`]);
  expect(link(D("minor"))).toEqual([IN_CONVERSATION, `/issues/${KEY}/conversation#b-minor`]);
  expect(
    [...view.container.querySelectorAll("[data-node-row]")].filter(
      (row) => row.querySelectorAll("a[data-entry-link]").length !== 1
    )
  ).toEqual([]);
  view.unmount();

  const wordless = renderBody({
    children: [
      statement("s1"),
      openAsk("q2", true, { children: [decisionNode("wordless")], text: "" }),
    ],
    made: [decision("wordless", { links: [shaped(specRef("s1"))] })],
  });
  const parent = rowOf(wordless, D("wordless")).querySelector("[data-node-parent-line]");
  expect(parent?.getAttribute("data-parent-id")).toBe("q2");
  expect(words(parent)).toBe(NODE_TYPE_NAMES.ask);
});

test("an entry's parent line reads a reference in its parent's words by its target's name", async () => {
  await warmMarkdownRenderer();
  const address = "dispatch://CORE-2/spec#b-r1";
  const getReferences = spyOn(api, "getReferences").mockImplementation(() => new Promise(() => {}));
  const view = renderBody(
    {
      children: [
        statement("s1"),
        openAsk("q2", true, {
          children: [decisionNode("under")],
          text: `Serve ${address} first. Then the rest.`,
        }),
      ],
      made: [decision("under", { links: [shaped(specRef("s1"))] })],
    },
    { published: publishedNames(new Map([[address, "The rows hold"]])) }
  );
  const line = () =>
    rowOf(view, D("under")).querySelector("[data-node-parent-line]")?.lastElementChild?.textContent;
  try {
    await waitFor(() => expect(line()).toBe("Serve The rows hold first."));
  } finally {
    getReferences.mockRestore();
    view.unmount();
  }
});

test("a focused row says Author unknown for a decision with no author, and gives an agent's whole title", async () => {
  const planner: Actor = {
    id: "session-planner",
    kind: "session",
    origin: { session_title: "Legion planner · CORE-1" },
  };
  const view = renderBody({
    children: [
      statement("s1"),
      openAsk("q-planner", true, { author: planner }),
      decisionNode("first"),
    ],
    made: [decision("first", { links: [shaped(specRef("s1"))] })],
  });

  const decided = rowOf(view, D("first"));
  await act(async () => decided.focus());
  expect(words(decided.querySelector("[data-node-body] [data-node-author]"))).toBe(
    CONTROL_LABELS.unknown_author
  );
  expect(decided.querySelector("[data-node-margin] [data-node-author]")).toBeNull();

  const asked = rowOf(view, "q-planner");
  await act(async () => asked.focus());
  expect(words(asked.querySelector("[data-node-margin] [data-node-author]"))).toBe("planner");
  expect(words(asked.querySelector("[data-node-body] [data-node-author-title]"))).toBe(
    "Legion planner · CORE-1"
  );
  expect(asked.querySelector("[data-node-margin] [data-node-author-title]")).toBeNull();
});

test("each statement on the informs line is named within 32 characters", () => {
  const view = renderBody({
    children: [
      statement("s1", { text: "Requirement 1 of the redesign stands on a row of its own." }),
      statement("s2"),
      decisionNode("first"),
    ],
    made: [decision("first", { links: [shaped(specRef("s1")), shaped(specRef("s2"))] })],
  });

  const informs = rowOf(view, D("first")).querySelector("[data-decision-informs]");
  const names = [...(informs?.querySelectorAll("a") ?? [])].map((link) => link.textContent ?? "");
  expect(names.length).toBe(2);
  const name = names[0] ?? "";
  expect(name.length).toBeLessThanOrEqual(32);
  expect(name.endsWith("…")).toBe(true);
  expect(name.startsWith("Requirement 1 of the redesign")).toBe(true);
  expect(name).not.toContain("dispatch://");
  expect(name).not.toContain("#b-");
  expect(names[1]).toBe("The page draws s2.");
  expect(
    [...(informs?.querySelectorAll("[data-decision-statement]") ?? [])].map((shape) =>
      shape.getAttribute("data-decision-statement")
    )
  ).toEqual([statement("s1").id, statement("s2").id]);
  view.unmount();

  const short = renderBody({
    children: [
      statement("s1", { text: "Rows stand alone.\n\nEach row draws one node of the tree." }),
      decisionNode("first"),
    ],
    made: [decision("first", { links: [shaped(specRef("s1"))] })],
  });
  expect(words(rowOf(short, D("first")).querySelector("[data-decision-statement] a"))).toBe(
    "Rows stand alone."
  );
});

test("a decision's row waits on the page's read for a reference the page asks for", async () => {
  const address = "dispatch://CORE-2/spec#b-r1";
  const written = `See ${address} first.`;
  const name = "the queue's drain";
  const getReferences = spyOn(api, "getReferences").mockImplementation(() => new Promise(() => {}));
  const view = renderBody(
    {
      children: [statement("s1"), decisionNode("first", { text: written })],
      made: [decision("first", { links: [shaped(specRef("s1"))] })],
    },
    { published: publishedNames(new Map(), { asked: [address] }) }
  );
  const rowWords = () =>
    rowOf(view, D("first")).querySelector("[data-node-words]")?.textContent ?? "";
  try {
    await waitFor(() => expect(rowWords()).toContain(written));
    expect(getReferences, "a row read the reference the page asks for").not.toHaveBeenCalled();
    view.again({ published: publishedNames(new Map([[address, name]])) });
    await waitFor(() => expect(rowWords()).toContain(`See ${name} first.`));
    expect(getReferences, "a row read the reference the page named").not.toHaveBeenCalled();
  } finally {
    getReferences.mockRestore();
    view.unmount();
  }
});

test("the outline's keys move through the parts and work a row's controls", async () => {
  const user = userEvent.setup();
  const kept = spyOn(api, "keepDecision").mockReturnValue(Promise.withResolvers<never>().promise);
  const view = renderBody(wholeIssue());
  try {
    const stops = () => [...view.container.querySelectorAll('[tabindex="0"]')];
    expect(stops().map((stop) => stop.getAttribute("data-node-id"))).toEqual(["q-open"]);

    await act(async () => rowOf(view, "q-open").focus());
    await user.keyboard("j");
    expect(focusedRow(view)).toBe(D("second"));
    await user.keyboard("j");
    expect(focusedRow(view)).toBe(D("first"));
    await user.keyboard("j");
    expect(focusedRow(view)).toBe(D("kept"));
    await user.keyboard("k");
    expect(focusedRow(view)).toBe(D("first"));
    expect(stops().map((stop) => stop.getAttribute("data-node-id"))).toEqual([D("first")]);

    await user.keyboard("{Shift>}K{/Shift}");
    await waitFor(() => expect(kept).toHaveBeenCalled());
    expect(kept.mock.calls[0]?.[1]).toBe("first");

    await user.keyboard("z");
    expect(rowsOfPart(view, "agents")).toEqual([D("minor"), D("replaced")]);
    await user.keyboard("{End}");
    expect(focusedRow(view)).toBe(D("replaced"));
    await user.keyboard("{Home}");
    expect(focusedRow(view)).toBe("q-open");
    await user.keyboard("z");
    expect(rowsOfPart(view, "agents")).toEqual([]);

    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(view.getByTestId("where").textContent).toBe(`/issues/${KEY}/asks/q-open`)
    );

    await user.keyboard("z");
    await act(async () => rowOf(view, D("minor")).focus());
    await user.keyboard("z");
    expect(rowsOfPart(view, "agents")).toEqual([]);
    expect(document.activeElement).toBe(footControlOf(view));

    await act(async () => rowOf(view, D("kept")).focus());
    await user.keyboard("o");
    await act(async () => rowOf(view, "q-open").focus());
    expect(rowOf(view, D("kept")).querySelector("[data-node-body][data-pinned]")).not.toBeNull();
    await user.click(view.getByRole("button", { name: CONTROL_LABELS.let_close }));
    expect(document.activeElement).toBe(rowOf(view, "q-open"));
    expect(rowOf(view, "q-open").querySelector("[data-node-body]")).not.toBeNull();
    expect(rowOf(view, D("kept")).querySelector("[data-node-body]")).toBeNull();
    view.unmount();

    const waitingFirst = renderBody({
      children: [statement("s1"), openAsk("q-other", false), openAsk("q-mine", true)],
    });
    expect(rowsOfPart(waitingFirst, "open_questions")).toEqual(["q-mine", "q-other"]);
    await act(async () => rowOf(waitingFirst, "q-mine").focus());
    await user.keyboard("q");
    expect(focusedRow(waitingFirst)).toBe("q-other");
    expect(waitingFirst.container.querySelector("[data-row-report]")).toBeNull();
    await user.keyboard("q");
    expect(focusedRow(waitingFirst)).toBe("q-other");
    expect(words(rowOf(waitingFirst, "q-other").querySelector("[data-row-report]"))).toBe(
      KEY_REPORTS.no_next_question
    );
  } finally {
    kept.mockRestore();
  }
});

test("the page's ask and the address put the focus on an entry, unfolding the foot for it", async () => {
  const view = renderBody(wholeIssue());
  expect(focusedRow(view)).toBeUndefined();

  view.again({ request: { focusBranch: false, id: D("first"), seq: 1 } });
  await waitFor(() => expect(focusedRow(view)).toBe(D("first")));
  await act(async () => rowOf(view, "q-open").focus());
  view.again({ request: { focusBranch: false, id: D("first"), seq: 1 } });
  expect(focusedRow(view)).toBe("q-open");

  expect(rowsOfPart(view, "agents")).toEqual([]);
  view.again({ reveal: D("replaced") });
  await waitFor(() => expect(focusedRow(view)).toBe(D("replaced")));
  expect(rowsOfPart(view, "agents")).toEqual([D("minor"), D("replaced")]);
});

test("a reader who moves to another field before the address's reads answer keeps the focus and the words typed there", async () => {
  const user = userEvent.setup();
  const asksOut = Promise.withResolvers<never[]>();
  const asksRead = spyOn(api, "listIssueAsks").mockReturnValue(asksOut.promise);
  const elsewhere = document.createElement("input");
  elsewhere.setAttribute("aria-label", "Elsewhere");
  document.body.append(elsewhere);
  const addressActs = { current: abortOnReaderAct() };
  const view = renderBody({ ...wholeIssue(), asks: null }, { addressActs, reveal: READING.id });
  try {
    expect(view.container.querySelector(`[data-node-id="${READING.id}"]`)).toBeNull();
    expect(focusedRow(view)).toBeUndefined();
    await user.click(elsewhere);
    await user.keyboard("ab");
    await act(async () => {
      asksOut.resolve([]);
      await view.client.getQueryCache().find({ queryKey: ["asks", KEY] })?.promise;
    });
    await waitInAct(20);
    expect(view.client.getQueryData<readonly unknown[]>(["asks", KEY])).toEqual([]);
    expect(document.activeElement, "the address's row took the focus from the other field").toBe(
      elsewhere
    );
    expect(elsewhere.value).toBe("ab");
  } finally {
    addressActs.current.abort();
    view.unmount();
    elsewhere.remove();
    asksRead.mockRestore();
  }
});

test("an address that names a comment draws its row first and focuses it", async () => {
  const said = node({
    at: "2026-11-12T09:00:00Z",
    author: READER_ACTOR,
    id: "c-said",
    reference: `dispatch://${KEY}/comment/c-said`,
    text: "The rail stays where it is.",
    type: "comment",
  });
  const children = [statement("s1"), said];
  const view = renderBody(
    { children },
    {
      reveal: said.id,
      view: presetView(issueTree(children), "decisions", "", new Set([said.id])).root,
    }
  );

  const first = view
    .getByRole("tree", { name: CONTROL_LABELS.tree })
    .querySelector<HTMLElement>("[data-node-row]");
  expect(first?.getAttribute("data-node-id")).toBe(said.id);
  expect(first?.closest("[data-decisions-part]") ?? null).toBeNull();
  expect(first?.getAttribute("aria-level")).toBe("1");
  await waitFor(() => expect(focusedRow(view)).toBe(said.id));

  const row = rowOf(view, said.id);
  expect(row.getAttribute("data-node-context")).toBe("");
  expect(row.querySelector("[data-node-tag]")).toBeNull();
  const author = row.querySelector("[data-node-margin] [data-node-author] [data-author-text]");
  expect(words(author)).toBe("alice");
  expect(pageInkText.split(" ").filter((name) => author?.classList.contains(name))).toEqual([]);
  expect(words(row.querySelector("[data-node-words]"))).toBe("The rail stays where it is.");
  expect(row.hasAttribute("data-node-state")).toBe(false);
  expect(row.querySelector("[data-node-margin] [data-node-state]")).toBeNull();
  const link = row.querySelector("a[data-entry-link]");
  expect(words(link)).toBe(IN_CONVERSATION);
  expect(link?.getAttribute("href")).toBe(`/issues/${KEY}/comments/${said.id}`);
  expect(row.querySelectorAll("button[data-row-action]").length).toBe(0);
  expect(view.container.querySelectorAll("[data-decisions-heading]").length).toBe(0);
  expect(view.getByText(EMPTY_LINE)).toBeTruthy();
});

const UNTITLED: Actor = { id: "0f8e2c4a-1111-4222-8333-444455556666", kind: "session" };

const DELETED_AT = "2026-11-12T10:00:00Z";
const EDITED_AT = "2026-11-12T11:00:00Z";

const DELETED_OPENING = `${CONTROL_LABELS.post_deleted_by} ${CONTROL_LABELS.unnamed_author} · `;

function deletedComment(id: string, children: readonly TreeNode[] = []): TreeNode {
  return node({
    at: "2026-11-12T09:00:00Z",
    author: UNTITLED,
    children,
    deletedAt: DELETED_AT,
    deletedBy: UNTITLED,
    id,
    reference: `dispatch://${KEY}/comment/${id}`,
    text: `${CONTROL_LABELS.post_deleted_by} ${actorLabelText(UNTITLED)} · ${DELETED_AT}`,
    type: "comment",
  });
}

test("a deleted comment an address named draws its deleted line, never the model's line", () => {
  const gone = deletedComment("c-gone");
  const children = [statement("s1"), gone];
  const view = renderBody(
    { children },
    {
      reveal: gone.id,
      view: presetView(issueTree(children), "decisions", "", new Set([gone.id])).root,
    }
  );
  const row = rowOf(view, gone.id);
  const deletedLine = row.querySelector("[data-node-words] [data-post-deleted]");
  expect(deletedLine?.textContent?.slice(0, DELETED_OPENING.length)).toBe(DELETED_OPENING);
  expect(deletedLine?.hasAttribute(PAGE_CHROME_ATTRIBUTE)).toBe(true);
  expect(row.textContent).not.toContain(actorLabelText(UNTITLED));
  expect(row.textContent).not.toContain(DELETED_AT);
});

test("an edited message an address named draws its words and says · edited after them", () => {
  const edited = node({
    at: "2026-11-12T09:00:00Z",
    author: READER_ACTOR,
    editedAt: EDITED_AT,
    id: "m-edited",
    reference: `dispatch://${KEY}/message/m-edited`,
    text: "The rail stays where it is, at 56 px.",
    type: "message",
  });
  const children = [statement("s1"), edited];
  const view = renderBody(
    { children },
    {
      reveal: edited.id,
      view: presetView(issueTree(children), "decisions", "", new Set([edited.id])).root,
    }
  );
  const row = rowOf(view, edited.id);
  expect(words(row.querySelector("[data-node-words]"))).toBe(edited.text);
  const mark = row.querySelector("[data-node-edited]");
  expect([mark?.textContent, mark?.hasAttribute(PAGE_CHROME_ATTRIBUTE)]).toEqual([
    ` · ${CONTROL_LABELS.post_edited}`,
    true,
  ]);
  expect(mark?.closest("[data-node-words]")).toBeNull();
});

test("an entry whose parent is a deleted comment draws the parent line as the deleted line", () => {
  const view = renderBody({
    children: [statement("s1"), deletedComment("c-gone", [decisionNode("under")])],
    made: [decision("under", { links: [shaped(specRef("s1"))] })],
  });
  const line = rowOf(view, D("under")).querySelector("[data-node-parent-line]");
  expect(line?.getAttribute("data-parent-id")).toBe("c-gone");
  const deletedLine = line?.querySelector("a [data-post-deleted]");
  expect(deletedLine?.textContent?.slice(0, DELETED_OPENING.length)).toBe(DELETED_OPENING);
  expect(line?.textContent).not.toContain(actorLabelText(UNTITLED));
  expect(line?.textContent).not.toContain(DELETED_AT);
  expect(
    [...(line?.querySelectorAll<HTMLAnchorElement>("a") ?? [])].map((link) => [
      link.getAttribute("href"),
      link.tabIndex,
    ])
  ).toEqual([[`/issues/${KEY}/comments/c-gone`, -1]]);
});

test("an entry whose parent is an edited comment draws · edited after the parent's line", () => {
  const edited = node({
    children: [decisionNode("under")],
    editedAt: EDITED_AT,
    id: "c-edited",
    reference: `dispatch://${KEY}/comment/c-edited`,
    text: "Where does the rail sit?",
    type: "comment",
  });
  const wordless = node({
    children: [decisionNode("bare")],
    editedAt: EDITED_AT,
    id: "c-wordless",
    reference: `dispatch://${KEY}/comment/c-wordless`,
    text: "",
    type: "comment",
  });
  const view = renderBody({
    children: [statement("s1"), edited, wordless],
    made: [
      decision("under", { links: [shaped(specRef("s1"))] }),
      decision("bare", { links: [shaped(specRef("s1"))] }),
    ],
  });
  const line = rowOf(view, D("under")).querySelector("[data-node-parent-line]");
  const link = line?.querySelector("a");
  expect(link?.textContent).toBe(`${edited.text} · ${CONTROL_LABELS.post_edited}`);
  expect(link?.querySelector(`[${PAGE_CHROME_ATTRIBUTE}]`)?.textContent).toBe(
    ` · ${CONTROL_LABELS.post_edited}`
  );
  expect(link?.getAttribute("href")).toBe(`/issues/${KEY}/comments/c-edited`);
  expect(words(rowOf(view, D("bare")).querySelector("[data-node-parent-line]"))).toBe(
    `${NODE_TYPE_NAMES.comment} · ${CONTROL_LABELS.post_edited}`
  );
});

test("a body drawn again does not act on a request the page already took", async () => {
  const request: OutlineRequest = { focusBranch: false, id: D("first"), seq: 1 };
  const view = renderBody(wholeIssue(), { request }, { requests: true });
  await waitFor(() => expect(focusedRow(view)).toBe(D("first")));

  const elsewhere = view.getByRole("button", { name: "Elsewhere" });
  await act(async () => elsewhere.focus());
  view.again({ drawn: false, request });
  expect(view.container.querySelector("[data-decisions-body]")).toBeNull();

  view.again({ request });
  expect(rowOf(view, D("first"))).toBeTruthy();
  await act(async () => {});
  expect(document.activeElement).toBe(elsewhere);
});

test("a list that holds only the foot gives the focus to the foot's control", async () => {
  const user = userEvent.setup();
  expect(document.activeElement).toBe(document.body);
  const view = renderBody(FOOT_ONLY);
  await waitFor(() => expect(document.activeElement).toBe(footControlOf(view)));

  (document.activeElement as HTMLElement).blur();
  expect(footControlOf(view)).not.toHaveFocus();
  await act(async () => view.getByRole("tree", { name: CONTROL_LABELS.tree }).focus());
  expect(document.activeElement).toBe(footControlOf(view));
  view.unmount();

  const early = renderBody(FOOT_ONLY);
  await waitFor(() => expect(document.activeElement).toBe(footControlOf(early)));
  early.again({ children: [openAsk("q-open"), decisionNode("minor")] });
  await waitFor(() => expect(focusedRow(early)).toBe("q-open"));
  early.unmount();

  const tieable = { children: [statement("s1"), decisionNode("minor")], made: [decision("minor")] };
  const tied = decisionsRead([decision("minor", { links: [shaped(specRef("s1"))] })]);
  for (const placed of ["the reader", "the body"] as const) {
    const left = renderBody(tieable);
    await waitFor(() => expect(document.activeElement).toBe(footControlOf(left)));
    if (placed === "the reader") {
      await act(async () => (document.activeElement as HTMLElement).blur());
      await user.tab();
      expect(document.activeElement).toBe(footControlOf(left));
    }
    await act(async () => left.client.setQueryData(["decisions", KEY], tied));
    await waitFor(() => expect(rowsOfPart(left, "review")).toEqual([D("minor")]));
    expect(footControlOf(left)).toBeNull();
    await waitFor(() =>
      expect({ placed, row: focusedRow(left) }).toEqual({ placed, row: D("minor") })
    );
    left.unmount();
  }

  const pressed = renderBody(FOOT_ONLY);
  await waitFor(() => expect(document.activeElement).toBe(footControlOf(pressed)));
  await user.click(footControlOf(pressed) as HTMLElement);
  expect(rowsOfPart(pressed, "agents")).toEqual([D("minor")]);
  expect(document.activeElement).toBe(footControlOf(pressed));
});

test("a list that holds only the foot, opened by a link inside the app, gives its control the focus once the reads answer", async () => {
  const answer = Promise.withResolvers<IssueDecisions>();
  const getIssueDecisions = spyOn(api, "getIssueDecisions").mockReturnValue(answer.promise);
  try {
    const view = renderBody({ ...FOOT_ONLY, made: null }, {}, { main: true, stage: true });
    await act(() => Promise.resolve());
    expect(footControlOf(view)).not.toBeNull();
    expect(document.activeElement).toBe(view.getByRole("main"));
    await act(async () => answer.resolve(decisionsRead(FOOT_ONLY.made)));
    await waitFor(() =>
      expect(
        document.activeElement,
        "the reads answered after the page mounted, and the focus stayed on the app's main element"
      ).toBe(footControlOf(view))
    );
    view.unmount();
  } finally {
    getIssueDecisions.mockRestore();
  }
});

test("a list that holds only the foot, opened by a link inside the app with its reads cached, takes back the focus the app puts on its main element", async () => {
  (document.activeElement as HTMLElement | null)?.blur();
  const view = renderBody(FOOT_ONLY, {}, { main: true, stage: true });
  expect(
    document.activeElement,
    "the app's main element did not take the focus after the body placed it"
  ).toBe(view.getByRole("main"));
  await act(() => nextFrame());
  expect(
    document.activeElement,
    "the reads were cached, and the focus stayed on the app's main element"
  ).toBe(footControlOf(view));
  view.unmount();
});

test.each(["reader act", "unrelated focus loss"] as const)(
  "a cached foot retake yields after a %s before its frame",
  async (after) => {
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    const frames = framesByHand();
    const elsewhere = document.createElement("button");
    elsewhere.textContent = "Elsewhere";
    let view: Drawn | undefined;
    try {
      view = renderBody(FOOT_ONLY, {}, { main: true, stage: true });
      const main = view.getByRole("main");
      expect(main, "the cached foot fixture did not reach the app's main focus").toHaveFocus();
      if (after === "reader act") {
        await userEvent.keyboard("{Shift}");
      } else {
        document.body.append(elsewhere);
        act(() => elsewhere.focus());
        expect(elsewhere).toHaveFocus();
        act(() => elsewhere.remove());
        expect(document.body).toHaveFocus();
      }
      for (let frame = 0; frame < 3; frame += 1) await frames.run();
      expect(document.activeElement, "the cached foot retake ignored the expired following").toBe(
        after === "reader act" ? main : document.body
      );
    } finally {
      view?.unmount();
      elsewhere.remove();
      frames.restore();
    }
  }
);

test("a decision the reader sent a Change on says so, leaves the review list and draws the change", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const whole = wholeIssue();
  const sent = changeOf("second", "2026-11-16T09:00:00Z", "Name the read, please.");
  const create = answerIssueComments().mockResolvedValue(sent as never);
  const list = spyOn(api, "listComments").mockResolvedValue([sent] as never);
  const markdown = decisionsText(whole.made);
  const text = spyOn(api, "getArtifactText").mockImplementation(
    async (): Promise<ArtifactText> => ({
      markdown,
      markdown_tree: displayTree(markdown),
      token: "token",
      version: 1,
      unsettled: false,
    })
  );
  const view = renderBody(whole);
  try {
    expect(rowsOfPart(view, "review")).toEqual([D("second"), D("first")]);
    const change = rowOf(view, D("second")).querySelector('button[data-row-action="change"]');
    if (change === null) throw new Error("the review row draws no Change");
    await user.click(change);
    await user.type(view.getByLabelText(CONTROL_LABELS.your_change), "Name the read, please.");
    await user.click(view.getByRole("button", { name: CONTROL_LABELS.send_change }));
    await waitFor(() => expect(create).toHaveBeenCalled());
    expect(create.mock.calls[0]?.slice(0, 2)).toEqual([
      KEY,
      {
        anchor: { artifact: SPEC_DOCUMENT.id, occurrence: 0, quote: "The decision second." },
        body: "Name the read, please.",
      },
    ]);

    await waitFor(() => expect(rowsOfPart(view, "review")).toEqual([D("first")]));
    await waitFor(() => expect(focusedRow(view)).toBe(D("first")));
    expect(list).toHaveBeenCalled();
    expect(rowsOfPart(view, "yours")[0]).toBe(D("second"));
    const row = rowOf(view, D("second"));
    expect(row.getAttribute("data-node-state")).toBe("change_requested");
    expect(words(row.querySelector("[data-node-margin] [data-node-state]"))).toBe(
      NODE_STATE_WORDS.decision.change_requested
    );
    expect(row.querySelectorAll("button[data-row-action]").length).toBe(0);
    expect(row.querySelector("[data-change-words]")?.textContent).toBe("Name the read, please.");
    const link = row.querySelector("a[data-change-link]");
    expect(words(link)).toBe(DECISIONS_WORDS.change);
    expect(link?.getAttribute("href")).toBe(`/issues/${KEY}/comments/change-second`);
    expect(words(row.querySelector("[data-change-by]"))).toBe("alice");
    expect(
      words(view.container.querySelector('[data-decisions-part="review"] [data-decisions-count]'))
    ).toBe("1");
  } finally {
    create.mockRestore();
    list.mockRestore();
    text.mockRestore();
  }
});

test("a Change's body is drawn through the renderer, its marks gone", async () => {
  await warmMarkdownRenderer();
  const body = "Name **the read**, and keep `x` as written.";
  const view = renderBody(wholeIssue());
  try {
    await act(async () =>
      view.client.setQueryData(
        ["comments", KEY],
        [changeOf("second", "2026-11-16T09:00:00Z", body)]
      )
    );
    await waitFor(() =>
      expect(rowOf(view, D("second")).querySelector("[data-change-words]")?.textContent).toBe(
        "Name the read, and keep x as written."
      )
    );
    expect(rowOf(view, D("second")).querySelector("[data-change-words] strong")?.textContent).toBe(
      "the read"
    );
  } finally {
    view.unmount();
  }
});

test("a Change its author edited draws its words, then · edited, and one nobody edited no mark", async () => {
  const edited: Comment = {
    ...changeOf("second", "2026-11-16T09:00:00Z", "Name the read, please."),
    edited_at: "2026-11-16T09:30:00Z",
  };
  const unedited = changeOf("first", "2026-11-16T10:00:00Z", "Keep it shorter.");
  const view = renderBody({ ...wholeIssue(), comments: [edited, unedited] });
  const changeWords = (block: string) => rowOf(view, D(block)).querySelector("[data-change-words]");
  await waitFor(() =>
    expect(changeWords("second")?.textContent).toBe("Name the read, please. · edited")
  );
  const mark = changeWords("second")?.lastElementChild;
  expect(mark?.textContent).toBe(" · edited");
  expect(mark?.hasAttribute(PAGE_CHROME_ATTRIBUTE)).toBe(true);
  expect(changeWords("first")?.textContent).toBe("Keep it shorter.");
  expect(changeWords("first")?.querySelector(`[${PAGE_CHROME_ATTRIBUTE}]`)).toBeNull();
});

test("another person's answer stands under Your decisions with their name", () => {
  const view = renderBody({
    children: [
      answeredAsk("a-mine", { at: "2026-11-14T09:00:00Z", text: "Mine." }),
      answeredAsk("a-bobs", {
        at: "2026-11-13T09:00:00Z",
        by: { id: "bob", kind: "user" },
        text: "Bob's.",
      }),
    ],
  });
  expect(rowsOfPart(view, "yours")).toEqual(["a-mine", "a-bobs"]);
  expect(words(rowOf(view, "a-bobs").querySelector("[data-answer-author]"))).toBe("bob");
  expect(view.container.querySelector('[data-decisions-part="others"]')).toBeNull();
});

test("a key with nowhere to go reports at the row it was pressed on", async () => {
  const user = userEvent.setup();
  const getIssueDecisions = spyOn(api, "getIssueDecisions").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  try {
    const cold = renderBody({ ...wholeIssue(), made: null });
    await act(async () => rowOf(cold, "q-open").focus());
    await user.keyboard("w");
    expect(focusedRow(cold)).toBe("q-open");
    expect(cold.container.querySelector("[data-row-report]")).toBeNull();
    cold.unmount();
  } finally {
    getIssueDecisions.mockRestore();
  }

  const view = renderBody(wholeIssue(), {}, { requests: true });
  await act(async () => rowOf(view, "q-open").focus());
  await user.keyboard("w");
  expect(words(rowOf(view, "q-open").querySelector("[data-row-report]"))).toBe(
    KEY_REPORTS.no_decision
  );
  expect(view.container.querySelectorAll("[data-row-report]").length).toBe(1);
  await user.keyboard("j");
  expect(view.container.querySelector("[data-row-report]")).toBeNull();

  await act(async () => rowOf(view, "q-open").focus());
  await user.keyboard("w");
  expect(view.container.querySelectorAll("[data-row-report]").length).toBe(1);
  const elsewhere = view.getByRole("button", { name: "Elsewhere" });
  await act(async () => elsewhere.focus());
  expect(view.container.querySelector("[data-row-report]")).toBeNull();

  await act(async () => rowOf(view, "q-open").focus());
  await user.keyboard("w");
  expect(view.container.querySelectorAll("[data-row-report]").length).toBe(1);
  await user.pointer({ keys: "[MouseLeft>]", target: elsewhere });
  expect(document.activeElement).toBe(elsewhere);
  expect(view.container.querySelectorAll("[data-row-report]").length).toBe(1);
  await user.pointer({ keys: "[/MouseLeft]", target: elsewhere });
  await waitFor(() => expect(view.container.querySelector("[data-row-report]")).toBeNull());
  view.unmount();

  const whole = wholeIssue();
  const noQuestion = renderBody({
    ...whole,
    children: whole.children.filter((child) => child.id !== "q-open"),
  });
  const control = footControlOf(noQuestion);
  await act(async () => control?.focus());
  await user.keyboard("q");
  expect(document.activeElement).toBe(control);
  expect(words(rowOf(noQuestion, D("second")).querySelector("[data-row-report]"))).toBe(
    KEY_REPORTS.no_next_question
  );
  expect(noQuestion.container.querySelectorAll("[data-row-report]").length).toBe(1);
});

test("Left on a row of the parts says the list has no level above it", async () => {
  const user = userEvent.setup();
  const view = renderBody(wholeIssue());
  await act(async () => rowOf(view, D("first")).focus());
  await user.keyboard("{ArrowLeft}");
  expect(focusedRow(view)).toBe(D("first"));
  expect(words(rowOf(view, D("first")).querySelector("[data-row-report]"))).toBe(
    ANSWER_LINES.no_level_above
  );
  expect(view.container.querySelectorAll("[data-row-report]").length).toBe(1);
});

test("Left on a row of the foot goes up to the foot's control", async () => {
  const view = renderBody(wholeIssue());
  const left = (on: HTMLElement) =>
    act(async () => {
      on.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "ArrowLeft" })
      );
    });
  const control = footControlOf(view) as HTMLElement;
  await act(async () => control.click());
  expect(rowsOfPart(view, "agents")).toEqual([D("minor"), D("replaced")]);
  const foot = rowOf(view, D("replaced"));
  expect(foot).toHaveAttribute("aria-level", "2");
  await act(async () => foot.focus());
  await left(foot);
  expect(control).toHaveFocus();
  expect(view.container.querySelector("[data-row-report]")).toBeNull();

  const first = rowOf(view, D("first"));
  await act(async () => first.focus());
  await left(first);
  expect(first).toHaveFocus();
  expect(words(first.querySelector("[data-row-report]"))).toBe(ANSWER_LINES.no_level_above);
});

test("a focused row's wide code block keeps a tab stop, and another row's does not", async () => {
  await warmMarkdownRenderer();
  const text = `Run it as one line.\n\n\`\`\`\n${"x".repeat(400)}\n\`\`\``;
  const tree = displayTree(text);
  const sheet = wordsScrollSheet();
  document.head.append(sheet);
  const restore = overflowing("[data-node-words] pre");
  try {
    const view = renderBody({
      children: [
        statement("s1"),
        decisionNode("first", { text, tree }),
        decisionNode("second", { text, tree }),
      ],
      made: [
        decision("first", { links: [shaped(specRef("s1"))] }),
        decision("second", { links: [shaped(specRef("s1"))] }),
      ],
    });
    const code = (id: string) => {
      const block = rowOf(view, id).querySelector("[data-node-words] pre");
      if (block === null) throw new Error(`the row of ${id} draws no code block in its words`);
      return { label: block.getAttribute("aria-label"), tabIndex: block.getAttribute("tabindex") };
    };
    await act(async () => rowOf(view, D("first")).focus());
    await waitFor(() =>
      expect(code(D("first")), "the focused row's wide code block keeps no tab stop").toEqual({
        label: SCROLLER_LABELS.code,
        tabIndex: "0",
      })
    );
    expect(code(D("second"))).toEqual({ label: null, tabIndex: "-1" });
    view.unmount();
  } finally {
    restore();
    sheet.remove();
  }
});

test("a focused row's answer keeps its wide code block as a tab stop, and another row's does not", async () => {
  await warmMarkdownRenderer();
  const text = `Run it as one line.\n\n\`\`\`\n${"x".repeat(400)}\n\`\`\``;
  const sheet = document.createElement("style");
  sheet.textContent = "[data-answer-text] pre { overflow-x: auto; }";
  document.head.append(sheet);
  const restore = overflowing("[data-answer-text] pre");
  try {
    const view = renderBody({
      children: [
        statement("s1"),
        answeredAsk("a-first", { at: "2026-11-14T09:00:00Z", text }),
        answeredAsk("a-second", { at: "2026-11-14T09:00:00Z", text }),
      ],
    });
    const code = (id: string) => {
      const block = rowOf(view, id).querySelector("[data-answer-text] pre");
      if (block === null) throw new Error(`the row of ${id} draws no code block in its answer`);
      return { label: block.getAttribute("aria-label"), tabIndex: block.getAttribute("tabindex") };
    };
    await waitFor(() =>
      expect(
        code("a-first"),
        "the unfocused row's answer block is not out of the tab order"
      ).toEqual({ label: null, tabIndex: "-1" })
    );
    await act(async () => rowOf(view, "a-first").focus());
    await waitFor(() =>
      expect(code("a-first"), "the focused row's wide answer block keeps no tab stop").toEqual({
        label: SCROLLER_LABELS.code,
        tabIndex: "0",
      })
    );
    expect(code("a-second")).toEqual({ label: null, tabIndex: "-1" });
    view.unmount();
  } finally {
    restore();
    sheet.remove();
  }
});

test("the body draws the entries the filter's view left", async () => {
  const whole = wholeIssue();
  const view = renderBody(whole, { view: issueTree([openAsk("q-open"), decisionNode("first")]) });
  expect(
    [...view.container.querySelectorAll("[data-node-row]")].map((row) =>
      row.getAttribute("data-node-id")
    )
  ).toEqual(["q-open", D("first")]);
  view.unmount();

  const user = userEvent.setup();
  const narrowed = renderBody(
    { ...whole, children: [...whole.children, openAsk("q-later")] },
    { view: issueTree([openAsk("q-later"), decisionNode("first")]) }
  );
  await act(async () => rowOf(narrowed, D("first")).focus());
  await user.keyboard("q");
  expect(focusedRow(narrowed)).toBe("q-later");
  await user.keyboard("q");
  await waitFor(() =>
    expect(narrowed.getByTestId("where").textContent).toBe(`/issues/${KEY}/asks/q-open`)
  );
  narrowed.unmount();

  const questionOut = renderBody(whole, { view: issueTree([decisionNode("first")]) });
  await act(async () => rowOf(questionOut, D("first")).focus());
  await user.keyboard("q");
  await waitFor(() =>
    expect(questionOut.getByTestId("where").textContent).toBe(`/issues/${KEY}/asks/q-open`)
  );
  questionOut.unmount();

  const behind = decisionNode("first", {
    chips: [
      {
        answered: true,
        gone: false,
        reading: { words: "Question q-open?" },
        ref: `dispatch://${KEY}/ask/q-open`,
      },
    ],
  });
  const decisionOut = renderBody(
    { children: [statement("s1"), openAsk("q-open"), behind], made: [decision("first")] },
    { view: issueTree([openAsk("q-open")]) }
  );
  await act(async () => rowOf(decisionOut, "q-open").focus());
  await user.keyboard("w");
  await waitFor(() =>
    expect(decisionOut.getByTestId("where").textContent).toBe(`/issues/${KEY}/conversation#b-first`)
  );
  decisionOut.unmount();

  const check = node({
    id: "verification#b-c1",
    reference: `dispatch://${KEY}/verification#b-c1`,
    text: "The page checks s1.",
    type: "check",
  });
  const checked = [
    statement("s1", { children: [check] }),
    decisionNode("first", {
      chips: [
        {
          answered: true,
          gone: false,
          reading: { words: "The page draws s1." },
          ref: specRef("s1"),
        },
      ],
    }),
  ];
  expect(decisionBehind(issueTree(checked), check.id)?.id).toBe(D("first"));
  const shapesS1 = [decision("first", { links: [shaped(specRef("s1"))] })];
  for (const named of [check.id, statement("s1").id]) {
    const at = renderBody(
      { children: checked, made: shapesS1 },
      {
        reveal: named,
        view: presetView(issueTree(checked), "decisions", "", new Set([named])).root,
      }
    );
    await waitFor(() => expect(focusedRow(at)).toBe(named));
    await user.keyboard("w");
    await waitFor(() => expect({ named, row: focusedRow(at) }).toEqual({ named, row: D("first") }));
    at.unmount();
  }

  const noQuestion = renderBody(
    { ...whole, children: whole.children.filter((child) => child.id !== "q-open") },
    { view: issueTree([decisionNode("first")]) }
  );
  await act(async () => rowOf(noQuestion, D("first")).focus());
  await user.keyboard("q");
  expect(words(rowOf(noQuestion, D("first")).querySelector("[data-row-report]"))).toBe(
    KEY_REPORTS.no_next_question
  );
  expect(noQuestion.getByTestId("where").textContent).toBe("/");
});

test("nothing the body draws is hidden at a width", async () => {
  const user = userEvent.setup();
  const view = renderBody(wholeIssue());
  await user.click(view.getByRole("button", FOOT_CONTROL));

  const hiding = /(^|\s)(\S+:)?(hidden|invisible|sr-only)(\s|$)/;
  expect(
    [...view.container.querySelectorAll("[data-decisions-body], [data-decisions-body] *")]
      .filter((element) => hiding.test(element.getAttribute("class") ?? ""))
      .map((element) => element.getAttribute("class"))
  ).toEqual([]);
  expect(view.container.querySelectorAll("[data-decisions-body] [hidden]").length).toBe(0);
});

test("the opening's foot does not take a Details focus that a live update removed after a question was drawn", async () => {
  const question = openAsk("q-live", true);
  const untied = decisionNode("untied");
  const view = renderBody({ children: [question, untied], made: [decision("untied")] });
  const control = document.createElement("button");
  document.body.append(control);
  try {
    const foot = footControlOf(view);
    expect(foot).not.toHaveFocus();
    act(() => {
      rowOf(view, question.id).focus();
      control.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      control.focus();
    });
    expect(control).toHaveFocus();
    act(() => control.remove());
    expect(document.activeElement).toBe(document.body);
    await act(async () => view.again({ children: [untied] }));
    await act(nextFrame);
    expect(footControlOf(view)).toBe(foot);
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
    control.remove();
  }
});

test("a decision address whose row arrives after the reader's act and a live loss leaves focus on the body", async () => {
  const answer = Promise.withResolvers<IssueDecisions>();
  const read = spyOn(api, "getIssueDecisions").mockReturnValue(answer.promise);
  const named = decisionNode("late");
  const view = renderBody({ children: [], made: null }, { reveal: named.id });
  const control = document.createElement("button");
  document.body.append(control);
  try {
    act(() => {
      control.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      control.focus();
    });
    expect(control).toHaveFocus();
    act(() => control.remove());
    expect(document.activeElement).toBe(document.body);
    await act(async () => {
      answer.resolve(decisionsRead([decision("late")]));
      view.again({ children: [named], reveal: named.id });
    });
    await waitFor(() => expect(rowOf(view, named.id)).toBeDefined());
    await act(nextFrame);
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
    control.remove();
    read.mockRestore();
  }
});

test.each(["reader stays", "reader act"] as const)(
  "a page request followed by a late Decisions address respects a %s",
  async (after) => {
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    let request: OutlineRequest = { focusBranch: false, id: D("minor"), seq: 1 };
    const view = renderBody(wholeIssue(), {}, { stage: true });
    try {
      expect(rowsOfPart(view, "agents")).toEqual([]);
      view.again({ request });
      await waitFor(() => expect(focusedRow(view)).toBe(D("minor")));
      if (after === "reader act") {
        await userEvent.keyboard("{Shift}");
        request = { focusBranch: false, id: "q-open", seq: 2 };
        view.again({ request });
        await waitFor(() => expect(focusedRow(view)).toBe("q-open"));
      }
      view.again({ request, reveal: D("replaced") });
      await waitFor(() =>
        expect(
          focusedRow(view),
          "the page request changed its following's address permission"
        ).toBe(after === "reader stays" ? D("replaced") : "q-open")
      );
      expect(rowsOfPart(view, "agents")).toEqual([D("minor"), D("replaced")]);
    } finally {
      view.unmount();
      view.client.clear();
    }
  }
);
