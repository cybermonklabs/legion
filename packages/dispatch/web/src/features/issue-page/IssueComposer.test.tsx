import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts";
import { turn as realTurn } from "@legion/test-fixtures/fake-clock";
import { QueryClient } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a paste of a file into the box, which user-event's paste cannot carry
import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";
import { correction, EDITED_AT, expectReadKept } from "../../__tests__/correction-feed";
import {
  endAsAReload,
  newQueryClient,
  signedInAsReader,
} from "../../__tests__/draft-matrix-fixture";
import { jump, realClock } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerRegistry, seedChunk } from "../../__tests__/registry-states";
import { issueCollaborators, plannerAgent, searchResponse } from "../../__tests__/search-fixture";
import { shownText } from "../../__tests__/shown-text";
import { stopTheLateWrite, untilAttempted } from "../../__tests__/stop-late-write";
import { test } from "../../__tests__/unmounting-test";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, commentBodyRequest } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  Actor,
  Agent,
  CommentWithTrees,
  IssueAskRow,
  IssueCollaboratorAgent,
  IssueDetails,
  MessageRead,
  SearchResult,
} from "../../api/types";
import {
  pageFailedText,
  pagePathRing,
  pagePathRingFolded,
  pagePointRing,
} from "../../theme/classes";
import { pageMutedText } from "../../theme/shell-classes";
import type { UploadResult } from "../artifacts/ArtifactUpload";
import { composerNameOf } from "../conversation/composer-names";
import { heldSends } from "../conversation/held-sends";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { agentsQuery } from "../refs/agent-registry";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { parseIssuePath } from "../refs/page-routes";
import { settleRefPickerSearch } from "../refs/ref-picker-fixture";
import { relativeTimeLabel } from "../refs/relative-time";
import { nodeRouteFromHref, shortForm } from "../refs/routes";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { KEY_HOURS } from "../writes/write-words";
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
  messageNode,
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
  STOPPED_IN_BOX,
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
import { AUTHOR_TEXT_ATTRIBUTE } from "./page-structure";
import {
  ANSWER_LINES,
  ANSWER_PHRASES,
  AUTHOR_KIND_WORDS,
  BOX_PICKER_LINES,
  BOX_PICKER_NAMES,
  COMPOSER_ANSWER_WORDS,
  CONTROL_LABELS,
  UNASKED_SOURCES,
} from "./page-words";
import { offPageColours } from "./shared-controls-fixture";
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

function kinds(): { kind: string | undefined; name: string | null; pressed: string | null }[] {
  return [...composerBox().querySelectorAll<HTMLElement>("[data-composer-kind]")]
    .filter((chip) => chip.closest("[hidden]") === null)
    .map((chip) => ({
      kind: chip.dataset.composerKind,
      name: chip.querySelector("[data-page-chrome]")?.textContent ?? null,
      pressed: chip.getAttribute("aria-pressed"),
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
    { kind: "comment", name: CONTROL_LABELS.composer_comment, pressed: "true" },
    { kind: "ask", name: CONTROL_LABELS.composer_question, pressed: "false" },
  ]);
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
  await act(async () => {
    out.resolve(commentRecord("comment-9", ALICE, "Sent at rest"));
    await new Promise((resolve) => setTimeout(resolve, 0));
  });
  await waitFor(() => expect(composerBox()).toHaveAttribute("hidden"));
});

