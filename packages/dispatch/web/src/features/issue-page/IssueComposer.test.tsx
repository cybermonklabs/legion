import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn } from "bun:test";
import type {
  Actor,
  Agent,
  CommentDelivery,
  CommentWithTrees,
  IssueAskRow,
  IssueCollaboratorAgent,
  IssueDetails,
} from "@legion/contracts";
import { turn as realTurn } from "@legion/test-fixtures/fake-clock";
import { QueryClient } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a pasted file has no form in user-event
import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";
import { correction, EDITED_AT, expectReadKept } from "../../__tests__/correction-feed";
import { jump, realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lostThenRefused } from "../../__tests__/late-endings";
import { untilUploadRefused, uploadLostThenRefused } from "../../__tests__/refused-before-key";
import { answerRegistry, seedChunk } from "../../__tests__/registry-states";
import { issueCollaborators, plannerAgent } from "../../__tests__/search-fixture";
import { answerAskAnswers, answerAskHandOns } from "../../__tests__/send-answers";
import { shownText } from "../../__tests__/shown-text";
import { stopTheLateWrite, untilAttempted } from "../../__tests__/stop-late-write";
import { test } from "../../__tests__/unmounting-test";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, commentBodyRequest, NetworkError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { issueDocumentCommentKey } from "../conversation/composer-model";
import { composerNameOf } from "../conversation/composer-names";
import { heldSends } from "../conversation/held-sends";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import "../dashboard/DashboardTab";
import { heldLanding } from "../inbox/held-landing-fixture";
import { focusAt, openWholePage, pressFromKeys } from "../margin/whole-page-fixture";
import { agentsQuery } from "../refs/agent-registry";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { parseIssuePath } from "../refs/page-routes";
import { refPickerFakeClockTest, settleRefPickerSearch } from "../refs/ref-picker-fixture";
import { quoteInto } from "../threads/quote-reply";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { emulateChromiumFocusFixup } from "./chromium-focus-fixup";
import {
  ALICE,
  answerBoxReads,
  askNode,
  askRecord,
  BOB,
  BOBS_COMMENT,
  type BoxPage,
  type BoxReads,
  type BoxTree,
  commentNode,
  commentRecord,
  composerBox,
  drawBoxPage,
  goneDrafts,
  KEPT_FOR_ISSUE,
  KEPT_FOR_STATEMENT,
  KEY,
  keptLines,
  keptReplyLine,
  node,
  outline,
  outlineRewritten,
  outlineWithout,
  type Place,
  READER,
  replyingTo,
  rowOf,
  SPEC_SOURCE,
  STATEMENT_QUOTE,
  STATEMENT_REWRITTEN,
  statementNode,
  targetNamed,
  targetWords,
  writeField,
} from "./composer-fixture";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import { FOOT_BOX_TEST_ID, FOOT_HEIGHT_PROPERTY } from "./identity-block";
import { presetPath } from "./issue-address";
import { buildIssueTree, type TreeNode } from "./issue-tree";
import type { OutlineWriter } from "./outline-writer";
import {
  ANSWER_LINES,
  AUTHOR_KIND_WORDS,
  BOX_PICKER_LINES,
  BOX_PICKER_NAMES,
  COMPOSER_ANSWER_WORDS,
  CONTROL_LABELS,
} from "./page-words";
import { FootSlot } from "./slots/foot";
import { ProvidersSlot } from "./slots/providers";
import { AppProviders, renderAtBrowserEntry, stubReads } from "./slots/stage-fixtures";

const ANSWERED_AT = "2026-11-06T00:00:00Z";

const PLANNER_MENTION = "[@Old](dispatch://agent/planner-session)";

const PLANNER: Actor = { id: "planner-session", kind: "session" };

const PLANNER_SEED = PLANNER_MENTION.replace("[@Old]", "[@Planner]");

const PLANNER_PREFILL = `${PLANNER_SEED} `;

const REFUSED_INPUT = COMPOSER_ANSWER_WORDS.refused.INVALID_INPUT;

let reads: BoxReads;

function answeredAsk(at: string, text: string, user = READER): IssueAskRow {
  return askRecord("ask-2", { answer: { at, selected: ["No"], text, user }, state: "answered" });
}

function renderPage(
  place: Place = {},
  root: BoxTree = outline(),
  client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  })
) {
  client.setQueryData(["whoami"], { kind: "user", login: READER });
  return { client, ...drawBoxPage(client, reads, place, root) };
}

async function listen(client: QueryClient, agents: readonly Agent[]): Promise<void> {
  answerRegistry([...agents], {
    listAgentStates: api.listAgentStates as unknown as Mock<typeof api.listAgentStates>,
    listAgents: api.listAgents as unknown as Mock<typeof api.listAgents>,
  });
  await act(async () => {
    client.setQueryData(agentsQuery().queryKey, [...agents]);
    for (const query of client.getQueryCache().findAll({ queryKey: ["agent-states"] })) {
      const [, values] = query.queryKey as [string, readonly string[]];
      seedChunk(client, values, agents);
    }
  });
}

function holdFrames(): { readonly release: () => void; readonly run: () => void } {
  const real = window.requestAnimationFrame;
  let held: FrameRequestCallback[] = [];
  window.requestAnimationFrame = (callback) => {
    held.push(callback);
    return held.length;
  };
  return {
    release: () => {
      window.requestAnimationFrame = real;
    },
    run: () => {
      for (let round = 0; round < 30 && held.length > 0; round += 1) {
        const now = held;
        held = [];
        for (const callback of now) callback(performance.now());
      }
    },
  };
}

async function editHoldingFrames(
  page: Pick<BoxPage, "writer">,
  id: string,
  body: string
): Promise<void> {
  const frames = holdFrames();
  try {
    await act(async () => page.writer().edit(id, body));
    act(() => frames.run());
  } finally {
    frames.release();
  }
}

interface DrawnKind {
  readonly kind: string | undefined;
  readonly pressed: string | null;
  readonly sign: string | null | undefined;
}

function kinds(): DrawnKind[] {
  return [...composerBox().querySelectorAll<HTMLElement>("[data-composer-kind]")]
    .filter((chip) => chip.closest("[hidden]") === null)
    .map((chip) => ({
      kind: chip.dataset.composerKind,
      pressed: chip.getAttribute("aria-pressed"),
      sign: chip.querySelector('svg[aria-hidden="true"]')?.getAttribute("data-sign"),
    }));
}

function focusedRowId(): string | undefined {
  return (
    document.activeElement?.closest<HTMLElement>("[data-node-row]")?.dataset.nodeId ?? undefined
  );
}

function footHeight(): string {
  return document.documentElement.style.getPropertyValue(FOOT_HEIGHT_PROPERTY);
}

const restores: (() => void)[] = [];
function stub<T extends { mockRestore: () => void }>(spy: T): T {
  restores.push(() => spy.mockRestore());
  return spy;
}

let commentsRead: Mock<typeof api.listComments>;
let searchRead: Mock<typeof api.search>;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  reads = {
    asks: [askRecord("ask-1"), answeredAsk(ANSWERED_AT, "Old reason")],
    comments: [
      commentRecord("comment-1", BOB, "Earlier words"),
      commentRecord("comment-2", ALICE, "My own words"),
    ],
  };
  const answered = answerBoxReads(reads);
  commentsRead = answered.commentsRead;
  searchRead = answered.searchRead;
  restores.push(answered.restore);
});

afterEach(() => {
  cleanup();
  for (const restore of restores.splice(0)) restore();
});

function AddressedFoot({ issue }: { readonly issue: IssueDetails }): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) return null;
  return (
    <ProvidersSlot issue={issue} route={route}>
      <FootSlot issue={issue} route={route} />
    </ProvidersSlot>
  );
}

function renderFoot() {
  for (const read of stubReads()) stub(read);
  stub(spyOn(api, "getMyState").mockResolvedValue({}));
  stub(spyOn(api, "getIssueEvents").mockResolvedValue([]));
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  return {
    client,
    ...renderAtBrowserEntry(
      presetPath(KEY, "conversation"),
      <AppProviders client={client}>
        <AddressedFoot issue={issueDetails()} />
      </AppProviders>
    ),
  };
}

test("the footer follows Conversation, document and Threads addresses without losing a hidden draft", async () => {
  const user = userEvent.setup();
  const page = renderFoot();
  await waitFor(() => expect(page.client.isFetching()).toBe(0));
  expect(composerBox()).not.toHaveAttribute("hidden");
  expect(page.container.querySelector("[data-outline-end]")).not.toBeNull();
  await user.type(writeField(), "Half a thought");

  page.follow(presetPath(KEY, "plan"));
  expect(composerBox()).toHaveAttribute("hidden");
  expect(writeField()).toHaveValue("Half a thought");
  expect(page.container.querySelector("[data-outline-end]")).toBeNull();
  page.follow(presetPath(KEY, "spec"));
  expect(composerBox()).toHaveAttribute("hidden");
  expect(writeField()).toHaveValue("Half a thought");

  page.follow(presetPath(KEY, "conversation"));
  expect(composerBox()).not.toHaveAttribute("hidden");
  expect(page.container.querySelector("[data-outline-end]")).not.toBeNull();
  page.follow(`/issues/${KEY}/artifacts/spec`);
  expect(composerBox()).toHaveAttribute("hidden");
  expect(writeField()).toHaveValue("Half a thought");
  expect(page.container.querySelector("[data-outline-end]")).toBeNull();

  page.follow(presetPath(KEY, "threads"));
  expect(page.queryByTestId(FOOT_BOX_TEST_ID)).toBeNull();
  expect(page.container.querySelector("[data-outline-end]")).toBeNull();
  page.follow(presetPath(KEY, "conversation"));
  expect(composerBox()).not.toHaveAttribute("hidden");
  expect(page.container.querySelector("[data-outline-end]")).not.toBeNull();
});

test("a pending send and its refusal stay in the footer through preset-only switches", async () => {
  const user = userEvent.setup();
  const pending = Promise.withResolvers<CommentWithTrees>();
  const createComment = stub(
    spyOn(api, "createComment")
      .mockReturnValueOnce(pending.promise)
      .mockResolvedValue(commentRecord("comment-9", ALICE, "Sent at rest"))
  );
  const page = renderFoot();
  await waitFor(() => expect(page.client.isFetching()).toBe(0));
  await user.click(writeField());
  await user.keyboard("Sent at rest{Enter}");
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
  page.follow(presetPath(KEY, "plan"));
  expect(composerBox()).not.toHaveAttribute("hidden");
  expect(writeField()).toHaveValue("Sent at rest");

  await act(async () =>
    pending.reject(new ApiError(400, { code: "INVALID_INPUT", error: "The comment was refused." }))
  );
  await waitFor(() =>
    expect(within(composerBox()).getByRole("alert")).toHaveTextContent(REFUSED_INPUT)
  );
  page.follow(presetPath(KEY, "spec"));
  expect(composerBox()).not.toHaveAttribute("hidden");
  expect(writeField()).toHaveValue("Sent at rest");
  expect(within(composerBox()).getByRole("alert")).toHaveTextContent(REFUSED_INPUT);
  await user.click(within(composerBox()).getByRole("button", { name: CONTROL_LABELS.retry }));
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
  expect(createComment.mock.calls[1]?.[1]).toEqual({ body: "Sent at rest" });
  await waitFor(() => expect(composerBox()).toHaveAttribute("hidden"));
});

