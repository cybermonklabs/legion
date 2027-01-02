import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import type {
  Agent,
  AgentStateRow,
  AskRead,
  Comment,
  DispatchWritingBox,
  InboxRow,
  IssueCollaborators,
  IssueReferenceSummary,
} from "@legion/contracts";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import type { CommentBodyBlockV2, CommentBodyV2 } from "@legion/contracts/dispatch-api-v2";
import { SegmentedControl } from "@legion/design/ui";
import {
  type MutationKey,
  onlineManager,
  QueryClient,
  QueryClientProvider,
  QueryObserver,
} from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a paste and a drop of files, an IME composition key, an edit into the control a send holds read-only, the same-batch pairs inside act, a press held down while the clock moves, and the hand-made beforeinput an edit's blocks are followed by
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { type ComponentProps, createRef, Fragment, type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { disarm } from "../../__tests__/armed-press";
import { movedMessage } from "../../__tests__/comment-fixture";
import { COMPOSER_MODES, COMPOSER_SESSION_MODES } from "../../__tests__/composer-modes";
import { displayTree } from "../../__tests__/display-trees";
import {
  endAsAReload,
  movedNote,
  newQueryClient,
  signedInAsReader,
} from "../../__tests__/draft-matrix-fixture";
import { jump, realClock, settle, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectWords, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import {
  COMPOSING,
  pressAsInputMethod,
  pressInputMethodKey,
} from "../../__tests__/input-method-keys";
import { expectNothingActsAtOnce, noAnswer, refusal } from "../../__tests__/kept-page";
import { stubKnownSessions } from "../../__tests__/known-sessions-stub";
import { lostThenRefused } from "../../__tests__/late-endings";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { answerRegistry, statesOf } from "../../__tests__/registry-states";
import {
  architectureTree,
  issueCollaborators,
  searchResponse,
} from "../../__tests__/search-fixture";
import { shownText } from "../../__tests__/shown-text";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ApiError,
  api,
  commentBodyRequest,
  NetworkError,
  REQUEST_DEADLINE_MS,
  type ReferenceSourceKind,
  requestTimeoutMessage,
} from "../../api/client";
import { inboxQuery } from "../../api/queries";
import * as focusPlace from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import * as panelParts from "../../components/panel-parts-loader";
import { loadPanelParts, resetPanelParts } from "../../components/panel-parts-store";
import { QueryError } from "../../components/QueryError";
import { LATEST_TAP_CLICK_MS } from "../../hooks/useHeldThroughPress";
import { useSending } from "../../hooks/useSending";
import { threadSendKey } from "../inbox/ThreadBody";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { NoTooltips } from "../issue-page/NoTooltips";
import { COMPOSER_ANSWER_WORDS } from "../issue-page/page-words-l";
import type { AgentText } from "../refs/AgentName";
import { loadDraftParties } from "../refs/draft-party-reader";
import { MarkdownBody } from "../refs/MarkdownBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedRoleOptions } from "../refs/party-options";
import { REF_PICKER_COMMENT_STOPPED_ROLE } from "../refs/ref-picker";
import { refPickerFakeClockTest, settleRefPickerSearch } from "../refs/ref-picker-fixture";
import { WHOLE_TEXT } from "../refs/task-comments";
import {
  KEYED_SEND_ATTEMPT_MS,
  leftOpenBy,
  SEND_DEADLINE_MS,
  SendExpiredError,
  SendStoppedError,
  stoppedWriteNote,
} from "../writes/keyed-write";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { KEYED_SEND_LATE_TEXT } from "../writes/write-words";
import { ComposerAllowMultiple } from "./ComposerAllowMultiple";
import { ComposerAskSettings } from "./ComposerAskSettings";
import { prefillMentions, replyPrefill } from "./composer-draft";
import type {
  ComposerOwner,
  DraftIntake,
  ListedReplies,
  ListedReply,
  ReplyParent,
  ReplyTarget,
} from "./composer-model";
import { composerNameOf } from "./composer-names";
import { COMPOSER_WORDS, EDIT_READ_FAILED, OFFER_REFUSAL } from "./composer-words";
import { DiscardDraftPrompt, MentionComposer, type OutlineLook } from "./MentionComposer";
import { withInsertText } from "./textarea-history-fixture";
import { unsentDraftsOf } from "./unsent-drafts";

const keyedAttempt = expect.objectContaining({
  deadlineMs: KEYED_SEND_ATTEMPT_MS,
  key: expect.any(String),
});

const COMMENT_REFUSED = "the comment was refused";
const commentRefused = new ApiError(400, { code: "COMMENT_INPUT", error: COMMENT_REFUSED });

const planner: Agent = {
  capabilities: ["btw"],
  state: "live",
  dir: "/workspaces/planner",
  host: "host-a",
  last_activity: null,
  last_seen: 1_700_000_000_000,
  machine_id: "host-a",
  open_asks: 0,
  roles: ["legion-planner"],
  session_id: "A",
  title: "Planner",
};

const worker: Agent = {
  capabilities: [],
  state: "live",
  dir: "/workspaces/worker",
  host: "host-b",
  last_activity: null,
  last_seen: 1_700_000_000_001,
  machine_id: "host-b",
  open_asks: 0,
  roles: [],
  session_id: "B",
  title: "Worker",
};

const plannerAuthor = { id: "Planner", kind: "user" } as const;

const createdComment: Comment = {
  anchor: null,
  answers: null,
  artifact_id: null,
  direct_session_id: null,
  broadcast_id: null,
  ask_id: null,
  reply_block: null,
  author: { id: "alice", kind: "user" },
  body: "sent",
  created_at: "2026-09-18T00:00:00Z",
  deleted_at: null,
  deleted_by: null,
  deliveries: [],
  edited_at: null,
  id: "comment-1",
  issue_key: "CORE-1",
  mentions: [],
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
};

interface ComposerOptions {
  agents?: readonly Agent[];
  anchor?: { artifact: string; mark_id: string; quote: string };
  box?: DispatchWritingBox;
  closed?: boolean;
  edit?: { body: string; id: string };
  frame?: string;
  heldSend?: boolean;
  kind?: "ask" | "comment" | "suggestion";
  seedMentions?: readonly { target: string; title: string }[];
  mutationKey?: MutationKey;
  onCancelReply?: () => void;
  onKindChange?: (kind: "ask" | "comment" | "suggestion") => string | undefined;
  onSent?: ComponentProps<typeof MentionComposer>["onSent"];
  outline?: OutlineLook;
  owner?: ComposerOwner;
  palette?: ComponentProps<typeof MentionComposer>["palette"];
  queryClient?: QueryClient;
  replyTo?: (Omit<ReplyTarget, "parentKind"> & { parentKind?: ReplyTarget["parentKind"] }) | null;
  replyParent?: ReplyParent;
  inMain?: boolean;
  beside?: ReactNode;
}

function boxFor(props: ComposerOptions): DispatchWritingBox {
  if (props.edit !== undefined) return "margin-comment-edit";
  if (props.anchor !== undefined || props.onKindChange !== undefined || props.kind !== undefined) {
    return "margin-composer";
  }
  if (props.owner?.kind === "session") return "agents-row-composer";
  return "conversation-composer";
}

function renderComposer(options: ComposerOptions = {}) {
  const queryClient =
    options.queryClient ??
    new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
  const composer = (props: ComposerOptions) => {
    const field = (
      <MentionComposer
        agents={props.agents}
        anchor={props.anchor}
        box={props.box ?? boxFor(props)}
        closed={props.closed}
        edit={props.edit}
        frame={props.frame}
        heldSend={props.heldSend}
        kind={props.kind}
        seedMentions={props.seedMentions}
        mutationKey={props.mutationKey}
        onCancelReply={props.onCancelReply}
        onClose={() => {}}
        onKindChange={props.onKindChange}
        onSent={props.onSent ?? (() => {})}
        outline={props.outline}
        owner={props.owner ?? { issueKey: "CORE-1", kind: "issue" }}
        palette={props.palette}
        replyParent={props.replyParent}
        replyTo={
          props.replyTo === null
            ? null
            : props.replyTo === undefined
              ? undefined
              : { ...props.replyTo, parentKind: props.replyTo.parentKind ?? "comment" }
        }
      />
    );
    return (
      <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
        <QueryClientProvider client={queryClient}>
          {props.beside}
          {props.inMain ? <main>{field}</main> : field}
        </QueryClientProvider>
      </MemoryRouter>
    );
  };
  const view = render(composer(options));
  return { queryClient, rerender: (next: ComposerOptions) => view.rerender(composer(next)), view };
}

test("Ctrl+Enter in a mention composer hands the focus on once its send lands", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const sent = Promise.withResolvers<Comment>();
  const create = spyOn(api, "createComment").mockReturnValue(sent.promise);
  const client = new QueryClient();
  function Host() {
    const [show, setShow] = useState(true);
    return (
      <main>
        <button type="button">Compose</button>
        {show && (
          <MentionComposer
            box="margin-composer"
            onClose={() => setShow(false)}
            onSent={() => {}}
            owner={{ issueKey: "CORE-1", kind: "issue" }}
          />
        )}
      </main>
    );
  }
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Host />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const field = screen.getByRole("textbox", { name: "Comment" });
    await user.type(field, "A comment");
    await user.keyboard("{Control>}{Enter}{/Control}");
    expect(create).toHaveBeenCalledTimes(1);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(field);
    await act(async () => sent.resolve(createdComment));
    expect(field).not.toBeInTheDocument();
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Compose" }));
  } finally {
    sent.resolve(createdComment);
    view.unmount();
    create.mockRestore();
    stopFocusFixup();
  }
});

function composerHeld(): boolean {
  const controls = screen.getByRole("form", { name: "Comment composer" }).querySelector("fieldset");
  if (!(controls instanceof HTMLFieldSetElement))
    throw new Error("expected composer control fieldset");
  return heldNotDisabled(controls, "the composer's control fieldset");
}

function focusedName(): string {
  const active = document.activeElement;
  if (active === null || active === document.body) return "the page's body";
  const label = active instanceof HTMLTextAreaElement ? active.labels[0]?.textContent : undefined;
  return active.getAttribute("aria-label") ?? label ?? active.textContent ?? active.tagName;
}

let collaboratorsRead: Mock<typeof api.getIssueCollaborators>;
let usersRead: Mock<typeof api.listUsers>;
let architectureRead: Mock<typeof api.getArchitecture>;
let searchRead: Mock<typeof api.search>;
let knownRead: Mock<typeof api.getKnownSessions>;
let summaryRead: Mock<typeof api.getIssueSummary>;
beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  collaboratorsRead = spyOn(api, "getIssueCollaborators").mockResolvedValue(issueCollaborators());
  usersRead = spyOn(api, "listUsers").mockResolvedValue([]);
  architectureRead = spyOn(api, "getArchitecture").mockResolvedValue(architectureTree());
  searchRead = spyOn(api, "search").mockResolvedValue(searchResponse([]));
  knownRead = stubKnownSessions();
  summaryRead = spyOn(api, "getIssueSummary").mockImplementation((key) =>
    Promise.resolve(summaryOf(key))
  );
});
afterEach(() => {
  collaboratorsRead.mockRestore();
  usersRead.mockRestore();
  architectureRead.mockRestore();
  searchRead.mockRestore();
  knownRead.mockRestore();
  summaryRead.mockRestore();
});

test("a comment that names nobody preserves /btw and omits delivery", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("/btw hello");
    await user.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith("CORE-1", { body: "/btw hello" }, keyedAttempt)
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a draft whose only party is a person strips /btw and sends a mode nobody is told in", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("/btw [Alice](dispatch://person/alice@example.com) please look");
    expect(screen.queryByRole("list", { name: "Mention targets" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "[Alice](dispatch://person/alice@example.com) please look",
          delivery: "btw",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

function summaryOf(key: string): IssueReferenceSummary {
  return {
    documents:
      key === "CORE-1"
        ? [
            {
              id: "spec-1",
              kind: "doc",
              latest_version: 1,
              name: "spec.md",
              primary: true,
              slug: "spec-md",
            },
          ]
        : [],
    key,
    project: "CORE",
    status: "todo",
    title: key === "CORE-1" ? "The host" : "Warm the cache",
  };
}

function askRead(id: string): AskRead {
  return {
    answers: [],
    ask: {
      anchor: null,
      answer: null,
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      author: { id: "planner", kind: "session" },
      block_id: "q2",
      created_at: "2026-09-09T00:00:00Z",
      edited_at: null,
      id,
      issue_key: "CORE-1",
      kind: "question",
      multiple: false,
      opened_event_id: 1,
      options: [],
      question: "Which way round?",
      state: "open",
      urgency: "med",
    },
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

function linkName(link: Element): string {
  const label = link.getAttribute("aria-label");
  if (label !== null) return label;
  const words = link.textContent ?? "";
  const mark = link.querySelector("svg[data-status-glyph]")?.getAttribute("aria-label");
  return mark === null || mark === undefined ? words : `${mark}${words}`;
}

function pillsDrawn(pills: HTMLElement): { href: string | null; name: string }[] {
  return within(pills)
    .getAllByRole("link")
    .map((pill) => ({ href: pill.getAttribute("href"), name: linkName(pill) }));
}

const CORE_2 = { href: "/issues/CORE-2", name: "CORE-2, Todo, Warm the cache" };

test("a person named in the draft gets no pill, and a reference with a page gets one", async () => {
  const user = userEvent.setup();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("[@Alice](dispatch://person/alice@example.com) and dispatch://CORE-2");
    const pills = await screen.findByRole("region", { name: "References" });
    await waitFor(() => expect(pillsDrawn(pills)).toEqual([CORE_2]));
    const pill = within(pills).getByRole("link", { name: CORE_2.name });
    expect(pill.querySelector("svg[data-status-glyph]")).toHaveAttribute("aria-label", "Todo");
    expect(pill.textContent?.trim()).toBe("CORE-2");
  } finally {
    view.unmount();
  }
});

test("a picture in the draft gets no pill", async () => {
  const user = userEvent.setup();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.paste("![shot.png](dispatch://CORE-1/artifact/shot-png@v1) and dispatch://CORE-2");
    const pills = await screen.findByRole("region", { name: "References" });
    await waitFor(() => expect(pillsDrawn(pills)).toEqual([CORE_2]));
    expect(pills.querySelectorAll("a")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test("an emptied draft takes its pills with it at once", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.paste("See CORE-2");
    await settleRefPickerSearch();
    await tick(20);
    expect(pillsDrawn(screen.getByRole("region", { name: "References" }))).toEqual([CORE_2]);
    await user.clear(field);
    expect(screen.queryByRole("region", { name: "References" })).toBeNull();
  } finally {
    realClock();
    view.unmount();
  }
});

for (const [pointerType, waits] of [
  ["mouse", 0],
  ["touch", LATEST_TAP_CLICK_MS],
] as const) {
  test(`pills the draft's reading draws while a ${pointerType} press is down wait until that press's click is no longer awaited`, async () => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const { view } = renderComposer();

    try {
      const field = screen.getByLabelText("Comment");
      await user.click(field);
      await user.paste("See CORE-2");
      const send = screen.getByRole("button", { name: "Send" });
      fireEvent.pointerDown(send, { pointerType });
      await settleRefPickerSearch();
      await tick(20);
      expect(screen.queryByRole("region", { name: "References" })).toBeNull();
      fireEvent.pointerUp(send, { pointerType });
      if (waits > 0) await jump(waits / 2);
      expect(screen.queryByRole("region", { name: "References" })).toBeNull();
      await jump(Math.max(waits / 2, 1));
      expect(pillsDrawn(screen.getByRole("region", { name: "References" }))).toEqual([CORE_2]);
    } finally {
      realClock();
      view.unmount();
    }
  });
}

test("a press whose context menu takes its pointerup lets go of the pills a task after the menu", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.paste("See CORE-2");
    // of its calls ends.
    fireEvent.pointerDown(field, { button: 2 });
    await settleRefPickerSearch();
    await tick(20);
    expect(screen.queryByRole("region", { name: "References" })).toBeNull();
    // The same press's menu, fired as its start is.
    fireEvent.contextMenu(field, { button: 2 });
    expect(screen.queryByRole("region", { name: "References" })).toBeNull();
    await jump(1);
    expect(pillsDrawn(screen.getByRole("region", { name: "References" }))).toEqual([CORE_2]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("a draft's bare key and #id get the titled pills a reader of the stored text sees", async () => {
  const user = userEvent.setup();
  summaryRead.mockImplementation((key) =>
    key === "CORE-9"
      ? Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "no such issue" }))
      : Promise.resolve(summaryOf(key))
  );
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockResolvedValue({
    document: "spec-1",
    questions: [{ ask: "ask-2", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-2" }],
  });
  const getAsk = spyOn(api, "getAsk").mockImplementation((id) => Promise.resolve(askRead(id)));
  const text = "See CORE-2, CORE-9 and #q2 here.";
  const { view } = renderComposer();
  const stored = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={text}
          source={{ document: "spec-1", id: "comment-1", issue: "CORE-1", kind: "comment" }}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.paste(text);
    const pills = await screen.findByRole("region", { name: "References" });
    const titled = [CORE_2, { href: "/issues/CORE-1/asks/ask-2", name: "Which way round?" }];
    await waitFor(() => expect(pillsDrawn(pills)).toEqual(titled));
    expect(getReferenceQuestions).toHaveBeenCalledWith("artifact", "spec-1");
    await waitFor(() =>
      expect(
        within(stored.container)
          .getAllByRole("link")
          .map((link) => ({ href: link.getAttribute("href"), name: linkName(link) }))
      ).toEqual(titled)
    );
  } finally {
    view.unmount();
    stored.unmount();
    getReferenceQuestions.mockRestore();
    getAsk.mockRestore();
  }
});

for (const row of [
  {
    calls: [["artifact", "notes-1"]] as [ReferenceSourceKind, string][],
    named: "notes-1" as string | undefined,
    title: "a reply's #id gets the pill its named parent scope declares, not the spec's",
  },
  {
    calls: [
      ["comment", "comment-9"],
      ["artifact", "notes-1"],
    ] as [ReferenceSourceKind, string][],
    named: undefined,
    title: "a reply's #id under a parent no read named reads the parent's binding, then its map",
  },
]) {
  test(row.title, async () => {
    const user = userEvent.setup();
    const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockImplementation(
      async (kind, id) =>
        (kind === "comment" && id === "comment-9") || (kind === "artifact" && id === "notes-1")
          ? {
              document: "notes-1",
              questions: [
                { ask: "ask-2", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-2" },
              ],
            }
          : {
              document: "spec-1",
              questions: [
                { ask: "ask-3", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-3" },
              ],
            }
    );
    const getAsk = spyOn(api, "getAsk").mockImplementation((id) => Promise.resolve(askRead(id)));
    const { view } = renderComposer({
      replyTo: {
        actor: plannerAuthor,
        excerpt: "Question",
        id: "comment-9",
        ...(row.named === undefined ? {} : { questionDocument: row.named }),
      },
    });

    try {
      const field = screen.getByLabelText("Comment");
      await user.click(field);
      await user.paste("See #q2 here.");
      const pills = await screen.findByRole("region", { name: "References" });
      await waitFor(() =>
        expect(pillsDrawn(pills)).toEqual([
          { href: "/issues/CORE-1/asks/ask-2", name: "Which way round?" },
        ])
      );
      expect(getReferenceQuestions.mock.calls).toEqual(row.calls);
    } finally {
      view.unmount();
      getReferenceQuestions.mockRestore();
      getAsk.mockRestore();
    }
  });
}

function storedLinks(body: HTMLElement): { href: string | null; name: string }[] {
  const links: { href: string | null; name: string }[] = [];
  for (const anchor of within(body).getAllByRole("link")) {
    const href = anchor.getAttribute("href");
    if (href?.startsWith("/") !== true) continue;
    const last = links.at(-1);
    if (last?.href === href) last.name += anchor.textContent ?? "";
    else links.push({ href, name: linkName(anchor) });
  }
  return links;
}

async function expectPillsAsStored(
  text: string,
  expected: { href: string; name: string }[]
): Promise<void> {
  const user = userEvent.setup();
  const { view } = renderComposer();
  const stored = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={text}
          source={{ document: "spec-1", id: "comment-1", issue: "CORE-1", kind: "comment" }}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await user.click(screen.getByLabelText("Comment"));
    await user.paste(text);
    const pills = await screen.findByRole("region", { name: "References" });
    await waitFor(() => expect(pillsDrawn(pills)).toEqual(expected));
    await waitFor(() => expect(storedLinks(stored.container)).toEqual(expected));
  } finally {
    view.unmount();
    stored.unmount();
  }
}

test("a key in the words of a link to somewhere else gets no pill", async () => {
  await expectPillsAsStored("[see CORE-1 here](https://x) and dispatch://CORE-2", [CORE_2]);
});

test("a key that is the words of a reference's link gets no pill of its own", async () => {
  await expectPillsAsStored("[CORE-1](dispatch://CORE-2)", [
    { href: "/issues/CORE-2", name: "Todo CORE-1" },
  ]);
});

test("a mention's pill reads as @ and the party's current name", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([{ ...planner, title: "Planner renamed" }])
  );
  const { view } = renderComposer({
    agents: [planner],
    seedMentions: [{ target: "session:A", title: "Planner" }],
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() => expect(field.value).toBe("[@Planner](dispatch://agent/A) "));
    const pills = await screen.findByRole("region", { name: "References" });
    await waitFor(() =>
      expect(pillsDrawn(pills)).toEqual([{ href: "/agents/A/live", name: "@Planner renamed" }])
    );
  } finally {
    view.unmount();
    listAgentStates.mockRestore();
  }
});

async function expectPlannerPillAsStored(text: string, name: string): Promise<void> {
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([{ ...planner, title: "Planner renamed" }])
  );
  try {
    await expectPillsAsStored(text, [{ href: "/agents/A/live", name }]);
  } finally {
    listAgentStates.mockRestore();
  }
}

test("a mention written bold whole reads as @ and the party's current name in its pill", async () => {
  await expectPlannerPillAsStored("[**@Planner**](dispatch://agent/A)", "@Planner renamed");
});

test("a mention's link with part of its words bold reads as the words written in its pill", async () => {
  await expectPlannerPillAsStored("[@Planner **now**](dispatch://agent/A)", "@Planner now");
});

test("a mention's link whose words are code reads as the words written in its pill", async () => {
  await expectPlannerPillAsStored("[`@Planner`](dispatch://agent/A)", "@Planner");
});

test("a stopped role the issue records reads as its token in its pill, as on the stored comment", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  collaboratorsRead.mockResolvedValue(
    issueCollaborators({ agents: collaboratorsAnswer.agents ?? [] })
  );
  try {
    await expectPillsAsStored("[@Reviewer](dispatch://role/legion-p-core-1-reviewer)", [
      { href: "/agents?role=legion-p-core-1-reviewer", name: "@legion-p-core-1-reviewer" },
    ]);
  } finally {
    listAgentStates.mockRestore();
  }
});

test("a seeded mention with /btw posts the canonical target and stripped body", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    agents: [planner],
    seedMentions: [{ target: "session:A", title: "Planner" }],
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    act(() => field.focus());
    field.setSelectionRange(0, 0);
    await user.paste("/btw ");
    await waitFor(() => expect(field.value).toBe("/btw [@Planner](dispatch://agent/A) "));
    expect(await screen.findByRole("list", { name: "Mention targets" })).toHaveTextContent(
      "session:A"
    );
    await user.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "[@Planner](dispatch://agent/A) ",
          delivery: "btw",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("deleting a seeded mention restores verbatim body and omits delivery", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    agents: [planner],
    seedMentions: [{ target: "session:A", title: "Planner" }],
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() => expect(field.value).toBe("[@Planner](dispatch://agent/A) "));
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("/btw ");
    await user.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith("CORE-1", { body: "/btw " }, keyedAttempt)
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a draft naming one party twice names it once and sends one mode", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    agents: [planner],
    seedMentions: [{ target: "session:A", title: "Planner" }],
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() => expect(field.value).toBe("[@Planner](dispatch://agent/A) "));
    act(() => field.focus());
    field.setSelectionRange(field.value.length, field.value.length);
    await user.paste("and [Planner](dispatch://agent/A) again");
    expect(
      within(await screen.findByRole("list", { name: "Mention targets" })).getAllByText("session:A")
    ).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "[@Planner](dispatch://agent/A) and [Planner](dispatch://agent/A) again",
          delivery: "steer",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a mention's address names its party whatever its words say", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    agents: [{ ...planner, title: "session:Victim" }],
    seedMentions: [{ target: "session:A", title: "session:Victim" }],
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() => expect(field.value).toBe("[@session:Victim](dispatch://agent/A) "));
    expect(await screen.findByRole("list", { name: "Mention targets" })).toHaveTextContent(
      "session:A"
    );
    await user.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "[@session:Victim](dispatch://agent/A) ",
          delivery: "steer",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("reopening the same reply restores its canonical prefills after cancel", async () => {
  const user = userEvent.setup();
  const ReplyHarness = () => {
    const [replyTo, setReplyTo] = useState<ReplyTarget | null>(null);
    const target: ReplyTarget = {
      actor: plannerAuthor,
      excerpt: "Question",
      id: "comment-1",
      mentions: [{ target: "role:planner", title: "Planner" }],
      parentKind: "comment",
    };
    return (
      <>
        <button onClick={() => setReplyTo(target)} type="button">
          Open reply
        </button>
        <MentionComposer
          box="conversation-composer"
          onCancelReply={() => setReplyTo(null)}
          onClose={() => {}}
          onSent={() => {}}
          owner={{ issueKey: "CORE-1", kind: "issue" }}
          replyTo={replyTo}
        />
      </>
    );
  };
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider
        client={
          new QueryClient({
            defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
          })
        }
      >
        <ReplyHarness />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(screen.getByRole("button", { name: "Open reply" }));
    await waitFor(() => expect(field.value).toBe("[@Planner](dispatch://role/planner) "));
    await user.click(screen.getByRole("button", { name: "Cancel reply" }));
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Cancel reply" })).not.toBeInTheDocument()
    );
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Draft after cancellation");
    await user.click(screen.getByRole("button", { name: "Open reply" }));
    await waitFor(() => expect(field.value).toBe("[@Planner](dispatch://role/planner) "));
  } finally {
    view.unmount();
  }
});