test("the kept lines name the Reply and the write-on-issue control by the words those controls draw", () => {
  expect(ANSWER_LINES.kept_on_issue).toContain(CONTROL_LABELS.write_on_issue);
  expect(ANSWER_LINES.kept_on_statement).toContain(`press ${CONTROL_LABELS.reply} `);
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
  return { ...root, children: [...root.children, messageNode("message-1", BOB, "A message")] };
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
    kept: keptReplyLine("bob", "message"),
    lead: goneLead("message", "bob"),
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
    aimed: [KEPT_FOR_STATEMENT, keptReplyLine("bob", "message"), KEPT_FOR_STATEMENT],
    back: {
      field: "On the first statement",
      kept: [keptReplyLine("bob", "message"), KEPT_FOR_STATEMENT],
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

test("the look keeps the targets off screen, and a picker row has no title", async () => {
  const user = userEvent.setup();
  const hit: SearchResult = {
    href: "/issues/CORE-2/comments/comment-7",
    id: "comment-7",
    kind: "comment",
    owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
    rank: 0.1,
    snippet: "The relay drops a reply",
  };
  searchRead.mockResolvedValue(searchResponse([hit]));
  renderPage();
  const field = writeField();
  expect(field).not.toHaveAttribute("aria-describedby");

  await user.click(field);
  await user.paste(`${PLANNER_MENTION} `);
  const targets = within(composerBox()).getByRole("list", {
    name: CONTROL_LABELS.composer_mentioned,
  });
  expect(targets).toHaveClass("sr-only");
  expect(targets.textContent).toBe("Planner");

  await user.keyboard("[[[[relay");
  const list = await within(composerBox()).findByRole("listbox", { name: BOX_PICKER_NAMES.label });
  const row = await within(list).findByRole("option", { name: /The relay drops a reply/ });
  const route = nodeRouteFromHref(hit.href);
  if (route === undefined) throw new Error("the hit names no address");
  expect(within(row).getByText(shortForm(route))).toBeInTheDocument();
  expect(list.querySelectorAll("[title]")).toHaveLength(0);
  expect(list.querySelectorAll("svg title")).toHaveLength(0);

  await user.keyboard(" @Plan");
  await settleRefPickerSearch();
  expect(searchRead.mock.calls.map(([words]) => words)).not.toContain("Plan");
  const parties = await within(composerBox()).findByRole("listbox", {
    name: BOX_PICKER_NAMES.label,
  });
  const session = await within(parties).findByRole("option", { name: /^Planner/ });
  expect(parties.querySelectorAll("[title]")).toHaveLength(0);
  expect(parties.querySelectorAll("svg title")).toHaveLength(0);
  expect(session).toHaveAccessibleDescription(PLANNER.id);
  expect(session).not.toHaveAccessibleName(new RegExp(PLANNER.id));
  const line = within(session).getByText(PLANNER.id);
  expect(line).not.toHaveClass("sr-only");
  expect(line).toHaveAttribute("aria-hidden", "true");
});

test("two sessions that share a title draw words on screen in the box's picker that tell them apart", async () => {
  const user = userEvent.setup();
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
});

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
        page.client.setQueryData(["issue-messages", KEY], [plannerThread()]);
      });
      await page.press(user, "message-1", "r");
      await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "message")));
    },
    "not told",
  ],
  [
    "a reply to bob's message in a thread aimed at nobody",
    async (page, user) => {
      act(() => {
        page.client.setQueryData(
          ["issue-messages", KEY],
          [{ ...plannerThread(), message: { ...plannerThread().message, target: null } }]
        );
      });
      await page.press(user, "message-1", "r");
      await waitFor(() => expect(targetWords()).toBe(replyingTo("bob", "message")));
    },
    "not told",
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

test("the box sets the foot height while drawn and removes it while hidden", async () => {
  const page = renderPage({ viewOn: true });
  const section = composerBox();
  expect(section).toHaveAttribute("hidden");
  expect(footHeight()).toBe("");

  let reach = 58;
  section.getBoundingClientRect = () => new DOMRect(0, window.innerHeight - reach, 1000, reach);
  page.redraw({});
  expect(section).not.toHaveAttribute("hidden");
  expect(footHeight()).toBe("58px");
  reach = 96;
  act(() => {
    window.dispatchEvent(new Event("resize"));
  });
  expect(footHeight()).toBe("96px");

  page.redraw({ viewOn: true });
  expect(section).toHaveAttribute("hidden");
  expect(footHeight()).toBe("");
  await act(async () => page.writer().replyTo(BOBS_COMMENT));
  await waitFor(() => expect(section).not.toHaveAttribute("hidden"));
  expect(footHeight()).toBe("96px");
  await act(async () => page.writer().clear());
  expect(section).toHaveAttribute("hidden");
  expect(footHeight()).toBe("");
});

test("the box publishes its own height while it stands above the screen's foot", () => {
  const page = renderPage({ viewOn: true });
  const section = composerBox();
  section.getBoundingClientRect = () => new DOMRect(0, window.innerHeight - 69, 1000, 54);
  page.redraw({});
  expect(section).not.toHaveAttribute("hidden");
  expect(footHeight()).toBe("54px");
});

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
    { author: "bob", kind: "message", row: "message-1", words: "A message" },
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

function dashboardColours(element: Element): string[] {
  return offPageColours("the composer", [element, ...element.querySelectorAll("*")]).offenders;
}

test("the box draws an upload's lines and a late send's in the page's colours", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let refuseUpload: ((refusal: ApiError) => void) | undefined;
  stub(
    spyOn(api, "uploadArtifact")
      .mockImplementationOnce(() => {
        const { promise, reject } = Promise.withResolvers<UploadResult>();
        refuseUpload = reject;
        return promise;
      })
      .mockRejectedValueOnce(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }))
  );
  const answer = Promise.withResolvers<CommentWithTrees>();
  const createComment = stub(spyOn(api, "createComment").mockReturnValueOnce(answer.promise));
  try {
    renderPage();
    await user.click(writeField());
    const file = new File(["# Notes"], "notes.md", { type: "text/markdown" });
    // user-event's paste carries text, never files.
    fireEvent.paste(writeField(), { clipboardData: { files: [file] } });

    const uploading = await within(composerBox()).findByText(ANSWER_LINES.uploading, {
      selector: '[role="status"]',
    });
    expect(dashboardColours(uploading)).toEqual([]);
    expect(uploading).toHaveClass(pageMutedText);

    await waitFor(() => expect(refuseUpload).toBeDefined());
    await act(async () =>
      refuseUpload?.(
        new ApiError(400, { code: "INVALID_INPUT", error: "The file is not allowed." })
      )
    );
    const refused = (
      await within(composerBox()).findByText(COMPOSER_ANSWER_WORDS.upload.other)
    ).closest('[role="alert"]');
    if (refused === null) throw new Error("the box drew the upload's refusal as no alert");
    expect(dashboardColours(refused)).toEqual([]);
    expect(refused).toHaveClass(pageFailedText);
    await user.click(within(refused as HTMLElement).getByRole("button", { name: "Retry" }));
    expect(writeField()).toHaveFocus();

    const unanswered = await within(composerBox()).findByTestId("landed-without-answer");
    expect(unanswered.textContent).toBe(ANSWER_LINES.uploaded_unanswered);
    expect(dashboardColours(unanswered)).toEqual([]);
    expect(unanswered).toHaveClass(pageMutedText);

    await user.keyboard("Agreed{Enter}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await jump(SEND_DEADLINE_MS);
    const late = within(composerBox()).getByText(COMPOSER_ANSWER_WORDS.late);
    expect(late).toHaveClass(pageMutedText);
    const lateLine = late.parentElement;
    if (lateLine === null) throw new Error("the box drew the late line alone");
    expect(dashboardColours(lateLine)).toEqual([]);
    expect(within(lateLine).getByRole("button", { name: "Stop trying" })).toHaveClass(
      pageMutedText
    );

    await act(async () => answer.resolve(commentRecord("comment-9", ALICE, "Agreed")));
    await waitFor(() => expect(writeField().value).toBe(""));
  } finally {
    realClock();
  }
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

function branchOutline(): TreeNode {
  const answer = madeAt(commentNode("comment-1b", ALICE, "My answer to it"), hour(3));
  const reply = madeAt(commentNode("comment-1a", BOB, "A reply"), hour(2));
  const first = madeAt(commentNode("comment-1", BOB, "Earlier words"), hour(1));
  return node({
    children: [
      { ...first, children: [{ ...reply, children: [answer], held: 1 }], held: 2 },
      statementNode(),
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

function pathThrough(...nodeIds: string[]): DrawnPoint {
  return { current: [], marks: nodeIds.map((nodeId) => `${nodeId} path`) };
}

function dotOf(nodeId: string): HTMLElement {
  const dot = rowOf(nodeId).querySelector<HTMLElement>("[data-node-bullet] i");
  if (dot === null) throw new Error(`the row of ${nodeId} drew no bullet`);
  return dot;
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

test("the rows above a folded-away point carry the path's ring, and its own row the point's", async () => {
  const user = userEvent.setup();
  renderPage({}, branchOutline());
  expect(drawnPoint()).toEqual(pathThrough("comment-1"));
  expect(dotOf("comment-1")).toHaveClass(pagePathRingFolded);

  await user.click(within(rowOf("comment-1")).getByRole("button", { name: CONTROL_LABELS.unfold }));
  await waitFor(() => expect(drawnPoint()).toEqual(pathThrough("comment-1", "comment-1a")));
  expect(dotOf("comment-1")).toHaveClass(pagePathRing);
  expect(dotOf("comment-1a")).toHaveClass(pagePathRingFolded);

  const toggle = (name: string) =>
    user.click(within(rowOf("comment-1a")).getByRole("button", { name }));
  await toggle(CONTROL_LABELS.unfold);
  await waitFor(() => expect(drawnPoint()).toEqual(pointOn("comment-1b")));
  expect(dotOf("comment-1b")).toHaveClass(pagePointRing);
  expect(dotOf("comment-1")).not.toHaveClass("outline-page-bullet");

  await toggle(CONTROL_LABELS.fold);
  await waitFor(() => expect(drawnPoint()).toEqual(pathThrough("comment-1", "comment-1a")));
  expect(dotOf("comment-1")).toHaveClass(pagePathRing);
  expect(dotOf("comment-1a")).toHaveClass(pagePathRingFolded);
  await toggle(CONTROL_LABELS.unfold);
  await waitFor(() => expect(drawnPoint()).toEqual(pointOn("comment-1b")));
  expect(dotOf("comment-1b")).toHaveClass(pagePointRing);
});

function stringsOf(value: unknown): readonly string[] {
  if (typeof value === "string") return [value];
  if (typeof value === "object" && value !== null) return Object.values(value).flatMap(stringsOf);
  return [];
}

const LISTED: readonly string[] = [...UNASKED_SOURCES.flatMap(stringsOf), ...ANSWER_PHRASES];

function madeOf(text: string, pieces: readonly string[]): boolean {
  const reached = new Set([0]);
  for (let at = 0; at < text.length; at += 1) {
    if (!reached.has(at)) continue;
    if (/\s/u.test(text.charAt(at))) reached.add(at + 1);
    for (const piece of pieces) {
      if (piece !== "" && text.startsWith(piece, at)) reached.add(at + piece.length);
    }
  }
  return reached.has(text.length);
}

const PLANNER_SEEN = Date.parse("2026-11-05T09:30:00Z");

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

const RELAY_HIT: SearchResult = {
  href: "/issues/CORE-2/comments/comment-7",
  id: "comment-7",
  kind: "comment",
  owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
  rank: 0.1,
  snippet: "The relay drops a reply",
};

const QUESTION_HIT: SearchResult = {
  href: "/issues/CORE-2/asks/ask-7",
  id: "ask-7",
  kind: "ask",
  owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
  rank: 0.2,
  snippet: "Should the relay retry",
};

const RELAY_TITLE = "Relay drops a reply";

const RELAY_ISSUE_HIT: SearchResult = {
  href: "/issues/CORE-2",
  id: "CORE-2",
  kind: "issue",
  owner: { key: "CORE-2", kind: "issue", status: "open", title: RELAY_TITLE },
  rank: 0.1,
  snippet: RELAY_TITLE,
};

const KIND_WORDS_REFUSED = /\b(?:asks?|blocks?)\b/iu;

const DRAWN_DATA = [
  KEY,
  "Planner",
  PLANNER.id,
  KEPT_WORDS,
  "My own words and more",
  String(KEY_HOURS),
];

const DISPATCH_SAID = [
  "Dispatch said no to this.",
  "The comment was refused.",
  "matches 2 places",
  "The file is not allowed.",
  "Name the version this replaces.",
  "The document moved on.",
  "the page broke",
  "already made",
  "the server is down",
  "Envoy is refilling its list.",
  "Envoy listener unreachable",
] as const;

function elementName(element: Element): string {
  const role = element.getAttribute("role");
  return `${element.tagName.toLowerCase()}${role === null ? "" : `[role="${role}"]`}`;
}

function textsNamed(ids: string | null): string[] {
  return (ids ?? "").split(/\s+/u).flatMap((id) => {
    const line = id === "" ? null : document.getElementById(id);
    return line === null ? [] : [line.textContent ?? ""];
  });
}

function unlisted(state: string, data: readonly string[] = []): string[] {
  const box = composerBox();
  const drawnData = [...DRAWN_DATA, ...data];
  const pieces = [...LISTED, ...drawnData];
  const found: string[] = [];
  const read = (where: string, said: string) => {
    if (said.trim() === "") return;
    const dispatch = DISPATCH_SAID.find((words) => said.includes(words));
    const pageWords = drawnData.reduce((text, piece) => text.replaceAll(piece, " "), said);
    const kindWord = KIND_WORDS_REFUSED.exec(pageWords)?.[0];
    if (dispatch !== undefined) {
      found.push(`${state}: ${where} holds Dispatch's own words "${dispatch}"`);
    } else if (kindWord !== undefined) {
      found.push(
        `${state}: ${where} names a kind "${kindWord}", which the page does not: "${said}"`
      );
    } else if (!madeOf(said, pieces)) {
      found.push(`${state}: ${where} "${said}"`);
    }
  };
  const notThePage = (element: Element) =>
    element.closest("[hidden]") !== null || element.closest(`[${AUTHOR_TEXT_ATTRIBUTE}]`) !== box;
  const walker = document.createTreeWalker(box, NodeFilter.SHOW_TEXT);
  for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
    const holder = text.parentElement;
    if (holder === null || notThePage(holder) || holder.closest("textarea") !== null) continue;
    read("text", text.nodeValue ?? "");
  }
  for (const element of [box, ...box.querySelectorAll("*")]) {
    if (element.closest("[hidden]") !== null) continue;
    const named = elementName(element);
    const everyName =
      !notThePage(element) && (element.parentElement?.closest('[role="img"]') ?? null) === null;
    const label = element.getAttribute("aria-label");
    if (label !== null && (everyName || element.getAttribute("role") === "img")) {
      read(`the name of ${named}`, label);
    }
    if (!everyName) continue;
    for (const said of textsNamed(element.getAttribute("aria-labelledby"))) {
      read(`the name of ${named}`, said);
    }
    for (const attribute of ["title", "placeholder"]) {
      const said = element.getAttribute(attribute);
      if (said !== null) read(`the ${attribute} of ${named}`, said);
    }
    for (const said of textsNamed(element.getAttribute("aria-describedby"))) {
      read(`the description of ${named}`, said);
    }
  }
  return found;
}

async function drawn(words: string): Promise<void> {
  await waitFor(() => expect(composerBox().textContent ?? "").toContain(words));
}

function plannerThread(): MessageRead {
  return {
    message: {
      ...messageCorrectionFields(),
      author: BOB,
      body: "A message",
      broadcast_id: null,
      created_at: "2026-11-05T00:00:00Z",
      deliveries: [],
      id: "message-1",
      in_reply_to: null,
      issue_key: KEY,
      reply_block: null,
      target: `session:${PLANNER.id}`,
    },
    replies: [],
  };
}

function builderAgent(capabilities: string[]): Agent {
  return plannerAgent({
    capabilities,
    roles: ["builder"],
    session_id: "builder-session",
    title: "Builder",
  });
}

const BUILDER_MENTION = "[@Builder](dispatch://agent/builder-session)";

const STOPPED_AUTHOR: Actor = { id: STOPPED_REVIEWER.session_id, kind: "session" };

function agentsOutline(): TreeNode {
  const root = outline();
  return {
    ...root,
    children: [
      ...root.children,
      commentNode("comment-3", PLANNER, "The relay is fixed"),
      commentNode("comment-4", STOPPED_AUTHOR, "Reviewed"),
    ],
  };
}

const JUST_NOW = "just now";

test("every string the box draws, in each of its states, is a word or sentence of the page's lists", async () => {
  const found: string[] = [];
  const user = userEvent.setup();
  const createComment = stub(
    spyOn(api, "createComment").mockRejectedValue(
      new ApiError(400, { code: "INVALID_INPUT", error: "The comment was refused." })
    )
  );
  const refusals = COMPOSER_ANSWER_WORDS.send_refusals;
  const send = () => within(composerBox()).getByRole("button", { name: CONTROL_LABELS.send });

  createComment.mockImplementationOnce(() => new Promise<CommentWithTrees>(() => {}));
  const reloaded = renderPage({}, outline(), signedInAsReader(newQueryClient()));
  await user.click(writeField());
  await user.keyboard("Agreed");
  jest.useFakeTimers();
  try {
    await userOnFakeClock().keyboard("{Enter}");
    await jump(KEPT_SEND_RESUME_MS + 1);
    endAsAReload(() => reloaded.view.unmount());
    renderPage({}, outline(), signedInAsReader(newQueryClient()));
    await drawn("Not sent: this page was closed before your comment went out.");
    found.push(...unlisted("a comment a reload ended"));
  } finally {
    realClock();
  }
  cleanup();

  let page = renderPage();
  await waitFor(() => expect(send()).toHaveAttribute("aria-disabled", "true"));
  expect(shownText(composerBox())).not.toContain(refusals.empty);
  expect(send()).toHaveAccessibleDescription(refusals.empty);
  found.push(...unlisted("at rest"));
  await user.click(send());
  await waitFor(() => expect(shownText(composerBox())).toContain(refusals.empty));
  expect(send()).toHaveAccessibleDescription(refusals.empty);
  found.push(...unlisted("at rest, Send pressed"));

  const question = composerBox().querySelector<HTMLElement>('[data-composer-kind="ask"]');
  if (question === null) throw new Error("the box drew no Question chip");
  await user.click(question);
  await waitFor(() => expect(shownText(composerBox())).not.toContain(refusals.empty));
  expect(shownText(composerBox())).not.toContain(refusals.emptyQuestion);
  expect(send()).toHaveAccessibleDescription(refusals.emptyQuestion);
  found.push(...unlisted("writing a question"));
  await user.click(writeField());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(shownText(composerBox())).toContain(refusals.emptyQuestion));
  found.push(...unlisted("writing a question, Enter pressed"));
  await user.keyboard("Half a thought");
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(keptLines()).toEqual([KEPT_FOR_ISSUE]));
  found.push(...unlisted("a reply, with a draft kept on the issue"));
  cleanup();

  const ownComments = reads.comments;
  reads.comments = [
    ...ownComments,
    commentRecord("comment-3", PLANNER, "The relay is fixed"),
    commentRecord("comment-4", STOPPED_AUTHOR, "Reviewed"),
  ];
  page = renderPage({}, agentsOutline());
  await page.press(user, "comment-3", "r");
  await waitFor(() => expect(targetWords()).toBe(replyingTo("Planner", "comment")));
  found.push(...unlisted("a reply to a running agent's comment", [JUST_NOW]));
  await page.press(user, "comment-4", "r");
  await waitFor(() =>
    expect(targetWords()).toBe(replyingTo(CONTROL_LABELS.unnamed_author, "comment"))
  );
  found.push(...unlisted("a reply to a comment of an agent that is not running"));
  cleanup();
  reads.comments = ownComments;

  const listAgents = api.listAgents as unknown as Mock<typeof api.listAgents>;
  const collaborators = api.getIssueCollaborators as unknown as Mock<
    typeof api.getIssueCollaborators
  >;
  const planner = plannerAgent({ last_seen: PLANNER_SEEN });
  listAgents.mockResolvedValue([planner]);
  collaborators.mockResolvedValue(
    issueCollaborators({ agents: [STOPPED_REVIEWER, UNTITLED_TESTER] })
  );
  stub(spyOn(api, "listAgentArtifacts").mockResolvedValue([]));
  const relay = nodeRouteFromHref(RELAY_HIT.href);
  const asked = nodeRouteFromHref(QUESTION_HIT.href);
  const relayIssue = nodeRouteFromHref(RELAY_ISSUE_HIT.href);
  if (relay === undefined || asked === undefined || relayIssue === undefined) {
    throw new Error("a hit names no address");
  }
  const listed = [
    planner.dir,
    new Date(PLANNER_SEEN).toLocaleString(),
    relativeTimeLabel(new Date(PLANNER_SEEN), Date.now()) ?? "",
    "planner",
    STOPPED_ROLE.token,
    STOPPED_ROLE.role,
    STOPPED_ROLE.title,
    UNTITLED_ROLE.token,
    UNTITLED_ROLE.role,
    RELAY_HIT.snippet,
    shortForm(relay),
    QUESTION_HIT.snippet,
    shortForm(asked),
    RELAY_TITLE,
    shortForm(relayIssue),
  ];
  page = renderPage();
  act(() => page.client.setQueryData(["agents"], [planner]));
  const picker = () =>
    within(composerBox()).findByRole("listbox", { name: BOX_PICKER_NAMES.label });
  const opened = async (door: string) => {
    await user.clear(writeField());
    await user.paste(door);
    await picker();
  };
  await user.click(writeField());
  await opened("@");
  await drawn(BOX_PICKER_LINES.stopped_role_kept);
  expect(composerBox().textContent ?? "").not.toContain(BOX_PICKER_LINES.instruction);
  found.push(...unlisted("the picker at @", listed));
  await user.click(
    within(await picker()).getByRole("button", { name: BOX_PICKER_NAMES.parts.documents })
  );
  await drawn(BOX_PICKER_LINES.parts_none.documents);
  found.push(...unlisted("the picker with an agent's documents opened, and none", listed));
  listAgents.mockRejectedValue(
    new ApiError(503, { code: "ENVOY_REFILLING", error: "Envoy is refilling its list." })
  );
  await act(() => page.client.refetchQueries({ queryKey: ["agents"] }));
  await drawn(BOX_PICKER_LINES.agents.refilling);
  found.push(...unlisted("the picker while the agent list refills", listed));
  listAgents.mockRejectedValue(
    new ApiError(502, { code: "ENVOY_UNREACHABLE", error: "Envoy listener unreachable" })
  );
  await act(() => page.client.refetchQueries({ queryKey: ["agents"] }));
  await drawn(BOX_PICKER_LINES.agents.unreachable);
  found.push(...unlisted("the picker while the agent list cannot be read", listed));
  listAgents.mockResolvedValue([planner]);
  await act(() => page.client.refetchQueries({ queryKey: ["agents"] }));
  await opened("#");
  await drawn(BOX_PICKER_LINES.instruction);
  found.push(...unlisted("the picker at #", listed));
  searchRead.mockResolvedValue(searchResponse([RELAY_ISSUE_HIT]));
  await opened("#relay");
  await drawn(RELAY_TITLE);
  found.push(...unlisted("the picker at # with a query", listed));
  await opened("[[");
  await drawn(BOX_PICKER_LINES.instruction);
  found.push(...unlisted("the picker at [[", listed));
  searchRead.mockResolvedValue(searchResponse([RELAY_HIT, QUESTION_HIT]));
  await opened("[[relay");
  await drawn(RELAY_HIT.snippet);
  await drawn(QUESTION_HIT.snippet);
  found.push(...unlisted("the picker at [[ with a match", listed));
  searchRead.mockResolvedValue(searchResponse([]));
  await opened("[[zzqq");
  await drawn(BOX_PICKER_LINES.empty);
  found.push(...unlisted("the picker at [[ with no match", listed));
  cleanup();
  listAgents.mockResolvedValue([plannerAgent()]);
  collaborators.mockResolvedValue(issueCollaborators());

  page = renderPage({}, messageOutline());
  await keepFor(user, page, "comment-1", KEPT_WORDS);
  await keepFor(user, page, "message-1", KEPT_WORDS);
  await keepFor(user, page, "spec#b-r1", KEPT_WORDS);
  await waitFor(() => expect(keptLines()).toHaveLength(3));
  found.push(...unlisted("drafts kept for a comment, a message and a statement"));
  const gone = outlineRewritten(STATEMENT_REWRITTEN, outlineWithout("comment-1", messageOutline()));
  page.redrawOutline({
    ...gone,
    children: gone.children.map((child) =>
      child.id === "message-1" ? { ...child, deletedAt: hour(4), deletedBy: BOB } : child
    ),
  });
  await waitFor(() => expect(goneDrafts()).toHaveLength(3));
  found.push(...unlisted("drafts whose targets are gone"));
  await user.click(writeField());
  await user.keyboard("Words of my own");
  await drawn(COMPOSER_ANSWER_WORDS.gone_reply.after.gone.waits);
  found.push(...unlisted("drafts whose targets are gone, over words of the field's own"));
  cleanup();

  page = renderPage();
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("Ship it.");
  reads.comments = [
    commentRecord("comment-1", BOB, "", { deleted_at: hour(4), deleted_by: BOB }),
    commentRecord("comment-2", ALICE, "My own words"),
  ];
  const drawnNow = outline();
  page.redrawOutline({
    ...drawnNow,
    children: drawnNow.children.map((child) =>
      child.id === "comment-1" ? { ...child, deletedAt: hour(4), deletedBy: BOB } : child
    ),
  });
  await act(() => page.client.invalidateQueries({ queryKey: ["comments", KEY] }));
  await drawn(COMPOSER_ANSWER_WORDS.deleted_reply.comment);
  found.push(...unlisted("a reply to a deleted comment"));
  cleanup();
  reads.comments = [
    commentRecord("comment-1", BOB, "Earlier words"),
    commentRecord("comment-2", ALICE, "My own words"),
  ];

  const { delivery } = COMPOSER_ANSWER_WORDS;
  page = renderPage();
  const advertises = (capabilities: string[]) =>
    listen(page.client, [plannerAgent({ capabilities })]);
  await advertises(["aside"]);
  await user.click(writeField());
  await user.paste(`${PLANNER_SEED} status please`);
  await drawn(delivery.plain.before);
  found.push(...unlisted("a mention of a session that takes Aside alone"));
  await advertises(["btw"]);
  await drawn(delivery.unsupported.instead.before);
  found.push(...unlisted("a mention of a session that takes BTW alone"));
  await advertises([]);
  await drawn(delivery.deaf.unlisted.one);
  found.push(...unlisted("a mention of a session that advertises nothing"));
  await advertises(["telepathy"]);
  await drawn(delivery.deaf.unknown.one);
  found.push(...unlisted("a mention of a session that advertises no mode this page knows"));
  await advertises(["aside"]);
  await user.keyboard("{Control>}a{/Control}{Backspace}");
  await user.paste(`/btw ${PLANNER_SEED} status please`);
  await drawn(`${delivery.unsupported.instead.before}/aside`);
  found.push(...unlisted("a mention of a session in a mode it does not advertise"));
  await advertises(["steer"]);
  await drawn(delivery.unsupported.after);
  found.push(...unlisted("a mention of a session in a mode it does not advertise, and no other"));
  cleanup();

  page = renderPage();
  const bothAdvertise = (planner: string[], builder: string[]) =>
    listen(page.client, [plannerAgent({ capabilities: planner }), builderAgent(builder)]);
  const both = `Planner${COMPOSER_ANSWER_WORDS.titles_joiner}Builder`;
  await bothAdvertise(["aside"], ["aside"]);
  await user.click(writeField());
  await user.paste(`${PLANNER_SEED} ${BUILDER_MENTION} status please`);
  await drawn(`${both}${delivery.plain.after.many}`);
  found.push(...unlisted("a mention of two sessions that take Aside alone", ["Builder"]));
  await user.keyboard("{Control>}a{/Control}{Backspace}");
  await user.paste(`/btw ${PLANNER_SEED} ${BUILDER_MENTION} status please`);
  await drawn(`${both}${delivery.unsupported.before.many}`);
  found.push(...unlisted("a mention of two sessions in a mode they do not advertise", ["Builder"]));
  await bothAdvertise([], []);
  await drawn(`${both}${delivery.deaf.unlisted.many}`);
  found.push(...unlisted("a mention of two sessions that advertise nothing", ["Builder"]));
  await bothAdvertise(["telepathy"], ["telepathy"]);
  await drawn(`${both}${delivery.deaf.unknown.many}`);
  found.push(
    ...unlisted("a mention of two sessions that advertise no mode this page knows", ["Builder"])
  );
  await bothAdvertise([], ["telepathy"]);
  await drawn(`${both}${delivery.deaf.mixed}`);
  found.push(
    ...unlisted("a mention of one session that advertises nothing and one no mode known", [
      "Builder",
    ])
  );
  cleanup();

  page = renderPage({}, messageOutline());
  await act(() => page.client.setQueryData(["issue-messages", KEY], [plannerThread()]));
  await page.press(user, "message-1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("/btw ");
  expect(shownText(composerBox())).not.toContain(refusals.afterCommand.before);
  await user.keyboard("{Enter}");
  await waitFor(() => expect(shownText(composerBox())).toContain(refusals.afterCommand.before));
  found.push(...unlisted("a reply in a thread with a command and nothing after it"));
  cleanup();

  createComment.mockRejectedValueOnce(
    new ApiError(400, { code: "SOMETHING_NEW", error: "Dispatch said no to this." })
  );
  page = renderPage();
  await user.click(writeField());
  await user.keyboard("Agreed{Enter}");
  await within(composerBox()).findByRole("alert");
  found.push(...unlisted("a comment refused with a code the box has no sentence for"));
  await user.click(within(composerBox()).getByRole("button", { name: CONTROL_LABELS.retry }));
  await drawn(REFUSED_INPUT);
  found.push(...unlisted("a refused comment"));
  await page.press(user, "comment-1", "r");
  await drawn(COMPOSER_ANSWER_WORDS.elsewhere.address.before);
  found.push(...unlisted("a refused comment held for the issue"));
  cleanup();

  page = renderPage();
  await user.click(writeField());
  await user.keyboard("Half a thought");
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("My reply to bob{Enter}");
  await drawn(REFUSED_INPUT);
  await user.click(
    within(composerBox()).getByRole("button", { name: CONTROL_LABELS.write_on_issue })
  );
  const { elsewhere } = COMPOSER_ANSWER_WORDS;
  await drawn(elsewhere.reply);
  found.push(
    ...unlisted("a refused reply held for bob's comment while the box writes on the issue")
  );
  page.redrawOutline(outlineWithout("comment-1"));
  await drawn(elsewhere.gone.comment.gone);
  found.push(...unlisted("a refused reply held for a comment no longer listed"));
  const deletedOne = outline();
  page.redrawOutline({
    ...deletedOne,
    children: deletedOne.children.map((child) =>
      child.id === "comment-1" ? { ...child, deletedAt: hour(4), deletedBy: BOB } : child
    ),
  });
  await drawn(elsewhere.gone.comment.deleted);
  found.push(...unlisted("a refused reply held for a comment since deleted"));
  cleanup();
  createComment.mockRejectedValue(
    new ApiError(409, { code: "TARGET_AMBIGUOUS", error: "matches 2 places" })
  );
  page = renderPage();
  await page.press(user, "spec#b-r1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("Agreed{Enter}");
  await drawn(ANSWER_LINES.statement_twice);
  found.push(...unlisted("a statement held twice"));
  cleanup();

  page = renderPage();
  await act(async () => rowOf("comment-2").focus());
  await editHoldingFrames(page, "comment-2", "My own words");
  await waitFor(() => expect(targetWords()).not.toBeNull());
  found.push(...unlisted("an edit"));
  await user.keyboard(" and more");
  await user.keyboard("{Escape}");
  await waitFor(() => expect(page.writer().editing).toBeUndefined());
  await editHoldingFrames(page, "comment-2", "My newer words");
  await drawn(COMPOSER_ANSWER_WORDS.changed_edit);
  found.push(...unlisted("an edit over a newer comment"));
  cleanup();

  let refuseUpload: ((refusal: Error) => void) | undefined;
  const uploadArtifact = stub(
    spyOn(api, "uploadArtifact")
      .mockImplementationOnce(() => {
        const { promise, reject } = Promise.withResolvers<UploadResult>();
        refuseUpload = reject;
        return promise;
      })
      .mockRejectedValueOnce(
        new ApiError(428, {
          code: "PRECONDITION_REQUIRED",
          error: "Name the version this replaces.",
        })
      )
      .mockRejectedValueOnce(
        new ApiError(409, { code: "PRECONDITION_FAILED", error: "The document moved on." })
      )
      .mockRejectedValueOnce(new Error("the page broke"))
      .mockRejectedValueOnce(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }))
  );
  const { upload } = COMPOSER_ANSWER_WORDS;
  const retryUpload = () =>
    user.click(within(composerBox()).getByRole("button", { name: CONTROL_LABELS.retry }));
  page = renderPage();
  await user.click(writeField());
  const file = new File(["# Notes"], "notes.md", { type: "text/markdown" });
  // user-event's paste carries text, never files.
  fireEvent.paste(writeField(), { clipboardData: { files: [file] } });
  await drawn(ANSWER_LINES.uploading);
  found.push(...unlisted("an upload out"));
  await waitFor(() => expect(refuseUpload).toBeDefined());
  await act(async () =>
    refuseUpload?.(new ApiError(400, { code: "INVALID_INPUT", error: "The file is not allowed." }))
  );
  await drawn(upload.other);
  found.push(...unlisted("an upload refused"));
  await retryUpload();
  await drawn(upload.refused.PRECONDITION_REQUIRED);
  found.push(...unlisted("an upload refused for the version it names"));
  await retryUpload();
  await drawn(upload.refused.PRECONDITION_FAILED);
  found.push(...unlisted("an upload refused for a document that moved on"));
  await retryUpload();
  await waitFor(() =>
    expect(composerBox().textContent ?? "").not.toContain(upload.refused.PRECONDITION_FAILED)
  );
  await drawn(upload.other);
  found.push(...unlisted("an upload failed"));
  await retryUpload();
  await drawn(ANSWER_LINES.uploaded_unanswered);
  found.push(...unlisted("an upload stored with no answer"));
  cleanup();

  uploadArtifact.mockImplementation((_owner, _input, bounds) => {
    bounds.sent?.({ method: "POST", path: `/api/v1/issues/${KEY}/artifacts` });
    return Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" }));
  });
  const uploadsBefore = uploadArtifact.mock.calls.length;
  jest.useFakeTimers();
  try {
    const uploadClock = userOnFakeClock();
    page = renderPage();
    await uploadClock.click(writeField());
    // user-event's paste carries text, never files.
    fireEvent.paste(writeField(), { clipboardData: { files: [file] } });
    await untilAttempted(uploadArtifact, uploadsBefore + 1);
    await stopTheLateWrite(page.client);
    const { expired, unconfirmed } = upload.stopped;
    await drawn(`${unconfirmed.before}${KEY_HOURS}${unconfirmed.after}`);
    found.push(...unlisted("an upload stopped"));
    await jump(IDEMPOTENCY_KEY_TTL_MS);
    await uploadClock.click(
      within(composerBox()).getByRole("button", { name: CONTROL_LABELS.retry })
    );
    await jump(0);
    await drawn(expired);
    found.push(...unlisted("an upload stopped a day ago"));
  } finally {
    realClock();
  }
  cleanup();

  const attempts: ((refusal: Error) => void)[] = [];
  createComment.mockImplementation((key, input, bounds) => {
    bounds.sent?.({ body: input, method: "POST", path: `/api/v1/issues/${key}/comments` });
    const { promise, reject } = Promise.withResolvers<CommentWithTrees>();
    attempts.push(reject);
    return promise;
  });
  page = renderPage();
  await page.press(user, "comment-1", "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await user.keyboard("My reply to bob");
  jest.useFakeTimers();
  const clocked = userOnFakeClock();
  try {
    await clocked.keyboard("{Enter}");
    await jump(SEND_DEADLINE_MS);
    await drawn(COMPOSER_ANSWER_WORDS.late);
    found.push(...unlisted("a late send"));
    await clocked.click(
      within(composerBox()).getByRole("button", { name: CONTROL_LABELS.stop_trying })
    );
    await drawn(ANSWER_LINES.stopping);
    found.push(...unlisted("a send stopping"));
    await act(async () =>
      attempts.at(-1)?.(new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" }))
    );
    await jump(0);
    await drawn(STOPPED_IN_BOX);
    found.push(...unlisted("a stopped send"));
    const { address, stopped } = COMPOSER_ANSWER_WORDS;
    await jump(IDEMPOTENCY_KEY_TTL_MS);
    await clocked.click(within(composerBox()).getByRole("button", { name: CONTROL_LABELS.retry }));
    await jump(0);
    await drawn(stopped.expired);
    found.push(...unlisted("a send whose key expired"));
    await clocked.click(
      within(composerBox()).getByRole("button", { name: CONTROL_LABELS.write_on_issue })
    );
    const { after, before } = stopped.moved.comment;
    await drawn(`${before}${address.reply}${after}`);
    found.push(...unlisted("a stopped send carried to the issue"));
  } finally {
    realClock();
  }

  expect(found).toEqual([]);
});

function sentencesIn(phrase: string): readonly string[] {
  return phrase.split(/(?<=[.!?])/u).filter((sentence) => /\p{L}/u.test(sentence));
}

function wholeAnswers(table: unknown): readonly string[] {
  if (typeof table === "string") return [table];
  if (typeof table !== "object" || table === null) return [];
  const { after, before, between, ...rest } = table as Record<string, unknown>;
  if (before === undefined || after === undefined) {
    return Object.values(table).flatMap(wholeAnswers);
  }
  const middles = between === undefined ? [""] : stringsOf(between).map((one) => `${one}NAME`);
  const cut = stringsOf(before).flatMap((head) =>
    middles.flatMap((middle) => stringsOf(after).map((tail) => `${head}NAME${middle}${tail}`))
  );
  return [...cut, ...Object.values(rest).flatMap(wholeAnswers)];
}

async function offeredModeWarnings(): Promise<string[]> {
  const user = userEvent.setup();
  const { instead } = COMPOSER_ANSWER_WORDS.delivery.unsupported;
  const warnings: string[] = [];
  for (const { agents, reply, sign, words } of [
    {
      agents: [plannerAgent({ capabilities: ["aside"] })],
      reply: false,
      sign: `${instead.before}/aside`,
      words: `/btw ${PLANNER_SEED} status please`,
    },
    {
      agents: [plannerAgent({ capabilities: ["aside"] }), builderAgent(["aside"])],
      reply: false,
      sign: `${instead.before}/aside`,
      words: `/btw ${PLANNER_SEED} ${BUILDER_MENTION} status please`,
    },
    {
      agents: [plannerAgent({ capabilities: ["btw", "aside"] })],
      reply: true,
      sign: `${instead.before}/btw${instead.or}/aside`,
      words: "status please",
    },
  ]) {
    const page = renderPage({}, messageOutline());
    act(() => {
      page.client.setQueryData(["issue-messages", KEY], [plannerThread()]);
    });
    await listen(page.client, agents);
    if (reply) {
      await page.press(user, "message-1", "r");
      await waitFor(() => expect(writeField()).toHaveFocus());
    } else {
      await user.click(writeField());
    }
    await user.paste(words);
    await drawn(sign);
    warnings.push(
      ...[...composerBox().querySelectorAll("p")]
        .map((line) => line.textContent ?? "")
        .filter((text) => text.includes(instead.before))
    );
    cleanup();
  }
  return warnings;
}

test("every answer of the box's own list is one sentence", async () => {
  const answers = [COMPOSER_ANSWER_WORDS, BOX_PICKER_LINES].flatMap(wholeAnswers);
  const warnings = await offeredModeWarnings();
  expect(answers.length).toBeGreaterThan(0);
  expect(warnings).toHaveLength(3);
  const { moved } = COMPOSER_ANSWER_WORDS.stopped;
  expect(answers).toEqual(
    expect.arrayContaining(
      [moved.comment, moved.message].map(({ after, before }) => `${before}NAME${after}`)
    )
  );
  expect([...answers, ...warnings].filter((answer) => sentencesIn(answer).length > 1)).toEqual([]);
});