test("the box draws two kinds, and none with a target or on a closed issue", async () => {
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment").mockResolvedValue(
      commentRecord("comment-9", ALICE, "Is the box done?")
    )
  );
  const createAsk = stub(
    spyOn(api, "createAsk").mockRejectedValue(
      new ApiError(409, { code: "ISSUE_CLOSED", error: "This issue is closed." })
    )
  );
  const page = renderPage();

  expect(kinds()).toEqual([
    { kind: "comment", pressed: "true", sign: "comment" },
    { kind: "ask", pressed: "false", sign: "question" },
  ]);
  const choice = (name: string) =>
    within(composerBox()).getByRole("button", { name }).dataset.composerKind;
  expect(choice(CONTROL_LABELS.composer_comment)).toBe("comment");
  expect(choice(CONTROL_LABELS.composer_question)).toBe("ask");
  const send = within(composerBox()).getByRole("button", { name: CONTROL_LABELS.send });
  for (const chip of composerBox().querySelectorAll("[data-composer-kind]")) {
    expect(chip.compareDocumentPosition(send) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  }

  const writeOnIssue = async () => {
    await user.click(
      within(composerBox()).getByRole("button", { name: CONTROL_LABELS.write_on_issue })
    );
    await waitFor(() => expect(targetWords()).toBeNull());
  };
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
  expect(kinds()).toEqual([]);
  await writeOnIssue();
  expect(kinds()).toHaveLength(2);
  await page.press(user, "spec#b-r1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo(undefined, "requirement")));
  expect(kinds()).toEqual([]);
  await writeOnIssue();
  expect(kinds()).toHaveLength(2);

  await user.click(
    within(composerBox()).getByRole("button", { name: CONTROL_LABELS.composer_question })
  );
  expect(kinds().map((chip) => chip.pressed)).toEqual(["false", "true"]);
  await user.click(writeField());
  await user.keyboard("Is the box done?");
  page.redraw({ closed: true });
  expect(kinds()).toEqual([]);
  await user.click(writeField());
  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(createComment).toHaveBeenCalledWith(KEY, { body: "Is the box done?" }, keyedAttempt)
  );
  expect(createAsk).not.toHaveBeenCalled();
});

test("under a view or a document the box is hidden until the reader asks to write, and its draft is kept", async () => {
  const user = userEvent.setup();
  const page = renderPage();
  expect(composerBox()).not.toHaveAttribute("hidden");
  await user.click(writeField());
  await user.keyboard("Half a thought");

  page.redraw({ viewOn: true });
  expect(composerBox()).toHaveAttribute("hidden");
  expect(writeField().value).toBe("Half a thought");
  page.redraw({ documentOpen: true });
  expect(composerBox()).toHaveAttribute("hidden");
  expect(writeField().value).toBe("Half a thought");
  page.redraw({});
  expect(composerBox()).not.toHaveAttribute("hidden");
  expect(writeField().value).toBe("Half a thought");

  page.redraw({ viewOn: true });
  const answer = screen.getByRole("button", { name: "Answer" });
  await user.click(answer);
  await waitFor(() => expect(page.writer().answer?.askId).toBe("ask-1"));
  expect(composerBox()).toHaveAttribute("hidden");
  expect(answer).toHaveFocus();
  expect(writeField().value).toBe("Half a thought");
  await act(async () => page.writer().clear());

  page.redraw({ documentOpen: true });
  await act(async () => rowOf("comment-2").focus());
  await editHoldingFrames(page, "comment-2", "My own words");
  await waitFor(() =>
    expect(
      within(composerBox()).getByRole("textbox", { name: CONTROL_LABELS.composer_edit })
    ).toHaveFocus()
  );
  expect(composerBox()).not.toHaveAttribute("hidden");
  await user.keyboard("{Escape}");
  await waitFor(() => expect(composerBox()).toHaveAttribute("hidden"));
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(composerBox()).not.toHaveAttribute("hidden");
  expect(writeField().value).toBe("");
  expect(keptLines()).toEqual([KEPT_FOR_ISSUE]);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(composerBox()).toHaveAttribute("hidden"));
  expect(writeField().value).toBe("Half a thought");

  const out = Promise.withResolvers<CommentWithTrees>();
  stub(spyOn(api, "createComment").mockReturnValue(out.promise));
  page.redraw({});
  await user.click(writeField());
  await user.keyboard("{Control>}a{/Control}Sent at rest{Enter}");
  await waitFor(() => expect(api.createComment).toHaveBeenCalledTimes(1));
  page.redraw({ viewOn: true });
  expect(composerBox()).not.toHaveAttribute("hidden");
  out.resolve(commentRecord("comment-9", ALICE, "Sent at rest"));
  await waitFor(() => expect(composerBox()).toHaveAttribute("hidden"));
});

test("a Reply keeps a comment half-typed in the box at rest", async () => {
  const user = userEvent.setup();
  const page = renderPage();
  await user.click(writeField());
  await user.keyboard("Half a thought");
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(writeField().value).toBe("");
  expect(keptLines()).toEqual([KEPT_FOR_ISSUE]);

  await user.keyboard("{Escape}");
  await waitFor(() => expect(targetWords()).toBeNull());
  expect(writeField().value).toBe("Half a thought");
  expect(keptLines()).toEqual([]);
});

test("a Reply on another row keeps the reply typed for its own row, and that row's Reply brings it back", async () => {
  const user = userEvent.setup();
  const page = renderPage();
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("My reply to bob");

  await act(async () => rowOf("ask-2").focus());
  const reply = rowOf("ask-2").querySelector<HTMLElement>('[data-row-act="reply"]');
  if (reply === null) throw new Error("the question's row drew no Reply");
  await user.click(reply);
  await waitFor(() => expect(targetWords()).toBe(replyingTo("carol", "ask")));
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(page.writer().reply?.id).toBe("ask-2");
  expect(writeField().value).toBe("");
  expect(keptLines()).toEqual([keptReplyLine("bob")]);

  await page.press(user, "spec#b-r1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo(undefined, "requirement")));
  expect(writeField().value).toBe("");
  expect(keptLines()).toEqual([keptReplyLine("bob")]);
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
  expect(writeField().value).toBe("My reply to bob");
  expect(keptLines()).toEqual([]);
});

const KEPT_WORDS = "Words for a target that goes";

const REWRITTEN_AGAIN = "The page draws **a single** box, at the foot.";

function messageOutline(): TreeNode {
  const root = outline();
  return { ...root, children: [...root.children, commentNode("message-1", BOB, "A message")] };
}

function goneLead(kind: keyof typeof COMPOSER_ANSWER_WORDS.gone_reply.before, author: string) {
  const { after, before } = COMPOSER_ANSWER_WORDS.gone_reply;
  return `${before[kind]}${author}${after.gone.now}`;
}

const GONE_TARGETS = [
  {
    drawn: outline,
    gone: () => outlineWithout("comment-1"),
    kept: keptReplyLine("bob"),
    lead: goneLead("comment", "bob"),
    name: "a reply kept for a comment a read then deletes",
    row: "comment-1",
  },
  {
    drawn: messageOutline,
    gone: () => outlineWithout("message-1", messageOutline()),
    kept: keptReplyLine("bob", "comment"),
    lead: goneLead("comment", "bob"),
    name: "a reply kept for a message a read then deletes",
    row: "message-1",
  },
  {
    drawn: outline,
    gone: () => outlineWithout("ask-1"),
    kept: keptReplyLine("carol", "ask"),
    lead: goneLead("ask", "carol"),
    name: "a reply kept for a question a read then deletes",
    row: "ask-1",
  },
  {
    drawn: outline,
    gone: () => outlineRewritten(STATEMENT_REWRITTEN),
    kept: KEPT_FOR_STATEMENT,
    lead: ANSWER_LINES.kept_statement_gone,
    name: "a comment kept for a statement whose words a new version changes",
    row: "spec#b-r1",
  },
] as const;

async function keepFor(
  user: UserEvent,
  page: DrawnPage,
  nodeId: string,
  words: string
): Promise<Pick<OutlineWriter, "reply" | "statement">> {
  await page.press(user, nodeId, "r");
  await waitFor(() => expect(targetWords()).not.toBeNull());
  await waitFor(() => expect(writeField()).toHaveFocus());
  const { reply, statement } = page.writer();
  await user.clear(writeField());
  await user.keyboard(words);
  await act(async () => page.writer().writeOnIssue());
  await waitFor(() => expect(targetWords()).toBeNull());
  return { reply, statement };
}

for (const target of GONE_TARGETS) {
  for (const press of ["Discard my draft", "Use it here"] as const) {
    test(`${target.name} is drawn whole with its presses, and ${press} ${press === "Use it here" ? "puts it in the field" : "forgets it"}`, async () => {
      const user = userEvent.setup();
      const page = renderPage({}, target.drawn());
      const { reply, statement } = await keepFor(user, page, target.row, KEPT_WORDS);
      const drawn = { gone: goneDrafts(), kept: keptLines() };

      page.redrawOutline(target.gone());
      await waitFor(() => expect(goneDrafts()).toHaveLength(1));
      const gone = { gone: goneDrafts(), kept: keptLines() };
      await user.click(within(composerBox()).getByRole("button", { name: press }));
      await waitFor(() => expect(goneDrafts()).toEqual([]));
      expect(writeField()).toHaveFocus();
      const stored = unsentDraftsOf(page.client).readAway(
        composerNameOf(["issue-composer", KEY]),
        reply,
        undefined,
        statement
      );
      expect({
        after: { field: writeField().value, kept: keptLines(), stored },
        drawn,
        gone,
      }).toEqual({
        after: { field: press === "Use it here" ? KEPT_WORDS : "", kept: [], stored: undefined },
        drawn: { gone: [], kept: [target.kept] },
        gone: {
          gone: [
            { draft: KEPT_WORDS, lead: target.lead, presses: ["Use it here", "Discard my draft"] },
          ],
          kept: [],
        },
      });
    });
  }
}

test("two drafts kept on one statement's row, for its words before a new version and after, are both drawn", async () => {
  const user = userEvent.setup();
  const errors = stub(spyOn(console, "error"));
  const page = renderPage();
  await keepFor(user, page, "spec#b-r1", "On the first words");
  page.redrawOutline(outlineRewritten(STATEMENT_REWRITTEN));
  await waitFor(() => expect(goneDrafts()).toHaveLength(1));
  await keepFor(user, page, "spec#b-r1", "On the second words");
  const once = { gone: goneDrafts().map(({ draft }) => draft), kept: keptLines() };

  page.redrawOutline(outlineRewritten(REWRITTEN_AGAIN));
  await waitFor(() => expect(goneDrafts()).toHaveLength(2));
  expect({
    keys: errors.mock.calls
      .map((call) => call.map(String).join(" "))
      .filter((said) => said.includes("same key")),
    once,
    twice: { gone: goneDrafts().map(({ draft }) => draft), kept: keptLines() },
  }).toEqual({
    keys: [],
    once: { gone: ["On the first words"], kept: [KEPT_FOR_STATEMENT] },
    twice: { gone: ["On the first words", "On the second words"], kept: [] },
  });
});

test("a statement draft that goes takes its kept line with it while drafts kept on another statement and a message wait", async () => {
  const user = userEvent.setup();
  const drawn = messageOutline();
  const second = node({
    id: "spec#b-r2",
    reference: `dispatch://${KEY}/spec#b-r2`,
    source: SPEC_SOURCE,
    statement: true,
    text: "The box sits at the foot of the outline.",
    type: "requirement",
  });
  const page = renderPage({}, { ...drawn, children: [...drawn.children, second] });
  await keepFor(user, page, "spec#b-r1", "On the first statement");
  await keepFor(user, page, "message-1", "To bob's message");
  await keepFor(user, page, "spec#b-r2", "On the second statement");
  await page.press(user, "comment-2", "r");
  await waitFor(() => expect(page.writer().reply?.id).toBe("comment-2"));
  const aimed = keptLines();

  await page.press(user, "spec#b-r1", "r");
  await waitFor(() => expect(page.writer().statement?.row).toBe("spec#b-r1"));
  expect({ aimed, back: { field: writeField().value, kept: keptLines() } }).toEqual({
    aimed: [KEPT_FOR_STATEMENT, keptReplyLine("bob", "comment"), KEPT_FOR_STATEMENT],
    back: {
      field: "On the first statement",
      kept: [keptReplyLine("bob", "comment"), KEPT_FOR_STATEMENT],
    },
  });
});

function plannerOutline(): TreeNode {
  const root = outline();
  return {
    ...root,
    children: [...root.children, commentNode("comment-3", PLANNER, "The relay is fixed")],
  };
}

function plannerThread(): CommentWithTrees {
  return commentRecord("message-1", BOB, "A message", {
    mentions: [{ delivery: "steer", session_id: PLANNER.id, target: `session:${PLANNER.id}` }],
  });
}

function renderWithPlannerComment() {
  reads.comments.push(commentRecord("comment-3", PLANNER, "The relay is fixed"));
  return renderPage({}, plannerOutline());
}

async function replyToPlanner(user: UserEvent, page: DrawnPage): Promise<void> {
  await page.press(user, "comment-3", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("Planner", "comment")));
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(writeField().value).toBe(PLANNER_PREFILL);
}