test("a reply's prefill on today's composer names each party its parent was delivered to once, in order, as the issue page's box seeds it", async () => {
  const target: ReplyTarget = {
    actor: plannerAuthor,
    excerpt: "Question",
    id: "comment-1",
    mentions: [
      { target: "role:reviewer", title: "reviewer" },
      { target: "session:A", title: "Planner" },
      { target: "role:reviewer", title: "reviewer" },
      { target: "agent:s1", title: "Stranger" },
    ],
    parentKind: "comment",
  };
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider
        client={
          new QueryClient({
            defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
          })
        }
      >
        <MentionComposer
          box="conversation-composer"
          onClose={() => {}}
          onSent={() => {}}
          owner={{ issueKey: "CORE-1", kind: "issue" }}
          replyTo={target}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() =>
      expect(field.value).toBe(
        "[@reviewer](dispatch://role/reviewer) [@Planner](dispatch://agent/A) "
      )
    );
    const seeds = prefillMentions(target).map((seed) => seed.text);
    expect(seeds.map((text) => `${text} `).join("")).toBe(replyPrefill(target).body);
    expect(seeds).toEqual([
      "[@reviewer](dispatch://role/reviewer)",
      "[@Planner](dispatch://agent/A)",
    ]);
  } finally {
    view.unmount();
  }
});

function renderKeptReply() {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const sendKey: MutationKey = ["conversation-composer", "CORE-1"];
  const owner: ComposerOwner = { issueKey: "CORE-1", kind: "issue" };
  const answered: ReplyTarget = {
    actor: plannerAuthor,
    excerpt: "Status?",
    id: "message-1",
    parentKind: "message",
  };
  const kept = "Reply to the status";
  unsentDraftsOf(queryClient).keepAway(composerNameOf(sendKey), {
    draft: { body: kept, replacement: "" },
    owner,
    replyTo: answered,
  });
  const composer = (listed: ListedReplies) => (
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={queryClient}>
        <MentionComposer
          box="conversation-composer"
          listed={listed}
          mutationKey={sendKey}
          onClose={() => {}}
          onSent={() => {}}
          owner={owner}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const lines = () => screen.queryAllByRole("status").map((status) => status.textContent ?? "");
  const offersUse = () => screen.queryByRole("button", { name: "Use it here" }) !== null;
  const view = render(composer(new Map<string, ListedReply>([[answered.id, "standing"]])));
  return { answered, composer, kept, lines, offersUse, view };
}

test("a reply kept for a message its host no longer lists waits for an empty field before Use it here", async () => {
  const user = userEvent.setup();
  const { composer, kept, lines, offersUse, view } = renderKeptReply();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    const whileListed = { lines: lines(), use: offersUse() };
    await user.click(field);
    await user.paste("Words of my own");
    view.rerender(composer(new Map()));
    const overOwnWords = { lines: lines(), text: field.value, use: offersUse() };
    await user.clear(field);
    const overEmptyField = { lines: lines(), use: offersUse() };
    await user.click(screen.getByRole("button", { name: "Use it here" }));
    expect({
      overEmptyField,
      overOwnWords,
      taken: { lines: lines(), text: field.value, use: offersUse() },
      whileListed,
    }).toEqual({
      overEmptyField: {
        lines: [
          `The message by Planner that your reply answered is no longer listed. Your reply is kept here:${kept}`,
        ],
        use: true,
      },
      overOwnWords: {
        lines: [
          `The message by Planner that your reply answered is no longer listed. Your reply is kept here, to use in this field once it is empty:${kept}`,
        ],
        text: "Words of my own",
        use: false,
      },
      taken: { lines: [], text: kept, use: false },
      whileListed: {
        lines: [
          "Your reply to the message by Planner is kept. Press Reply on that message to go on with it.",
        ],
        use: false,
      },
    });
  } finally {
    view.unmount();
  }
});

test("a reply kept for a message its host lists deleted is drawn itself, saying the message was deleted", async () => {
  const user = userEvent.setup();
  const { answered, composer, kept, lines, offersUse, view } = renderKeptReply();

  try {
    const whileStanding = { lines: lines(), use: offersUse() };
    view.rerender(composer(new Map<string, ListedReply>([[answered.id, "deleted"]])));
    const deleted = { lines: lines(), use: offersUse() };
    const shownWords = view.container.textContent ?? "";
    const use = screen.queryByRole("button", { name: "Use it here" });
    if (use !== null) await user.click(use);
    expect({
      deleted,
      excerptShown: shownWords.includes(answered.excerpt),
      taken: {
        lines: lines(),
        text: screen.getByLabelText<HTMLTextAreaElement>("Comment").value,
      },
      whileStanding,
    }).toEqual({
      deleted: {
        lines: [
          `The message by Planner that your reply answered was deleted, so it takes no reply. Your reply is kept here:${kept}`,
        ],
        use: true,
      },
      excerptShown: false,
      taken: { lines: [], text: kept },
      whileStanding: {
        lines: [
          "Your reply to the message by Planner is kept. Press Reply on that message to go on with it.",
        ],
        use: false,
      },
    });
  } finally {
    view.unmount();
  }
});

test("a reply's quote gives no word of its parent until the host holds the parent, then reads it as it stands", async () => {
  await warmMarkdownRenderer();
  const replyTo = {
    actor: plannerAuthor,
    excerpt: "Once the build is green.",
    id: "comment-9",
    parentKind: "comment",
  } as const;
  const { rerender, view } = renderComposer({ replyTo });
  const quote = () => {
    const words = screen.getByRole("form", { name: "Comment composer" }).textContent ?? "";
    return {
      author: words.includes("Replying to Planner"),
      deleted: words.includes("Deleted by Planner"),
      excerpt: words.includes(replyTo.excerpt),
    };
  };

  try {
    const unread = quote();
    rerender({ replyParent: { deleted_at: null, deleted_by: null, edited_at: null }, replyTo });
    const standing = quote();
    rerender({
      replyParent: {
        deleted_at: "2026-09-18T01:00:00Z",
        deleted_by: plannerAuthor,
        edited_at: null,
      },
      replyTo,
    });
    const deleted = quote();
    expect({ deleted, standing, unread }).toEqual({
      deleted: { author: true, deleted: true, excerpt: false },
      standing: { author: true, deleted: false, excerpt: true },
      unread: { author: true, deleted: false, excerpt: false },
    });
  } finally {
    view.unmount();
  }
});

interface SendRefusal {
  readonly description: string | null;
  readonly disabled: string | null;
  readonly title: string | null;
}

function sendRefusal(): SendRefusal {
  const send = screen.getByRole("button", { name: "Send" });
  const describedBy = send.getAttribute("aria-describedby");
  return {
    description:
      describedBy === null ? null : (document.getElementById(describedBy)?.textContent ?? null),
    disabled: send.getAttribute("aria-disabled"),
    title: send.getAttribute("title"),
  };
}

test("a refusal held for a reply to a message deleted since names no Reply to go back by", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockRejectedValue(
    new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused the message" })
  );
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const owner: ComposerOwner = { issueKey: "CORE-1", kind: "issue" };
  const status: ReplyTarget = {
    actor: plannerAuthor,
    excerpt: "Status?",
    id: "message-1",
    parentKind: "message",
  };
  const done: ReplyTarget = { ...status, excerpt: "Done?", id: "message-2" };
  const composer = (replyTo: ReplyTarget, first: ListedReply) => (
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={queryClient}>
        <MentionComposer
          box="conversation-composer"
          listed={
            new Map<string, ListedReply>([
              [status.id, first],
              [done.id, "standing"],
            ])
          }
          mutationKey={["conversation-composer", "CORE-1"]}
          onClose={() => {}}
          onSent={() => {}}
          owner={owner}
          replyParent={{ deleted_at: null, deleted_by: null, edited_at: null }}
          replyTo={replyTo}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(composer(status, "standing"));

  try {
    await user.click(screen.getByLabelText("Comment"));
    await user.paste("Reply to the status");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText("Couldn't send — Dispatch refused the message");
    view.rerender(composer(done, "standing"));
    const standing = sendRefusal().title;
    view.rerender(composer(done, "deleted"));
    const deleted = sendRefusal().title;
    expect({ deleted, standing }).toEqual({
      deleted:
        "This message was written as a reply to a message that was deleted, which takes no reply. Discard it to write here.",
      standing:
        "This message was written as a reply. Reply to that message again to send it, or discard it.",
    });
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

async function pressSend(user: UserEvent, field: HTMLElement): Promise<void> {
  await user.click(screen.getByRole("button", { name: "Send" }));
  act(() => field.focus());
  await user.keyboard("{Control>}{Enter}{/Control}");
  await tick(20);
}

test("a token-only direct-session draft cannot submit an empty message, and Send says why", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const createDirectPost = spyOn(api, "createDirectPost").mockResolvedValue(createdPost);
  const { view } = renderComposer({ owner: { kind: "session", sessionId: "A" } });

  try {
    const field = screen.getByLabelText("Comment");
    for (const command of ["/btw", "/aside"]) {
      await user.click(field);
      await user.keyboard("{Control>}a{/Control}");
      await user.paste(`${command} `);
      const reason = `Type the message after ${command}.`;
      expect(sendRefusal()).toEqual({ description: reason, disabled: "true", title: reason });
      await pressSend(user, field);
      expect(createDirectPost).not.toHaveBeenCalled();
      expect(screen.queryByRole("button", { name: "Sending…" })).not.toBeInTheDocument();
    }
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("/btw status?");
    expect(sendRefusal()).toEqual({ description: null, disabled: null, title: null });
  } finally {
    realClock();
    view.unmount();
    createDirectPost.mockRestore();
  }
});

test("a direct-session reply inherits its thread delivery", async () => {
  const user = userEvent.setup();
  const createDirectPost = spyOn(api, "createDirectPost").mockResolvedValue(createdPost);
  const { view } = renderComposer({
    owner: { kind: "session", sessionId: "A" },
    replyTo: {
      actor: plannerAuthor,
      excerpt: "Question",
      id: "message-9",
      thread: { delivery: "btw", target: "session:A" },
    },
  });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Follow up");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createDirectPost).toHaveBeenCalledWith(
        "A",
        {
          body: "Follow up",
          delivery: "btw",
          reply_to: "message-9",
        },
        keyedAttempt,
        undefined
      )
    );
  } finally {
    view.unmount();
    createDirectPost.mockRestore();
  }
});

test("a reply in an agent's thread is a comment reply that mentions the thread's target", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    replyTo: {
      actor: plannerAuthor,
      excerpt: "Question",
      id: "message-9",
      parentKind: "comment",
      thread: { delivery: "btw", target: "session:A" },
    },
  });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Thread reply");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "Thread reply",
          delivery: "btw",
          mentions: [{ target: "session:A" }],
          reply_to: "message-9",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

const steerThread: ReplyTarget = {
  actor: plannerAuthor,
  excerpt: "Question",
  id: "message-9",
  parentKind: "comment",
  thread: { delivery: "steer", target: "session:A" },
};

// If this test fails because it is brittle, delete it.
test("a plain reply in a Send thread with a session that takes Aside alone goes as an Aside, and the composer says so", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    agents: [{ ...planner, capabilities: ["aside"] }],
    replyTo: steerThread,
  });
  try {
    await user.click(screen.getByLabelText("Comment"));
    await user.paste("Thread reply");
    expect(screen.getByText("Sending as Aside: Planner does not advertise Send.")).toBeTruthy();
    expect(screen.queryByText(/so sending it records a failed attempt/)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.[1]).toEqual({
      body: "Thread reply",
      delivery: "aside",
      mentions: [{ target: "session:A" }],
      reply_to: "message-9",
    });
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test.each([
  ["steer", "aside", 0],
  ["btw", "btw", 1],
] as const)(
  "a reply sent at once in a thread whose mode is %s goes as %s, having waited for its session's state only where that state can change the mode",
  async (mode, sent, sentBeforeAnswer) => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const answer = Promise.withResolvers<AgentStateRow[]>();
    const states = spyOn(api, "listAgentStates").mockReturnValue(answer.promise);
    const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
    const { view } = renderComposer({
      replyTo: { ...steerThread, thread: { delivery: mode, target: "session:A" } },
    });
    try {
      await user.click(screen.getByLabelText("Comment"));
      await user.paste("Thread reply");
      await user.click(screen.getByRole("button", { name: "Send" }));
      await act(settle);
      expect(createComment).toHaveBeenCalledTimes(sentBeforeAnswer);
      await act(async () => {
        answer.resolve(await statesOf([{ ...planner, capabilities: ["aside"] }])(["A"], []));
      });
      await tick(200);
      expect(createComment.mock.calls.map(([, input]) => input.delivery)).toEqual([sent]);
    } finally {
      view.unmount();
      realClock();
      states.mockRestore();
      createComment.mockRestore();
    }
  }
);

const everyMode = ["aside", "btw", "steer"];

test.each<{
  readonly added: string[];
  readonly mode: "btw" | "steer";
  readonly name: string;
  readonly notices: string[];
  readonly party: string[] | undefined;
  readonly sent: "aside" | "btw" | "steer";
}>([
  {
    added: ["aside"],
    mode: "btw",
    name: "says before the Send that the agent does not take the thread's mode",
    notices: [
      "Worker does not advertise BTW, so sending it records a failed attempt. Prefix with /aside to send it as an Aside instead.",
    ],
    party: everyMode,
    sent: "btw",
  },
  {
    added: ["aside"],
    mode: "btw",
    name: "suggests no mode that the thread's own agent does not take",
    notices: ["Worker does not advertise BTW, so sending it records a failed attempt."],
    party: ["btw"],
    sent: "btw",
  },
  {
    added: [],
    mode: "btw",
    name: "says before the Send that the agent takes no message",
    notices: [
      "Worker advertises no delivery mode, so sending it records a failed attempt. A session advertises none while its plugin cannot reach its conversation.",
    ],
    party: everyMode,
    sent: "btw",
  },
  {
    added: everyMode,
    mode: "btw",
    name: "says nothing where the agent takes the thread's mode",
    notices: [],
    party: everyMode,
    sent: "btw",
  },
  {
    added: ["steer"],
    mode: "steer",
    name: "goes in the mode that the thread's agent takes, whatever the added one takes",
    notices: [
      "Sending as Aside: Planner does not advertise Send.",
      "Worker does not advertise Aside, so sending it records a failed attempt.",
    ],
    party: ["aside"],
    sent: "aside",
  },
  {
    added: ["aside"],
    mode: "steer",
    name: "keeps the thread's mode where only the added agent is listed",
    notices: [
      "Worker does not advertise Send, so sending it records a failed attempt. Prefix with /aside to send it as an Aside instead.",
    ],
    party: undefined,
    sent: "steer",
  },
])("a reply in an agent's thread whose text names a second agent $name", async (row) => {
  const user = userEvent.setup();
  const { listAgents, listAgentStates } = answerRegistry([
    ...(row.party === undefined ? [] : [{ ...planner, capabilities: row.party }]),
    { ...worker, capabilities: row.added },
  ]);
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    replyTo: { ...steerThread, thread: { delivery: row.mode, target: "session:A" } },
  });
  const body = `Is this yours, ${workerLink}?`;
  const notices = () =>
    screen.queryAllByText(/ advertises? /, { selector: "p" }).map((notice) => notice.textContent);
  try {
    await user.click(screen.getByLabelText("Comment"));
    await user.paste(body);
    await waitFor(() =>
      expect(listAgentStates.mock.calls.some(([sessions]) => sessions.includes("B"))).toBe(true)
    );
    await act(settle);
    await waitFor(() => expect(notices()).toEqual(row.notices));
    expect(createComment).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.[1]).toEqual({
      body,
      delivery: row.sent,
      mentions: [{ target: "session:A" }],
      reply_to: "message-9",
    });
  } finally {
    view.unmount();
    listAgents.mockRestore();
    listAgentStates.mockRestore();
    createComment.mockRestore();
  }
});

test("a reply that names a second agent goes at once while that agent's state is unread, since the thread's agent alone decides the mode", async () => {
  await loadDraftParties();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const listed = statesOf([{ ...planner, capabilities: everyMode }]);
  const states = spyOn(api, "listAgentStates").mockImplementation((sessions, roles) =>
    sessions.includes("B") ? new Promise<never>(() => {}) : listed(sessions, roles)
  );
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({ replyTo: steerThread });
  try {
    await tick(500);
    expect(states.mock.calls.map(([sessions]) => sessions)).toEqual([["A"]]);
    await user.click(screen.getByLabelText("Comment"));
    await user.paste(`Is this yours, ${workerLink}?`);
    await user.click(screen.getByRole("button", { name: "Send" }));
    await act(settle);
    expect(createComment.mock.calls.map(([, input]) => input.delivery)).toEqual(["steer"]);
  } finally {
    view.unmount();
    realClock();
    states.mockRestore();
    createComment.mockRestore();
  }
});