test("a Reply on a person's comment after one on an agent's takes the agent's mention out of the send", async () => {
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment").mockResolvedValue(commentRecord("comment-9", ALICE, "Thanks"))
  );
  const page = renderWithPlannerComment();
  await replyToPlanner(user, page);

  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
  await waitFor(() => expect(writeField()).toHaveFocus());
  const draft = writeField().value;
  await user.keyboard("Thanks{Enter}");
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
  const [key, input] = createComment.mock.calls[0] ?? [];
  expect(key).toBe(KEY);
  expect(input).toEqual({ body: "Thanks", reply_to: "comment-1" });
  expect(draft).toBe("");
});

test("a Reply in the thread of an old message whose mention only an edit gave names nobody", async () => {
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment").mockResolvedValue(commentRecord("comment-9", ALICE, "Thanks"))
  );
  reads.comments.push(
    commentRecord("comment-3", ALICE, "Run the relay checks", {
      moved: true,
      mentions: [
        {
          added_at: "2026-10-12T00:30:00Z",
          delivery: "steer",
          session_id: "later",
          target: "session:later",
        },
      ],
    })
  );
  const root = outline();
  const page = renderPage(
    {},
    {
      ...root,
      children: [...root.children, commentNode("comment-3", ALICE, "Run the relay checks")],
    }
  );
  await page.press(user, "comment-3", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("Thanks{Enter}");
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
  expect(createComment.mock.calls[0]?.slice(0, 2)).toEqual([
    KEY,
    { body: "Thanks", reply_to: "comment-3" },
  ]);
});

test("a reply into an agent thread that begins with /btw goes as BTW to the mention the root was written with", async () => {
  const user = userEvent.setup();
  const target = `session:${PLANNER.id}`;
  const createComment = stub(
    spyOn(api, "createComment").mockResolvedValue(commentRecord("comment-9", ALICE, "Ship it."))
  );
  reads.comments.push(
    commentRecord("comment-3", ALICE, "Run the relay checks", {
      addressed_to: target,
      moved: true,
      mentions: [
        { delivery: "steer", session_id: PLANNER.id, target },
        {
          added_at: "2026-10-12T00:30:00Z",
          delivery: "steer",
          session_id: "later",
          target: "session:later",
        },
      ],
    })
  );
  const root = outline();
  const page = renderPage(
    {},
    {
      ...root,
      children: [...root.children, commentNode("comment-3", ALICE, "Run the relay checks")],
    }
  );
  await page.press(user, "comment-3", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(writeField().value, "the line wrote the root's mention in front of the words").toBe("");
  await user.keyboard("/btw Ship it.{Enter}");
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
  const [key, input] = createComment.mock.calls[0] ?? [];
  expect(key).toBe(KEY);
  expect(input).toEqual({
    body: "Ship it.",
    delivery: "btw",
    mentions: [{ target }],
    reply_to: "comment-3",
  });
});

// If this test fails because it is brittle, delete it.
test.each([
  ["btw", ["aside", "btw", "steer"], "btw"],
  ["aside", ["aside", "btw", "steer"], "aside"],
  ["steer", ["aside", "btw"], "btw"],
] as const)(
  "a plain reply on the issue page after a %s to a session taking %j goes as %s",
  async (last, capabilities, delivery) => {
    const user = userEvent.setup();
    const target = `session:${PLANNER.id}`;
    const createComment = stub(
      spyOn(api, "createComment").mockResolvedValue(commentRecord("comment-9", ALICE, "Ship it."))
    );
    reads.comments.push(
      commentRecord("comment-3", ALICE, "Run the relay checks", {
        addressed_to: target,
        mentions: [{ delivery: "aside", session_id: PLANNER.id, target }],
      }),
      commentRecord("comment-4", ALICE, "The slow ones too", {
        deliveries: [
          {
            created_at: "2026-10-12T01:00:00Z",
            delivery: last,
            session_id: PLANNER.id,
            target,
          } as CommentDelivery,
        ],
        reply_to: "comment-3",
      })
    );
    const root = outline();
    const page = renderPage(
      {},
      {
        ...root,
        children: [...root.children, commentNode("comment-3", ALICE, "Run the relay checks")],
      }
    );
    await listen(page.client, [plannerAgent({ capabilities: [...capabilities] })]);
    await page.press(user, "comment-3", "r");
    await waitFor(() => expect(writeField()).toHaveFocus());
    await user.keyboard("Ship it.{Enter}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.[1]).toEqual({
      body: "Ship it.",
      delivery,
      mentions: [{ target }],
      reply_to: "comment-3",
    });
  }
);

test("ending a reply to an agent's comment takes the agent's mention out of the box", async () => {
  const user = userEvent.setup();
  const page = renderWithPlannerComment();
  await replyToPlanner(user, page);
  await user.click(
    within(composerBox()).getByRole("button", { name: CONTROL_LABELS.write_on_issue })
  );
  await waitFor(() => expect(targetWords()).toBeNull());
  expect(writeField().value).toBe("");

  await replyToPlanner(user, page);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(targetWords()).toBeNull());
  expect(writeField().value).toBe("");

  await replyToPlanner(user, page);
  await page.press(user, "spec#b-r1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo(undefined, "requirement")));
  expect(writeField().value).toBe("");
});

async function toBobAndBack(
  user: UserEvent,
  page: DrawnPage
): Promise<{ held: string; kept: string[] }> {
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
  const away = { held: writeField().value, kept: keptLines() };
  await page.press(user, "comment-3", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("Planner", "comment")));
  await waitFor(() => expect(writeField()).toHaveFocus());
  return away;
}

const KEPT_FOR_PLANNER = { held: "", kept: [keptReplyLine("Planner")] };

test("ending a reply to an agent's comment keeps the words typed straight after the agent's mention, and takes the mention out", async () => {
  const user = userEvent.setup();
  const page = renderWithPlannerComment();
  await replyToPlanner(user, page);
  await user.keyboard("{Backspace}please look again");
  expect(writeField().value).toBe(`${PLANNER_SEED}please look again`);

  expect(await toBobAndBack(user, page)).toEqual(KEPT_FOR_PLANNER);
  expect(writeField().value).toBe(`${PLANNER_SEED}please look again`);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(targetWords()).toBeNull());
  expect(writeField().value).toBe("please look again");
});

test("a mention of the agent the reader wrote stays when the reader ends the reply, after the box turned to a person's comment and back", async () => {
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment").mockResolvedValue(commentRecord("comment-9", ALICE, "cc"))
  );
  const page = renderWithPlannerComment();
  await replyToPlanner(user, page);
  await user.keyboard("cc ");
  await user.paste(PLANNER_SEED);
  const written = `${PLANNER_PREFILL}cc ${PLANNER_SEED}`;
  expect(writeField().value).toBe(written);

  expect(await toBobAndBack(user, page)).toEqual(KEPT_FOR_PLANNER);
  expect(writeField().value).toBe(written);
  await user.click(
    within(composerBox()).getByRole("button", { name: CONTROL_LABELS.write_on_issue })
  );
  await waitFor(() => expect(targetWords()).toBeNull());
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(writeField().value).toBe(`cc ${PLANNER_SEED}`);

  await user.keyboard("{Enter}");
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
  expect(createComment.mock.calls[0]?.[1]).toEqual({
    body: `cc ${PLANNER_SEED}`,
    delivery: "steer",
  });
});

test("a link to the agent the reader writes after their own word, in place of the box's, stays through a new target", async () => {
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment").mockResolvedValue(commentRecord("comment-9", ALICE, "cc"))
  );
  const page = renderWithPlannerComment();
  await replyToPlanner(user, page);
  await user.keyboard("{Control>}a{/Control}{Backspace}cc ");
  await user.paste(PLANNER_SEED);
  expect(writeField().value).toBe(`cc ${PLANNER_SEED}`);

  expect(await toBobAndBack(user, page)).toEqual(KEPT_FOR_PLANNER);
  expect(writeField().value).toBe(`cc ${PLANNER_SEED}`);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(targetWords()).toBeNull());
  const draft = writeField().value;
  await user.keyboard("{Enter}");
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
  expect(createComment.mock.calls[0]?.[1]).toEqual({
    body: `cc ${PLANNER_SEED}`,
    delivery: "steer",
  });
  expect(draft).toBe(`cc ${PLANNER_SEED}`);
});

const OWN_LINK_IN_FRONT = `${PLANNER_SEED} the reader wrote this link.`;

async function writeOwnLinkInFront(user: UserEvent): Promise<void> {
  await user.keyboard("{Control>}a{/Control}{Backspace}");
  await user.paste(PLANNER_SEED);
  await user.keyboard(" the reader wrote this link.");
  expect(writeField().value).toBe(OWN_LINK_IN_FRONT);
}

test("a link to the agent the reader writes at the front, in place of the box's they deleted, stays when they end the reply", async () => {
  const user = userEvent.setup();
  const page = renderWithPlannerComment();
  await replyToPlanner(user, page);
  await writeOwnLinkInFront(user);

  await user.keyboard("{Escape}");
  await waitFor(() => expect(targetWords()).toBeNull());
  expect(writeField().value).toBe(OWN_LINK_IN_FRONT);
});

test("a link to the agent the reader writes at the front, in place of the box's they deleted, stays through a new target", async () => {
  const user = userEvent.setup();
  const page = renderWithPlannerComment();
  await replyToPlanner(user, page);
  await writeOwnLinkInFront(user);

  expect(await toBobAndBack(user, page)).toEqual(KEPT_FOR_PLANNER);
  expect(writeField().value).toBe(OWN_LINK_IN_FRONT);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(targetWords()).toBeNull());
  expect(writeField().value).toBe(OWN_LINK_IN_FRONT);
});

test("a reply carried to the issue with the reader's words before the agent's mention keeps no mention of the box's as the page goes", async () => {
  const user = userEvent.setup();
  const page = renderWithPlannerComment();
  await replyToPlanner(user, page);
  await user.keyboard("{Home}cc ");
  expect(writeField().value).toBe(`cc ${PLANNER_PREFILL}`);
  await user.click(
    within(composerBox()).getByRole("button", { name: CONTROL_LABELS.write_on_issue })
  );
  await waitFor(() => expect(targetWords()).toBeNull());
  expect(writeField().value).toBe(`cc ${PLANNER_PREFILL}`);

  page.view.unmount();
  const kept = unsentDraftsOf(page.client).readAway(composerNameOf(["issue-composer", KEY]), null);
  expect(kept?.draft.body).toBe(`cc ${PLANNER_PREFILL}`);
  expect(kept?.seeds).toBeUndefined();
});

const PLANNER_HELLO = `${PLANNER_PREFILL}hello`;
const OWN_HELLO = `${PLANNER_MENTION} hello`;

const WRITTEN_FOR_ISSUE = `${COMPOSER_ANSWER_WORDS.elsewhere.address.before}${COMPOSER_ANSWER_WORDS.address.prepositions[0]} ${KEY}${COMPOSER_ANSWER_WORDS.elsewhere.address.after}`;

type AfterRefusal =
  | "retry"
  | "end with Escape"
  | "end with its control"
  | "move with r"
  | "move with Reply";

async function afterRefusedPlannerReply(
  then: AfterRefusal,
  { ownLink, remount }: { readonly ownLink: boolean; readonly remount: boolean }
) {
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment")
      .mockRejectedValueOnce(
        new ApiError(400, { code: "INVALID_INPUT", error: "The reply was refused." })
      )
      .mockResolvedValue(commentRecord("comment-9", ALICE, "hello"))
  );
  const first = renderWithPlannerComment();
  await replyToPlanner(user, first);
  if (ownLink) {
    await user.keyboard("{Control>}a{/Control}{Backspace}");
    await user.paste(OWN_HELLO);
  } else {
    await user.keyboard("hello");
  }
  const written = ownLink ? OWN_HELLO : PLANNER_HELLO;
  expect(writeField().value).toBe(written);
  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(within(composerBox()).getByRole("alert")).toHaveTextContent(REFUSED_INPUT)
  );
  expect(createComment.mock.calls[0]?.[1]).toEqual({
    body: written,
    delivery: "steer",
    reply_to: "comment-3",
  });

  let page = first;
  if (remount) {
    first.view.unmount();
    page = renderPage({}, plannerOutline(), first.client);
    await waitFor(() => expect(targetWords()).toBe(replyingTo("Planner", "comment")));
    expect(page.writer().reply?.id).toBe("comment-3");
    expect(writeField().value).toBe(written);
  }

  if (then !== "retry") {
    if (then === "end with Escape" || then === "move with r") {
      await user.click(writeField());
      await user.keyboard("{Escape}");
    } else {
      await user.click(
        within(composerBox()).getByRole("button", { name: CONTROL_LABELS.write_on_issue })
      );
    }
    await waitFor(() => expect(targetWords()).toBeNull());
  }
  let away: { refused: boolean; retry: boolean; text: string } | undefined;
  if (then === "move with r" || then === "move with Reply") {
    if (then === "move with r") await page.press(user, "comment-1", "r");
    else {
      await act(async () => rowOf("comment-1").focus());
      const reply = rowOf("comment-1").querySelector<HTMLElement>('[data-row-act="reply"]');
      if (reply === null) throw new Error("bob's row drew no Reply");
      await user.click(reply);
    }
    await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
    await waitFor(() => expect(writeField()).toHaveFocus());
    await user.keyboard("{Enter}");
    const send = within(composerBox()).getByRole("button", { name: CONTROL_LABELS.send });
    away = {
      refused: send.getAttribute("aria-disabled") === "true",
      retry: within(composerBox()).queryByRole("button", { name: "Retry" }) !== null,
      text: writeField().value,
    };
    expect(send).toHaveAccessibleDescription(WRITTEN_FOR_ISSUE);
    expect(createComment).toHaveBeenCalledTimes(1);
    await act(async () => rowOf("comment-1").focus());
    await act(async () => page.writer().writeOnIssue());
    await waitFor(() => expect(targetWords()).toBeNull());
  }
  const draft = writeField().value;
  await user.click(within(composerBox()).getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
  return { away, draft, sent: createComment.mock.calls[1]?.[1] };
}

test("a refused reply let go stays on the issue through a Reply on bob's comment, without the agent's link the box wrote", async () => {
  const { away, draft, sent } = await afterRefusedPlannerReply("move with r", {
    ownLink: false,
    remount: false,
  });
  expect(away).toEqual({ refused: true, retry: false, text: "hello" });
  expect(draft).toBe("hello");
  expect(sent).toEqual({ body: "hello" });
});

test("a refused reply ended takes out the agent's link the box wrote", async () => {
  const { draft, sent } = await afterRefusedPlannerReply("end with its control", {
    ownLink: false,
    remount: false,
  });
  expect(draft).toBe("hello");
  expect(sent).toEqual({ body: "hello" });
});

test("a refused reply retried keeps the agent's link the box wrote", async () => {
  const { draft, sent } = await afterRefusedPlannerReply("retry", {
    ownLink: false,
    remount: false,
  });
  expect(draft).toBe(PLANNER_HELLO);
  expect(sent).toEqual({ body: PLANNER_HELLO, delivery: "steer", reply_to: "comment-3" });
});

test("a refused reply let go stays on the issue through a Reply on bob's comment, with the reader's own link to the agent", async () => {
  const { away, draft, sent } = await afterRefusedPlannerReply("move with Reply", {
    ownLink: true,
    remount: false,
  });
  expect(away).toEqual({ refused: true, retry: false, text: OWN_HELLO });
  expect(draft).toBe(OWN_HELLO);
  expect(sent).toEqual({ body: OWN_HELLO, delivery: "steer" });
});

test("a refused reply ended keeps the reader's own link to the agent", async () => {
  const { draft, sent } = await afterRefusedPlannerReply("end with Escape", {
    ownLink: true,
    remount: false,
  });
  expect(draft).toBe(OWN_HELLO);
  expect(sent).toEqual({ body: OWN_HELLO, delivery: "steer" });
});

test("a refused reply retried keeps the reader's own link to the agent", async () => {
  const { draft, sent } = await afterRefusedPlannerReply("retry", {
    ownLink: true,
    remount: false,
  });
  expect(draft).toBe(OWN_HELLO);
  expect(sent).toEqual({ body: OWN_HELLO, delivery: "steer", reply_to: "comment-3" });
});

test("a box mounted again over a refused reply let go keeps it on the issue through a Reply on bob's comment, without the agent's link the box wrote", async () => {
  const { away, draft, sent } = await afterRefusedPlannerReply("move with r", {
    ownLink: false,
    remount: true,
  });
  expect(away).toEqual({ refused: true, retry: false, text: "hello" });
  expect(draft).toBe("hello");
  expect(sent).toEqual({ body: "hello" });
});

test("a box mounted again over a refused reply ended takes out the agent's link the box wrote", async () => {
  const { draft, sent } = await afterRefusedPlannerReply("end with its control", {
    ownLink: false,
    remount: true,
  });
  expect(draft).toBe("hello");
  expect(sent).toEqual({ body: "hello" });
});

test("a box mounted again over a refused reply retried keeps the agent's link the box wrote", async () => {
  const { draft, sent } = await afterRefusedPlannerReply("retry", {
    ownLink: false,
    remount: true,
  });
  expect(draft).toBe(PLANNER_HELLO);
  expect(sent).toEqual({ body: PLANNER_HELLO, delivery: "steer", reply_to: "comment-3" });
});

test("a box mounted again over a refused reply let go keeps it on the issue through a Reply on bob's comment, with the reader's own link to the agent", async () => {
  const { away, draft, sent } = await afterRefusedPlannerReply("move with Reply", {
    ownLink: true,
    remount: true,
  });
  expect(away).toEqual({ refused: true, retry: false, text: OWN_HELLO });
  expect(draft).toBe(OWN_HELLO);
  expect(sent).toEqual({ body: OWN_HELLO, delivery: "steer" });
});

test("the reader's own link at the front survives a remount and an ended target", async () => {
  const { draft, sent } = await afterRefusedPlannerReply("end with Escape", {
    ownLink: true,
    remount: true,
  });
  expect(draft).toBe(OWN_HELLO);
  expect(sent).toEqual({ body: OWN_HELLO, delivery: "steer" });
});

test("a box mounted again over a refused reply retried keeps the reader's own link to the agent", async () => {
  const { draft, sent } = await afterRefusedPlannerReply("retry", {
    ownLink: true,
    remount: true,
  });
  expect(draft).toBe(OWN_HELLO);
  expect(sent).toEqual({ body: OWN_HELLO, delivery: "steer", reply_to: "comment-3" });
});

test("a box mounted again over a refused reply takes no focus, and the reader's next Reply does", async () => {
  const user = userEvent.setup();
  stub(
    spyOn(api, "createComment").mockRejectedValue(
      new ApiError(400, { code: "INVALID_INPUT", error: "The reply was refused." })
    )
  );
  const page = renderPage({ viewOn: true });
  await user.click(screen.getByRole("button", { name: "Reply" }));
  await waitFor(() =>
    expect(writeField(), "the reader's Reply put no caret in the box").toHaveFocus()
  );
  await user.paste("A reply for bob");
  const written = writeField().value;
  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(within(composerBox()).getByRole("alert")).toHaveTextContent(REFUSED_INPUT)
  );

  page.remountWriter();
  await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
  expect(writeField().value).toBe(written);
  expect(document.activeElement, "the refused reply drawn again took the focus").toBe(
    document.body
  );

  await user.click(screen.getByRole("button", { name: "Reply" }));
  await waitFor(() =>
    expect(writeField(), "the reader's next Reply put no caret in the box").toHaveFocus()
  );
});

test("a link to the agent the reader writes at the front over a refused reply, in place of the box's they deleted, stays when they end the reply in a box mounted again", async () => {
  const user = userEvent.setup();
  stub(
    spyOn(api, "createComment").mockRejectedValueOnce(
      new ApiError(400, { code: "INVALID_INPUT", error: "The reply was refused." })
    )
  );
  const first = renderWithPlannerComment();
  await replyToPlanner(user, first);
  await user.keyboard("hello{Enter}");
  await waitFor(() =>
    expect(within(composerBox()).getByRole("alert")).toHaveTextContent(REFUSED_INPUT)
  );
  await user.click(writeField());
  await writeOwnLinkInFront(user);

  first.view.unmount();
  const page = renderPage({}, plannerOutline(), first.client);
  await waitFor(() => expect(targetWords()).toBe(replyingTo("Planner", "comment")));
  expect(page.writer().reply?.id).toBe("comment-3");
  expect(writeField().value).toBe(OWN_LINK_IN_FRONT);
  await user.click(writeField());
  await user.keyboard("{Escape}");
  await waitFor(() => expect(targetWords()).toBeNull());
  expect(writeField().value).toBe(OWN_LINK_IN_FRONT);
});

test("a link to the agent the reader writes at the front, in place of the box's they deleted, stays when they end the reply in a box mounted again over the kept draft", async () => {
  const user = userEvent.setup();
  const first = renderWithPlannerComment();
  await replyToPlanner(user, first);
  await writeOwnLinkInFront(user);

  first.view.unmount();
  const page = renderPage({}, plannerOutline(), first.client);
  await page.press(user, "comment-3", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("Planner", "comment")));
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(writeField().value).toBe(OWN_LINK_IN_FRONT);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(targetWords()).toBeNull());
  expect(writeField().value).toBe(OWN_LINK_IN_FRONT);
});

test("the writer's answer, its change and an option's press open nothing in the box and put no caret in it", async () => {
  const user = userEvent.setup();
  const page = renderPage();
  await user.click(writeField());
  await user.keyboard("Half a thought");
  const presses = [
    ["an answer", () => page.writer().answerNode(askNode("ask-1", "open"))],
    ["a change of answer", () => page.writer().changeAnswer(askNode("ask-2", "answered"))],
    ["an option", () => page.writer().pick(askNode("ask-1", "open"), "Yes")],
  ] as const;
  const frames = holdFrames();
  try {
    for (const [name, press] of presses) {
      await act(async () => rowOf("comment-1").focus());
      await act(async () => press());
      act(() => frames.run());
      expect(page.writer().answer, name).toBeDefined();
      expect(document.activeElement, name).toBe(rowOf("comment-1"));
      expect(composerBox().contains(document.activeElement), name).toBe(false);
      expect(composerBox(), name).not.toHaveAttribute("hidden");
      expect(writeField().closest("[hidden]"), name).toBeNull();
      expect(within(composerBox()).getAllByRole("textbox"), name).toEqual([writeField()]);
      expect(targetWords(), name).toBeNull();
      expect(kinds(), name).toHaveLength(2);
      expect(writeField().value, name).toBe("Half a thought");
    }
  } finally {
    frames.release();
  }
});