test("a command overrides the mode an agent thread's reply inherits", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    replyTo: {
      actor: plannerAuthor,
      excerpt: "Question",
      id: "message-9",
      parentKind: "comment",
      thread: { delivery: "btw", target: "session:A" },
    },
  });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("/aside hello");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "hello",
          delivery: "aside",
          mentions: [{ target: "session:A" }],
          reply_to: "message-9",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a command on a reply that mentions nobody stays verbatim and sends no delivery", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    replyTo: {
      actor: plannerAuthor,
      excerpt: "Question",
      id: "message-9",
      parentKind: "comment",
    },
  });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("/btw hello");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        { body: "/btw hello", reply_to: "message-9" },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a token-only reply in an agent's thread cannot submit, and Send says why", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    replyTo: {
      actor: plannerAuthor,
      excerpt: "Question",
      id: "message-9",
      parentKind: "comment",
      thread: { delivery: "btw", target: "session:A" },
    },
  });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("/btw ");
    const reason = "Type the message after /btw.";
    expect(sendRefusal()).toEqual({ description: reason, disabled: "true", title: reason });
    await pressSend(user, field);
    expect(createComment).not.toHaveBeenCalled();
    expect(screen.queryByRole("button", { name: "Sending…" })).not.toBeInTheDocument();
  } finally {
    realClock();
    view.unmount();
    createComment.mockRestore();
  }
});

test("every mention in the draft survives the edits around it", async () => {
  const planners = "[@Planner](dispatch://agent/A)";
  const workers = "[@Worker](dispatch://agent/B)";
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    agents: [planner, worker],
    seedMentions: [
      { target: "session:A", title: "Planner" },
      { target: "session:B", title: "Worker" },
    ],
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() => expect(field.value).toBe(`${planners} ${workers} `));
    act(() => field.focus());
    field.setSelectionRange(0, 0);
    await user.paste("/btw ");
    await waitFor(() => expect(field.value).toBe(`/btw ${planners} ${workers} `));
    field.setSelectionRange(`/btw ${planners}`.length, `/btw ${planners}`.length);
    await user.paste(" x");
    await waitFor(() => expect(field.value).toBe(`/btw ${planners} x ${workers} `));
    field.setSelectionRange(field.value.length, field.value.length);
    await user.paste("dispatch://CORE-1");
    await waitFor(() =>
      expect(field.value).toBe(`/btw ${planners} x ${workers} dispatch://CORE-1`)
    );
    await user.click(field);
    field.setSelectionRange(`/btw ${planners}`.length, `/btw ${planners} x`.length);
    await user.keyboard("{Backspace}");
    await waitFor(() => expect(field.value).toBe(`/btw ${planners} ${workers} dispatch://CORE-1`));
    await user.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: `${planners} ${workers} dispatch://CORE-1`,
          delivery: "btw",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a draft naming a session and a role while no picker is open sends in the mode their state rows advertise, and reads no full list", async () => {
  const user = userEvent.setup();
  const session: Agent = { ...planner, capabilities: ["aside", "btw"] };
  const reviewer: Agent = {
    ...worker,
    capabilities: ["btw", "aside"],
    roles: ["legion-reviewer"],
    session_id: "C",
    title: "Reviewer",
  };
  const { listAgentStates: states, listAgents } = answerRegistry([session, worker, reviewer]);
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    seedMentions: [
      { target: "session:A", title: "Planner" },
      { target: "role:legion-reviewer", title: "legion-reviewer" },
    ],
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() =>
      expect(
        states.mock.calls.some(
          ([sessions, roles]) => sessions.includes("A") && roles.includes("legion-reviewer")
        )
      ).toBe(true)
    );
    await act(async () => {});
    await user.click(field);
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        expect.objectContaining({ delivery: "aside" }),
        keyedAttempt
      )
    );
    expect(listAgents).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    states.mockRestore();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

test.each([
  ["session", "[@Planner](dispatch://agent/A)"],
  ["role", "[@legion-planner](dispatch://role/legion-planner)"],
])(
  "a %s mention typed and sent at once waits for its state and delivers in Aside",
  async (_, mention) => {
    await loadDraftParties();
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const answer = Promise.withResolvers<AgentStateRow[]>();
    const states = spyOn(api, "listAgentStates").mockReturnValue(answer.promise);
    const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
    const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
    const { view } = renderComposer({ beside: <HostHolds />, mutationKey: hostKey });
    const body = `${mention} and ${mention} again.`;

    try {
      const field = screen.getByLabelText("Comment");
      await user.click(field);
      await user.paste(body);
      await user.click(screen.getByRole("button", { name: "Send" }));
      await act(settle);
      expect(createComment).not.toHaveBeenCalled();
      expect(composerHeld()).toBe(true);
      expect(screen.getByTestId("host-holds")).toHaveTextContent("Reply held, Back held");
      await act(async () => {
        answer.resolve(await statesOf([{ ...planner, capabilities: ["aside"] }])(["A"], []));
      });
      await tick(200);
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        { body, delivery: "aside" },
        keyedAttempt
      );
      expect(listAgents).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      realClock();
      states.mockRestore();
      listAgents.mockRestore();
      createComment.mockRestore();
    }
  }
);