test.each([
  [
    "a reply",
    (writer: OutlineWriter) => writer.replyTo(BOBS_COMMENT),
    undefined,
    replyingTo("bob", "comment"),
  ],
  [
    "an edit",
    (writer: OutlineWriter) => writer.edit("comment-2", "My own words"),
    undefined,
    targetNamed(CONTROL_LABELS.editing, READER, "comment"),
  ],
  [
    "an answer",
    (writer: OutlineWriter) => writer.answerNode(askNode("ask-1", "open")),
    "ask-1",
    null,
  ],
  [
    "a change of answer",
    (writer: OutlineWriter) => writer.changeAnswer(askNode("ask-2", "answered")),
    "ask-2",
    null,
  ],
  [
    "an option",
    (writer: OutlineWriter) => writer.pick(askNode("ask-1", "open"), "Yes"),
    "ask-1",
    null,
  ],
] as const)(
  "%s started while a quote of a document is open takes the quote's place in the box",
  async (_start, press, askId, target) => {
    const page = renderPage();
    act(() => quoteInto(issueDocumentCommentKey(KEY, true), ["Quoted words"]));
    await waitFor(() => expect(writeField().value).toBe("> Quoted words\n\n"));
    expect(page.writer().documentQuote.active).toBe(true);

    await act(async () => press(page.writer()));

    expect(page.writer().documentQuote.active).toBe(false);
    expect(page.writer().answer?.askId).toBe(askId);
    await waitFor(() => expect(targetWords()).toBe(target));
    expect(writeField().value).toBe("");
  }
);

test("an edit saves the comment's words", async () => {
  const user = userEvent.setup();
  const saveCommentBody = stub(
    spyOn(api, "saveCommentBody").mockResolvedValue({
      blocks: [],
      body: "My better words",
      id: "comment-2",
      indexed: false,
    })
  );
  const page = renderPage();

  await act(async () => rowOf("comment-2").focus());
  await act(async () => page.writer().edit("comment-2", "My own words"));
  const field = within(composerBox()).getByRole<HTMLTextAreaElement>("textbox", {
    name: CONTROL_LABELS.composer_edit,
  });
  await waitFor(() => expect(field).toHaveFocus());
  expect(field.value).toBe("My own words");
  expect(targetWords()).toBe(targetNamed(CONTROL_LABELS.editing, READER, "comment"));
  expect(kinds()).toEqual([]);
  expect(within(composerBox()).getByRole("button", { name: CONTROL_LABELS.save })).toBeTruthy();

  const readsBefore = commentsRead.mock.calls.length;
  await user.keyboard("{Control>}a{/Control}My better words{Enter}");
  await waitFor(() =>
    expect(saveCommentBody).toHaveBeenCalledWith(
      commentBodyRequest("comment-2", { body: "My better words" }, '"0"'),
      keyedAttempt
    )
  );
  await waitFor(() => expect(page.writer().editing).toBeUndefined());
  expect(commentsRead.mock.calls.length).toBeGreaterThan(readsBefore);
  await waitFor(() => expect(focusedRowId()).toBe("comment-2"));
});

test("the outline edit's held comments read survives the viewer's edit event and draws the saved words with their mark", async () => {
  const user = userEvent.setup();
  const saved = commentRecord("comment-2", ALICE, "My better words");
  const first = Promise.withResolvers<CommentWithTrees[]>();
  const landing = Promise.withResolvers<CommentWithTrees[]>();
  const answer = reads.comments.map((comment) => (comment.id === saved.id ? saved : comment));
  const marked = answer.map((comment) =>
    comment.id === saved.id ? { ...comment, edited_at: EDITED_AT } : comment
  );
  commentsRead
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => landing.promise)
    .mockResolvedValue(marked);
  const save = stub(
    spyOn(api, "saveCommentBody").mockResolvedValue({
      blocks: [],
      body: saved.body,
      id: saved.id,
      indexed: false,
    })
  );
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const page = renderPage(
    {},
    (comments) => buildIssueTree({ comments, issue: issueDetails(), viewer: READER }),
    client
  );
  try {
    await editHoldingFrames(page, saved.id, "My own words");
    const field = within(composerBox()).getByRole<HTMLTextAreaElement>("textbox", {
      name: CONTROL_LABELS.composer_edit,
    });
    await user.clear(field);
    await user.paste(saved.body);
    await user.click(within(composerBox()).getByRole("button", { name: CONTROL_LABELS.save }));
    await waitFor(() => expect(commentsRead).toHaveBeenCalledTimes(1));
    expect(save).toHaveBeenCalledWith(
      commentBodyRequest(saved.id, { body: saved.body }, '"0"'),
      keyedAttempt
    );

    expectReadKept(client, ["comments", KEY], correction("comment", saved.id, true), READER);

    expect(commentsRead).toHaveBeenCalledTimes(1);
    await waitFor(() =>
      expect(rowOf(saved.id).querySelector("[data-node-edited]")).toHaveTextContent(
        CONTROL_LABELS.post_edited
      )
    );

    await act(async () => first.resolve(answer));
    await waitFor(() => expect(commentsRead).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(page.writer().editing).toBeUndefined());
    await waitFor(() => expect(rowOf(saved.id)).toHaveTextContent(saved.body));
    expect(rowOf(saved.id).querySelector("[data-node-edited]")).toHaveTextContent(
      CONTROL_LABELS.post_edited
    );
    await act(async () => landing.resolve(marked));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(commentsRead).toHaveBeenCalledTimes(2);
    expect(rowOf(saved.id)).toHaveTextContent(saved.body);
    expect(rowOf(saved.id).querySelector("[data-node-edited]")).toHaveTextContent(
      CONTROL_LABELS.post_edited
    );
  } finally {
    await act(async () => {
      first.resolve(answer);
      landing.resolve(marked);
      cleanup();
    });
    client.clear();
  }
});

refPickerFakeClockTest(
  "two sessions that share a title draw words on screen in the box's picker that tell them apart",
  async () => {
    const user = userOnFakeClock();
    const seen = Date.now();
    const at = { last_activity: new Date(seen).toISOString(), last_seen: seen };
    const twins = [plannerAgent(at), plannerAgent({ ...at, session_id: "planner-session-2" })];
    (api.listAgents as unknown as Mock<typeof api.listAgents>).mockResolvedValue(twins);
    const { client } = renderPage();
    act(() => client.setQueryData(["agents"], twins));
    await user.click(writeField());
    await user.keyboard("@Plan");
    await settleRefPickerSearch();
    expect(searchRead.mock.calls.map(([words]) => words)).not.toContain("Plan");
    const parties = await within(composerBox()).findByRole("listbox", {
      name: BOX_PICKER_NAMES.label,
    });
    const rows = await within(parties).findAllByRole("option", { name: /^Planner/ });
    expect(rows).toHaveLength(2);
    const drawnWords = (element: Element): string => shownText(element).replace(/\s+/g, " ").trim();
    const onScreen = rows.map((row) => {
      const line = document.getElementById(row.getAttribute("aria-describedby") ?? "");
      const described = line === null || line.classList.contains("sr-only") ? "" : drawnWords(line);
      return `${drawnWords(row)} ${described}`.trim();
    });
    expect(
      onScreen[0],
      "the two sessions' rows draw the same words on screen, so a sighted reader cannot tell which session each is"
    ).not.toBe(onScreen[1]);
  }
);

test("the box's list of who a comment is delivered to reads a stopped session by the page's word, never its short address", async () => {
  const user = userEvent.setup();
  renderPage();
  await user.click(writeField());
  await user.paste(
    `${PLANNER_SEED} [@${STOPPED_REVIEWER.title}](dispatch://agent/${STOPPED_REVIEWER.session_id}) [@planner](dispatch://role/planner) status please`
  );
  const mentioned = await within(composerBox()).findByRole("list", {
    name: CONTROL_LABELS.composer_mentioned,
  });
  expect(
    within(mentioned)
      .getAllByRole("listitem")
      .map((item) => item.textContent)
  ).toEqual(["Planner", CONTROL_LABELS.unnamed_author, "planner"]);
});

test("the box's picker names the image of a session nobody titled by the page's word, never its short form", async () => {
  const user = userEvent.setup();
  (
    api.getIssueCollaborators as unknown as Mock<typeof api.getIssueCollaborators>
  ).mockResolvedValue(issueCollaborators({ agents: [UNTITLED_TESTER] }));
  const { client } = renderPage();
  act(() => client.setQueryData(["agents"], [plannerAgent()]));
  await user.click(writeField());
  await user.keyboard("@");
  const parties = await within(composerBox()).findByRole("listbox", {
    name: BOX_PICKER_NAMES.label,
  });
  const agent = await waitFor(() => {
    const found = parties.querySelector(`[data-agent-name="${UNTITLED_TESTER.session_id}"]`);
    if (found === null) throw new Error("the picker draws no row of the tester's role");
    return found;
  });
  const image = agent.closest('[role="img"]');
  const row = agent.closest('[role="option"]');
  expect({
    drawn: row?.textContent ?? "",
    named: image?.getAttribute("aria-label"),
  }).toEqual({
    drawn: `${UNTITLED_ROLE.token}${CONTROL_LABELS.unnamed_author} · ${UNTITLED_ROLE.role} · ${BOX_PICKER_LINES.stopped_role_kept} ${BOX_PICKER_NAMES.kinds.role}`,
    named: CONTROL_LABELS.unnamed_author,
  });
  expect(row).not.toHaveAccessibleName(new RegExp(UNTITLED_ROLE.short, "u"));
});

interface DrawnBoxPage extends BoxPage {
  readonly client: QueryClient;
}

type BoxAim = (page: DrawnBoxPage, user: UserEvent) => Promise<void>;

async function boxStoppedReviewerDetail(aim: BoxAim): Promise<string> {
  const user = userEvent.setup();
  (
    api.getIssueCollaborators as unknown as Mock<typeof api.getIssueCollaborators>
  ).mockResolvedValue(issueCollaborators({ agents: [STOPPED_REVIEWER] }));
  const page = renderPage({}, messageOutline());
  act(() => page.client.setQueryData(["agents"], [plannerAgent()]));
  await aim(page, user);
  await user.click(writeField());
  await user.keyboard("{End}");
  await user.paste(" @");
  const parties = await within(composerBox()).findByRole("listbox", {
    name: BOX_PICKER_NAMES.label,
  });
  const row = await within(parties).findByRole("option", {
    name: new RegExp(STOPPED_ROLE.token, "u"),
  });
  return row.textContent ?? "";
}