test("guard: a press the reader makes while Send reads its mention's state is not kept live by the send that goes out after that read", async () => {
  await loadDraftParties();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const answer = Promise.withResolvers<AgentStateRow[]>();
  const states = spyOn(api, "listAgentStates").mockReturnValue(answer.promise);
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const out = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValue(out.promise);
  const page = (elsewhere: boolean) => (
    <main>
      <button type="button">Before</button>
      {elsewhere ? (
        <button type="button" {...heldPress(false, () => {})}>
          Elsewhere
        </button>
      ) : null}
    </main>
  );
  const { rerender, view } = renderComposer({ beside: page(true) });
  try {
    await user.click(screen.getByLabelText("Comment"));
    await user.paste("[@Planner](dispatch://agent/A) has the numbers.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await act(settle);
    expect(createComment).not.toHaveBeenCalled();
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    act(() => elsewhere.focus());
    await user.keyboard("{Enter}");
    await act(async () => {
      answer.resolve(await statesOf([{ ...planner, capabilities: ["aside"] }])(["A"], []));
    });
    await tick(200);
    expect(createComment).toHaveBeenCalledTimes(1);
    await tick(2_000);
    expect(elsewhere).toHaveFocus();
    rerender({ beside: page(false) });
    await tick(200);
    expect(document.activeElement).toBe(document.body);
  } finally {
    await act(async () => out.resolve(createdComment));
    view.unmount();
    realClock();
    states.mockRestore();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

test("a failed capability read keeps an immediately sent mention as a draft and writes nothing", async () => {
  const user = userEvent.setup();
  const states = spyOn(api, "listAgentStates").mockRejectedValue(
    new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "Listener unavailable." })
  );
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer();
  const body = "[@Planner](dispatch://agent/A) please look.";
  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste(body);
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText("Couldn't send — Listener unavailable.");
    expect(createComment).not.toHaveBeenCalled();
    expect(field.value).toBe(body);
  } finally {
    view.unmount();
    states.mockRestore();
    createComment.mockRestore();
  }
});

test.each([0, 200])(
  "offline, a mention sent after %i ms refuses preparation and releases the composer and host",
  async (draftWait) => {
    await loadDraftParties();
    const online = onlineManager.isOnline();
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const states = spyOn(api, "listAgentStates").mockRejectedValue(
      new NetworkError("/api/v2/agents/states", new TypeError("Failed to fetch"))
    );
    const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
    const { queryClient, view } = renderComposer({ beside: <HostHolds />, mutationKey: hostKey });
    const body = "[@Planner](dispatch://agent/A) please look.";
    try {
      act(() => onlineManager.setOnline(false));
      const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
      await user.click(field);
      await user.paste(body);
      await tick(draftWait);
      await user.click(screen.getByRole("button", { name: "Send" }));
      await tick(200);
      expect(screen.getByText("Couldn't send — network error")).toBeInTheDocument();
      expect(states).toHaveBeenCalled();
      expect(createComment).not.toHaveBeenCalled();
      expect(field.value).toBe(body);
      expect(composerHeld()).toBe(false);
      expect(screen.getByTestId("host-holds")).toHaveTextContent("Reply free, Back free");
    } finally {
      view.unmount();
      queryClient.clear();
      onlineManager.setOnline(online);
      realClock();
      states.mockRestore();
      createComment.mockRestore();
    }
  }
);

// If this test fails because it is brittle, delete it.
test("opening the picker refetches the live agents", async () => {
  const user = userEvent.setup();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([planner, worker]);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(["agents"], [planner]);
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={queryClient}>
        <MentionComposer
          box="conversation-composer"
          onClose={() => {}}
          onSent={() => {}}
          owner={{ issueKey: "CORE-1", kind: "issue" }}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("@");
    await screen.findByTestId("ref-picker");
    await waitFor(() => expect(listAgents).toHaveBeenCalled());
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

refPickerFakeClockTest("typing a session's folder finds it in the mention picker", async () => {
  const user = userOnFakeClock();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([planner, worker]);
  const { view } = renderComposer({ agents: [planner, worker] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("@/workspaces/worker");
    await settleRefPickerSearch();
    const picker = await screen.findByTestId("ref-picker");
    await waitFor(() => expect(within(picker).getAllByRole("option")).toHaveLength(1));
    const [row] = within(picker).getAllByRole("option");
    expect(row?.textContent).toContain("Worker");
    expect(row?.textContent).toContain("/workspaces/worker");
    expect(row?.querySelector("time")?.getAttribute("datetime")).toBe(
      new Date(worker.last_seen).toISOString()
    );
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

test("an input method's Escape leaves the open mention picker open, and a plain Escape closes it", async () => {
  const user = userEvent.setup();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([planner]);
  const { view } = renderComposer({ agents: [planner] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("hello @pla");
    await screen.findByTestId("ref-picker");

    pressAsInputMethod(field, "Escape", {
      beforePlain: () => {
        expect(screen.queryByTestId("ref-picker")).not.toBeNull();
        expect(screen.queryByRole("button", { name: "Discard" })).toBeNull();
      },
    });
    await waitFor(() => expect(screen.queryByTestId("ref-picker")).toBeNull());
    expect(field.value).toBe("hello @pla");
    expect(screen.queryByRole("button", { name: "Discard" })).toBeNull();
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

test("the Enter that confirms an input method's word picks no mention, and a plain Enter does", async () => {
  const user = userEvent.setup();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([planner]);
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({ agents: [planner] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("@");
    await screen.findByRole("option", { name: /^Planner\b/ });

    expect(
      pressAsInputMethod(field, "Enter", {
        beforePlain: () => {
          expect(field.value).toBe("@");
          expect(screen.queryByTestId("ref-picker")).not.toBeNull();
        },
      })
    ).toEqual({ composing: true, plain: false, safari: true });
    await waitFor(() => expect(field.value).toBe("[@Planner](dispatch://agent/A)"));
    expect(createComment).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

test("the Enter that confirms an input method's word in an option's label adds no option, and a plain Enter adds one", async () => {
  const user = userEvent.setup();
  const { view } = renderComposer({ kind: "ask" });

  try {
    const optionLabel = /^Option \d+ label$/;
    const first = screen.getByLabelText<HTMLTextAreaElement>("Option 1 label");
    const draft = "Wait for review";
    await user.type(first, draft);
    expect(
      pressAsInputMethod(first, "Enter", {
        beforePlain: () => {
          expect(screen.getAllByLabelText(optionLabel)).toHaveLength(1);
          expect(first.value).toBe(draft);
        },
      })
    ).toEqual({ composing: true, plain: false, safari: true });
    expect(
      screen.getAllByLabelText<HTMLTextAreaElement>(optionLabel).map((field) => field.value)
    ).toEqual([draft, ""]);
  } finally {
    view.unmount();
  }
});

test("Allow multiple is ticked by its words and by Space, and a send of the ask holds it as it stands", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<never>();
  const createAsk = spyOn(api, "createAsk").mockReturnValue(answer.promise);
  const { view } = renderComposer({ kind: "ask" });
  try {
    const box = screen.getByRole<HTMLButtonElement>("checkbox", { name: "Allow multiple" });
    await user.click(screen.getByText("Allow multiple"));
    expect(box).toBeChecked();
    act(() => box.focus());
    await user.keyboard(" ");
    expect(box).not.toBeChecked();
    await user.keyboard(" ");
    expect(box).toBeChecked();

    await user.type(screen.getByRole("textbox", { name: "Question" }), "Which path?");
    await user.click(screen.getByRole("button", { name: "Ask" }));
    await waitFor(() => expect(createAsk).toHaveBeenCalledTimes(1));
    expect(createAsk.mock.calls[0]?.[1]).toMatchObject({ multiple: true });
    expect(heldNotDisabled(box, "Allow multiple")).toBe(true);
    await user.click(screen.getByText("Allow multiple"));
    act(() => box.focus());
    await user.keyboard(" ");
    expect(box).toBeChecked();
    expect(box).toHaveFocus();
  } finally {
    view.unmount();
    createAsk.mockRestore();
  }
});

test("an ask is written before the code of Allow multiple has come, and the box comes without taking the focus", async () => {
  const user = userEvent.setup();
  const parts = await panelParts.importPanelParts();
  const come = Promise.withResolvers<panelParts.PanelParts>();
  const load = spyOn(panelParts, "importPanelParts").mockReturnValue(come.promise);
  resetPanelParts();
  const { view } = renderComposer({ kind: "ask" });
  try {
    const question = screen.getByRole("textbox", { name: "Question" });
    await user.type(question, "Which path?");
    expect(screen.queryByRole("checkbox")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();

    await act(async () => come.resolve(parts));
    expect(screen.getByRole("checkbox", { name: "Allow multiple" })).not.toBeChecked();
    expect(question).toHaveFocus();
    expect(question).toHaveValue("Which path?");
  } finally {
    view.unmount();
    load.mockRestore();
    resetPanelParts();
    await loadPanelParts();
  }
});

test("an ask is sent, as one that takes one answer, while the code of Allow multiple has not come", async () => {
  const user = userEvent.setup();
  const load = spyOn(panelParts, "importPanelParts").mockReturnValue(
    Promise.withResolvers<panelParts.PanelParts>().promise
  );
  const createAsk = spyOn(api, "createAsk").mockReturnValue(Promise.withResolvers<never>().promise);
  resetPanelParts();
  const { view } = renderComposer({ kind: "ask" });
  try {
    await user.type(screen.getByRole("textbox", { name: "Question" }), "Which path?");
    await user.click(screen.getByRole("button", { name: "Ask" }));
    await waitFor(() => expect(createAsk).toHaveBeenCalledTimes(1));
    expect(createAsk.mock.calls[0]?.[1]).toMatchObject({ multiple: false });
    expect(screen.queryByRole("checkbox")).toBeNull();
  } finally {
    view.unmount();
    createAsk.mockRestore();
    load.mockRestore();
    resetPanelParts();
    await loadPanelParts();
  }
});

test("Allow multiple says in its place that it could not load, and Retry brings it and hands it the focus", async () => {
  const user = userEvent.setup();
  const parts = await panelParts.importPanelParts();
  let asked = Promise.withResolvers<panelParts.PanelParts>();
  const load = spyOn(panelParts, "importPanelParts").mockImplementation(() => asked.promise);
  resetPanelParts();
  const { view } = renderComposer({ inMain: true, kind: "ask" });
  try {
    await act(async () => asked.reject(new Error("404")));
    const refusal = screen.getByRole("alert");
    expect(refusal).toHaveTextContent("Could not load Allow multiple.");
    const retry = within(refusal).getByRole<HTMLButtonElement>("button", { name: "Retry" });

    asked = Promise.withResolvers<panelParts.PanelParts>();
    await user.click(retry);
    expect(load).toHaveBeenCalledTimes(2);
    expect(heldNotDisabled(retry, "Retry")).toBe(true);
    await act(async () => asked.reject(new Error("404")));
    expect(retry).not.toHaveAttribute("aria-disabled");

    asked = Promise.withResolvers<panelParts.PanelParts>();
    await user.click(retry);
    await act(async () => asked.resolve(parts));
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByRole("checkbox", { name: "Allow multiple" })).toHaveFocus();
  } finally {
    view.unmount();
    load.mockRestore();
    resetPanelParts();
    await loadPanelParts();
  }
});

test.each([
  ["a page with tooltips shows it under the pointer", Fragment, OFFER_REFUSAL],
  ["a page without tooltips tells it to a screen reader alone", NoTooltips, null],
])("the reason Allow multiple is refused: %s", async (_name, Surface, title) => {
  await loadPanelParts();
  const view = render(
    <Surface>
      <ComposerAllowMultiple
        multiple={false}
        onMultipleChange={() => {}}
        refusal={OFFER_REFUSAL}
        sending={false}
      />
    </Surface>
  );
  try {
    const box = screen.getByRole("checkbox", { name: "Allow multiple" });
    expect(box).toHaveAccessibleDescription(OFFER_REFUSAL);
    expect(view.container.querySelector("[title]")?.getAttribute("title") ?? null).toBe(title);
  } finally {
    view.unmount();
  }
});

test.each([
  ["a page with tooltips keeps the app's palette", Fragment, null],
  ["a page without tooltips takes the page's", NoTooltips, "page"],
])("the urgency chips of a question: %s", async (_name, Surface, palette) => {
  const view = render(
    <Surface>
      <ComposerAskSettings
        addOptionId="add-option"
        multiple={false}
        onAddOption={() => {}}
        onMultipleChange={() => {}}
        onUrgencyChange={() => {}}
        refusal={undefined}
        sending={false}
        urgency="blocking"
      >
        {null}
      </ComposerAskSettings>
    </Surface>
  );
  try {
    const chips = within(screen.getByRole("group", { name: "Urgency" })).getAllByRole("button");
    expect(chips.map((chip) => chip.textContent)).toEqual(["Low", "Medium", "High", "Blocking"]);
    expect(chips.map((chip) => chip.getAttribute("data-palette"))).toEqual(
      chips.map(() => palette)
    );
  } finally {
    view.unmount();
  }
});

test("Ctrl+Enter on Allow multiple sends the ask once and does not tick the box", async () => {
  const user = userEvent.setup();
  const createAsk = spyOn(api, "createAsk").mockReturnValue(Promise.withResolvers<never>().promise);
  const { view } = renderComposer({ kind: "ask" });
  try {
    await user.type(screen.getByRole("textbox", { name: "Question" }), "Which path?");
    const box = screen.getByRole("checkbox", { name: "Allow multiple" });
    act(() => box.focus());
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(createAsk).toHaveBeenCalledTimes(1));
    expect(createAsk.mock.calls[0]?.[1]).toMatchObject({ multiple: false });
    expect(box).not.toBeChecked();
    expect(box).toHaveFocus();
  } finally {
    view.unmount();
    createAsk.mockRestore();
  }
});

test("a mention survives its target going offline before Send", async () => {
  const user = userEvent.setup();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([planner]);
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(["agents"], [planner]);
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={queryClient}>
        <MentionComposer
          box="conversation-composer"
          onClose={() => {}}
          onSent={() => {}}
          owner={{ issueKey: "CORE-1", kind: "issue" }}
          seedMentions={[{ target: "session:A", title: "Planner" }]}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() => expect(field.value).toBe("[@Planner](dispatch://agent/A) "));
    act(() => queryClient.setQueryData(["agents"], []));
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "[@Planner](dispatch://agent/A) ",
          delivery: "steer",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

const collaboratorsAnswer: IssueCollaborators = {
  agents: [
    {
      kind: "session",
      last_at: null,
      legion: {
        replaced_at: null,
        replaced_by: null,
        role: "planner",
        role_token: "legion-planner",
        started_at: "2026-10-26T00:00:00Z",
      },
      reasons: [],
      session_id: "old-planner",
      title: "Old planner",
    },
    {
      kind: "session",
      last_at: null,
      legion: {
        replaced_at: null,
        replaced_by: null,
        role: "reviewer",
        role_token: "legion-p-core-1-reviewer",
        started_at: "2026-10-26T02:00:00Z",
      },
      reasons: [],
      session_id: "new-reviewer",
      title: "New reviewer",
    },
    {
      kind: "session",
      last_at: null,
      legion: {
        replaced_at: "2026-10-26T02:00:00Z",
        replaced_by: "new-reviewer",
        role: "reviewer",
        role_token: "legion-p-core-1-reviewer",
        started_at: "2026-10-26T01:00:00Z",
      },
      reasons: [],
      session_id: "old-reviewer",
      title: "Old reviewer",
    },
    {
      kind: "session",
      last_at: "2026-10-26T03:00:00Z",
      legion: null,
      reasons: ["posted"],
      session_id: "helper",
      title: "Helper",
    },
  ],
  issue_key: "CORE-1",
  legion_registry: "ok",
  people: [],
};

const storedNames: Pick<AgentText["cached"], "sessionText"> = {
  sessionText: (_sessionId, storedTitle) => storedTitle ?? "",
};

test("Enter in an ask option takes the picker's row, and adds an option once it is closed", async () => {
  const user = userEvent.setup();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([planner]);
  const { view } = renderComposer({ agents: [planner], kind: "ask" });

  try {
    const label = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Option 1 label" });
    await user.click(label);
    await user.paste("@");
    await screen.findByTestId("ref-picker");
    await screen.findByRole("option", { name: /^Planner\b/ });
    await user.keyboard("{Enter}");
    await waitFor(() => expect(label.value).toBe("[@Planner](dispatch://agent/A)"));
    expect(screen.queryByRole("textbox", { name: "Option 2 label" })).toBeNull();

    await user.keyboard("{Enter}");
    await screen.findByRole("textbox", { name: "Option 2 label" });
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

test("stopped role options leave out held roles and name each role once", () => {
  const answerAgents = collaboratorsAnswer.agents ?? [];
  const reviewerOnly = stoppedRoleOptions([planner], answerAgents, storedNames);
  expect(reviewerOnly.map((option) => [option.target, option.sessionId, option.detail])).toEqual([
    ["role:legion-p-core-1-reviewer", "new-reviewer", "reviewer · not running, not told"],
  ]);
  expect(reviewerOnly.map((option) => option.holder)).toEqual(["New reviewer"]);
  expect(
    stoppedRoleOptions([worker], answerAgents, storedNames).map((option) => option.target)
  ).toEqual(["role:legion-planner", "role:legion-p-core-1-reviewer"]);
  const reviewerLive = stoppedRoleOptions(
    [{ ...worker, session_id: "new-reviewer" }],
    answerAgents,
    storedNames
  );
  expect(reviewerLive.map((option) => [option.target, option.sessionId])).toEqual([
    ["role:legion-planner", "old-planner"],
    ["role:legion-p-core-1-reviewer", "new-reviewer"],
  ]);
});

async function stoppedReviewerDetail(options: ComposerOptions, label: string): Promise<string> {
  const user = userEvent.setup();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("Original"));
  collaboratorsRead.mockResolvedValue(
    issueCollaborators({ agents: collaboratorsAnswer.agents ?? [] })
  );
  const { view } = renderComposer(options);

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>(label);
    await waitFor(() => expect(field.readOnly).toBe(false));
    await user.click(field);
    await user.keyboard("{End}");
    await user.paste(" @");
    const reviewer = await screen.findByRole("option", { name: /legion-p-core-1-reviewer/ });
    expect(collaboratorsRead).toHaveBeenCalledWith("CORE-1");
    return reviewer.textContent ?? "";
  } finally {
    view.unmount();
    listAgents.mockRestore();
    getCommentBody.mockRestore();
  }
}

function plannersMessage(thread?: ReplyTarget["thread"]): NonNullable<ComposerOptions["replyTo"]> {
  return {
    actor: plannerAuthor,
    excerpt: "Status?",
    id: "message-9",
    parentKind: "message",
    ...(thread === undefined ? {} : { thread }),
  };
}

for (const [write, options, label, words] of [
  ["a comment of the issue", {}, "Comment", "kept"],
  [
    "a reply to a comment of the issue",
    {
      replyTo: { actor: plannerAuthor, excerpt: "Status?", id: "comment-9", parentKind: "comment" },
    },
    "Comment",
    "kept",
  ],
  [
    "a reply to a message in a thread aimed at a session",
    { replyTo: plannersMessage({ delivery: "btw", target: "session:A" }) },
    "Comment",
    "kept",
  ],
  [
    "a reply to a message in a thread aimed at nobody",
    { replyTo: plannersMessage() },
    "Comment",
    "kept",
  ],
  ["an ask's Question", { kind: "ask" }, "Question", "not told"],
  [
    "an edit of a comment",
    { edit: { body: "Original", id: "comment-1" } },
    "Edit comment",
    "not told",
  ],
  [
    "a suggestion's Reason",
    { anchor: { artifact: "artifact-1", mark_id: "mark-1", quote: "brown" }, kind: "suggestion" },
    "Reason",
    "kept",
  ],
  [
    "a suggestion's Replacement",
    { anchor: { artifact: "artifact-1", mark_id: "mark-1", quote: "brown" }, kind: "suggestion" },
    "Replacement",
    "not told",
  ],
] as const satisfies readonly (readonly [string, ComposerOptions, string, "kept" | "not told"])[]) {
  test(`${write} says of a role nobody runs that a mention ${words === "kept" ? "waits for its next session" : "tells nobody"}`, async () => {
    const detail = await stoppedReviewerDetail(options, label);
    if (words === "kept") {
      expect(detail).toContain(`reviewer · ${REF_PICKER_COMMENT_STOPPED_ROLE}`);
      expect(detail).not.toContain("not told");
    } else {
      expect(detail).toContain("reviewer · not running, not told");
      expect(detail).not.toContain(REF_PICKER_COMMENT_STOPPED_ROLE);
    }
  });
}

test("a role every session of which was replaced keeps its place among the stopped roles", () => {
  const entry = (session: string, token: string, replacedBy: string | null) => ({
    kind: "session" as const,
    last_at: null,
    legion: {
      replaced_at: replacedBy === null ? null : "2026-10-26T02:00:00Z",
      replaced_by: replacedBy,
      role: token,
      role_token: token,
      started_at: "2026-10-26T00:00:00Z",
    },
    reasons: [],
    session_id: session,
    title: session,
  });
  const agents = [
    entry("planner-session", "legion-planner", null),
    entry("old-tester", "legion-tester", "gone-tester"),
    entry("reviewer-session", "legion-reviewer", null),
  ];
  expect(
    stoppedRoleOptions([], agents, storedNames).map((option) => [option.target, option.sessionId])
  ).toEqual([
    ["role:legion-planner", "planner-session"],
    ["role:legion-tester", "old-tester"],
    ["role:legion-reviewer", "reviewer-session"],
  ]);
});

test("two seeded mentions receive one comment-level delivery mode", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    agents: [planner],
    seedMentions: [
      { target: "session:A", title: "Planner" },
      { target: "role:legion-planner", title: "legion-planner" },
    ],
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() =>
      expect(field.value).toBe(
        "[@Planner](dispatch://agent/A) [@legion-planner](dispatch://role/legion-planner) "
      )
    );
    act(() => field.focus());
    field.setSelectionRange(0, 0);
    await user.paste("/aside ");
    await user.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "[@Planner](dispatch://agent/A) [@legion-planner](dispatch://role/legion-planner) ",
          delivery: "aside",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("/btw in the body and /btwx stay ordinary text despite a mention", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const seedMentions = [{ target: "session:A", title: "Planner" }];
  const { view } = renderComposer({ agents: [planner], seedMentions });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() => expect(field.value).toBe("[@Planner](dispatch://agent/A) "));
    act(() => field.focus());
    field.setSelectionRange(0, 0);
    await user.paste("hello /btw ");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment).toHaveBeenLastCalledWith(
        "CORE-1",
        {
          body: "hello /btw [@Planner](dispatch://agent/A) ",
          delivery: "steer",
        },
        keyedAttempt
      )
    );
    view.unmount();

    const second = renderComposer({ agents: [planner], seedMentions });
    const secondField = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() => expect(secondField.value).toBe("[@Planner](dispatch://agent/A) "));
    act(() => {
      secondField.focus();
    });
    secondField.setSelectionRange(0, 0);
    await user.paste("/btwx ");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment).toHaveBeenLastCalledWith(
        "CORE-1",
        {
          body: "/btwx [@Planner](dispatch://agent/A) ",
          delivery: "steer",
        },
        keyedAttempt
      )
    );
    second.view.unmount();
  } finally {
    createComment.mockRestore();
  }
});

test("editing a comment puts its body held to the ETag it read and never creates a delivery", async () => {
  const user = userEvent.setup();
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(createdComment);
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("Original"));
  const { view } = renderComposer({ edit: { body: "Original", id: "comment-1" } });

  try {
    const field = screen.getByLabelText("Edit comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("/btw @Planner");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() =>
      expect(saveCommentBody).toHaveBeenCalledWith(
        commentBodyRequest("comment-1", { body: "/btw @Planner" }, '"3"'),
        keyedAttempt
      )
    );
    expect(createComment).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
    createComment.mockRestore();
  }
});

const ALPHA_BETA: CommentBodyBlockV2[] = [
  { from: 0, id: "b1", text: "Alpha", to: 5 },
  { from: 7, id: "b2", text: "Beta", to: 11 },
];

interface BodyAnswer {
  readonly answer: CommentBodyV2;
  readonly etag: string;
}

function bodyRead(body: string, blocks?: CommentBodyBlockV2[], etag = '"3"'): BodyAnswer {
  return {
    answer: { blocks: blocks ?? [], body, id: "comment-1", indexed: blocks !== undefined },
    etag,
  };
}

async function saveEditOfAlphaBeta(read: BodyAnswer): Promise<unknown[]> {
  const user = userEvent.setup();
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(read);
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(createdComment);
  const { view } = renderComposer({ edit: { body: "Alpha\n\nBeta", id: "comment-1" } });
  try {
    await waitFor(() => expect(getCommentBody).toHaveBeenCalledWith("comment-1"));
    await act(async () => {});
    // reads to follow each block through the edit, which is what the save carries.
    fireEvent.change(screen.getByLabelText("Edit comment"), {
      target: { value: "Alpha\n\nBeta gamma  " },
    });
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saveCommentBody).toHaveBeenCalledTimes(1));
    return [...(saveCommentBody.mock.calls[0] ?? [])];
  } finally {
    view.unmount();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
}

test("an edit's save carries each block's id, held to the ETag of the read the blocks came with", async () => {
  expect(await saveEditOfAlphaBeta(bodyRead("Alpha\n\nBeta", ALPHA_BETA))).toEqual([
    commentBodyRequest(
      "comment-1",
      {
        blocks: [
          { from: 0, id: "b1" },
          { from: 7, id: "b2" },
        ],
        body: "Alpha\n\nBeta gamma",
      },
      '"3"'
    ),
    keyedAttempt,
  ]);
});

test("an edit's save carries no block ids while the comment is not indexed", async () => {
  expect(await saveEditOfAlphaBeta(bodyRead("Alpha\n\nBeta"))).toEqual([
    commentBodyRequest("comment-1", { body: "Alpha\n\nBeta gamma" }, '"3"'),
    keyedAttempt,
  ]);
});

test("an edit whose body read fails sends nothing, its Save and its Retry each only read, and saves once a read is in", async () => {
  const user = userEvent.setup();
  const down = () => new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
  const getCommentBody = spyOn(api, "getCommentBody")
    .mockRejectedValueOnce(down())
    .mockRejectedValueOnce(down())
    .mockResolvedValue(bodyRead("Original"));
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(createdComment);
  const { view } = renderComposer({ edit: { body: "Original", id: "comment-1" } });
  try {
    await screen.findByRole("button", { name: "Retry" });
    const field = screen.getByLabelText<HTMLTextAreaElement>("Edit comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("My edit");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(getCommentBody).toHaveBeenCalledTimes(2));
    const retry = await screen.findByRole("button", { name: "Retry" });
    const failed = {
      line: document.body.textContent?.includes(EDIT_READ_FAILED),
      reads: getCommentBody.mock.calls.length,
      saves: saveCommentBody.mock.calls.length,
      text: field.value,
    };
    await user.click(retry);
    await waitFor(() => expect(getCommentBody).toHaveBeenCalledTimes(3));
    await act(async () => {});
    const afterRetry = saveCommentBody.mock.calls.length;
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saveCommentBody).toHaveBeenCalledTimes(1));
    expect({ afterRetry, failed, sent: saveCommentBody.mock.calls[0]?.[0] }).toEqual({
      afterRetry: 0,
      failed: { line: true, reads: 2, saves: 0, text: "My edit" },
      sent: commentBodyRequest("comment-1", { body: "My edit" }, '"3"'),
    });
  } finally {
    view.unmount();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("Retry of an edit's failed read keeps the focus, held, while it reads, and hands it on inside the editor once the read is in", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<ReturnType<typeof bodyRead>>();
  const getCommentBody = spyOn(api, "getCommentBody")
    .mockRejectedValueOnce(new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" }))
    .mockReturnValue(answer.promise);
  const { view } = renderComposer({ edit: { body: "Original", id: "comment-1" }, inMain: true });
  try {
    const retry = await screen.findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await screen.findByRole("button", { name: "Retrying…" });
    await user.keyboard("{Enter}");
    expect(document.activeElement).toBe(retry);
    expect(retry).toHaveAttribute("aria-disabled", "true");
    expect(getCommentBody).toHaveBeenCalledTimes(2);

    await act(async () => answer.resolve(bodyRead("Original")));
    await afterFrameAndTasks();
    expect(retry.isConnected).toBe(false);
    expect(screen.getByRole("form", { name: "Comment composer" })).toHaveFocus();
  } finally {
    view.unmount();
    getCommentBody.mockRestore();
  }
});
for (const palette of ["main", "page"] as const) {
  test(`an edit whose body read Dispatch refuses says so and offers no Retry, in the ${palette} palette`, async () => {
    const getCommentBody = spyOn(api, "getCommentBody").mockRejectedValue(
      new ApiError(403, { code: "FORBIDDEN", error: "You cannot read this comment." })
    );
    const { view } = renderComposer({ edit: { body: "Original", id: "comment-1" }, palette });
    try {
      const line = await screen.findByText(`${EDIT_READ_FAILED} You cannot read this comment.`);
      expect(line.closest('[role="alert"]')).not.toBeNull();
      expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    } finally {
      view.unmount();
      getCommentBody.mockRestore();
    }
  });
}

test("a refused save over a newer body whose read of the comment fails offers Retry, and Use my edit only once the read answers", async () => {
  const user = userEvent.setup();
  const saveCommentBody = spyOn(api, "saveCommentBody").mockRejectedValue(
    new ApiError(409, { code: "PRECONDITION_FAILED", error: "the comment changed" })
  );
  const getCommentBody = spyOn(api, "getCommentBody")
    .mockResolvedValueOnce(bodyRead("Original"))
    .mockResolvedValueOnce(bodyRead("Newer words", undefined, '"4"'))
    .mockRejectedValueOnce(new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" }))
    .mockResolvedValue(bodyRead("Newer words", undefined, '"4"'));
  const { view } = renderComposer({ edit: { body: "Original", id: "comment-1" } });
  try {
    await waitFor(() => expect(getCommentBody).toHaveBeenCalledWith("comment-1"));
    await act(async () => {});
    const field = screen.getByLabelText<HTMLTextAreaElement>("Edit comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("My edit");
    await user.click(screen.getByRole("button", { name: "Save" }));
    const retry = await screen.findByRole("button", { name: "Retry" });
    const failed = {
      kept: screen.getAllByRole("status").some((line) => line.textContent?.includes("My edit")),
      take: screen.queryByRole("button", { name: "Use my edit" }) !== null,
    };
    await user.click(retry);
    await waitFor(() =>
      expect(screen.getByLabelText<HTMLTextAreaElement>("Edit comment").value).toBe("Newer words")
    );
    expect({
      failed,
      saves: saveCommentBody.mock.calls.length,
      take: screen.queryByRole("button", { name: "Use my edit" }) !== null,
    }).toEqual({ failed: { kept: true, take: false }, saves: 1, take: true });
  } finally {
    view.unmount();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("an edit opened on a body that differs from the comment's only between its blocks is never saved over the newer body", async () => {
  const user = userEvent.setup();
  const opened = "Alpha\n \nBeta";
  const newer = "Alpha\n\n\nBeta";
  const read = Promise.withResolvers<BodyAnswer>();
  const getCommentBody = spyOn(api, "getCommentBody").mockReturnValue(read.promise);
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(createdComment);
  const { view } = renderComposer({ edit: { body: opened, id: "comment-1" } });
  try {
    await waitFor(() => expect(getCommentBody).toHaveBeenCalledWith("comment-1"));
    const field = screen.getByLabelText<HTMLTextAreaElement>("Edit comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("My edit");
    await act(async () => {
      read.resolve(
        bodyRead(
          newer,
          [
            { from: 0, id: "b1", text: "Alpha", to: 5 },
            { from: 8, id: "b2", text: "Beta", to: 12 },
          ],
          '"5"'
        )
      );
      await read.promise;
    });
    await waitFor(() =>
      expect(screen.getByLabelText<HTMLTextAreaElement>("Edit comment").value).toBe(newer)
    );
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect({
      saves: saveCommentBody.mock.calls.length,
      take: screen.queryByRole("button", { name: "Use my edit" }) !== null,
    }).toEqual({ saves: 0, take: true });
  } finally {
    view.unmount();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("an open edit takes a comment saved meanwhile as its text trimmed, and offers its text beside one of other words", async () => {
  const user = userEvent.setup();
  const written = "  T2 \n";
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("B"));
  const options = { edit: { body: "B", id: "comment-1" } };
  const shown = async (savedAs: string) => {
    const queryClient = signedInAsReader(newQueryClient());
    const { rerender, view } = renderComposer({ ...options, queryClient });
    try {
      await waitFor(() => expect(getCommentBody).toHaveBeenCalledWith("comment-1"));
      await act(async () => {});
      await user.click(screen.getByLabelText("Edit comment"));
      await user.keyboard("{Control>}a{/Control}");
      await user.paste(written);
      rerender({ ...options, edit: { body: savedAs, id: "comment-1" }, queryClient });
      await waitFor(() =>
        expect(screen.getByLabelText<HTMLTextAreaElement>("Edit comment").value).toBe(savedAs)
      );
      return screen.queryByRole("button", { name: "Use my edit" }) !== null;
    } finally {
      view.unmount();
    }
  };
  try {
    expect({ otherWords: await shown("T3"), trimmed: await shown("T2") }).toEqual({
      otherWords: true,
      trimmed: false,
    });
  } finally {
    getCommentBody.mockRestore();
  }
});

test("an unchanged edit of a comment stored with CR LF carries each block's id", async () => {
  const user = userEvent.setup();
  const descriptor = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value");
  if (descriptor?.get === undefined || descriptor.set === undefined) {
    throw new Error("expected HTMLTextAreaElement.prototype.value to be an accessor");
  }
  const { get, set } = descriptor;
  Object.defineProperty(HTMLTextAreaElement.prototype, "value", {
    ...descriptor,
    get(this: HTMLTextAreaElement) {
      return (get.call(this) as string).replaceAll("\r\n", "\n");
    },
    set(this: HTMLTextAreaElement, value: string) {
      set.call(this, value);
    },
  });
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(
    bodyRead("Alpha\r\n\r\nBeta", [
      { from: 0, id: "b1", text: "Alpha", to: 5 },
      { from: 9, id: "b2", text: "Beta", to: 13 },
    ])
  );
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(createdComment);
  const { view } = renderComposer({ edit: { body: "Alpha\r\n\r\nBeta", id: "comment-1" } });
  try {
    await waitFor(() => expect(getCommentBody).toHaveBeenCalledWith("comment-1"));
    await act(async () => {});
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saveCommentBody).toHaveBeenCalledTimes(1));
    expect(saveCommentBody.mock.calls[0]).toEqual([
      commentBodyRequest(
        "comment-1",
        {
          blocks: [
            { from: 0, id: "b1" },
            { from: 7, id: "b2" },
          ],
          body: "Alpha\n\nBeta",
        },
        '"3"'
      ),
      keyedAttempt,
    ]);
  } finally {
    view.unmount();
    Object.defineProperty(HTMLTextAreaElement.prototype, "value", descriptor);
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("an edit's save an older server refuses keeps the draft", async () => {
  const user = userEvent.setup();
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(
    bodyRead("Alpha\n\nBeta", ALPHA_BETA)
  );
  const saveCommentBody = spyOn(api, "saveCommentBody").mockRejectedValueOnce(
    new ApiError(400, { code: "INVALID_JSON", error: 'json: unknown field "blocks"' })
  );
  const { view } = renderComposer({ edit: { body: "Alpha\n\nBeta", id: "comment-1" } });

  try {
    await waitFor(() => expect(getCommentBody).toHaveBeenCalledWith("comment-1"));
    await act(async () => {});
    const field = screen.getByLabelText<HTMLTextAreaElement>("Edit comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Alpha\n\nBeta gamma");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByRole("alert")).toHaveTextContent('unknown field "blocks"');
    expect(field.value).toBe("Alpha\n\nBeta gamma");
    expect(saveCommentBody).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("a block cut and pasted elsewhere keeps its id in the edit's save", async () => {
  const user = userEvent.setup();
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(
    bodyRead("Alpha\n\nBeta", ALPHA_BETA)
  );
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(createdComment);
  const { view } = renderComposer({ edit: { body: "Alpha\n\nBeta", id: "comment-1" } });
  const beforeInput = (field: HTMLTextAreaElement, start: number, end: number, type: string) => {
    field.setSelectionRange(start, end);
    field.dispatchEvent(
      new InputEvent("beforeinput", { bubbles: true, cancelable: true, inputType: type })
    );
  };

  try {
    await waitFor(() => expect(getCommentBody).toHaveBeenCalledWith("comment-1"));
    await act(async () => {});
    const field = screen.getByLabelText<HTMLTextAreaElement>("Edit comment");
    beforeInput(field, 0, 7, "deleteByCut");
    // user-event's own `beforeinput` would replace the cut above, which the save follows.
    fireEvent.change(field, { target: { value: "Beta" } });
    beforeInput(field, 4, 4, "insertFromPaste");
    // user-event's own `beforeinput` would replace the paste above, which the save follows.
    fireEvent.change(field, { target: { value: "Beta\n\nAlpha" } });
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saveCommentBody).toHaveBeenCalledTimes(1));
    expect(saveCommentBody.mock.calls[0]).toEqual([
      commentBodyRequest(
        "comment-1",
        {
          blocks: [
            { from: 0, id: "b2" },
            { from: 6, id: "b1" },
          ],
          body: "Beta\n\nAlpha",
        },
        '"3"'
      ),
      keyedAttempt,
    ]);
  } finally {
    view.unmount();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("an edit whose answer was lost and whose repeat is answered KEY_COMMITTED ends as saved and reads the comments again", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("Original"));
  const answers = [
    new NetworkError("/api/v2/comments/comment-1/body", new TypeError("Failed to fetch")),
    new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }),
  ];
  const saveCommentBody = spyOn(api, "saveCommentBody").mockImplementation(
    async (request, bounds) => {
      bounds.sent?.(request);
      throw answers.shift();
    }
  );
  const queryClient = newQueryClient();
  const comments = new QueryObserver(queryClient, {
    initialData: ["Original"],
    queryFn: async () => ["Updated"],
    queryKey: ["comments", "CORE-1"],
    staleTime: Number.POSITIVE_INFINITY,
  });
  const stop = comments.subscribe(() => {});
  const onSent = jest.fn();
  const { view } = renderComposer({
    edit: { body: "Original", id: "comment-1" },
    onSent,
    queryClient,
  });

  try {
    await tick(0);
    const field = screen.getByLabelText<HTMLTextAreaElement>("Edit comment");
    await user.clear(field);
    await user.click(field);
    await user.paste("Updated");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await tick(0);
    expect(saveCommentBody).toHaveBeenCalledTimes(1);
    expect(onSent).not.toHaveBeenCalled();
    await jump(1_000);
    expect(saveCommentBody).toHaveBeenCalledTimes(2);
    expect(new Set(saveCommentBody.mock.calls.map(([, bounds]) => bounds.key)).size).toBe(1);
    expect(onSent).toHaveBeenCalledTimes(1);
    expect(comments.getCurrentResult().data).toEqual(["Updated"]);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    stop();
    view.unmount();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
    queryClient.clear();
    realClock();
  }
});

test("a failed send keeps its draft and retries", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment")
    .mockRejectedValueOnce(new ApiError(400, { error: "boom" }))
    .mockResolvedValueOnce(createdComment);
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("keep me");
    act(() => field.focus());
    await user.keyboard("{Control>}{Enter}{/Control}");
    expect(await screen.findByRole("alert")).toHaveTextContent("Couldn't send — boom");
    expect(field.value).toBe("keep me");
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(field.value).toBe(""));
    expect(createComment).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("Ctrl+Enter sends while Enter, whitespace, and IME composition leave the draft intact", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("   ");
    act(() => field.focus());
    await user.keyboard("{Control>}{Enter}{/Control}");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("line one");
    await user.keyboard("{Enter}");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("still composing");
    pressInputMethodKey(field, "Enter", COMPOSING, { ctrlKey: true });
    expect(createComment).not.toHaveBeenCalled();
    act(() => field.focus());
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a Ctrl+Enter that ends an IME composition in Safari, at keyCode 229, sends nothing", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("composed");
    // user-event has no form for this: it cannot mark a key as an IME composition.
    fireEvent.keyDown(field, { ctrlKey: true, isComposing: false, key: "Enter", keyCode: 229 });
    await tick(20);
    expect(createComment).not.toHaveBeenCalled();

    await user.keyboard("{Control>}{Enter}{/Control}");
    await tick(20);
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    view.unmount();
    createComment.mockRestore();
  }
});

test.each(["{Enter}", "{Shift>}{Enter}{/Shift}"])(
  "%s on a list item line in an ask option's label adds an option and leaves the label as typed",
  async (key) => {
    await withInsertText(async () => {
      const user = userEvent.setup();
      const { view } = renderComposer({ kind: "ask" });
      try {
        const label = screen.getByLabelText<HTMLTextAreaElement>("Option 1 label");
        await user.click(label);
        await user.keyboard("- One");
        await user.keyboard(key);
        expect(screen.queryAllByLabelText(/^Option \d+ label$/)).toHaveLength(2);
        expect(label.value).toBe("- One");
      } finally {
        view.unmount();
      }
    });
  }
);

test("reply mode shows the quote, sends reply_to, and cancels by chip or Escape", async () => {
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const user = userEvent.setup();
  let cancelled = 0;
  const { view } = renderComposer({
    onCancelReply: () => {
      cancelled += 1;
    },
    replyParent: { deleted_at: null, deleted_by: null, edited_at: null },
    replyTo: {
      actor: plannerAuthor,
      excerpt: "Once the build is green.",
      id: "comment-9",
      parentKind: "comment",
      to: "/issues/CORE-1/comments/comment-9",
    },
  });

  try {
    expect(screen.getByText("Replying to Planner").closest("a")).toBeNull();
    expect(screen.getByRole("link", { name: /^— Once the build is green\./ })).toBeDefined();
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Ship it.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "Ship it.",
          reply_to: "comment-9",
        },
        keyedAttempt
      )
    );
    await user.click(screen.getByRole("button", { name: "Cancel reply" }));
    act(() => field.focus());
    await user.keyboard("{Escape}");
    expect(cancelled).toBe(2);
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("an input method's Escape, marked composing or sent with keyCode 229, ends no reply and asks nothing, and a plain Escape does each", async () => {
  const user = userEvent.setup();
  let cancelled = 0;
  const reply = renderComposer({
    onCancelReply: () => {
      cancelled += 1;
    },
    replyTo: {
      actor: plannerAuthor,
      excerpt: "Once the build is green.",
      id: "comment-9",
      parentKind: "comment",
      to: "/issues/CORE-1/comments/comment-9",
    },
  });
  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    expect(
      pressAsInputMethod(field, "Escape", { beforePlain: () => expect(cancelled).toBe(0) })
    ).toEqual({ composing: true, plain: false, safari: true });
    expect(cancelled).toBe(1);
  } finally {
    reply.view.unmount();
  }

  const draft = renderComposer();
  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Half a thought");
    pressAsInputMethod(field, "Escape", {
      beforePlain: () => {
        expect(screen.queryByRole("button", { name: "Discard" })).toBeNull();
        expect(field.value).toBe("Half a thought");
      },
    });
    await screen.findByRole("button", { name: "Discard" });
  } finally {
    draft.view.unmount();
  }
});

test("the Replying-to chip draws its parent from the tree the reply's host read", async () => {
  const { view } = renderComposer({
    replyParent: { deleted_at: null, deleted_by: null, edited_at: null },
    replyTo: {
      actor: plannerAuthor,
      excerpt: "Once the **build** is green.",
      excerptTree: displayTree("Once the **build** is green, from the tree."),
      id: "comment-9",
      parentKind: "comment",
      to: "/issues/CORE-1/comments/comment-9",
    },
  });
  try {
    const quote = await screen.findByRole("link", {
      name: /^— Once the build is green, from the tree\./,
    });
    expect(quote.querySelector("strong")?.textContent).toBe("build");
  } finally {
    view.unmount();
  }
});

test("a direct message to a session that advertises no mode warns that it takes none", async () => {
  const user = userEvent.setup();
  const { view } = renderComposer({ agents: [worker], owner: { kind: "session", sessionId: "B" } });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Ship it.");
    const warning = screen.getByText(/Worker advertises no delivery mode, so sending it records/);
    expect(warning).toHaveTextContent("while its plugin cannot reach its conversation");
    expect(warning.textContent).not.toContain("None of the capabilities");
    expect(warning.textContent).not.toContain("Prefix with");
  } finally {
    view.unmount();
  }
});

test("a direct message to a session whose capabilities hold no delivery mode warns that it takes none", async () => {
  const user = userEvent.setup();
  const session: Agent = { ...worker, capabilities: ["future-capability"] };
  const { view } = renderComposer({
    agents: [session],
    owner: { kind: "session", sessionId: "B" },
  });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Ship it.");
    expect(
      screen.getByText(/Worker advertises no delivery mode, so sending it records/).textContent
    ).toBe(
      "Worker advertises no delivery mode, so sending it records a failed attempt. None of the capabilities it lists is a delivery mode this Dispatch knows."
    );
    expect(screen.queryByText(/while its plugin cannot reach/)).not.toBeInTheDocument();
    expect(screen.queryByText(/does not advertise Send/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a plain message to a session known by its record alone, with no capabilities, goes as a Send with no warning", async () => {
  const user = userEvent.setup();
  const createDirectPost = spyOn(api, "createDirectPost").mockResolvedValue(createdPost);
  const session: Agent = {
    ...worker,
    capabilities: [],
    from_record: true,
    state: "unresponsive",
  };
  const { view } = renderComposer({
    agents: [session],
    owner: { kind: "session", sessionId: "B" },
  });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Ship it.");
    expect(screen.queryByText(/so sending it records a failed attempt/)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createDirectPost).toHaveBeenCalledWith(
        "B",
        { body: "Ship it.", delivery: "steer" },
        keyedAttempt,
        undefined
      )
    );
  } finally {
    view.unmount();
    createDirectPost.mockRestore();
  }
});

for (const capabilities of [["aside"], ["aside", "btw"]]) {
  test(`a plain message to a session advertising ${capabilities.join(" and ")} goes as an Aside`, async () => {
    const user = userEvent.setup();
    const createDirectPost = spyOn(api, "createDirectPost").mockResolvedValue(createdPost);
    const session: Agent = { ...worker, capabilities: [...capabilities] };
    const { view } = renderComposer({
      agents: [session],
      owner: { kind: "session", sessionId: "B" },
    });

    try {
      const field = screen.getByLabelText("Comment");
      await user.click(field);
      await user.keyboard("{Control>}a{/Control}");
      await user.paste("Ship it.");
      expect(screen.getByText("Sending as Aside: Worker does not advertise Send.")).toBeTruthy();
      expect(screen.queryByText(/so sending it records a failed attempt/)).not.toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Send" }));
      await waitFor(() =>
        expect(createDirectPost).toHaveBeenCalledWith(
          "B",
          { body: "Ship it.", delivery: "aside" },
          keyedAttempt,
          undefined
        )
      );
    } finally {
      view.unmount();
      createDirectPost.mockRestore();
    }
  });
}

test("when a session takes only BTW, a plain message warns and offers /btw", async () => {
  const user = userEvent.setup();
  const session: Agent = { ...worker, capabilities: ["btw"] };
  const { view } = renderComposer({
    agents: [session],
    owner: { kind: "session", sessionId: "B" },
  });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Ship it.");
    expect(
      screen.getByText(/Worker does not advertise Send, so sending it records/)
    ).toHaveTextContent("Prefix with /btw to send it as a BTW instead.");
  } finally {
    view.unmount();
  }
});

test("a mention of a session that takes only Aside goes as an Aside", async () => {
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const user = userEvent.setup();
  const session: Agent = { ...planner, capabilities: ["aside"] };
  const { view } = renderComposer({
    agents: [session],
    seedMentions: [{ target: "session:A", title: "Planner" }],
  });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.paste(" hello");
    expect(
      await screen.findByText("Sending as Aside: Planner does not advertise Send.")
    ).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        expect.objectContaining({ delivery: "aside" }),
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a comment's Retry goes in the mode the composer shows now, not the refused one's", async () => {
  const createComment = spyOn(api, "createComment")
    .mockRejectedValueOnce(commentRefused)
    .mockResolvedValueOnce(createdComment);
  const steers: Agent = { ...planner, capabilities: ["aside", "btw", "steer"] };
  const asides: Agent = { ...planner, capabilities: ["aside", "btw"] };
  const user = userEvent.setup();
  const seedMentions = [plannerMention];
  const { rerender, view } = renderComposer({ agents: [steers], seedMentions });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste(" hello");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    expect(createComment.mock.calls[0]?.[1]).toEqual(
      expect.objectContaining({ delivery: "steer" })
    );

    rerender({ agents: [asides], seedMentions });
    expect(screen.getByText("Sending as Aside: Planner does not advertise Send.")).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    expect(createComment.mock.calls[1]?.[1]).toEqual(
      expect.objectContaining({ delivery: "aside" })
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("the Sending as Aside line leaves out a mentioned session that takes no messages", async () => {
  const user = userEvent.setup();
  const aside: Agent = { ...planner, capabilities: ["aside"] };
  const deaf: Agent = { ...worker, capabilities: [] };
  const { view } = renderComposer({
    agents: [aside, deaf],
    seedMentions: [
      { target: "session:A", title: "Planner" },
      { target: "session:B", title: "Worker" },
    ],
  });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.paste(" hello");
    expect(
      await screen.findByText("Sending as Aside: Planner does not advertise Send.")
    ).toBeVisible();
    expect(screen.getByText(/Worker advertises no delivery mode/)).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("a mentioned session whose capabilities hold no delivery mode decides no mode and gets its own warning", async () => {
  const user = userEvent.setup();
  const aside: Agent = { ...planner, capabilities: ["aside"] };
  const unknown: Agent = { ...worker, capabilities: ["future-capability"] };
  const { view } = renderComposer({
    agents: [aside, unknown],
    seedMentions: [
      { target: "session:A", title: "Planner" },
      { target: "session:B", title: "Worker" },
    ],
  });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.paste(" hello");
    expect(
      await screen.findByText("Sending as Aside: Planner does not advertise Send.")
    ).toBeVisible();
    expect(screen.getByText(/Worker advertises no delivery mode/).textContent).toBe(
      "Worker advertises no delivery mode, so sending it records a failed attempt. None of the capabilities it lists is a delivery mode this Dispatch knows."
    );
    expect(screen.queryByText(/while its plugin cannot reach/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

for (const { lists, reasons } of [
  {
    lists: [[], [], []],
    reasons: "A session advertises none while its plugin cannot reach its conversation.",
  },
  {
    lists: [["future-capability"], ["other-capability"], ["future-capability"]],
    reasons: "None of the capabilities they list is a delivery mode this Dispatch knows.",
  },
  {
    lists: [["future-capability"], [], []],
    reasons:
      "A session advertises none while its plugin cannot reach its conversation. None of the capabilities Planner lists is a delivery mode this Dispatch knows.",
  },
  {
    lists: [["future-capability"], [], ["other-capability"]],
    reasons:
      "A session advertises none while its plugin cannot reach its conversation. None of the capabilities Planner and Tester list is a delivery mode this Dispatch knows.",
  },
]) {
  test(`the no-delivery-mode warning for sessions listing ${JSON.stringify(lists)} says why each takes none`, async () => {
    const user = userEvent.setup();
    const [first = [], second = [], third = []] = lists;
    const { view } = renderComposer({
      agents: [
        { ...planner, capabilities: first },
        { ...worker, capabilities: second },
        { ...worker, capabilities: third, session_id: "C", title: "Tester" },
      ],
      seedMentions: [
        { target: "session:A", title: "Planner" },
        { target: "session:B", title: "Worker" },
        { target: "session:C", title: "Tester" },
      ],
    });

    try {
      const field = screen.getByLabelText("Comment");
      await user.click(field);
      await user.paste(" hello");
      expect((await screen.findByText(/advertise no delivery mode/)).textContent).toBe(
        `Planner and Worker and Tester advertise no delivery mode, so sending it records a failed attempt. ${reasons}`
      );
    } finally {
      view.unmount();
    }
  });
}

test("mentioning two targets that both lack the outbound mode names both in the warning", async () => {
  const { view } = renderComposer({
    agents: [planner, worker],
    seedMentions: [
      { target: "session:A", title: "Planner" },
      { target: "session:B", title: "Worker" },
    ],
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() =>
      expect(field.value).toBe("[@Planner](dispatch://agent/A) [@Worker](dispatch://agent/B) ")
    );
    expect(await screen.findByText(/Planner and Worker do not advertise Send/)).toBeVisible();
  } finally {
    view.unmount();
  }
});

const plannerMention = { target: "session:A", title: "Planner" };
const workerMention = { target: "session:B", title: "Worker" };
const plannerLink = "[@Planner](dispatch://agent/A)";
const workerLink = "[@Worker](dispatch://agent/B)";
const createdPost = movedMessage({
  author: { id: "alice", kind: "user" },
  body: "sent",
  broadcast_id: null,
  reply_block: null,
  created_at: "2026-09-18T00:00:00Z",
  deliveries: [],
  ...messageCorrectionFields(),
  id: "message-1",
  in_reply_to: null,
  issue_key: null,
  target: null,
});

test("an immediate send after switching to a direct message removes only the addressed seed", async () => {
  const send = spyOn(api, "createDirectPost").mockResolvedValue(createdPost);
  const post = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { rerender, view } = renderComposer({
    agents: [planner],
    seedMentions: [plannerMention],
  });
  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    const quote = `> ${plannerLink} asked earlier.`;
    fireEvent.change(field, { target: { value: `${quote}\n\n${plannerLink} Here is my reply.` } });
    rerender({ agents: [planner], owner: { kind: "session", sessionId: "A" } });
    const form = field.form;
    if (form === null) throw new Error("the draft's form was removed during the channel switch");
    fireEvent.submit(form);
    fireEvent.submit(form);

    await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
    expect(send.mock.calls[0]?.[1]).toEqual({
      body: `${quote}\n\nHere is my reply.`,
      delivery: "steer",
    });
    expect(post).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    send.mockRestore();
    post.mockRestore();
  }
});

test("a mount seeds the owner's mention and sends it", async () => {
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const user = userEvent.setup();
  const { view } = renderComposer({ seedMentions: [plannerMention] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    expect(field.value).toBe(`${plannerLink} `);
    await user.click(field);
    await user.paste("hello");
    await user.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: `${plannerLink} hello`,
          delivery: "steer",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a draft entering a channel that owes a mention is seeded in front of it", async () => {
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const user = userEvent.setup();
  const { rerender, view } = renderComposer({
    agents: [planner, worker],
    seedMentions: [workerMention],
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() => expect(field.value).toBe(`${workerLink} `));
    act(() => field.focus());
    field.setSelectionRange(0, 0);
    await user.paste("hello ");
    await waitFor(() => expect(field.value).toBe(`hello ${workerLink} `));
    rerender({ agents: [planner, worker], seedMentions: [plannerMention] });
    await waitFor(() => expect(field.value).toBe(`${plannerLink} hello ${workerLink} `));
    await user.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: `${plannerLink} hello ${workerLink} `,
          delivery: "steer",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a draft that already holds the channel's mention is not seeded twice, wherever it sits", async () => {
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const user = userEvent.setup();
  const { rerender, view } = renderComposer({
    agents: [planner, worker],
    seedMentions: [plannerMention],
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await waitFor(() => expect(field.value).toBe(`${plannerLink} `));
    act(() => field.focus());
    field.setSelectionRange(0, 0);
    await user.paste("y");
    field.setSelectionRange(field.value.length, field.value.length);
    await user.paste("x");
    await waitFor(() => expect(field.value).toBe(`y${plannerLink} x`));
    rerender({ agents: [planner, worker], seedMentions: [plannerMention, workerMention] });
    await waitFor(() => expect(field.value).toBe(`${workerLink} y${plannerLink} x`));
    await user.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: `${workerLink} y${plannerLink} x`,
          delivery: "steer",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a mention seeded after a reseed lands in front of the one before it", async () => {
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const direct = { kind: "session" as const, sessionId: "A" };
  const user = userEvent.setup();
  const { rerender, view } = renderComposer({ agents: [planner, worker], owner: direct });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("hello");
    rerender({ agents: [planner, worker], seedMentions: [plannerMention] });
    await waitFor(() => expect(field.value).toBe(`${plannerLink} hello`));
    rerender({ agents: [planner, worker], seedMentions: [plannerMention, workerMention] });
    await waitFor(() => expect(field.value).toBe(`${workerLink} ${plannerLink} hello`));
    await user.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: `${workerLink} ${plannerLink} hello`,
          delivery: "steer",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("the owner's own untouched mention leaves with the channel that seeded it", async () => {
  const createDirectPost = spyOn(api, "createDirectPost").mockResolvedValue(createdPost);
  const user = userEvent.setup();
  const { rerender, view } = renderComposer({ seedMentions: [plannerMention] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("hello");
    rerender({ owner: { kind: "session", sessionId: "A" } });
    await waitFor(() => expect(field.value).toBe("hello"));
    await user.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() =>
      expect(createDirectPost).toHaveBeenCalledWith(
        "A",
        { body: "hello", delivery: "steer" },
        keyedAttempt,
        undefined
      )
    );
  } finally {
    view.unmount();
    createDirectPost.mockRestore();
  }
});

test("an owner mention the reader edited is their prose and stays", async () => {
  const user = userEvent.setup();
  const { rerender, view } = renderComposer({ seedMentions: [plannerMention] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("@Plannr hello");
    rerender({ owner: { kind: "session", sessionId: "A" } });
    await waitFor(() => expect(field.value).toBe("@Plannr hello"));
  } finally {
    view.unmount();
  }
});

test("the draft prompt skips Discard during idle focus recovery and neither action submits its form", async () => {
  let discarded = 0;
  let kept = 0;
  let submitted = 0;
  const error = new Error("The read got no answer.");
  function PromptPage(): ReactNode {
    const [failed, setFailed] = useState(true);
    return (
      <main>
        <form
          onSubmit={(event) => {
            event.preventDefault();
            submitted += 1;
          }}
        >
          {failed ? (
            <QueryError
              message="Could not read the draft."
              onRetry={() => setFailed(false)}
              reads={[{ error, fetchStatus: "idle" }]}
            />
          ) : null}
          <DiscardDraftPrompt
            onDiscard={() => {
              discarded += 1;
            }}
            onKeep={() => {
              kept += 1;
            }}
          />
        </form>
      </main>
    );
  }
  const restoreFocus = emulateChromiumFocusFixup();
  const view = render(<PromptPage />);
  try {
    const user = userEvent.setup();
    const discard = screen.getByRole("button", { name: "Discard" });
    const keep = screen.getByRole("button", { name: "Keep" });
    act(() => screen.getByRole("button", { name: "Retry" }).focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(keep).toHaveFocus();
    expect({ discarded, kept, submitted }).toEqual({ discarded: 0, kept: 0, submitted: 0 });
    await user.keyboard("{Enter}");
    expect({ discarded, kept, submitted }).toEqual({ discarded: 0, kept: 1, submitted: 0 });
    await user.click(discard);
    expect({ discarded, kept, submitted }).toEqual({ discarded: 1, kept: 1, submitted: 0 });
  } finally {
    disarm();
    view.unmount();
    restoreFocus();
  }
});

test("Discard clears the draft to what a mount shows, wherever the host takes focus", async () => {
  const user = userEvent.setup();
  const { view } = renderComposer({ seedMentions: [plannerMention] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Discard me");
    act(() => field.focus());
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "Discard" }));

    expect(field.value).toBe(`${plannerLink} `);
  } finally {
    view.unmount();
  }
});

test("a refused send's Retry asks what Send asks, and Discard takes the notice with the draft", async () => {
  const createComment = spyOn(api, "createComment").mockRejectedValue(commentRefused);
  const user = userEvent.setup();
  const { view } = renderComposer({ seedMentions: [plannerMention] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("@Planner hello");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    expect(field.value).toBe("@Planner hello");
    expect(screen.getByRole("button", { name: "Retry" })).toBeDefined();

    await user.clear(field);
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(screen.getByText(`Couldn't send — ${COMMENT_REFUSED}`)).toBeDefined();

    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("@Planner hello");
    await waitFor(() => expect(screen.queryByTestId("ref-picker")).not.toBeInTheDocument());
    act(() => field.focus());
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "Discard" }));
    expect(field.value).toBe(`${plannerLink} `);
    expect(screen.queryByText(`Couldn't send — ${COMMENT_REFUSED}`)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("the box Ctrl+Enter sent from keeps the focus through the send, and no key or press sends again", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const answer = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(answer.promise);
  const restoreFocus = emulateChromiumFocusFixup();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("Ship it.");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await tick(20);
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(focusedName()).toBe("Comment");
    expect(composerHeld()).toBe(true);
    expect(field).toHaveAttribute("aria-disabled", "true");
    expect(field.readOnly).toBe(true);

    await user.keyboard("x");
    expect(field.value).toBe("Ship it.");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await tick(20);
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(focusedName()).toBe("Comment");

    await user.tab();
    expect(focusedName()).toBe("Sending…");
    await user.keyboard("{Enter}");
    await user.click(screen.getByRole("button", { name: "Sending…" }));
    await tick(20);
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(focusedName()).toBe("Sending…");

    await act(async () => answer.resolve(createdComment));
    await tick(20);
    expect(field.value).toBe("");
    expect(composerHeld()).toBe(false);
  } finally {
    restoreFocus();
    realClock();
    view.unmount();
    createComment.mockRestore();
  }
});

test("while a send is out, Ctrl+C, Ctrl+F and F5 in the box reach the browser, and a character, Escape and Ctrl+Enter do nothing", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const answer = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(answer.promise);
  const { view } = renderComposer();
  const pressed: KeyboardEvent[] = [];
  const record = (event: KeyboardEvent) => {
    if (event.key !== "Control") pressed.push(event);
  };

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("Ship it.");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await tick(20);
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(composerHeld()).toBe(true);

    window.addEventListener("keydown", record, true);
    await user.keyboard(
      "{Control>}c{/Control}{Control>}f{/Control}{F5}x{Backspace}{Escape}{Control>}{Enter}{/Control}"
    );
    await tick(20);
    expect(
      pressed.map(
        (event) =>
          `${event.ctrlKey ? "Ctrl+" : ""}${event.key}: ${event.defaultPrevented ? "taken" : "the browser's"}`
      )
    ).toEqual([
      "Ctrl+c: the browser's",
      "Ctrl+f: the browser's",
      "F5: the browser's",
      "x: taken",
      "Backspace: taken",
      "Escape: taken",
      "Ctrl+Enter: taken",
    ]);
    expect(field.value).toBe("Ship it.");
    expect(screen.queryByRole("button", { name: "Discard" })).not.toBeInTheDocument();
    expect(createComment).toHaveBeenCalledTimes(1);

    await act(async () => answer.resolve(createdComment));
    await tick(20);
    expect(composerHeld()).toBe(false);
  } finally {
    window.removeEventListener("keydown", record, true);
    realClock();
    view.unmount();
    createComment.mockRestore();
  }
});

test("offline, the box a send went from keeps the focus while the send is out past the write deadline", async () => {
  const online = onlineManager.isOnline();
  const answer = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(answer.promise);
  const restoreFocus = emulateChromiumFocusFixup();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { queryClient, view } = renderComposer({ inMain: true });

  try {
    act(() => onlineManager.setOnline(false));
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("Sent offline");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await tick(20);
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(focusedName()).toBe("Comment");

    await tick(SEND_DEADLINE_MS + 5_000);
    expect(screen.getByText(KEYED_SEND_LATE_TEXT)).toBeTruthy();
    expect(composerHeld()).toBe(true);
    expect(focusedName()).toBe("Comment");

    await act(async () => answer.resolve(createdComment));
    await tick(20);
    expect(field.value).toBe("");
    expect(composerHeld()).toBe(false);
    expect(focusedName()).toBe("Comment");
  } finally {
    view.unmount();
    queryClient.clear();
    onlineManager.setOnline(online);
    realClock();
    restoreFocus();
    createComment.mockRestore();
  }
});

test.each([
  ["offline", "is refused"],
  ["offline", "lands"],
  ["online", "is refused"],
  ["online", "lands"],
] as const)(
  "%s, Stop trying pressed from the keyboard hands the focus on once its last attempt %s past the write deadline after the press",
  async (network, end) => {
    const online = onlineManager.isOnline();
    const answer = Promise.withResolvers<Comment>();
    const createComment = spyOn(api, "createComment").mockReturnValueOnce(answer.promise);
    const restoreFocus = emulateChromiumFocusFixup();
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const { queryClient, view } = renderComposer({ inMain: true });

    try {
      if (network === "offline") act(() => onlineManager.setOnline(false));
      const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
      await user.click(field);
      await user.paste("Sent on a slow line");
      await user.keyboard("{Control>}{Enter}{/Control}");
      await tick(SEND_DEADLINE_MS + 5_000);
      const stop = screen.getByRole("button", { name: "Stop trying" });
      act(() => stop.focus());
      await user.keyboard("{Enter}");
      await tick(20);
      expect(stop).toHaveTextContent("Stopping…");
      expect(stop).toHaveFocus();

      await tick(SEND_DEADLINE_MS + 5_000);
      expect(stop).toHaveFocus();
      if (end === "is refused") {
        await act(async () => {
          answer.reject(new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" }));
          await answer.promise.catch(() => {});
        });
      } else {
        await act(async () => answer.resolve(createdComment));
      }
      await tick(20);
      expect(stop).not.toBeInTheDocument();
      expect(focusedName()).toBe("Send");
    } finally {
      disarm();
      view.unmount();
      queryClient.clear();
      onlineManager.setOnline(online);
      realClock();
      restoreFocus();
      createComment.mockRestore();
    }
  }
);

test("a file pasted or dropped into the box while a send is out uploads nothing", async () => {
  const answer = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(answer.promise);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(
    uploaded("shot-png", "shot.png", 1)
  );
  const user = userEvent.setup();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("Ship it.");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    const file = new File([new Uint8Array([137, 80, 78, 71])], "shot.png", { type: "image/png" });
    // user-event's paste carries text, never files.
    fireEvent.paste(field, { clipboardData: { files: [file] } });
    // user-event has no drop: it sends no DragEvent and carries no dataTransfer.
    fireEvent.drop(field, { dataTransfer: { files: [file] } });

    await act(async () => answer.resolve(createdComment));
    await waitFor(() => expect(field.value).toBe(""));
    expect(uploadArtifact).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    createComment.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("a send takes the Discard prompt with it and Escape raises none until the server answers", async () => {
  const refused = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(refused.promise);
  const user = userEvent.setup();
  const { view } = renderComposer({ seedMentions: [plannerMention] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("@Planner hello");
    await waitFor(() => expect(screen.queryByTestId("ref-picker")).not.toBeInTheDocument());
    act(() => field.focus());
    await user.keyboard("{Escape}");
    expect(screen.getByRole("button", { name: "Discard" })).toBeDefined();
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(composerHeld()).toBe(true));
    expect(screen.queryByRole("button", { name: "Discard" })).not.toBeInTheDocument();
    act(() => field.focus());
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("button", { name: "Discard" })).not.toBeInTheDocument();

    refused.reject(commentRefused);
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    expect(field.value).toBe("@Planner hello");
    expect(screen.getByRole("button", { name: "Retry" })).toBeDefined();
    expect(screen.queryByRole("button", { name: "Discard" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a send holds every suggestion control and a refusal restores the replacement it sent", async () => {
  const refused = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment")
    .mockReturnValueOnce(refused.promise)
    .mockResolvedValueOnce(createdComment);
  const user = userEvent.setup();
  const { view } = renderComposer({
    anchor: { artifact: "artifact-1", mark_id: "mark-1", quote: "brown" },
    kind: "suggestion",
  });

  try {
    const reason = screen.getByLabelText<HTMLTextAreaElement>("Reason");
    const replacement = screen.getByLabelText<HTMLTextAreaElement>("Replacement");
    await user.click(reason);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("why");
    await user.click(replacement);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("quick");
    await user.click(screen.getByRole("button", { name: "Send" }));
    // user-event refuses to write into a read-only control, which the send holds this one.
    fireEvent.change(replacement, { target: { value: "quick edited while sending" } });

    await waitFor(() => expect(composerHeld()).toBe(true));
    expect(replacement).toHaveAttribute("aria-disabled", "true");
    expect(replacement.readOnly).toBe(true);

    refused.reject(commentRefused);
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    expect(replacement.value).toBe("quick");
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    expect(createComment.mock.calls[1]?.slice(0, 2)).toEqual([
      "CORE-1",
      {
        anchor: { artifact: "artifact-1", mark_id: "mark-1" },
        body: "why",
        suggestion: { replace_with: "quick" },
      },
    ]);
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("an Escape in Send's task cannot offer Discard", async () => {
  const refused = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(refused.promise);
  const user = userEvent.setup();
  const { view } = renderComposer({ seedMentions: [plannerMention] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("@Planner hello");
    act(() => {
      // One React batch: user-event renders between its own interactions.
      fireEvent.click(screen.getByRole("button", { name: "Send" }));
      // The same batch: the key reaches the field in Send's own task.
      fireEvent.keyDown(field, { key: "Escape" });
    });

    expect(screen.queryByRole("button", { name: "Discard" })).not.toBeInTheDocument();
    refused.reject(commentRefused);
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    expect(field.value).toBe("@Planner hello");
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a send closes the reference picker open over its draft", async () => {
  const refused = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(refused.promise);
  const user = userEvent.setup();
  const { view } = renderComposer({ agents: [planner, worker] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("hello @Pl");
    await screen.findByTestId("ref-picker");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(composerHeld()).toBe(true));
    expect(screen.queryByTestId("ref-picker")).not.toBeInTheDocument();

    refused.reject(commentRefused);
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    expect(field.value).toBe("hello @Pl");
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a refused reply keeps the reply its send started with until the server answers", async () => {
  const refused = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment")
    .mockReturnValueOnce(refused.promise)
    .mockResolvedValueOnce(createdComment);
  let cancelled = 0;
  const cancelReply = () => {
    cancelled += 1;
  };
  const user = userEvent.setup();
  const { view } = renderComposer({
    onCancelReply: cancelReply,
    replyTo: { actor: { id: "Bob", kind: "user" }, excerpt: "Earlier", id: "comment-0" },
    seedMentions: [plannerMention],
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Reply body");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    const cancel = screen.getByRole("button", { name: "Cancel reply" }) as HTMLButtonElement;
    expect(composerHeld()).toBe(true);
    await user.click(cancel);
    expect(cancelled).toBe(0);

    refused.reject(commentRefused);
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    expect(field.value).toBe("Reply body");
    await user.click(cancel);
    expect(cancelled).toBe(1);

    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    expect(createComment.mock.calls[1]?.slice(0, 2)).toEqual([
      "CORE-1",
      { body: "Reply body", reply_to: "comment-0" },
    ]);
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a host that re-addresses the composer in Send's task cannot re-address the send", async () => {
  const refused = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(refused.promise);
  const createDirectPost = spyOn(api, "createDirectPost").mockResolvedValue(createdPost);
  const createAsk = spyOn(api, "createAsk").mockResolvedValue({} as never);
  const user = userEvent.setup();
  const { rerender, view } = renderComposer({
    anchor: { artifact: "artifact-1", mark_id: "mark-1", quote: "brown" },
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Status please");
    act(() => {
      // re-address under it cannot both be its.
      fireEvent.click(screen.getByRole("button", { name: "Send" }));
      rerender({
        anchor: { artifact: "artifact-2", mark_id: "mark-2", quote: "fox" },
        kind: "ask",
        owner: { kind: "session", sessionId: "A" },
        replyTo: {
          actor: plannerAuthor,
          excerpt: "Can this ship?",
          id: "message-0",
          parentKind: "message",
          thread: { delivery: "btw", target: "session:A" },
        },
      });
    });

    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.slice(0, 2)).toEqual([
      "CORE-1",
      { anchor: { artifact: "artifact-1", mark_id: "mark-1" }, body: "Status please" },
    ]);
    expect(createDirectPost).not.toHaveBeenCalled();
    expect(createAsk).not.toHaveBeenCalled();

    refused.reject(commentRefused);
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    expect(field.value).toBe("Status please");
  } finally {
    view.unmount();
    createComment.mockRestore();
    createDirectPost.mockRestore();
    createAsk.mockRestore();
  }
});

test("the kind switch hands the pick to the host and shows why the host refused it", async () => {
  const user = userEvent.setup();
  const picks: string[] = [];
  const { view } = renderComposer({
    anchor: { artifact: "artifact-1", mark_id: "m-1", quote: "brown" },
    onKindChange: (next) => {
      picks.push(next);
      return next === "suggestion"
        ? "A suggestion needs whole words inside one table cell."
        : undefined;
    },
  });

  try {
    const kinds = screen.getByRole("group", { name: "Kind" });
    const pressed = (name: string) =>
      within(kinds).getByRole("button", { name }).getAttribute("aria-pressed");

    await user.click(within(kinds).getByRole("button", { name: "Suggest" }));
    expect(picks).toEqual(["suggestion"]);
    expect(screen.getByRole("status").textContent).toBe(
      "A suggestion needs whole words inside one table cell."
    );
    expect(pressed("Comment")).toBe("true");
    expect(pressed("Suggest")).toBe("false");

    await user.click(within(kinds).getByRole("button", { name: "Ask" }));
    expect(picks).toEqual(["suggestion", "ask"]);
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
    expect(pressed("Comment")).toBe("true");
  } finally {
    view.unmount();
  }
});

test("the kind switch is the package's SegmentedControl", () => {
  const probe = render(
    <SegmentedControl
      label="Probe"
      onChange={() => {}}
      parts={[
        { label: "Comment", value: "comment" },
        { label: "Suggest", value: "suggestion" },
        { label: "Ask", value: "ask" },
      ]}
      size="page"
      value="comment"
    />
  );
  const look = [probe.getByRole("group"), ...probe.getAllByRole("button")].map(
    (part) => part.className
  );
  probe.unmount();
  const { view } = renderComposer({
    anchor: { artifact: "artifact-1", mark_id: "m-1", quote: "brown" },
    onKindChange: () => undefined,
  });

  try {
    const kinds = screen.getByRole("group", { name: "Kind" });
    expect(
      [kinds, ...within(kinds).getAllByRole("button")].map((part) => part.className),
      "the switch and its three parts draw as the package's SegmentedControl"
    ).toEqual(look);
  } finally {
    view.unmount();
  }
});

test("a refusal belongs to the mark it answered: a newer anchor leaves it behind", async () => {
  const user = userEvent.setup();
  function Host(): ReactNode {
    const [markId, setMarkId] = useState("m-1");
    return (
      <>
        <button onClick={() => setMarkId("m-2")} type="button">
          Replace mark
        </button>
        <MentionComposer
          anchor={{ artifact: "artifact-1", mark_id: markId, quote: "brown" }}
          box="margin-composer"
          onClose={() => {}}
          onKindChange={() => "Not this one."}
          onSent={() => {}}
          owner={{ issueKey: "CORE-1", kind: "issue" }}
        />
      </>
    );
  }
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={queryClient}>
        <Host />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const kinds = screen.getByRole("group", { name: "Kind" });
    await user.click(within(kinds).getByRole("button", { name: "Suggest" }));
    expect(screen.getByRole("status").textContent).toBe("Not this one.");
    await user.click(screen.getByRole("button", { name: "Replace mark" }));
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

const hostKey: MutationKey = ["conversation-composer", "CORE-1"];

function HostHolds(): ReactNode {
  const reply = useSending(hostKey).sending;
  const back = useSending(hostKey, { untilDeadline: true }).sending;
  return (
    <output data-testid="host-holds">{`Reply ${reply ? "held" : "free"}, Back ${back ? "held" : "free"}`}</output>
  );
}

function renderHostedComposer() {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const invalidated = spyOn(queryClient, "invalidateQueries");
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={queryClient}>
        <HostHolds />
        <MentionComposer
          box="conversation-composer"
          mutationKey={hostKey}
          onClose={() => {}}
          onSent={() => {}}
          owner={{ issueKey: "CORE-1", kind: "issue" }}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { invalidated, view };
}

const stillSending = KEYED_SEND_LATE_TEXT;

test("a send the server answers at 35 s posts once: the deadline offers no Retry, and the answer lands", async () => {
  const answer = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(answer.promise);
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { invalidated, view } = renderHostedComposer();
  const holds = () => screen.getByTestId("host-holds").textContent;

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Slow but sure");
    await user.click(screen.getByRole("button", { name: "Send" }));
    expect(holds()).toBe("Reply held, Back held");

    await act(async () => {
      jest.advanceTimersByTime(SEND_DEADLINE_MS);
    });
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(screen.getByText(stillSending)).toBeTruthy();
    expect(field.value).toBe("Slow but sure");
    expect(composerHeld()).toBe(true);
    expect(holds()).toBe("Reply held, Back free");
    act(() => field.focus());
    await user.keyboard("{Control>}{Enter}{/Control}");

    await act(async () => {
      jest.advanceTimersByTime(5_000);
      answer.resolve(createdComment);
    });
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(field.value).toBe("");
    expect(screen.queryByText(stillSending)).not.toBeInTheDocument();
    expect(holds()).toBe("Reply free, Back free");
    const refreshed = invalidated.mock.calls.map(([filters]) => JSON.stringify(filters?.queryKey));
    expect(refreshed).toContain(JSON.stringify(["comments", "CORE-1"]));
    expect(refreshed).toContain(JSON.stringify(["events", "CORE-1"]));
  } finally {
    realClock();
    view.unmount();
    createComment.mockRestore();
  }
});

test("a refusal after the deadline hands the draft back with Retry", async () => {
  const answer = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(answer.promise);
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { view } = renderHostedComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Refused late");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await act(async () => {
      jest.advanceTimersByTime(SEND_DEADLINE_MS);
    });
    expect(screen.getByText(stillSending)).toBeTruthy();

    await act(async () => {
      answer.reject(commentRefused);
    });
    expect(screen.getByText(`Couldn't send — ${COMMENT_REFUSED}`)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(screen.queryByText(stillSending)).not.toBeInTheDocument();
    expect(field.value).toBe("Refused late");
    expect(composerHeld()).toBe(false);
    expect(screen.getByTestId("host-holds").textContent).toBe("Reply free, Back free");
  } finally {
    realClock();
    view.unmount();
    createComment.mockRestore();
  }
});

function sentKeys(createDirectPost: Mock<typeof api.createDirectPost>): string[] {
  return createDirectPost.mock.calls.map(([, , bounds]) => bounds.key);
}

const SEND_KEY = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

const messageRefused = new ApiError(400, {
  code: "MESSAGE_INPUT",
  error: "Dispatch refused the message",
});

test("a send to one session carries a key", async () => {
  const createDirectPost = spyOn(api, "createDirectPost").mockResolvedValue(createdPost);
  const user = userEvent.setup();
  const { view } = renderComposer({ owner: { kind: "session", sessionId: "A" } });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Status please");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createDirectPost).toHaveBeenCalledTimes(1));
    expect(createDirectPost).toHaveBeenCalledWith(
      "A",
      { body: "Status please", delivery: "steer" },
      expect.objectContaining({ key: expect.stringMatching(SEND_KEY) }),
      undefined
    );

    await waitFor(() => expect(field.value).toBe(""));
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Status please");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createDirectPost).toHaveBeenCalledTimes(2));
    const [first, second] = sentKeys(createDirectPost);
    expect(second).toMatch(SEND_KEY);
    expect(second).not.toBe(first);
  } finally {
    view.unmount();
    createDirectPost.mockRestore();
  }
});

test("after Dispatch's refusal every Retry, edited or not, gets a key of its own", async () => {
  const createDirectPost = spyOn(api, "createDirectPost").mockRejectedValue(messageRefused);
  const direct = { kind: "session" as const, sessionId: "A" };
  const user = userEvent.setup();
  const { rerender, view } = renderComposer({ owner: direct });
  const refusedText = "Couldn't send — Dispatch refused the message";
  const retry = async (calls: number, edit?: () => Promise<void>) => {
    await screen.findByText(refusedText);
    await edit?.();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createDirectPost).toHaveBeenCalledTimes(calls));
  };

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Status please");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createDirectPost).toHaveBeenCalledTimes(1));

    await retry(2, async () => {
      await user.click(field);
      await user.keyboard("{Control>}a{/Control}");
      await user.paste("Status please, now");
    });
    await retry(3, async () => {
      await user.click(field);
      await user.keyboard("{Control>}a{/Control}");
      await user.paste("/aside Status please, now");
    });
    await screen.findByText(refusedText);
    rerender({
      owner: direct,
      replyTo: {
        actor: { id: "A", kind: "session", origin: { session_title: "Planner" } },
        excerpt: "Question",
        id: "message-9",
        thread: { delivery: "btw", target: "session:A" },
      },
    });
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    rerender({ owner: direct, replyTo: null });
    await retry(4);

    const keys = sentKeys(createDirectPost);
    expect(new Set(keys).size).toBe(4);
    expect(createDirectPost.mock.calls.map(([, input]) => input)).toEqual([
      { body: "Status please", delivery: "steer" },
      { body: "Status please, now", delivery: "steer" },
      { body: "Status please, now", delivery: "aside" },
      { body: "Status please, now", delivery: "aside" },
    ]);
  } finally {
    view.unmount();
    createDirectPost.mockRestore();
  }
});

async function failToTheDeadline(): Promise<void> {
  for (const wait of [1_000, 2_000, 4_000, 8_000]) await jump(wait);
  expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
  await jump(15_000);
}

const stoppedText = new SendStoppedError().message;

test.each([false, true])(
  "a send kept failing shows Stop trying once late, which stops it for Retry or Discard (Inbox: %j)",
  async (inbox) => {
    const createDirectPost = spyOn(api, "createDirectPost").mockRejectedValue(
      new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
    );
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const { view } = renderComposer({
      mutationKey: inbox ? threadSendKey("agent-thread") : undefined,
      owner: { kind: "session", sessionId: "A" },
    });

    try {
      const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
      await user.click(field);
      await user.keyboard("{Control>}a{/Control}");
      await user.paste("Status please");
      await user.click(screen.getByRole("button", { name: "Send" }));
      await failToTheDeadline();
      expect(screen.getByText(KEYED_SEND_LATE_TEXT)).toBeTruthy();
      expect(field.readOnly).toBe(true);
      expect(composerHeld()).toBe(true);
      await user.type(field, "Not taken");
      expect(field.value).toBe("Status please");
      expect(createDirectPost).toHaveBeenCalledTimes(5);

      await user.click(screen.getByRole("button", { name: "Stop trying" }));
      await tick(0);
      expect(screen.getByText(stoppedText)).toBeTruthy();
      expect(screen.queryByText(KEYED_SEND_LATE_TEXT)).not.toBeInTheDocument();
      expect(field.value).toBe("Status please");
      expect(composerHeld()).toBe(false);
      expect(screen.getByRole("button", { name: "Discard draft" })).toBeTruthy();
      await jump(30 * 60_000);
      expect(createDirectPost).toHaveBeenCalledTimes(5);

      await user.click(screen.getByRole("button", { name: "Retry" }));
      await tick(0);
      expect(createDirectPost).toHaveBeenCalledTimes(6);
      expect(new Set(sentKeys(createDirectPost)).size).toBe(1);

      await failToTheDeadline();
      await user.click(screen.getByRole("button", { name: "Stop trying" }));
      await tick(0);
      const tried = createDirectPost.mock.calls.length;
      await user.click(screen.getByRole("button", { name: "Discard draft" }));
      expect(field.value).toBe("");
      expect(screen.queryByText(stoppedText)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      await jump(30 * 60_000);
      expect(createDirectPost).toHaveBeenCalledTimes(tried);
    } finally {
      realClock();
      view.unmount();
      createDirectPost.mockRestore();
    }
  }
);

test("a send that lost its answer and was then refused before Dispatch read its key says that it may have arrived, also after its Retry is refused", async () => {
  const createAgentMessage = spyOn(api, "createDirectPost").mockImplementation(
    lostThenRefused("/api/v2/agents/A/comments")
  );
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { view } = renderComposer({ owner: { kind: "session", sessionId: "A" } });
  const doubt = stoppedWriteNote("your message", "delivered", {
    method: "POST",
    stopped: leftOpenBy(refusedBeforeKey(), "elsewhere"),
  });
  try {
    await user.click(screen.getByLabelText("Comment"));
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Status please");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await tick(2_000);
    expect(screen.getByText(doubt)).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(1_000);
    expect(new Set(sentKeys(createAgentMessage)).size).toBe(2);
    expect(createAgentMessage).toHaveBeenCalledTimes(3);
    expect(screen.getByText(doubt)).toBeInTheDocument();
  } finally {
    realClock();
    view.unmount();
    createAgentMessage.mockRestore();
  }
});

test("a stopped send the reader comes back to a day later says its key has run out", async () => {
  const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
    (sessionID, input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: `/api/v2/agents/${sessionID}/comments` });
      return Promise.reject(
        new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
      );
    }
  );
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { view } = renderComposer({ owner: { kind: "session", sessionId: "A" } });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.type(field, "Status please");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await failToTheDeadline();
    await user.click(screen.getByRole("button", { name: "Stop trying" }));
    await tick(0);
    const tried = createDirectPost.mock.calls.length;

    await jump(IDEMPOTENCY_KEY_TTL_MS);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(createDirectPost).toHaveBeenCalledTimes(tried);
    expect(screen.getByText(new SendExpiredError().message)).toBeTruthy();
    expect(field.value).toBe("Status please");
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Discard draft" })).toBeTruthy();
  } finally {
    realClock();
    view.unmount();
    createDirectPost.mockRestore();
  }
});

test("nothing went out: a comment a reload interrupted before its request went out says the comment was not sent", async () => {
  const createComment = spyOn(api, "createComment").mockImplementation(
    () => new Promise<Comment>(() => {})
  );
  const mutationKey: MutationKey = ["conversation-composer", "CORE-1"];
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const before = renderComposer({ mutationKey, queryClient: signedInAsReader(newQueryClient()) });
  let unmountAfter = () => {};
  try {
    await user.type(screen.getByLabelText("Comment"), "Agreed");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await jump(KEPT_SEND_RESUME_MS + 1);
    endAsAReload(() => before.view.unmount());
    const after = renderComposer({ mutationKey, queryClient: signedInAsReader(newQueryClient()) });
    unmountAfter = () => after.view.unmount();
    await tick(0);
    expect(
      screen.getByText(
        "Not sent: this page was closed before your comment went out. Retry sends it again. If " +
          "you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 " +
          "hours, a Retry is a new write, and it can be posted twice."
      )
    ).toBeTruthy();
    expect(screen.queryByText(/your message/)).toBeNull();
    expect(screen.getByLabelText<HTMLTextAreaElement>("Comment").value).toBe("Agreed");
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Discard draft" })).toBeTruthy();
  } finally {
    realClock();
    unmountAfter();
    createComment.mockRestore();
  }
});

const interruptedAfterItWent: Record<
  "comment" | "message",
  { readonly mutationKey: MutationKey; readonly owner: ComposerOwner; readonly text: string }
> = {
  comment: {
    mutationKey: ["conversation-composer", "CORE-1"],
    owner: { issueKey: "CORE-1", kind: "issue" },
    text:
      "Dispatch has not confirmed your comment: it may have been posted. Retry sends it again. " +
      "If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 " +
      "hours, a Retry is a new write, and it can be posted twice.",
  },
  message: {
    mutationKey: ["agent-composer", "A"],
    owner: { kind: "session", sessionId: "A" },
    text:
      "Dispatch has not confirmed your message: it may have been delivered. Retry sends it " +
      "again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After " +
      "24 hours, a Retry is a new write, and it can be delivered twice.",
  },
};

for (const kind of ["comment", "message"] as const) {
  test(`unknown outcome: a ${kind} a reload interrupted after its request went out says Dispatch has not confirmed the ${kind}`, async () => {
    const createComment = spyOn(api, "createComment").mockImplementation((key, input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: `/api/v1/issues/${key}/comments` });
      return new Promise<Comment>(() => {});
    });
    const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
      (sessionID, input, bounds) => {
        bounds.sent?.({
          body: input,
          method: "POST",
          path: `/api/v2/agents/${sessionID}/comments`,
        });
        return new Promise<typeof createdPost>(() => {});
      }
    );
    const { mutationKey, owner, text } = interruptedAfterItWent[kind];
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const before = renderComposer({
      mutationKey,
      owner,
      queryClient: signedInAsReader(newQueryClient()),
    });
    let unmountAfter = () => {};
    try {
      await user.type(screen.getByLabelText("Comment"), "Agreed");
      await user.click(screen.getByRole("button", { name: "Send" }));
      await jump(KEPT_SEND_RESUME_MS + 1);
      endAsAReload(() => before.view.unmount());
      const after = renderComposer({
        mutationKey,
        owner,
        queryClient: signedInAsReader(newQueryClient()),
      });
      unmountAfter = () => after.view.unmount();
      await tick(0);
      expect(screen.getByText(text)).toBeTruthy();
      expect(screen.queryByText(/Not sent/)).toBeNull();
      expect(screen.getByLabelText<HTMLTextAreaElement>("Comment").value).toBe("Agreed");
      expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
      expect(screen.getByRole("button", { name: "Discard draft" })).toBeTruthy();
    } finally {
      realClock();
      unmountAfter();
      createComment.mockRestore();
      createDirectPost.mockRestore();
    }
  });
}

const plannerQuestion: ReplyTarget = {
  actor: plannerAuthor,
  excerpt: "Question",
  id: "message-9",
  parentKind: "message",
  thread: { delivery: "btw", target: "session:A" },
};

function renderMovingReply() {
  function Host(): ReactNode {
    const [replyTo, setReplyTo] = useState<ReplyTarget | null>(plannerQuestion);
    return (
      <>
        <button onClick={() => setReplyTo(null)} type="button">
          Host move
        </button>
        <MentionComposer
          box="agents-row-composer"
          onCancelReply={() => setReplyTo(null)}
          onClose={() => {}}
          onSent={() => {}}
          owner={{ kind: "session", sessionId: "A" }}
          replyTo={replyTo}
        />
      </>
    );
  }
  return render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider
        client={
          new QueryClient({
            defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
          })
        }
      >
        <Host />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

async function sendReply(user: UserEvent): Promise<HTMLTextAreaElement> {
  const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
  await user.click(field);
  await user.paste("Status please");
  await user.click(screen.getByRole("button", { name: "Send" }));
  return field;
}

const WRITTEN_AS_REPLY =
  "This message was written as a reply. Reply to that message again to send it, or discard it.";

const STOPPED_AS_REPLY = movedNote("message", "as a reply");

async function stopReply(
  user: UserEvent,
  createDirectPost: Mock<typeof api.createDirectPost>
): Promise<number> {
  await sendReply(user);
  await failToTheDeadline();
  await user.click(screen.getByRole("button", { name: "Stop trying" }));
  await tick(0);
  expect(screen.getByText(stoppedText)).toBeTruthy();
  return createDirectPost.mock.calls.length;
}

test("a refused reply the host moves off its question stays held for that question", async () => {
  const createDirectPost = spyOn(api, "createDirectPost").mockRejectedValue(messageRefused);
  const user = userEvent.setup();
  const view = renderMovingReply();

  try {
    const field = await sendReply(user);
    await screen.findByText("Couldn't send — Dispatch refused the message");
    await user.click(screen.getByRole("button", { name: "Host move" }));
    expect(screen.queryByRole("button", { name: "Cancel reply" })).not.toBeInTheDocument();

    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(sendRefusal().title).toBe(WRITTEN_AS_REPLY);
    expect(field.value).toBe("Status please");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await act(settle);
    expect(createDirectPost).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    createDirectPost.mockRestore();
  }
});

test("a refused reply the reader cancels goes with them, and its Retry goes from there", async () => {
  const createDirectPost = spyOn(api, "createDirectPost")
    .mockRejectedValueOnce(messageRefused)
    .mockResolvedValueOnce(createdPost);
  const user = userEvent.setup();
  const view = renderMovingReply();

  try {
    const field = await sendReply(user);
    await screen.findByText("Couldn't send — Dispatch refused the message");
    await user.click(screen.getByRole("button", { name: "Cancel reply" }));

    expect(field.value).toBe("Status please");
    expect(sendRefusal().title).toBeNull();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createDirectPost).toHaveBeenCalledTimes(2));
    expect(createDirectPost.mock.calls.map(([, input]) => input)).toEqual([
      { body: "Status please", delivery: "btw", reply_to: "message-9" },
      { body: "Status please", delivery: "steer" },
    ]);
    const [first, retried] = sentKeys(createDirectPost);
    expect(retried).toMatch(SEND_KEY);
    expect(retried).not.toBe(first);
  } finally {
    view.unmount();
    createDirectPost.mockRestore();
  }
});

test("a stopped reply the host moves off its question stays held for that question", async () => {
  const createDirectPost = spyOn(api, "createDirectPost").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
  );
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const view = renderMovingReply();

  try {
    const tried = await stopReply(user, createDirectPost);
    await user.click(screen.getByRole("button", { name: "Host move" }));

    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(sendRefusal().title).toBe(WRITTEN_AS_REPLY);
    expect(screen.getByText(stoppedText)).toBeTruthy();
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    expect(field.value).toBe("Status please");
    await pressSend(user, field);
    expect(createDirectPost).toHaveBeenCalledTimes(tried);
  } finally {
    realClock();
    view.unmount();
    createDirectPost.mockRestore();
  }
});

test("a stopped reply the reader cancels is sent anew from there, saying the first may have gone", async () => {
  const createDirectPost = spyOn(api, "createDirectPost").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
  );
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const view = renderMovingReply();

  try {
    const tried = await stopReply(user, createDirectPost);
    await user.click(screen.getByRole("button", { name: "Cancel reply" }));

    expect(screen.getByText(STOPPED_AS_REPLY)).toBeTruthy();
    expect(screen.queryByText(stoppedText)).not.toBeInTheDocument();
    createDirectPost.mockResolvedValueOnce(createdPost);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(createDirectPost).toHaveBeenCalledTimes(tried + 1);
    expect(createDirectPost.mock.calls.at(-1)?.[1]).toEqual({
      body: "Status please",
      delivery: "steer",
    });
    const keys = sentKeys(createDirectPost);
    expect(new Set(keys.slice(0, tried)).size).toBe(1);
    expect(keys.at(-1)).toMatch(SEND_KEY);
    expect(keys.slice(0, tried)).not.toContain(keys.at(-1));
  } finally {
    realClock();
    view.unmount();
    createDirectPost.mockRestore();
  }
});

test("a refused reply the host moves to another reply keeps the words typed since its last keep", async () => {
  const createComment = spyOn(api, "createComment").mockRejectedValue(commentRefused);
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const replyTo = { actor: plannerAuthor, excerpt: "Is the build green?", id: "comment-1" };
  const { rerender, view } = renderComposer({ mutationKey: hostKey, replyTo });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Status please");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await tick(20);
    expect(screen.getByText(`Couldn't send — ${COMMENT_REFUSED}`)).toBeTruthy();

    await user.click(field);
    await user.paste(" and the logs");
    await tick(300);
    await user.paste(" too");
    rerender({
      mutationKey: hostKey,
      replyTo: { actor: plannerAuthor, excerpt: "And the deploy?", id: "comment-2" },
    });

    expect(field.value).toBe("Status please and the logs too");
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    view.unmount();
    createComment.mockRestore();
  }
});

test("a refused draft's words typed since its last keep reach a box that takes this one's place", async () => {
  const createComment = spyOn(api, "createComment").mockRejectedValue(commentRefused);
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { rerender, view } = renderComposer({ mutationKey: hostKey });
  const field = () => screen.getByLabelText<HTMLTextAreaElement>("Comment");

  try {
    const refused = field();
    await user.click(refused);
    await user.paste("Status please");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await tick(20);
    expect(screen.getByText(`Couldn't send — ${COMMENT_REFUSED}`)).toBeTruthy();
    await user.click(refused);
    await user.paste(" and the logs");

    rerender({ inMain: true, mutationKey: hostKey });

    expect(field()).not.toBe(refused);
    expect(field().value).toBe("Status please and the logs");
    await tick(300);
    rerender({ mutationKey: hostKey });
    expect(field().value).toBe("Status please and the logs");
    expect(screen.getByText(`Couldn't send — ${COMMENT_REFUSED}`)).toBeTruthy();
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    view.unmount();
    createComment.mockRestore();
  }
});

test("a closed composer sends a comment, hides Suggest and Ask, and still shows a refusal", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment")
    .mockRejectedValueOnce(commentRefused)
    .mockResolvedValueOnce(createdComment);
  const anchor = { artifact: "artifact-1", mark_id: "mark-1", quote: "brown" };
  const props = { anchor, closed: true, onKindChange: () => undefined };
  const { rerender, view } = renderComposer(props);

  try {
    expect(screen.getByRole("form", { name: "Comment composer" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Suggest" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Ask" })).toBeNull();
    rerender({ anchor, onKindChange: () => undefined });
    expect(screen.getByRole("button", { name: "Suggest" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Ask" })).toBeTruthy();
    rerender(props);

    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("After the close");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    expect(field.value).toBe("After the close");
    expect(screen.queryByRole("button", { name: "Discard draft" })).toBeNull();

    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    expect(createComment.mock.calls.at(-1)?.[1]).toEqual({
      anchor: { artifact: "artifact-1", mark_id: "mark-1" },
      body: "After the close",
    });
    await waitFor(() => expect(field.value).toBe(""));
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a closed suggestion composer shows only a send of its own still out, then its refusal with Discard", async () => {
  const refused = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(refused.promise);
  const user = userEvent.setup();
  const anchor = { artifact: "artifact-1", mark_id: "mark-1", quote: "brown" };
  const { rerender, view } = renderComposer({ anchor, kind: "suggestion" });

  try {
    rerender({ anchor, closed: true, kind: "suggestion" });
    expect(screen.queryByRole("form", { name: "Comment composer" })).not.toBeInTheDocument();
    rerender({ anchor, kind: "suggestion" });

    const replacement = screen.getByLabelText<HTMLTextAreaElement>("Replacement");
    await user.click(replacement);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("red");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    rerender({ anchor, closed: true, kind: "suggestion" });
    expect(screen.getByRole("form", { name: "Comment composer" })).toBeTruthy();
    expect(composerHeld()).toBe(true);

    refused.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: "issue is closed" }));
    await screen.findByText("Couldn't send — issue is closed");
    expect(screen.getByLabelText<HTMLTextAreaElement>("Replacement").value).toBe("red");
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    const send = screen.getByRole("button", { name: "Send" });
    expect(send).toHaveAttribute("aria-disabled", "true");
    expect(send).toHaveAttribute("title", "This issue is closed. Reopen it to send.");

    await user.click(screen.getByRole("button", { name: "Discard draft" }));
    expect(screen.queryByRole("form", { name: "Comment composer" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a host move in the paste's own task cannot move the upload", async () => {
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue({
    artifact: { slug: "notes-md" } as never,
    version: {} as never,
  });
  const { rerender, view } = renderComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    const file = new File(["# Notes"], "notes.md", { type: "text/markdown" });
    act(() => {
      // with the rerender under it.
      fireEvent.paste(field, { clipboardData: { files: [file] } });
      rerender({ owner: { issueKey: "CORE-2", kind: "issue" } });
    });

    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    expect(uploadArtifact.mock.calls[0]?.[0]).toEqual({ issue: "CORE-1" });
    expect(
      await screen.findByText(
        "The file pasted for CORE-1 is uploaded. Its reference joins the message when you go back to it."
      )
    ).toBeTruthy();
    expect(field.value).toBe("");

    rerender({});
    await waitFor(() => expect(field.value).toBe("dispatch://CORE-1/artifact/notes-md"));
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("a composer holding a refused send of its own takes no carried draft, even over an empty field", async () => {
  const createComment = spyOn(api, "createComment").mockRejectedValueOnce(
    new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
  );
  const user = userEvent.setup();
  const intake = createRef<DraftIntake>();
  const owner: ComposerOwner = { issueKey: "CORE-1", kind: "issue" };
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={queryClient}>
        <MentionComposer
          box="conversation-composer"
          intake={intake}
          onClose={() => {}}
          onSent={() => {}}
          owner={owner}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("Docked");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText("Couldn't send — the server is down");
    await user.clear(field);
    expect(field.value).toBe("");

    let took: boolean | undefined;
    act(() => {
      took = intake.current?.take({ body: "Carried", replacement: "" }, { owner, replyTo: null });
    });
    expect(took).toBe(false);
    expect(field.value).toBe("");
    expect(screen.getByText("Couldn't send — the server is down")).toBeTruthy();
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a pasted file answered KEY_COMMITTED says it was stored and adds no reference", async () => {
  jest.useFakeTimers();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new ApiError(409, { code: "KEY_COMMITTED", error: "already made" })
  );
  const user = userOnFakeClock();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("See ");
    const file = new File(["# Notes"], "notes.md", { type: "text/markdown" });
    // user-event's paste carries text, never files.
    fireEvent.paste(field, { clipboardData: { files: [file] } });

    const made = await screen.findByTestId("landed-without-answer");
    expect(made.textContent).toBe(
      "The upload of notes.md was made, but Dispatch lost its answer, so it may take a moment to appear. Its reference was not added to your message."
    );
    expect(field.value).toBe("See ");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await tick(20);
    expect(uploadArtifact).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

const hostLook: OutlineLook = {
  cancelReply: "Write on the issue",
  discardDraft: "Drop the draft",
  end: () => {},
  kinds: [],
  placeholder: "Write a comment",
  retry: "Try again",
  send: "Post",
  sending: "Posting…",
  uploadedUnanswered: "The file was stored, and its reference was not added.",
  uploading: "Uploading the file…",
};

test("a stopped edit in the issue page's box says what a Retry does to the comment, before and after its key runs out", async () => {
  const words = COMPOSER_ANSWER_WORDS;
  const answers: OutlineLook["answers"] = {
    changedEdit: words.changed_edit,
    deletedReply: words.deleted_reply,
    delivery: words.delivery,
    elsewhere: words.elsewhere,
    goneReply: words.gone_reply,
    keptReply: words.kept_reply,
    late: words.late,
    refusals: words.send_refusals,
    refused: words.refused,
    stopped: words.stopped,
    upload: words.upload,
  };
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("Original"));
  const saveCommentBody = spyOn(api, "saveCommentBody").mockImplementation((request, bounds) => {
    bounds.sent?.(request);
    return Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" }));
  });
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { view } = renderComposer({
    box: "issue-page-composer",
    edit: { body: "Original", id: "comment-1" },
    outline: { ...hostLook, answers },
  });
  const said = () => screen.getByRole("alert").querySelector("p")?.textContent;
  try {
    await tick(0);
    await user.click(screen.getByLabelText("Edit comment"));
    await user.paste(" and more");
    await user.click(screen.getByRole("button", { name: /^(?:Post|Save)$/u }));
    await failToTheDeadline();
    await user.click(screen.getByRole("button", { name: "Stop trying" }));
    await tick(0);
    expect(said()).toBe(
      "Dispatch has not confirmed your comment: it may have been posted. Retry sends it again. " +
        "If you retry within 24 hours of the first try, Dispatch makes this change only once. " +
        "After 24 hours, a Retry is a new write, so check first that nobody has made a newer " +
        "change."
    );
    await jump(IDEMPOTENCY_KEY_TTL_MS);
    await user.click(screen.getByRole("button", { name: "Try again" }));
    await tick(0);
    expect(said()).toBe(
      "Dispatch has not confirmed your comment: it may have been posted. The first try is 24 " +
        "hours old or more, so a Retry is a new write. Check first that nobody has made a newer " +
        "change."
    );
  } finally {
    realClock();
    view.unmount();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("the issue page's box draws its host's Retry word beside a refused upload and a refused send", async () => {
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new ApiError(400, { code: "INVALID_INPUT", error: "The file is not allowed." })
  );
  const createComment = spyOn(api, "createComment").mockRejectedValue(commentRefused);
  const user = userEvent.setup();
  const { view } = renderComposer({ box: "issue-page-composer", outline: hostLook });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    const file = new File(["# Notes"], "notes.md", { type: "text/markdown" });
    // user-event's paste carries text, never files.
    fireEvent.paste(field, { clipboardData: { files: [file] } });
    const uploadRefused = (await screen.findByText("The file is not allowed.")).closest(
      '[role="alert"]'
    );
    if (!(uploadRefused instanceof HTMLElement))
      throw new Error("the upload's refusal is no alert");
    expect(within(uploadRefused).getByRole("button", { name: "Try again" })).toBeTruthy();

    await user.click(field);
    await user.paste("Agreed");
    await user.click(screen.getByRole("button", { name: "Post" }));
    const sendRefused = (await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`)).closest(
      '[role="alert"]'
    );
    if (!(sendRefused instanceof HTMLElement)) throw new Error("the send's refusal is no alert");
    expect(within(sendRefused).getByRole("button", { name: "Try again" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(uploadArtifact).toHaveBeenCalledTimes(1);
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    createComment.mockRestore();
  }
});

test("Retry of a refused upload in the issue page's box says that it retries while the document it would replace is read, and has its host's word back once the upload is refused again", async () => {
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new ApiError(400, { code: "INVALID_INPUT", error: "The file is not allowed." })
  );
  const noDocument = () =>
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" });
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(noDocument());
  const { view } = renderComposer({ box: "issue-page-composer", outline: hostLook });

  try {
    const file = new File(["# Notes"], "notes.md", { type: "text/markdown" });
    fireEvent.paste(screen.getByLabelText("Comment"), { clipboardData: { files: [file] } });
    const name = "Try again";
    const retry = await screen.findByRole("button", { name });
    const base = Promise.withResolvers<never>();
    ownerArtifactText.mockReturnValue(base.promise);
    const reads = ownerArtifactText.mock.calls.length;
    await pressHeld(userEvent.setup(), retry, {
      busy: { words: "Retrying…" },
      name,
      sent: () => ownerArtifactText.mock.calls.length - reads,
    });
    expect(uploadArtifact).toHaveBeenCalledTimes(1);

    await act(async () => base.reject(noDocument()));
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(2));
    expectWords(await screen.findByRole("button", { name }), { words: name });
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    ownerArtifactText.mockRestore();
  }
});

test("Retry of a refused send in the issue page's box goes with its line while the send is out, and comes back with its host's word once the send is refused again", async () => {
  const answer = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment")
    .mockRejectedValueOnce(commentRefused)
    .mockReturnValueOnce(answer.promise);
  const user = userEvent.setup();
  const { view } = renderComposer({ box: "issue-page-composer", outline: hostLook });

  try {
    await user.click(screen.getByLabelText("Comment"));
    await user.paste("Agreed");
    await user.click(screen.getByRole("button", { name: "Post" }));
    const retry = await screen.findByRole("button", { name: "Try again" });
    await user.click(retry);
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    expect(retry).not.toBeInTheDocument();

    await act(async () => answer.reject(commentRefused));
    expectWords(await screen.findByRole("button", { name: "Try again" }), { words: "Try again" });
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test.each([
  ["a read that Dispatch refuses", () => Promise.reject(refusal())],
  ["a read that answers", () => Promise.resolve(bodyRead("Original"))],
] as const)(
  "Retry of an edit's failed read in the issue page's box hands the focus to nothing that sends or ends the edit after %s",
  async (_what, next) => {
    const user = userEvent.setup();
    const stopFixup = emulateChromiumFocusFixup();
    const getCommentBody = spyOn(api, "getCommentBody").mockRejectedValue(noAnswer());
    const { view } = renderComposer({
      box: "issue-page-composer",
      edit: { body: "Original", id: "comment-1" },
      inMain: true,
      outline: { ...hostLook, target: "Edit your comment" },
    });
    try {
      const retry = await screen.findByRole("button", { name: "Try again" });
      act(() => retry.focus());
      getCommentBody.mockImplementation(next);
      await user.keyboard("{Enter}");
      await waitFor(() => expect(retry).not.toBeInTheDocument());
      await afterFrameAndTasks();
      expectNothingActsAtOnce();
      expect(screen.getByRole("button", { name: hostLook.cancelReply })).not.toHaveFocus();
      expect(screen.getByRole("main").contains(document.activeElement)).toBe(true);
    } finally {
      view.unmount();
      stopFixup();
      getCommentBody.mockRestore();
    }
  }
);

test("recovery beside the outline composer's refused send skips its sending Retry", async () => {
  const createComment = spyOn(api, "createComment").mockRejectedValue(commentRefused);
  const user = userEvent.setup();
  const { view } = renderComposer({
    box: "issue-page-composer",
    inMain: true,
    outline: hostLook,
  });
  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("Agreed");
    await user.click(screen.getByRole("button", { name: "Post" }));
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    const retry = screen.getByRole("button", { name: "Try again" });
    const notice = document.createElement("button");
    notice.textContent = "Retry read";
    retry.parentElement?.append(notice);
    focusPlace.errorGoes(notice);
    const recover = focusPlace.returnFromPlaceOf(notice);
    act(() => {
      notice.focus();
      notice.remove();
      recover();
    });
    await afterFrameAndTasks();
    expect(retry).not.toHaveFocus();
    expect(document.body).not.toHaveFocus();
    expect(screen.getByRole("main").contains(document.activeElement)).toBe(true);
    expect(createComment).toHaveBeenCalledTimes(1);
    await user.click(retry);
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("recovery beside the outline composer's failed read can choose its read-only Retry", async () => {
  const getCommentBody = spyOn(api, "getCommentBody").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
  );
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(createdComment);
  const user = userEvent.setup();
  const { view } = renderComposer({
    box: "issue-page-composer",
    edit: { body: "Original", id: "comment-1" },
    inMain: true,
    outline: hostLook,
  });
  try {
    const retry = await screen.findByRole("button", { name: "Try again" });
    const notice = document.createElement("button");
    notice.textContent = "Retry read";
    retry.parentElement?.append(notice);
    focusPlace.errorGoes(notice);
    const recover = focusPlace.returnFromPlaceOf(notice);
    act(() => {
      notice.focus();
      notice.remove();
      recover();
    });
    await afterFrameAndTasks();
    expect(retry).toHaveFocus();
    expect(getCommentBody).toHaveBeenCalledTimes(1);
    expect(saveCommentBody).not.toHaveBeenCalled();
    await user.click(retry);
    await waitFor(() => expect(getCommentBody).toHaveBeenCalledTimes(2));
    expect(saveCommentBody).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

function describedLines(button: HTMLElement): string[] {
  return (button.getAttribute("aria-describedby") ?? "")
    .split(/\s+/u)
    .filter((id) => id !== "")
    .map((id) => document.getElementById(id)?.textContent ?? `no element ${id}`);
}

test("the issue page's Send describes its actual refusal before a press, after it, and once the draft is emptied again", async () => {
  const user = userEvent.setup();
  const { view } = renderComposer({ box: "issue-page-composer", outline: hostLook });
  const { empty } = COMPOSER_WORDS.refusals;
  const send = () => screen.getByRole("button", { name: "Post" });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    expect(send()).toHaveAttribute("aria-disabled", "true");
    expect(describedLines(send())).toEqual([empty]);
    expect(send()).toHaveAccessibleDescription(empty);
    expect(shownText(view.container)).not.toContain(empty);

    expect(send()).toHaveAttribute("data-palette", "page");

    await user.click(send());
    await waitFor(() => expect(shownText(view.container)).toContain(empty));
    expect(describedLines(send())).toEqual([empty]);
    expect(send()).toHaveAccessibleDescription(empty);

    await user.click(field);
    await user.paste("Agreed");
    await waitFor(() => expect(send()).not.toHaveAttribute("aria-disabled"));
    expect(describedLines(send())).toEqual([]);
    expect(shownText(view.container)).not.toContain(empty);

    await user.clear(field);
    await waitFor(() => expect(send()).toHaveAttribute("aria-disabled", "true"));
    expect(describedLines(send())).toEqual([empty]);
    expect(send()).toHaveAccessibleDescription(empty);
    expect(shownText(view.container)).not.toContain(empty);
  } finally {
    view.unmount();
  }
});

test("the Enter that confirms an input method's word in the issue page's box sends nothing, and a plain Enter sends", async () => {
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const user = userEvent.setup();
  const { view } = renderComposer({ box: "issue-page-composer", outline: hostLook });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("Agreed");
    expect(
      pressAsInputMethod(field, "Enter", {
        beforePlain: () => expect(createComment).not.toHaveBeenCalled(),
      })
    ).toEqual({ composing: true, plain: false, safari: true });
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("in the issue page's box, Ctrl+Enter with the reference picker open sends the draft, and a plain Enter with it open sends nothing", async () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([planner]);
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const user = userEvent.setup();
  const { view } = renderComposer({
    agents: [planner],
    box: "issue-page-composer",
    outline: hostLook,
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("hello @zzz");
    await screen.findByTestId("ref-picker");
    await user.keyboard("{Enter}");
    expect(field.value).toBe("hello @zzz\n");

    await user.paste("@pla");
    await screen.findByRole("option", { name: /^Planner\b/ });
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        { body: "hello @zzz\n@pla" },
        keyedAttempt
      )
    );
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

function uploaded(slug: string, name: string, version: number) {
  return {
    artifact: { kind: "image", name, slug } as never,
    version: { number: version } as never,
  };
}

test("a pasted picture is written as an inline picture of its version", async () => {
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(
    uploaded("shot-png", "shot.png", 3)
  );
  const user = userEvent.setup();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Look");
    const file = new File([new Uint8Array([137, 80, 78, 71])], "shot.png", { type: "image/png" });
    // user-event's paste carries text, never files.
    fireEvent.paste(field, { clipboardData: { files: [file] } });

    await waitFor(() =>
      expect(field.value).toBe("Look ![shot.png](dispatch://CORE-1/artifact/shot-png@v3)")
    );
    expect(uploadArtifact.mock.calls[0]?.[0]).toEqual({ issue: "CORE-1" });
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("a send waits for a pasted picture still uploading, by Send and by Ctrl+Enter", async () => {
  jest.useFakeTimers();
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation(async () => {
    await landed;
    return uploaded("shot-png", "shot.png", 1);
  });
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const user = userOnFakeClock();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Look");
    const file = new File([new Uint8Array([137, 80, 78, 71])], "shot.png", { type: "image/png" });
    // user-event's paste carries text, never files.
    fireEvent.paste(field, { clipboardData: { files: [file] } });

    const send = await screen.findByRole("button", { name: "Uploading file…" });
    expect(send).toHaveAttribute("aria-disabled", "true");
    expect(send).not.toHaveAttribute("disabled");
    await user.click(send);
    act(() => field.focus());
    await user.keyboard("{Control>}{Enter}{/Control}");
    await tick(20);
    expect(createComment).not.toHaveBeenCalled();

    land();
    const body = "Look ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";
    await waitFor(() => expect(field.value).toBe(body));
    act(() => field.focus());
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith("CORE-1", { body }, keyedAttempt)
    );
  } finally {
    realClock();
    view.unmount();
    uploadArtifact.mockRestore();
    createComment.mockRestore();
  }
});

test("a picture dropped into a direct message uploads to the agent's conversation", async () => {
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(
    uploaded("face-png", "face [1].png", 1)
  );
  const { view } = renderComposer({ agents: [], owner: { kind: "session", sessionId: "ses-1" } });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    const file = new File([new Uint8Array([137, 80, 78, 71])], "face [1].png", {
      type: "image/png",
    });
    // user-event has no drop: it sends no DragEvent and carries no dataTransfer.
    fireEvent.drop(field, { dataTransfer: { files: [file] } });

    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    expect(uploadArtifact.mock.calls[0]?.[0]).toEqual({ session: "ses-1" });
    await waitFor(() =>
      expect(field.value).toBe("![face \\[1\\].png](dispatch://agent/ses-1/artifact/face-png@v1)")
    );
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("a pasted SVG is written as a plain reference, not a picture", async () => {
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(
    uploaded("diagram-svg", "diagram.svg", 1)
  );
  const { view } = renderComposer({ agents: [], owner: { kind: "issue", issueKey: "CORE-1" } });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    const file = new File(["<svg xmlns='http://www.w3.org/2000/svg'/>"], "diagram.svg", {
      type: "image/svg+xml",
    });
    // user-event's paste carries text, never files.
    fireEvent.paste(field, { clipboardData: { files: [file] } });

    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(field.value).toBe("dispatch://CORE-1/artifact/diagram-svg"));
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

const threadReplyKey: MutationKey = ["conversation-composer", "CORE-1", "thread-card", "root"];

function renderRemountedReply(user: UserEvent) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const invalidated = spyOn(queryClient, "invalidateQueries");
  function Host(): ReactNode {
    const [shown, setShown] = useState(true);
    return (
      <>
        <button onClick={() => setShown((current) => !current)} type="button">
          {shown ? "Collapse thread" : "Expand thread"}
        </button>
        {shown ? (
          <MentionComposer
            box="inbox-thread-reply"
            inline
            mutationKey={threadReplyKey}
            onClose={() => {}}
            onSent={() => {}}
            owner={{ issueKey: "CORE-1", kind: "issue" }}
            replyTo={{ actor: plannerAuthor, excerpt: "", id: "root", parentKind: "comment" }}
          />
        ) : null}
      </>
    );
  }
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={queryClient}>
        <Host />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const toggle = () =>
    user.click(screen.getByRole("button", { name: /^(Collapse|Expand) thread$/ }));
  return { invalidated, toggle, view };
}

test("a reply composer mounted again while its send is out holds it, and then shows its refusal", async () => {
  const user = userEvent.setup();
  const refused = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment")
    .mockReturnValueOnce(refused.promise)
    .mockResolvedValueOnce(createdComment);
  const { toggle, view } = renderRemountedReply(user);

  try {
    const reply = screen.getByLabelText("Reply");
    await user.click(reply);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Out of view");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await toggle();
    await toggle();
    expect(screen.getByLabelText<HTMLTextAreaElement>("Reply").value).toBe("Out of view");
    expect(composerHeld()).toBe(true);

    await toggle();
    await act(async () => {
      refused.reject(commentRefused);
      await refused.promise.catch(() => {});
    });
    await toggle();
    expect(screen.getByText(`Couldn't send — ${COMMENT_REFUSED}`)).toBeTruthy();
    expect(screen.getByLabelText<HTMLTextAreaElement>("Reply").value).toBe("Out of view");
    expect(composerHeld()).toBe(false);

    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    expect(createComment.mock.calls[1]?.slice(0, 2)).toEqual([
      "CORE-1",
      { body: "Out of view", reply_to: "root" },
    ]);
    await waitFor(() => expect(screen.getByLabelText<HTMLTextAreaElement>("Reply").value).toBe(""));
    expect(screen.queryByText(`Couldn't send — ${COMMENT_REFUSED}`)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a reply that lands while its composer is unmounted refreshes the thread and leaves nothing held", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(answer.promise);
  const { invalidated, toggle, view } = renderRemountedReply(user);

  try {
    const reply = screen.getByLabelText("Reply");
    await user.click(reply);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Landed out of view");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await toggle();
    await act(async () => {
      answer.resolve(createdComment);
      await answer.promise;
    });
    const refreshed = invalidated.mock.calls.map(([filters]) => JSON.stringify(filters?.queryKey));
    expect(refreshed).toContain(JSON.stringify(["comments", "CORE-1"]));

    await toggle();
    expect(screen.getByLabelText<HTMLTextAreaElement>("Reply").value).toBe("");
    expect(composerHeld()).toBe(false);
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a held Send comes back enabled with its error", async () => {
  const refused = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(refused.promise);
  const user = userEvent.setup();
  const { view } = renderComposer({
    mutationKey: threadSendKey("comment-thread"),
  });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("Keep me");
    const send = screen.getByRole<HTMLButtonElement>("button", { name: "Send" });
    act(() => send.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(heldNotDisabled(send, "Send")).toBe(true);
    expect(send).toHaveFocus();
    expect(field.readOnly).toBe(true);
    expect(composerHeld()).toBe(true);

    refused.reject(commentRefused);
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    expect(heldNotDisabled(send, "Send")).toBe(false);
    expect(send).toHaveTextContent("Send");
    expect(send).toHaveFocus();
    expect(field).toHaveValue("Keep me");
    expect(field.readOnly).toBe(false);
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("an already-landed Inbox Send releases its read hold at the write deadline", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const landing = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValue(landing.promise);
  const read = Promise.withResolvers<InboxRow[]>();
  const mutationKey = threadSendKey("comment-thread");
  const { queryClient, rerender, view } = renderComposer({ mutationKey });
  const reason = `The Inbox has not refreshed. ${requestTimeoutMessage(REQUEST_DEADLINE_MS)}.`;
  const asks = new QueryObserver(queryClient, {
    queryKey: inboxQuery().queryKey,
    initialData: [],
    queryFn: () => read.promise,
    staleTime: Infinity,
  });
  const stop = asks.subscribe(() => {});

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("Sent once");
    const send = screen.getByRole<HTMLButtonElement>("button", { name: "Send" });
    await user.click(send);
    await tick(20);
    expect(heldNotDisabled(send, "Send")).toBe(true);
    await jump(5_000);
    await act(async () => landing.resolve(createdComment));
    await tick(20);
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(screen.getByText("Your message is sent.")).toBeInTheDocument();
    expect(field).toHaveValue("");
    expect(field.readOnly).toBe(true);
    expect(heldNotDisabled(send, "Send")).toBe(true);
    expect(send).toHaveFocus();
    await user.keyboard("{Enter}");
    await user.click(send);
    expect(createComment).toHaveBeenCalledTimes(1);

    await jump(REQUEST_DEADLINE_MS - 1_000);
    expect(field.readOnly).toBe(true);
    expect(screen.queryByText(reason)).not.toBeInTheDocument();
    await jump(1_000);
    expect(field.readOnly).toBe(false);
    expect(screen.getByText(reason)).toBeVisible();
    rerender({ mutationKey: threadSendKey("another-thread") });
    expect(screen.queryByText(reason)).not.toBeInTheDocument();
    rerender({ mutationKey });
    expect(screen.getByText(reason)).toBeVisible();
    await user.click(field);
    await user.paste("A second message");
    expect(heldNotDisabled(send, "Send")).toBe(false);
    expect(screen.queryByText("Your message is sent.")).not.toBeInTheDocument();
    await act(async () => read.resolve([]));
    await tick(20);
    expect(screen.queryByText(reason)).not.toBeInTheDocument();
    expect(field).toHaveValue("A second message");
    expect(heldNotDisabled(send, "Send")).toBe(false);
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    stop();
    view.unmount();
    realClock();
    createComment.mockRestore();
  }
});

test("a held Compose Send comes back enabled with its error", async () => {
  const refused = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(refused.promise);
  const user = userEvent.setup();
  const { view } = renderComposer({ heldSend: true });
  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("keep me");
    const send = screen.getByRole("button", { name: "Send" });
    act(() => send.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(send.getAttribute("aria-disabled")).toBe("true"));
    expect(send).toHaveFocus();
    expect(send.hasAttribute("disabled")).toBe(false);
    expect(composerHeld()).toBe(true);
    expect(field.readOnly).toBe(true);

    await act(async () => refused.reject(commentRefused));
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    await waitFor(() => expect(send.getAttribute("aria-disabled")).toBeNull());
    expect(send).toHaveFocus();
    expect(send.textContent).toBe("Send");
    expect(field.value).toBe("keep me");
    expect(field.readOnly).toBe(false);
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

const MODE_AGENTS: readonly Agent[] = Object.entries(COMPOSER_SESSION_MODES).map(
  ([target, capabilities]) => ({
    ...worker,
    capabilities: [...capabilities],
    session_id: target.slice("session:".length),
    title: target,
  })
);

for (const row of COMPOSER_MODES.filter((one) => one.composer.startsWith("conversation"))) {
  const [target] = row.mentions;
  test(`${row.composer}, ${target === undefined ? "without a mention" : `with a mention of ${target}`}: "${row.body}" is stored as "${row.storedBody}"${target === undefined ? "" : ` and sent as ${row.mode}`}`, async () => {
    const user = userEvent.setup();
    const onDocument = row.composer === "conversation on a document";
    const link =
      target === undefined ? "" : ` [@Agent](dispatch://agent/${target.slice("session:".length)})`;
    const out = () => new Promise<never>(() => {});
    const createComment = spyOn(api, "createComment").mockImplementation(out);
    const createArtifactComment = spyOn(api, "createArtifactComment").mockImplementation(out);
    const { view } = renderComposer({
      agents: MODE_AGENTS,
      owner: onDocument
        ? { artifactId: "artifact-1", kind: "artifact", project: "CORE" }
        : { issueKey: "CORE-1", kind: "issue" },
    });
    try {
      const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
      await user.click(field);
      await user.paste(`${row.body}${link}`);
      expect(screen.queryByText(/^Sending as /)?.textContent).toBe(
        row.noticed ? `Sending as Aside: ${target} does not advertise Send.` : undefined
      );
      await user.click(screen.getByRole("button", { name: "Send" }));
      const create = onDocument ? createArtifactComment : createComment;
      await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
      expect(create.mock.calls[0]?.slice(0, 2)).toEqual([
        onDocument ? "artifact-1" : "CORE-1",
        target === undefined
          ? { body: row.storedBody }
          : { body: `${row.storedBody}${link}`, delivery: row.mode },
      ]);
    } finally {
      view.unmount();
      createComment.mockRestore();
      createArtifactComment.mockRestore();
    }
  });
}