for (const [write, aim, words] of [
  ["a comment of the issue", async () => {}, "kept"],
  [
    "a reply to bob's comment",
    async (page) => {
      await act(async () => page.writer().replyTo(BOBS_COMMENT));
      await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
    },
    "kept",
  ],
  [
    "a reply to bob's message in a thread aimed at the planner",
    async (page, user) => {
      act(() => {
        page.client.setQueryData(["comments", KEY], [...reads.comments, plannerThread()]);
      });
      await page.press(user, "message-1", "r");
      await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
    },
    "kept",
  ],
  [
    "a reply to bob's message in a thread aimed at nobody",
    async (page, user) => {
      act(() => {
        page.client.setQueryData(
          ["comments", KEY],
          [...reads.comments, { ...plannerThread(), mentions: [] }]
        );
      });
      await page.press(user, "message-1", "r");
      await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
    },
    "kept",
  ],
  [
    "a question",
    async (_page, user) => {
      await user.click(
        within(composerBox()).getByRole("button", { name: CONTROL_LABELS.composer_question })
      );
      expect(kinds().map((chip) => chip.pressed)).toEqual(["false", "true"]);
    },
    "not told",
  ],
] satisfies readonly (readonly [string, BoxAim, "kept" | "not told"])[]) {
  test(`the box's picker, writing ${write}, says of a role nobody runs that a mention ${words === "kept" ? "waits for its next session" : "tells nobody"}`, async () => {
    const detail = await boxStoppedReviewerDetail(aim);
    if (words === "kept") {
      expect(detail).toContain(
        `${STOPPED_ROLE.role} · not running: a mention waits an hour for it`
      );
      expect(detail).not.toContain("not told");
    } else {
      expect(detail).toContain(`${STOPPED_ROLE.role} · ${BOX_PICKER_LINES.stopped_role}`);
      expect(detail).toContain("not told");
      expect(detail).not.toContain("waits");
    }
  });
}

test("a comment typed in the box is still there after an edit ends", async () => {
  const user = userEvent.setup();
  const page = renderPage();
  await user.click(writeField());
  await user.keyboard("Half a thought");

  await editHoldingFrames(page, "comment-2", "My own words");
  const edit = within(composerBox()).getByRole("textbox", { name: CONTROL_LABELS.composer_edit });
  await waitFor(() => expect(edit).toHaveFocus());
  expect(writeField().closest("[hidden]")).not.toBeNull();
  expect(writeField().value).toBe("Half a thought");
  await user.keyboard("{Escape}");
  await waitFor(() => expect(page.writer().editing).toBeUndefined());
  expect(writeField().closest("[hidden]")).toBeNull();
  expect(writeField().value).toBe("Half a thought");
});

test("under a view a sent write leaves no landing and gives the focus back where it came from", async () => {
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment").mockResolvedValue(
      commentRecord("comment-9", ALICE, "Under the view", { reply_to: "comment-1" })
    )
  );
  const page = renderPage({ viewOn: true });
  expect(composerBox()).toHaveAttribute("hidden");

  const reply = screen.getByRole("button", { name: "Reply" });
  await user.click(reply);
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(composerBox()).not.toHaveAttribute("hidden");
  await user.keyboard("Under the view{Enter}");
  await waitFor(() =>
    expect(createComment).toHaveBeenCalledWith(
      KEY,
      { body: "Under the view", reply_to: "comment-1" },
      keyedAttempt
    )
  );
  await waitFor(() => expect(reply).toHaveFocus());
  expect(page.writer().landing).toBeUndefined();
  expect(page.writer().reply).toBeNull();
  expect(composerBox()).toHaveAttribute("hidden");
});

test("under a view a send leaves the focus where the reader moved during the send", async () => {
  const user = userEvent.setup();
  const sent = Promise.withResolvers<CommentWithTrees>();
  const createComment = stub(spyOn(api, "createComment").mockReturnValue(sent.promise));
  const page = renderPage({ viewOn: true });
  await user.click(screen.getByRole("button", { name: "Reply" }));
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("Under the view{Enter}");
  await waitFor(() => expect(createComment).toHaveBeenCalled());
  const elsewhere = screen.getByRole("button", { name: "Answer" });
  await act(async () => elsewhere.focus());
  expect(elsewhere).toHaveFocus();
  await act(async () => {
    sent.resolve(commentRecord("comment-9", ALICE, "Under the view", { reply_to: "comment-1" }));
  });
  await waitFor(() => expect(composerBox()).toHaveAttribute("hidden"));
  expect(page.writer().reply).toBeNull();
  expect(page.writer().landing).toBeUndefined();
  expect(elsewhere).toHaveFocus();
});

test("a statement's target line names its kind, and its comment carries its words as the quote and lands on its row", async () => {
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment").mockResolvedValue(commentRecord("comment-9", ALICE, "Agreed"))
  );
  const page = renderPage();

  await page.press(user, "spec#b-r1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await waitFor(() => expect(targetWords()).toBe(replyingTo(undefined, "requirement")));
  expect(writeField()).toHaveAttribute("placeholder", CONTROL_LABELS.statement_placeholder);
  expect(kinds()).toEqual([]);

  await user.keyboard("Agreed{Enter}");
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
  const [key, input, bounds] = createComment.mock.calls[0] ?? [];
  expect(key).toBe(KEY);
  expect(bounds).toEqual(keyedAttempt);
  expect(input).toEqual({ anchor: { artifact: "spec", quote: STATEMENT_QUOTE }, body: "Agreed" });
  expect(Object.keys(input?.anchor ?? {}).sort()).toEqual(["artifact", "quote"]);
  await waitFor(() => expect(page.writer().statement).toBeUndefined());
  expect(page.writer().landing).toBeUndefined();
  await waitFor(() => expect(focusedRowId()).toBe("spec#b-r1"));
});

test("a statement's target line names the first author its node lists, and no one where the list is empty", async () => {
  const user = userEvent.setup();
  const words = "The box sits at the foot of the outline.";
  const drawn = outline();
  const authored = node({
    author: BOB,
    id: "spec#b-r2",
    reference: `dispatch://${KEY}/spec#b-r2`,
    source: SPEC_SOURCE,
    statement: true,
    text: words,
    type: "requirement",
  });
  const page = renderPage({}, { ...drawn, children: [...drawn.children, authored] });

  await page.press(user, "spec#b-r2", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "requirement")));
  expect(page.writer().statement?.row).toBe("spec#b-r2");
  expect(targetWords()).not.toContain(words);

  await page.press(user, "spec#b-r1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo(undefined, "requirement")));
  expect(page.writer().statement?.row).toBe("spec#b-r1");
  for (const part of STATEMENT_QUOTE.split(". ")) expect(targetWords()).not.toContain(part);
});

test("a refused comment on a statement keeps its words and its statement, through a Reply elsewhere and a new mount", async () => {
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment")
      .mockRejectedValueOnce(
        new ApiError(400, { code: "INVALID_INPUT", error: "The comment was refused." })
      )
      .mockResolvedValue(commentRecord("comment-9", ALICE, "Agreed"))
  );
  const first = renderPage();
  await first.press(user, "spec#b-r1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("Agreed{Enter}");
  await waitFor(() =>
    expect(within(composerBox()).getByRole("alert")).toHaveTextContent(REFUSED_INPUT)
  );
  const retry = () => within(composerBox()).queryByRole("button", { name: "Retry" });
  expect(retry()).not.toBeNull();

  const named = replyingTo(undefined, "requirement");
  for (const [row, key] of [
    ["comment-1", "r"],
    ["ask-1", "a"],
  ] as const) {
    await first.press(user, row, key);
    if (key === "r") await waitFor(() => expect(writeField()).toHaveFocus());
    else expect(focusedRowId(), `${key} on ${row}`).toBe(row);
    expect(targetWords(), `${key} on ${row}`).toBe(named);
    expect(writeField().value, `${key} on ${row}`).toBe("Agreed");
    expect(first.writer().reply, `${key} on ${row}`).toBeNull();
    expect(first.writer().answer, `${key} on ${row}`).toBeUndefined();
    expect(retry(), `${key} on ${row}`).not.toBeNull();
  }

  first.view.unmount();
  const again = renderPage({}, outline(), first.client);
  await waitFor(() => expect(targetWords()).toBe(named));
  expect(again.writer().statement).toEqual({
    artifact: "spec",
    quote: STATEMENT_QUOTE,
    row: "spec#b-r1",
  });
  expect(writeField().value).toBe("Agreed");
  await user.click(within(composerBox()).getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
  expect(createComment.mock.calls[1]?.[1]).toEqual({
    anchor: { artifact: "spec", quote: STATEMENT_QUOTE },
    body: "Agreed",
  });
  await waitFor(() => expect(again.writer().statement).toBeUndefined());
  expect(again.writer().landing).toBeUndefined();
  await waitFor(() => expect(focusedRowId()).toBe("spec#b-r1"));
});

test("a comment on a statement sent again from a box mounted over its refused send lands on the statement's row", async () => {
  const user = userEvent.setup();
  stub(
    spyOn(api, "createComment")
      .mockRejectedValueOnce(
        new ApiError(400, { code: "INVALID_INPUT", error: "The comment was refused." })
      )
      .mockResolvedValue(commentRecord("comment-9", ALICE, "Agreed"))
  );
  const first = renderPage();
  await first.press(user, "spec#b-r1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("Agreed{Enter}");
  await waitFor(() =>
    expect(within(composerBox()).getByRole("alert")).toHaveTextContent(REFUSED_INPUT)
  );

  first.view.unmount();
  const again = renderPage({}, outline(), first.client);
  await waitFor(() => expect(targetWords()).toBe(replyingTo(undefined, "requirement")));
  expect(writeField().value).toBe("Agreed");
  expect(
    within(composerBox()).getByRole("button", { name: CONTROL_LABELS.send })
  ).not.toHaveAttribute("aria-disabled");

  const scrolled = stub(spyOn(window, "scrollBy").mockImplementation(() => {}));
  stub(
    spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
      this: HTMLElement
    ) {
      return this.dataset.nodeId === "spec#b-r1" ? new DOMRect(0, 2000, 800, 24) : new DOMRect();
    })
  );
  await user.click(within(composerBox()).getByRole("button", { name: CONTROL_LABELS.send }));
  await waitFor(() => expect(again.writer().statement).toBeUndefined());
  expect(again.writer().landing).toBeUndefined();
  await waitFor(() => expect(focusedRowId()).toBe("spec#b-r1"));
  const floor = window.innerHeight - (Number.parseFloat(footHeight()) || 0);
  expect(scrolled).toHaveBeenCalledWith(0, 2024 - floor + 8);
});

test("a statement held twice is refused in the page's words, with no Retry and the draft kept", async () => {
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment").mockRejectedValue(
      new ApiError(409, {
        code: "TARGET_AMBIGUOUS",
        error: `"${STATEMENT_QUOTE}" matches 2 places; pass a zero-based occurrence, or quote more of the surrounding text`,
      })
    )
  );
  const page = renderPage();
  await page.press(user, "spec#b-r1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("Agreed{Enter}");
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
  const alert = await within(composerBox()).findByRole("alert");
  expect(alert).toHaveTextContent(ANSWER_LINES.statement_twice);
  expect(alert.textContent).not.toContain("occurrence");
  expect(within(composerBox()).queryByRole("button", { name: "Retry" })).toBeNull();
  expect(writeField().value).toBe("Agreed");
  expect(targetWords()).toBe(replyingTo(undefined, "requirement"));
});

test("a refused statement let go with the target line's control frees a Reply", async () => {
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment").mockRejectedValue(
      new ApiError(409, {
        code: "TARGET_AMBIGUOUS",
        error: `"${STATEMENT_QUOTE}" matches 2 places; pass a zero-based occurrence, or quote more of the surrounding text`,
      })
    )
  );
  const page = renderPage();
  await page.press(user, "spec#b-r1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("Agreed{Enter}");
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
  expect(await within(composerBox()).findByRole("alert")).toHaveTextContent(
    ANSWER_LINES.statement_twice
  );

  await user.click(
    within(composerBox()).getByRole("button", { name: CONTROL_LABELS.write_on_issue })
  );
  await waitFor(() => expect(targetWords()).toBeNull());
  expect(page.writer().statement).toBeUndefined();

  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(page.writer().reply?.id).toBe("comment-1");
  expect(page.writer().statement).toBeUndefined();
  expect(writeField().value).toBe("Agreed");

  const held = heldSends(page.client).get(["issue-composer", KEY]);
  expect(held?.status).toBe("refused");
  expect(held?.request.statement).toBeUndefined();
});

test("r on a statement keeps the box on a refused reply, and the send carries the reply", async () => {
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment")
      .mockRejectedValueOnce(
        new ApiError(400, { code: "INVALID_INPUT", error: "The reply was refused." })
      )
      .mockResolvedValue(
        commentRecord("comment-9", ALICE, "My reply to bob", { reply_to: "comment-1" })
      )
  );
  const page = renderPage();
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("My reply to bob{Enter}");
  await waitFor(() =>
    expect(within(composerBox()).getByRole("alert")).toHaveTextContent(REFUSED_INPUT)
  );

  await page.press(user, "spec#b-r1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(targetWords()).toBe(replyingTo("bob", "comment"));
  expect(page.writer().reply?.id).toBe("comment-1");
  expect(page.writer().statement).toBeUndefined();
  expect(writeField().value).toBe("My reply to bob");

  await user.keyboard("{Enter}");
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
  expect(createComment.mock.calls[1]?.[1]).toEqual({
    body: "My reply to bob",
    reply_to: "comment-1",
  });
});

type DrawnPage = Pick<BoxPage, "press" | "writer">;

async function refuseReply(user: UserEvent, page: DrawnPage): Promise<void> {
  stub(
    spyOn(api, "createComment").mockRejectedValue(
      new ApiError(400, { code: "INVALID_INPUT", error: "The reply was refused." })
    )
  );
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("My reply to bob{Enter}");
  await waitFor(() =>
    expect(within(composerBox()).getByRole("alert")).toHaveTextContent(REFUSED_INPUT)
  );
}

async function onRefusedReply(page: DrawnPage): Promise<void> {
  expect(targetWords()).toBe(replyingTo("bob", "comment"));
  expect(page.writer().answer).toBeUndefined();
  expect(page.writer().editing).toBeUndefined();
  expect(page.writer().reply?.id).toBe("comment-1");
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(writeField().value).toBe("My reply to bob");
}

test("an Edit keeps the box on a refused reply", async () => {
  const user = userEvent.setup();
  const page = renderPage();
  await refuseReply(user, page);
  await act(async () => page.writer().edit("comment-2", "My own words"));
  await onRefusedReply(page);
});

test("the issue's own Reply keeps the box on a refused reply", async () => {
  const user = userEvent.setup();
  const page = renderPage();
  await refuseReply(user, page);
  await act(async () => rowOf("comment-2").focus());
  await act(async () => page.writer().writeOnIssue());
  await onRefusedReply(page);
  const held = heldSends(page.client).get(["issue-composer", KEY]);
  expect(held?.status).toBe("refused");
  expect(held?.request.replyTo?.id).toBe("comment-1");
});

test("the issue's own Reply keeps the box on a refused comment on a statement", async () => {
  const user = userEvent.setup();
  stub(
    spyOn(api, "createComment").mockRejectedValue(
      new ApiError(400, { code: "INVALID_INPUT", error: "The comment was refused." })
    )
  );
  const page = renderPage();
  await page.press(user, "spec#b-r1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("Agreed{Enter}");
  await waitFor(() =>
    expect(within(composerBox()).getByRole("alert")).toHaveTextContent(REFUSED_INPUT)
  );
  await act(async () => rowOf("comment-2").focus());
  await act(async () => page.writer().writeOnIssue());
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(targetWords()).toBe(replyingTo(undefined, "requirement"));
  expect(writeField().value).toBe("Agreed");
  expect(page.writer().statement?.quote).toBe(STATEMENT_QUOTE);
  expect(heldSends(page.client).get(["issue-composer", KEY])?.request.statement).toEqual({
    artifact: "spec",
    quote: STATEMENT_QUOTE,
    row: "spec#b-r1",
  });
});

test("a refused reply let go with the target line's control frees a Reply on another row", async () => {
  const user = userEvent.setup();
  const page = renderPage();
  await refuseReply(user, page);

  await user.click(
    within(composerBox()).getByRole("button", { name: CONTROL_LABELS.write_on_issue })
  );
  await waitFor(() => expect(targetWords()).toBeNull());

  await page.press(user, "ask-2", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("carol", "ask")));
  expect(page.writer().reply?.id).toBe("ask-2");
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(writeField().value).toBe("My reply to bob");

  const held = heldSends(page.client).get(["issue-composer", KEY]);
  expect(held?.status).toBe("refused");
  expect(held?.request.replyTo).toBeNull();
});

test("a stopped reply let go with the target line's control is sent under a new key", async () => {
  const user = userEvent.setup();
  let down = true;
  const createComment = stub(
    spyOn(api, "createComment").mockImplementation(async (_issue, input) => {
      if (down) throw new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
      return commentRecord("comment-9", ALICE, input.body ?? "");
    })
  );
  const page = renderPage();
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("My reply to bob");

  jest.useFakeTimers();
  const clocked = userOnFakeClock();
  try {
    await clocked.keyboard("{Enter}");
    await jump(SEND_DEADLINE_MS);
    await clocked.click(within(composerBox()).getByRole("button", { name: "Stop trying" }));
    await jump(0);
    expect(heldSends(page.client).get(["issue-composer", KEY])?.status).toBe("refused");
    const tried = createComment.mock.calls.length;
    expect(tried).toBeGreaterThan(0);
    down = false;

    await clocked.click(
      within(composerBox()).getByRole("button", { name: CONTROL_LABELS.write_on_issue })
    );
    expect(targetWords()).toBeNull();
    await clocked.click(writeField());
    await clocked.keyboard("{Enter}");
    await jump(0);
    expect(createComment).toHaveBeenCalledTimes(tried + 1);
    const [, comment, bounds] = createComment.mock.calls[tried] ?? [];
    expect(comment).toEqual({ body: "My reply to bob" });
    expect(bounds?.key).toBeDefined();
    expect(bounds?.key).not.toBe(createComment.mock.calls[0]?.[2]?.key);
  } finally {
    realClock();
  }
});

test("a reply that lost its answer and was then refused before Dispatch read its key says that it may have been posted, also once it is let go", async () => {
  const user = userEvent.setup();
  stub(
    spyOn(api, "createComment").mockImplementation(
      lostThenRefused("/api/v1/issues/CORE-1/comments")
    )
  );
  const page = renderPage();
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("My reply to bob");

  jest.useFakeTimers();
  const clocked = userOnFakeClock();
  const alert = () => within(composerBox()).getByRole("alert").textContent;
  try {
    await clocked.keyboard("{Enter}");
    await tick(2_000);
    expect(alert()).toStartWith(
      `${COMPOSER_ANSWER_WORDS.stopped.doubted} Dispatch's last answer: "This attempt was forbidden".`
    );
    await clocked.click(
      within(composerBox()).getByRole("button", { name: CONTROL_LABELS.write_on_issue })
    );
    await tick(0);
    expect(alert()).toStartWith(COMPOSER_ANSWER_WORDS.stopped.moved.comment.before);
  } finally {
    realClock();
  }
});

test("a reply open when its comment is deleted is refused before Send, and a press sends nothing", async () => {
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment").mockResolvedValue(commentRecord("comment-9", ALICE, "Ship it."))
  );
  const page = renderPage();
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("Ship it.");

  const deletedAt = "2026-11-05T12:00:00Z";
  reads.comments = [
    commentRecord("comment-1", BOB, "", { deleted_at: deletedAt, deleted_by: BOB }),
    commentRecord("comment-2", ALICE, "My own words"),
  ];
  const drawn = outline();
  page.redrawOutline({
    ...drawn,
    children: drawn.children.map((child) =>
      child.id === "comment-1"
        ? { ...child, deletedAt, deletedBy: BOB, text: `Deleted by bob · ${deletedAt}` }
        : child
    ),
  });
  await act(() => page.client.invalidateQueries({ queryKey: ["comments", KEY] }));

  const refused = COMPOSER_ANSWER_WORDS.deleted_reply.comment;
  expect(refused).toContain(`press ${CONTROL_LABELS.write_on_issue} `);
  const line = await within(composerBox()).findByText(refused);
  const send = within(composerBox()).getByRole("button", { name: CONTROL_LABELS.send });
  expect({
    describedBy: send.getAttribute("aria-describedby"),
    disabled: send.getAttribute("aria-disabled"),
    offScreen: line.closest(".sr-only") !== null,
  }).toEqual({ describedBy: line.id, disabled: "true", offScreen: false });

  await user.click(send);
  await user.click(writeField());
  await user.keyboard("{Enter}");
  for (let turns = 0; turns < 100; turns += 1) await act(realTurn);
  expect(createComment).not.toHaveBeenCalled();
  expect(writeField().value).toBe("Ship it.");
  expect(targetWords()).toBe(replyingTo("bob", "comment"));
});

test("Send's reason drawn after a press goes when the box moves to another target", async () => {
  const user = userEvent.setup();
  const { empty } = COMPOSER_ANSWER_WORDS.send_refusals;
  const send = () => within(composerBox()).getByRole("button", { name: CONTROL_LABELS.send });
  const page = renderPage();
  await user.click(send());
  await waitFor(() => expect(shownText(composerBox())).toContain(empty));
  expect(send()).toHaveAccessibleDescription(empty);

  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
  await waitFor(() => expect(writeField()).toHaveFocus());
  expect(send()).toHaveAccessibleDescription(empty);
  expect(shownText(composerBox())).not.toContain(empty);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(targetWords()).toBeNull());
  expect(send()).toHaveAccessibleDescription(empty);
  expect(shownText(composerBox())).not.toContain(empty);

  await user.click(send());
  await waitFor(() => expect(shownText(composerBox())).toContain(empty));
  expect(send()).toHaveAccessibleDescription(empty);

  await editHoldingFrames(page, "comment-2", "My own words");
  await waitFor(() =>
    expect(
      within(composerBox()).getByRole("textbox", { name: CONTROL_LABELS.composer_edit })
    ).toHaveFocus()
  );
  await user.keyboard("{Escape}");
  await waitFor(() => expect(page.writer().editing).toBeUndefined());
  expect(send()).toHaveAccessibleDescription(empty);
  expect(shownText(composerBox())).not.toContain(empty);
});

test("the target line names the entry by its author and its kind, and draws none of its words", async () => {
  const user = userEvent.setup();
  const page = renderPage({}, messageOutline());
  for (const { author, kind, row, words } of [
    { author: "bob", kind: "comment", row: "comment-1", words: "Earlier words" },
    { author: "bob", kind: "comment", row: "message-1", words: "A message" },
    { author: "carol", kind: "ask", row: "ask-1", words: "Question ask-1?" },
  ] as const) {
    await page.press(user, row, "r");
    await waitFor(() => expect(targetWords(), row).toBe(replyingTo(author, kind)));
    expect(page.writer().reply?.id, row).toBe(row);
    expect(targetWords(), row).not.toContain(words);
  }
});

test("the target line names a person who acted through a session as the page names an author", async () => {
  const user = userEvent.setup();
  const through: Actor = { act: { session: PLANNER.id }, id: "bob", kind: "user" };
  const words = "Written through the planner";
  reads.comments.push(commentRecord("comment-4", through, words));
  const root = outline();
  const drawn = { ...root, children: [...root.children, commentNode("comment-4", through, words)] };
  const page = renderPage({}, drawn);
  await page.press(user, "comment-4", "r");
  await waitFor(() =>
    expect(targetWords()).toBe(
      replyingTo(`bob, acting through ${AUTHOR_KIND_WORDS.agent}`, "comment")
    )
  );
  expect(page.writer().reply?.id).toBe("comment-4");
});

test("the target line names an agent's state mark in the page's words, in each state", async () => {
  const user = userEvent.setup();
  const page = renderWithPlannerComment();
  await replyToPlanner(user, page);
  const markIn = async (state: string) => {
    const mark = await waitFor(() => {
      const found = composerBox().querySelector(
        `[data-composer-target] [data-agent-state="${state}"] [role="img"]`
      );
      if (found === null) throw new Error(`the target line draws no ${state} agent`);
      return found;
    });
    return mark.getAttribute("aria-label");
  };
  const named: Record<string, string | null> = {};
  for (const [state, agents] of [
    ["running", [plannerAgent()]],
    ["unresponsive", [plannerAgent({ state: "unresponsive" })]],
    ["not-running", []],
  ] as const) {
    await listen(page.client, agents);
    named[state] = await markIn(state);
  }
  (api.listAgentStates as unknown as Mock<typeof api.listAgentStates>).mockRejectedValue(
    new ApiError(502, { code: "ENVOY_UNREACHABLE", error: "Envoy listener unreachable" })
  );
  await act(() => page.client.refetchQueries({ queryKey: ["agent-states"] }));
  named.unknown = await markIn("unknown");
  const { agent_running, agent_seen, agent_unresponsive_note } = CONTROL_LABELS;
  expect(named).toEqual({
    "not-running": CONTROL_LABELS.not_running,
    running: agent_running,
    unknown: CONTROL_LABELS.unchecked,
    unresponsive: `${CONTROL_LABELS.unresponsive}${agent_seen}${JUST_NOW}${agent_unresponsive_note}`,
  });
});

function hour(hours: number): string {
  return `2026-11-05T${String(hours).padStart(2, "0")}:00:00Z`;
}

function madeAt(made: TreeNode, at: string): TreeNode {
  return { ...made, at };
}

function timedOutline(...later: TreeNode[]): TreeNode {
  return node({
    children: [
      madeAt(commentNode("comment-1", BOB, "Earlier words"), hour(1)),
      madeAt(commentNode("comment-2", ALICE, "My own words"), hour(2)),
      statementNode(),
      ...later,
    ],
    id: KEY,
    type: "issue",
  });
}

function questionOutline(ask: Partial<TreeNode>, ...later: TreeNode[]): TreeNode {
  return node({
    children: [
      { ...madeAt(askNode("ask-1", "open"), hour(1)), waiting: true, ...ask },
      madeAt(commentNode("comment-2", ALICE, "My own words"), hour(2)),
      ...later,
    ],
    id: KEY,
    type: "issue",
  });
}

interface DrawnPoint {
  readonly current: readonly string[];
  readonly marks: readonly string[];
}

function drawnPoint(): DrawnPoint {
  const rows = [...document.querySelectorAll<HTMLElement>("[data-node-row]")];
  return {
    current: rows
      .filter((row) => row.hasAttribute("aria-current"))
      .map((row) => `${row.dataset.nodeId} ${row.getAttribute("aria-current")}`),
    marks: rows
      .filter((row) => row.dataset.currentPoint !== undefined)
      .map((row) => `${row.dataset.nodeId} ${row.dataset.currentPoint}`),
  };
}

function pointOn(nodeId: string): DrawnPoint {
  return { current: [`${nodeId} location`], marks: [`${nodeId} here`] };
}

test("the current point follows the box's target as it is set and ended", async () => {
  const user = userEvent.setup();
  const page = renderPage({}, timedOutline());
  expect(drawnPoint()).toEqual(pointOn("comment-2"));

  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "comment")));
  expect(drawnPoint()).toEqual(pointOn("comment-1"));
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("{Escape}");
  await waitFor(() => expect(targetWords()).toBeNull());
  expect(drawnPoint()).toEqual(pointOn("comment-2"));

  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(drawnPoint()).toEqual(pointOn("comment-1")));
  await user.click(
    within(composerBox()).getByRole("button", { name: CONTROL_LABELS.write_on_issue })
  );
  await waitFor(() => expect(targetWords()).toBeNull());
  expect(drawnPoint()).toEqual(pointOn("comment-2"));
});

test("a new act landing moves the current point to it, and the mark takes no focus", async () => {
  const page = renderPage({}, timedOutline());
  expect(drawnPoint()).toEqual(pointOn("comment-2"));
  await act(async () => rowOf("comment-1").focus());
  const focused = document.activeElement;
  expect(focused).toBe(rowOf("comment-1"));

  page.redrawOutline(timedOutline(madeAt(commentNode("comment-3", BOB, "Newer words"), hour(3))));
  await waitFor(() => expect(drawnPoint()).toEqual(pointOn("comment-3")));
  expect(document.activeElement).toBe(focused);
  expect(rowOf("comment-3")).toHaveAttribute("tabindex", "-1");
});

test("the current point is the question that waits on the reader, then the newest act once it is answered", async () => {
  const page = renderPage({}, questionOutline({}));
  expect(drawnPoint()).toEqual(pointOn("ask-1"));

  const answered: Partial<TreeNode> = {
    answer: { at: hour(3), by: BOB, selected: ["No"], text: "Not yet" },
    question: false,
    state: "answered",
    waiting: false,
  };
  page.redrawOutline(questionOutline(answered));
  await waitFor(() => expect(rowOf("ask-1")).toHaveAttribute("data-node-state", "answered"));
  expect(drawnPoint()).toEqual(pointOn("ask-1"));

  page.redrawOutline(
    questionOutline(answered, madeAt(commentNode("comment-3", BOB, "Newer words"), hour(4)))
  );
  await waitFor(() => expect(drawnPoint()).toEqual(pointOn("comment-3")));
});

const STOPPED_ROLE = {
  role: "reviewer",
  title: "Old reviewer",
  token: "legion-p-core-1-reviewer",
} as const;
const STOPPED_REVIEWER: IssueCollaboratorAgent = {
  kind: "session",
  last_at: null,
  legion: {
    replaced_at: null,
    replaced_by: null,
    role: STOPPED_ROLE.role,
    role_token: STOPPED_ROLE.token,
    started_at: "2026-10-26T02:00:00Z",
  },
  reasons: [],
  session_id: "old-reviewer",
  title: STOPPED_ROLE.title,
};

const UNTITLED_ROLE = {
  role: "tester",
  short: "session:untitled…",
  token: "legion-p-core-1-tester",
} as const;
const UNTITLED_TESTER: IssueCollaboratorAgent = {
  kind: "session",
  last_at: null,
  legion: {
    replaced_at: null,
    replaced_by: null,
    role: UNTITLED_ROLE.role,
    role_token: UNTITLED_ROLE.token,
    started_at: "2026-10-26T03:00:00Z",
  },
  reasons: [],
  session_id: "untitled-tester",
  title: null,
};

const JUST_NOW = "just now";

const wholePageAsk = askRecord("ask-1", { waiting_on: "human", waiting_on_person: "alice" });

const questionRow = () => waitFor(() => rowOf("ask-1"));

const PAGE_REREADS = {
  "a hand-on in Details": async (user) => {
    const row = await questionRow();
    act(() => row.focus());
    const picker = await screen.findByRole("button", { name: /^Hand this question to/ });
    await pressFromKeys(user, picker);
    await user.keyboard("bob{Enter}");
  },
  "the dashboard's Answer": async (user) => {
    const card = within(await screen.findByTestId("dashboard-item-question-ask-1"));
    await user.click(await card.findByRole("radio", { name: /Yes/ }));
    await pressFromKeys(user, card.getByRole("button", { name: "Answer" }));
  },
  "a question row's reply": async (user) => {
    const row = await questionRow();
    act(() => row.focus());
    await user.keyboard("r");
    await user.type(writeField(), "Because.");
    const send = within(composerBox()).getByRole("button", { name: CONTROL_LABELS.send });
    await pressFromKeys(user, send);
  },
  "the box's Send": async (user) => {
    await questionRow();
    await user.type(writeField(), "Because.");
    const send = within(composerBox()).getByRole("button", { name: CONTROL_LABELS.send });
    await pressFromKeys(user, send);
  },
  "the box, sent from its field": async (user) => {
    await questionRow();
    await user.type(writeField(), "Because.");
    await user.keyboard("{Control>}{Enter}{/Control}");
  },
} satisfies Record<string, (user: UserEvent) => Promise<void>>;

test.each(Object.keys(PAGE_REREADS) as (keyof typeof PAGE_REREADS)[])(
  "%s hands the focus to the error's Back to inbox when Dispatch refuses the issue's read after it",
  async (control) => {
    const user = userEvent.setup();
    const whole = openWholePage("the new issue page", {
      address: presetPath(
        "CORE-1",
        control === "the dashboard's Answer" ? "dashboard" : "conversation"
      ),
      asks: [wholePageAsk],
      of: { ...issueDetails(), artifacts: [] },
    });
    const landing = heldLanding(() => whole.holdRereads("page"));
    const writes = [
      spyOn(api, "listUsers").mockResolvedValue([{ login: "alice" }, { login: "bob" }]),
      spyOn(api, "createComment").mockImplementation(() =>
        landing.answer(commentRecord("comment-3", ALICE, "Because."))
      ),
      answerAskAnswers().mockImplementation(() =>
        landing.answer({ ...wholePageAsk, state: "answered" })
      ),
      answerAskHandOns().mockImplementation((_id, { asked_of }) =>
        landing.answer({ ...wholePageAsk, asked_of })
      ),
    ];
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      await PAGE_REREADS[control](user);
      await landing.land();
      await whole.refuseRereads(404);
      const error = await screen.findByRole("link", { name: "Back to inbox" });
      await afterFrameAndTasks();
      expect(focusAt(error, "Back to inbox")).toBe("Back to inbox");
    } finally {
      whole.restore();
      stopFocusFixup();
      for (const write of writes) write.mockRestore();
    }
  }
);

test("a file pasted in the box that lost its answer and was then refused says that it may be stored, also after its Retry is stopped", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const path = `/api/v1/issues/${KEY}/artifacts`;
  const uploadArtifact = uploadLostThenRefused(path);
  const { client } = renderPage();
  const alert = () => within(composerBox()).getByRole("alert");

  try {
    fireEvent.paste(writeField(), { clipboardData: { files: [new File(["b"], "chart.png")] } });
    await untilUploadRefused(uploadArtifact);
    expect(alert().textContent).toStartWith(
      `${COMPOSER_ANSWER_WORDS.upload.stopped.doubted} Dispatch's last answer: "This attempt was forbidden".`
    );

    uploadArtifact.mockRejectedValue(new NetworkError(path, new TypeError("Failed to fetch")));
    await user.click(within(alert()).getByRole("button"));
    await untilAttempted(uploadArtifact, 3);
    await stopTheLateWrite(client);
    expect(alert().textContent).toStartWith(COMPOSER_ANSWER_WORDS.upload.stopped.doubted);
  } finally {
    uploadArtifact.mockRestore();
    realClock();
  }
});

test.each([
  { current: undefined, was: "deleted" },
  { current: { document: "sha256:live", version: 2 }, was: "changed" },
])(
  "a file pasted in the box over a document that was $was meanwhile says how to upload it",
  async ({ current, was }) => {
    const { gone, refused } = COMPOSER_ANSWER_WORDS.upload;
    const moved = { code: "PRECONDITION_FAILED", current, error: "the document moved" };
    const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(new ApiError(409, moved));
    renderPage();

    try {
      fireEvent.paste(writeField(), { clipboardData: { files: [new File(["b"], "chart.png")] } });
      const alert = await within(composerBox()).findByRole("alert");
      expect(alert.textContent).toStartWith(was === "deleted" ? gone : refused.PRECONDITION_FAILED);
    } finally {
      uploadArtifact.mockRestore();
    }
  }
);
