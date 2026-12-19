import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { DispatchWritingBox } from "@legion/contracts";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import type { CommentBodyBlockV2, CommentBodyV2 } from "@legion/contracts/dispatch-api-v2";
import {
  type MutationKey,
  onlineManager,
  type QueryClient,
  QueryClientProvider,
  QueryObserver,
} from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a paste and a drop of files, an IME composition key, an edit into the control a send holds read-only, the same-batch pairs inside act, a press held down while the clock moves, and the hand-made beforeinput an edit's blocks are followed by
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { type ComponentProps, createRef, type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { agentsLiveBody } from "../../__tests__/agents-live";
import { displayTree } from "../../__tests__/display-trees";
import {
  endAsAReload,
  movedNote,
  newQueryClient,
  signedInAsReader,
} from "../../__tests__/draft-matrix-fixture";
import { jump, realClock, settle, tick } from "../../__tests__/fake-clock";
import { heldNotDisabled } from "../../__tests__/held-press";
import {
  COMPOSING,
  pressAsInputMethod,
  pressInputMethodKey,
} from "../../__tests__/input-method-keys";
import { listSnapshotFrame, serveListViews } from "../../__tests__/live-socket-harness";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerRequests } from "../../__tests__/network";
import { answerRegistry } from "../../__tests__/registry-states";
import {
  architectureTree,
  issueCollaborators,
  searchResponse,
} from "../../__tests__/search-fixture";
import { api } from "../../__tests__/shared-api";
import { userOnFakeClock } from "../../__tests__/user";
import { type Admission, backgroundAdmission } from "../../api/background-admission";
import {
  ApiError,
  commentBodyRequest,
  REQUEST_DEADLINE_MS,
  requestTimeoutMessage,
} from "../../api/client";
import { inboxThreadsQuery, userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { readInBackground, watchReadGestures } from "../../api/read-purpose";
import type {
  Agent,
  AskRead,
  Comment,
  IssueCollaborators,
  IssueReferenceSummary,
  Message,
  MyRepliesResponse,
} from "../../api/types";
import { FOOT_COMPOSER_FRAME_BOUND } from "../../hooks/useFootInset";
import { useSending } from "../../hooks/useSending";
import { threadSendKey } from "../inbox/ThreadBody";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import type { AgentText } from "../refs/AgentName";
import { AgentRegistryViews, useAgentRegistry, useAgentRows } from "../refs/agent-registry";
import { MarkdownBody } from "../refs/MarkdownBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { mentionOptions, stoppedRoleOptions } from "../refs/party-options";
import { REF_PICKER_COMMENT_STOPPED_ROLE } from "../refs/ref-picker";
import { settleRefPickerSearch } from "../refs/ref-picker-fixture";
import { relativeTimeLabel } from "../refs/relative-time";
import { recordedRoles, roleHolders } from "../refs/role-holders";
import { WHOLE_TEXT } from "../refs/task-comments";
import {
  KEYED_SEND_ATTEMPT_MS,
  SEND_DEADLINE_MS,
  SendExpiredError,
  SendStoppedError,
} from "../writes/keyed-write";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { KEYED_SEND_LATE_TEXT } from "../writes/write-words";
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
import { COMPOSER_WORDS, EDIT_READ_FAILED } from "./composer-words";
import type { OutlineLook } from "./MentionComposer";
import { MentionComposer } from "./MentionComposer";
import { unsentDraftsOf } from "./unsent-drafts";

/** What each attempt of a send is held to, beside the request it carries: its deadline and the
 *  key that names the press, sent as `Idempotency-Key`. */
const keyedAttempt = expect.objectContaining({
  deadlineMs: KEYED_SEND_ATTEMPT_MS,
  key: expect.any(String),
});

/** Dispatch's verdict on a comment. A 5xx, a 429 or a failed fetch is not one: the send is tried
 *  again under its key, so a row that needs a comment refused refuses it with a 4xx. */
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

/** A reply parent's author: a user, drawn as plain text, so a quote reads `Replying to Planner`
 *  with no registry read. */
const plannerAuthor = { id: "Planner", kind: "user" } as const;

const createdComment: Comment = {
  anchor: null,
  answers: null,
  artifact_id: null,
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
  /** Which box of the writing list this mount stands for; `boxFor` picks the one a host with
   *  these props would be (`DISPATCH_WRITING_BOXES`). */
  box?: DispatchWritingBox;
  closed?: boolean;
  edit?: { body: string; id: string };
  /** The box the host places the composer in (`MentionComposer`'s `frame`). */
  frame?: string;
  heldSend?: boolean;
  kind?: "ask" | "comment" | "suggestion";
  seedMentions?: readonly { target: string; title: string }[];
  /** The send's name, under which the composer keeps a draft for the address it was written at
   *  (`keptNames`' `awayName`), as the Conversation tab's composer does. */
  mutationKey?: MutationKey;
  onCancelReply?: () => void;
  onKindChange?: (kind: "ask" | "comment" | "suggestion") => string | undefined;
  onSent?: ComponentProps<typeof MentionComposer>["onSent"];
  /** Draws the composer as the issue page's box, in that host's words (`OutlineLook`). */
  outline?: OutlineLook;
  owner?: ComposerOwner;
  /** The page's query client, where a row signs it in and takes up what the tab kept, as the
   *  app's shell does (`signedInAsReader`); a client of the composer's own, signed in as nobody,
   *  otherwise. */
  queryClient?: QueryClient;
  replyTo?: (Omit<ReplyTarget, "parentKind"> & { parentKind?: ReplyTarget["parentKind"] }) | null;
  /** The host's copy of the post `replyTo` answers, as its read holds it now. */
  replyParent?: ReplyParent;
  inMain?: boolean;
  /** Drawn beside the composer, inside its providers: the page's other readers. */
  beside?: ReactNode;
}

/** The box a host passing these props would be, in the order the composer reads its own write
 *  in: an edit is a margin card's editor, a suggestion or an ask the margin's composer, a
 *  message to one session an Agents row, and everything else the issue's Conversation. */
function boxFor(props: ComposerOptions): DispatchWritingBox {
  if (props.edit !== undefined) return "margin-comment-edit";
  if (props.anchor !== undefined || props.onKindChange !== undefined || props.kind !== undefined) {
    return "margin-composer";
  }
  if (props.owner?.kind === "session") return "agents-row-composer";
  return "conversation-composer";
}

/** Renders the composer, and hands back `rerender` for a host that changes its props on the live
 *  instance - an Agents row's owner and seed when the reader picks an issue. `inMain` draws it in
 *  the shell's main content, as the app shell draws it, and `beside` draws the page around it. */
function renderComposer(options: ComposerOptions = {}) {
  const queryClient =
    options.queryClient ??
    new DispatchQueryClient({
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
          <AgentRegistryViews />
          {props.beside}
          {props.inMain ? <main>{field}</main> : field}
        </QueryClientProvider>
      </MemoryRouter>
    );
  };
  const view = render(composer(options));
  return { queryClient, rerender: (next: ComposerOptions) => view.rerender(composer(next)), view };
}

/** Whether a send holds the composer's controls: their fieldset is `aria-disabled`. It is never
 *  `disabled`, which takes the focus off the control the reader sent from. */
function composerHeld(): boolean {
  const controls = screen.getByRole("form", { name: "Comment composer" }).querySelector("fieldset");
  if (!(controls instanceof HTMLFieldSetElement))
    throw new Error("expected composer control fieldset");
  return heldNotDisabled(controls, "the composer's control fieldset");
}

/** What holds the focus, as a failed check prints it: a control's accessible label or its text. */
function focusedName(): string {
  const active = document.activeElement;
  if (active === null || active === document.body) return "the page's body";
  return active.getAttribute("aria-label") ?? active.textContent ?? active.tagName;
}

/** Every source the picker reads when a door opens over the composer, and a read no handler
 *  answers fails its test: the issue's collaborators (its people and the roles nobody is
 *  running), everyone who has signed in, whom `@` offers beside the issue's people, the project's
 *  components and the search behind the kinds that need a query. The rows that are about a
 *  stopped role answer the collaborators themselves. The pills under a draft draw each reference
 *  as the stored record will (`RefLink`), so an issue a pill names is read for its status and its
 *  title (`summaryOf`), and a session the registry does not list is asked about once: Dispatch
 *  holds no record of one here. */
let collaboratorsRead: Mock<typeof api.getIssueCollaborators>;
let usersRead: Mock<typeof api.listUsers>;
let architectureRead: Mock<typeof api.getArchitecture>;
let searchRead: Mock<typeof api.search>;
let knownRead: Mock<typeof api.getKnownSessions>;
let summaryRead: Mock<typeof api.getIssueSummary>;
// The pills read the draft through the parse (`draftReading`), and a quote is drawn by the lazy
// Markdown engine, and several rows read them on the fake clock, where the engine's load cannot
// land. The rows run in random order, so the file loads the engine before its first row,
// whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  serveListViews();
  collaboratorsRead = spyOn(api, "getIssueCollaborators").mockResolvedValue(issueCollaborators());
  usersRead = spyOn(api, "listUsers").mockResolvedValue([]);
  architectureRead = spyOn(api, "getArchitecture").mockResolvedValue(architectureTree());
  searchRead = spyOn(api, "search").mockResolvedValue(searchResponse([]));
  knownRead = spyOn(api, "getKnownSessions").mockResolvedValue({ sessions: [] });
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

// A frame that holds the composer at the foot of the screen scrolls past its bound, and Firefox
// makes such a box a Tab stop of its own, so it takes -1. A frame that does not scroll (a card's,
// a block's, a margin's) is no Tab stop in any engine, and keeps no tab index.
test("only a frame that scrolls at the foot of the screen is out of the tab order", () => {
  const foot = renderComposer({ frame: `fixed inset-x-0 bottom-0 ${FOOT_COMPOSER_FRAME_BOUND}` });
  const footFrame = screen.getByRole("form", { name: "Comment composer" }).parentElement;
  expect(footFrame?.getAttribute("tabindex")).toBe("-1");
  foot.view.unmount();
  for (const frame of ["mt-2", "pt-3", "card", "block"]) {
    const { view } = renderComposer({ frame });
    const box = screen.getByRole("form", { name: "Comment composer" }).parentElement;
    expect(box?.className).toBe(frame);
    expect(box?.hasAttribute("tabindex"), `the frame "${frame}" has a tab index`).toBe(false);
    view.unmount();
  }
});

// Whether a typed `/btw` is a command is decided by the parties the shared reader finds in the
// draft: with nobody named it is the reader's own first word, and with a person named - who is
// delivered nothing - it is the command it looks like.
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
    // A person is no delivery target, so the box offers no chip for one.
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

/** What a reference to CORE-1 or CORE-2 shows: CORE-1's spec is the document its own text's
 *  `#id`s resolve against. */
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

/** The ask `#q2` names, as its reference reads it for the title. */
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

/** `link`'s accessible name as a reader hears it: the name its element carries, which a bare
 *  issue reference's does (its key, its status's words and its title), or else its content - the
 *  words of the status mark a link to an issue draws before its words, then the words. */
function linkName(link: Element): string {
  const label = link.getAttribute("aria-label");
  if (label !== null) return label;
  const words = link.textContent ?? "";
  const mark = link.querySelector("svg[data-status-glyph]")?.getAttribute("aria-label");
  return mark === null || mark === undefined ? words : `${mark}${words}`;
}

/** Each pill under the draft, by its accessible name and the page it opens. */
function pillsDrawn(pills: HTMLElement): { href: string | null; name: string }[] {
  return within(pills)
    .getAllByRole("link")
    .map((pill) => ({ href: pill.getAttribute("href"), name: linkName(pill) }));
}

/** CORE-2's bare pill and link, by the name its element carries. */
const CORE_2 = { href: "/issues/CORE-2", name: "CORE-2, Todo, Warm the cache" };

// Each pill under the draft is a link to the page its reference opens, written through the one
// gate between a typed reference and an `href` (`routes.ts`'s `appHref`), and reads as the stored
// record will. A person has no page, so the draft that names one shows no pill for them: an
// empty `href` navigates to this very page, which would drop the draft the reader is writing.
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
    // The pill draws the issue's status mark and its key, and its title only in its name.
    const pill = within(pills).getByRole("link", { name: CORE_2.name });
    expect(pill.querySelector("svg[data-status-glyph]")).toHaveAttribute("aria-label", "Todo");
    expect(pill.textContent?.trim()).toBe("CORE-2");
  } finally {
    view.unmount();
  }
});

// A picture is drawn as the picture in the stored record, never as a link to its document, so
// the draft shows no pill for it either; a reference beside it still gets one.
test("a picture in the draft gets no pill", async () => {
  const user = userEvent.setup();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.paste("![shot.png](dispatch://CORE-1/artifact/shot-png@v1) and dispatch://CORE-2");
    const pills = await screen.findByRole("region", { name: "References" });
    await waitFor(() => expect(pillsDrawn(pills)).toEqual([CORE_2]));
    // No pill at all for the picture, not even one that lost its link: its document is not one
    // CORE-1's summary lists, so a pill for it would read as its words with no link.
    expect(pills.querySelectorAll("a")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

// The pills read the draft once the typing rests: a key typed a letter at a time passes through
// `CORE-1` and `CORE-12` on its way to `CORE-123`, and only the key the reader stopped at is read.
// The clock is the test's, so no keystroke can fall behind the rest by chance.
test("a key typed letter by letter reads only the summary of the key the typing rested on", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("See CORE-123");
    await settleRefPickerSearch("fake");
    await tick(20);
    expect(summaryRead.mock.calls.map(([key]) => key)).toEqual(["CORE-123"]);
    expect(pillsDrawn(screen.getByRole("region", { name: "References" }))).toEqual([
      { href: "/issues/CORE-123", name: "CORE-123, Todo, Warm the cache" },
    ]);
  } finally {
    realClock();
    view.unmount();
  }
});

// A draft emptied takes its pills with it at once, rather than once the typing rests: the clock
// does not move between the clear and the check.
test("an emptied draft takes its pills with it at once", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.paste("See CORE-2");
    await settleRefPickerSearch("fake");
    await tick(20);
    expect(pillsDrawn(screen.getByRole("region", { name: "References" }))).toEqual([CORE_2]);
    await user.clear(field);
    expect(screen.queryByRole("region", { name: "References" })).toBeNull();
  } finally {
    realClock();
    view.unmount();
  }
});

// Typing opens no scope of a person's read (`read-purpose.ts`). The name of a reference the
// person typed, which its pill waits on, is read as theirs all the same: the draft opens a scope
// as its typing rests. The page's watch of presses is on here, and nothing is pressed: the field
// takes the focus, and the words are typed.
test("the name of a reference typed into the draft is read as the person's", async () => {
  // What each read of CORE-2's summary named itself for, which this row answers itself.
  summaryRead.mockRestore();
  const named: (string | null)[] = [];
  answerRequests(
    http.get("/api/v1/issues/CORE-2/summary", ({ request }) => {
      named.push(request.headers.get("Dispatch-Web-Read"));
      return Response.json(summaryOf("CORE-2"));
    })
  );
  const { queryClient, view } = renderComposer();
  const stopWatching = watchReadGestures(queryClient, window);

  try {
    const field = screen.getByLabelText("Comment");
    act(() => field.focus());
    await userEvent.setup().keyboard("See CORE-2");
    await waitFor(() => expect(named).toHaveLength(1));
    expect(named).toEqual(["interactive"]);
    const pills = await screen.findByRole("region", { name: "References" });
    await waitFor(() => expect(pillsDrawn(pills)).toEqual([CORE_2]));
  } finally {
    stopWatching();
    view.unmount();
  }
});

// A press under way keeps the pills as they were drawn when it began. The reading settles while
// the pointer is down on Send, and the References section it brings, which would move Send from
// under the pointer, is drawn a task after the pointer comes up: a mouse press's click follows
// its pointerup in the same task, so it has run by then. The clock is the test's, so the reading
// settles inside the press, and the task after the release runs only when the row moves the clock.
test("pills the draft's reading draws while a press is down wait until that press's click has run", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.paste("See CORE-2");
    const send = screen.getByRole("button", { name: "Send" });
    // user-event lets the clock through as each of its calls ends, so a release it sent would
    // run the task after it in the same call: the press is fired, which moves no clock.
    fireEvent.pointerDown(send);
    await settleRefPickerSearch("fake");
    await tick(20);
    expect(screen.queryByRole("region", { name: "References" })).toBeNull();
    // The same press's release, fired as its start is.
    fireEvent.pointerUp(send);
    expect(screen.queryByRole("region", { name: "References" })).toBeNull();
    await jump(1);
    expect(pillsDrawn(screen.getByRole("region", { name: "References" }))).toEqual([CORE_2]);
  } finally {
    realClock();
    view.unmount();
  }
});

// Where the context menu opens as the right button goes down, the menu takes the pointerup, so
// the page hears the press go down and the contextmenu and nothing after them. The press ends
// there: the pills it held are drawn a task after the contextmenu, rather than staying as they
// were until some later press is released.
test("a press whose context menu takes its pointerup lets go of the pills a task after the menu", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.paste("See CORE-2");
    // user-event sends no contextmenu without a pointerup, and lets the clock through as each
    // of its calls ends.
    fireEvent.pointerDown(field, { button: 2 });
    await settleRefPickerSearch("fake");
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

// R7: the pills read the draft with the facts the renderer reads the stored record with, and
// with the record the write will have - here an issue comment, whose `#id`s resolve against its
// issue's spec. So a bare key whose issue exists and a `#id` the spec declares get the pills the
// stored comment's links are, named alike, and a key no issue holds gets none, as it gets no link.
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
        client={new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={text}
          source={{ id: "comment-1", issue: "CORE-1", kind: "comment" }}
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
    // The draft's `#id` is read against the spec its comment will be written on.
    expect(getReferenceQuestions).toHaveBeenCalledWith("artifact", "spec-1");
    // The stored comment the reader sees links the same two, named the same way.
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

// The record the write will have decides which question map a draft's `#id` reads, and nothing
// else does (`draftSource`): a reply to a comment on an issue is in its parent's scope, so its
// `#q2` gets the pill that scope declares, never the one the issue's spec would. The reply's
// source names its document, `notes-1`, whose map the draft then reads (`useQuestionMap`).
test("a reply's #id gets the pill its parent comment's scope declares, not the spec's", async () => {
  const user = userEvent.setup();
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockImplementation(
    async (kind, id) =>
      (kind === "comment" && id === "comment-9") || (kind === "artifact" && id === "notes-1")
        ? {
            document: "notes-1",
            questions: [{ ask: "ask-2", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-2" }],
          }
        : {
            document: "spec-1",
            questions: [{ ask: "ask-3", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-3" }],
          }
  );
  const getAsk = spyOn(api, "getAsk").mockImplementation((id) => Promise.resolve(askRead(id)));
  const { view } = renderComposer({
    replyTo: { actor: plannerAuthor, excerpt: "Question", id: "comment-9" },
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
    expect(getReferenceQuestions.mock.calls).toEqual([
      ["comment", "comment-9"],
      ["artifact", "notes-1"],
    ]);
  } finally {
    view.unmount();
    getReferenceQuestions.mockRestore();
    getAsk.mockRestore();
  }
});

/** The links of this dashboard a rendered body draws, by what each reads as and the page it
 *  opens. A link whose words are partly formatted is drawn as one anchor for each stretch of
 *  them, so anchors that follow each other to one page are read as the one link they are. An
 *  author's link to somewhere else is no reference and is left out. */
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

/** Pastes `text` into a comment's draft and holds its pills to `expected`, and to the links the
 *  stored comment draws for the same text (`storedLinks`). */
async function expectPillsAsStored(
  text: string,
  expected: { href: string; name: string }[]
): Promise<void> {
  const user = userEvent.setup();
  const { view } = renderComposer();
  const stored = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider
        client={new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={text}
          source={{ id: "comment-1", issue: "CORE-1", kind: "comment" }}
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

// A reference written in another link's words is part of those words: the renderer links none
// under a link (`RefLink.tsx`'s `excludedRefAncestorTags`), so the draft shows no pill for it.
// The key in the words of a link to somewhere else gets none, and the address beside it gets its
// own.
test("a key in the words of a link to somewhere else gets no pill", async () => {
  await expectPillsAsStored("[see CORE-1 here](https://x) and dispatch://CORE-2", [CORE_2]);
});

// A link whose words are one issue's key and whose address is another's is one reference, to
// the issue its address names, read as the words its author wrote after that issue's status mark.
test("a key that is the words of a reference's link gets no pill of its own", async () => {
  await expectPillsAsStored("[CORE-1](dispatch://CORE-2)", [
    { href: "/issues/CORE-2", name: "Todo CORE-1" },
  ]);
});

// R4: a seeded mention's pill reads as `@` and the party's current name, as the stored record
// will, though the draft wrote the name the session had when the channel seeded it.
test("a mention's pill reads as @ and the party's current name", async () => {
  // The registry's states read the pill reads names the session as it is called now.
  const listAgentStates = answerRegistry([
    { ...planner, title: "Planner renamed" },
  ]).listAgentStates;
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

/** The registry names the planner as it is called now, while `text` is read as a draft and as
 *  the stored comment (`expectPillsAsStored`). */
async function expectPlannerPillAsStored(text: string, name: string): Promise<void> {
  const listAgentStates = answerRegistry([
    { ...planner, title: "Planner renamed" },
  ]).listAgentStates;
  try {
    await expectPillsAsStored(text, [{ href: "/agents/A/live", name }]);
  } finally {
    listAgentStates.mockRestore();
  }
}

// Formatting over all of a mention's words is formatting around the link, so the pill still
// reads as `@` and the party's current name, as the stored record does.
test("a mention written bold whole reads as @ and the party's current name in its pill", async () => {
  await expectPlannerPillAsStored("[**@Planner**](dispatch://agent/A)", "@Planner renamed");
});

// Formatting over some of a link's words makes them words its author wrote, and so does a code
// span: the pill keeps them, as the stored record does, rather than reading them as a mention.
test("a mention's link with part of its words bold reads as the words written in its pill", async () => {
  await expectPlannerPillAsStored("[@Planner **now**](dispatch://agent/A)", "@Planner now");
});

test("a mention's link whose words are code reads as the words written in its pill", async () => {
  await expectPlannerPillAsStored("[`@Planner`](dispatch://agent/A)", "@Planner");
});

// A role no running session holds is still known where the issue's collaborators record it
// (`role-holders.ts`), so the stored comment on CORE-1 names it and links it. The pill is read on
// the issue the draft is written on (`RecordIssue`), so it reads the same way: as `@` and the
// role's token, linked to the role's page, rather than as the words the draft wrote.
test("a stopped role the issue records reads as its token in its pill, as on the stored comment", async () => {
  const listAgentStates = answerRegistry([]).listAgentStates;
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

// A mention reaches a draft from the channel it is written in (`seedMentions`) or from the
// reply it answers: a pick in the reference picker writes the party's link and no record
// beside it, so these rows seed what they deliver.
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
    expect(screen.getByRole("list", { name: "Mention targets" })).toHaveTextContent("session:A");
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

// A party named twice is one party: the text is read for who it names, so the second mention
// adds no second delivery and no second chip.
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
      within(screen.getByRole("list", { name: "Mention targets" })).getAllByText("session:A")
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

// The words of a mention are the reader's; its address is what names the party. A session that
// calls itself `session:Victim` therefore mentions nobody but itself.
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
    expect(screen.getByRole("list", { name: "Mention targets" })).toHaveTextContent("session:A");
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
          new DispatchQueryClient({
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

// The issue page's box remembers the links a reply opens with (`prefillMentions`), and today's
// composer writes that reply's prefill (`replyPrefill`): the two read the parent's mentions each
// on its own, so they must name the same parties, each once, in the same order. A party the
// parent was delivered to twice is one link, and an address no party route reaches is none.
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
          new DispatchQueryClient({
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

/** A composer at the issue's own address that keeps a reply for Planner's message `message-1`
 *  (`answered`), drawn while its host lists that message standing: `composer` draws it under
 *  another listing, `lines` reads its status lines and `offersUse` whether it offers Use it here. */
function renderKeptReply() {
  const queryClient = new DispatchQueryClient({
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

// A draft the composer keeps for another reply draws the line naming that reply's Reply while the
// host lists the reply. Once the host lists it no longer, that Reply is gone, so the draft is
// drawn itself, with Discard my draft and, on the issue's own address, Use it here, which never
// writes over words of the reader's own in the field: it shows once the field is empty, as the
// line says.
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

/** A draft as the build before this one kept it in the tab: its body holds only the cosmetic
 *  `@Planner` that build drew, and the party it names stands in a `mentions` array beside it. */
const olderDraft = {
  body: "@Planner please look",
  mentions: [{ end: 8, start: 0, target: "session:A", text: "Planner" }],
  replacement: "",
};

/** That draft as it is read back (`restoredDraft`): the mention that names the party. */
const OLDER_DRAFT_RESTORED = "[@Planner](dispatch://agent/A) please look";

// A tab can hold drafts the build before this one kept, in the store of a standing box's unsent
// words and in the one of the drafts a composer keeps by address. Each store reads such a draft
// back as a held send's is (`restoredDraft`), so its `@Planner` comes back as the mention that
// names the party, and the send built from it delivers to that party, where dropping the array
// would send it to nobody.
test("an unsent reply an older build kept with its mentions comes back naming them, and sends to them", async () => {
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const sendKey: MutationKey = ["inbox-thread", "thread-1"];
  unsentDraftsOf(queryClient).write(composerNameOf(sendKey), olderDraft);
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={queryClient}>
        <MentionComposer
          box="inbox-thread-reply"
          inline
          kind="comment"
          mutationKey={sendKey}
          onClose={() => {}}
          onSent={() => {}}
          owner={{ issueKey: "CORE-1", kind: "issue" }}
          replyTo={{ actor: plannerAuthor, excerpt: "", id: "comment-9", parentKind: "comment" }}
          standing
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    expect(screen.getByLabelText<HTMLTextAreaElement>("Reply").value).toBe(OLDER_DRAFT_RESTORED);
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        { body: OLDER_DRAFT_RESTORED, delivery: "steer", reply_to: "comment-9" },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a draft an older build kept for an address with its mentions comes back naming them, and sends to them", async () => {
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const sendKey: MutationKey = ["conversation-composer", "CORE-1"];
  const owner: ComposerOwner = { issueKey: "CORE-1", kind: "issue" };
  unsentDraftsOf(queryClient).keepAway(composerNameOf(sendKey), {
    draft: olderDraft,
    owner,
    replyTo: null,
  });
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={queryClient}>
        <MentionComposer
          box="conversation-composer"
          mutationKey={sendKey}
          onClose={() => {}}
          onSent={() => {}}
          owner={owner}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    expect(screen.getByLabelText<HTMLTextAreaElement>("Comment").value).toBe(OLDER_DRAFT_RESTORED);
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        { body: OLDER_DRAFT_RESTORED, delivery: "steer" },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

// A message its author deleted keeps its place in the host's list, but Dispatch takes no reply to
// it (409 POST_DELETED), so a reply kept for it has no Reply to go on with: it is drawn itself,
// saying the message was deleted and giving no word of it - not the excerpt its Reply took - with
// Discard my draft and, at the issue's own address, Use it here, which puts it in the field as a
// message that answers none.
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

// Reply takes the post it answers as it stands at the press (`ReplyTarget`), and a held send or a
// kept draft keeps that copy in the tab across a reload. The quote gives the copy's words only
// while the host holds the post now (`replyParent`): until the host's read answers, or once it
// fails, it names the author alone, so a post deleted since never shows the words it had; once
// the read answers, the quote reads the post as it stands - standing, then deleted.
test("a reply's quote gives no word of its parent until the host holds the parent, then reads it as it stands", async () => {
  // The quote is read in the commit that mounts the composer, which only a loaded engine draws
  // (`MarkdownPreview`).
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

/** Send's refusal as a reader meets it: `aria-disabled`, and the reason on `title` and in the
 *  element `aria-describedby` names. */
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

// A refusal the composer holds for a reply its host has moved it off stays with that reply, and
// Send says where it was written and the way out: that message's Reply, while it stands. A message
// its author deleted keeps its place, but Dispatch takes no reply to it, so Send names no Reply
// that would bring the refusal back, and says the message was deleted: Discard is the way out.
test("a refusal held for a reply to a message deleted since names no Reply to go back by", async () => {
  const user = userEvent.setup();
  const createMessage = spyOn(api, "createMessage").mockRejectedValue(
    new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused the message" })
  );
  const queryClient = new DispatchQueryClient({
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
    // The host moves the composer to another message's reply, as another message's Reply does.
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
    createMessage.mockRestore();
  }
});

/** Presses Send both ways a reader can - the button, and Ctrl+Enter in the box - then moves the
 *  fake clock a task on. TanStack awaits `onMutate` before it calls the mutation function, so an
 *  API spy read straight after the press shows no call whether or not Send refused. Each test
 *  that presses this way installs the fake clock before it renders. */
async function pressSend(user: UserEvent, field: HTMLElement): Promise<void> {
  await user.click(screen.getByRole("button", { name: "Send" }));
  act(() => field.focus());
  await user.keyboard("{Control>}{Enter}{/Control}");
  await tick(20);
}

test("a token-only direct-session draft cannot submit an empty message, and Send says why", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const createAgentMessage = spyOn(api, "createAgentMessage").mockResolvedValue(createdMessage);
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
      expect(createAgentMessage).not.toHaveBeenCalled();
      expect(screen.queryByRole("button", { name: "Sending…" })).not.toBeInTheDocument();
    }
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("/btw status?");
    expect(sendRefusal()).toEqual({ description: null, disabled: null, title: null });
  } finally {
    realClock();
    view.unmount();
    createAgentMessage.mockRestore();
  }
});

test("a direct-session reply inherits its thread delivery", async () => {
  const user = userEvent.setup();
  const createAgentMessage = spyOn(api, "createAgentMessage").mockResolvedValue(createdMessage);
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
      expect(createAgentMessage).toHaveBeenCalledWith(
        "A",
        {
          body: "Follow up",
          delivery: "btw",
          in_reply_to: "message-9",
        },
        keyedAttempt,
        undefined
      )
    );
  } finally {
    view.unmount();
    createAgentMessage.mockRestore();
  }
});

test("a legacy targeted-message reply keeps the message endpoint while a comment reply stays a comment", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const createMessage = spyOn(api, "createMessage").mockResolvedValue({} as never);
  const { view } = renderComposer({
    replyTo: {
      actor: plannerAuthor,
      excerpt: "Question",
      id: "message-9",
      parentKind: "message",
      thread: { delivery: "btw", target: "session:A" },
    },
  });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Legacy reply");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createMessage).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "Legacy reply",
          delivery: "btw",
          in_reply_to: "message-9",
          target: "session:A",
        },
        keyedAttempt
      )
    );
    expect(createComment).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    createComment.mockRestore();
    createMessage.mockRestore();
  }
});

test("a command overrides a targeted legacy reply's inherited delivery", async () => {
  const user = userEvent.setup();
  const createMessage = spyOn(api, "createMessage").mockResolvedValue({} as never);
  const { view } = renderComposer({
    replyTo: {
      actor: plannerAuthor,
      excerpt: "Question",
      id: "message-9",
      parentKind: "message",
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
      expect(createMessage).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "hello",
          delivery: "aside",
          in_reply_to: "message-9",
          target: "session:A",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createMessage.mockRestore();
  }
});

test("a command on a plain legacy reply stays verbatim and sends no delivery", async () => {
  const user = userEvent.setup();
  const createMessage = spyOn(api, "createMessage").mockResolvedValue({} as never);
  const { view } = renderComposer({
    replyTo: {
      actor: plannerAuthor,
      excerpt: "Question",
      id: "message-9",
      parentKind: "message",
    },
  });

  try {
    const field = screen.getByLabelText("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("/btw hello");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createMessage).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "/btw hello",
          in_reply_to: "message-9",
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createMessage.mockRestore();
  }
});

test("a token-only targeted legacy reply cannot submit, and Send says why", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const createMessage = spyOn(api, "createMessage").mockResolvedValue({} as never);
  const { view } = renderComposer({
    replyTo: {
      actor: plannerAuthor,
      excerpt: "Question",
      id: "message-9",
      parentKind: "message",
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
    expect(createMessage).not.toHaveBeenCalled();
    expect(screen.queryByRole("button", { name: "Sending…" })).not.toBeInTheDocument();
  } finally {
    realClock();
    view.unmount();
    createMessage.mockRestore();
  }
});

// A mention is a reference, so it survives an edit of the words around it: the reader types in
// front of it, between the two, and after them, and both parties are still named.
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
    // An address written into the draft is an edit like any other.
    field.setSelectionRange(field.value.length, field.value.length);
    await user.paste("dispatch://CORE-1");
    await waitFor(() =>
      expect(field.value).toBe(`/btw ${planners} x ${workers} dispatch://CORE-1`)
    );
    // The ` x` goes, and both mentions are still the text's own.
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

// While its draft names a party it delivers to, the composer reads that party's row from the view
// of every session without `seen`, held from the draft's first party on: a session by its id and a
// role by its holder's row, which that view lists. Neither row advertises Send and both advertise
// Aside, so a plain message goes as an Aside, the mode those rows advertise (a composer that read
// no row would send it in Send), and the view's snapshot answers it with no route read.
test("a draft naming a session and a role sends in the mode the view of every session gives their rows, and reads no route", async () => {
  const user = userEvent.setup();
  const session: Agent = { ...planner, capabilities: ["aside", "btw"] };
  const reviewer: Agent = {
    ...worker,
    capabilities: ["btw", "aside"],
    roles: ["legion-reviewer"],
    session_id: "C",
    title: "Reviewer",
  };
  const {
    listAgentStates: states,
    listAgents,
    views,
  } = answerRegistry([session, worker, reviewer]);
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
      expect(views.agents.subscribes().map(({ view }) => view)).toContainEqual({
        kind: "agents",
        all: true,
      })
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
    expect(states).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    states.mockRestore();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

// An address typed by hand names a party from the first letters that read as one, and the
// composer holds the view of every session from that render on, with no wait: one subscribe
// however many prefixes the typing passes through, and while it is held no scoped read names any
// of them. The page's set takes the address as the typing left it (`useSettled`), held only while
// the draft names it (`keep: false`). Once the draft lets it go, the view of every session goes
// with it, and nothing of the address stays in the page's set: the next chunk the page reads names
// only what the page itself draws. The clock is the test's, so no keystroke can fall behind the
// rest by chance.
test("a role typed a letter at a time holds the view of every session once, from its first party, and nothing of it stays once the draft lets it go", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { listAgentStates: states, views } = answerRegistry([planner]);
  const reads = () =>
    views.agents.subscribes().flatMap(({ view }) => {
      if (view.kind !== "agents" || !("query" in view)) return [];
      const query = new URLSearchParams(view.query);
      return [{ roles: query.getAll("role"), sessions: query.getAll("id") }];
    });
  const everySession = () =>
    views.agents
      .subscribes()
      .filter(({ view }) => view.kind === "agents" && "all" in view && view.seen !== true);
  function PageNames({ sessions }: { readonly sessions: readonly string[] }): null {
    useAgentRegistry({ sessions });
    return null;
  }
  const { rerender, view } = renderComposer({ beside: <PageNames sessions={["A"]} /> });

  try {
    const field = screen.getByLabelText("Comment");
    await tick(20);
    expect(reads()).toEqual([{ roles: [], sessions: ["A"] }]);
    await user.click(field);
    await user.keyboard("dispatch://role/implementer");
    await settleRefPickerSearch("fake");
    await tick(20);
    expect(everySession().map(({ view }) => view)).toEqual([{ kind: "agents", all: true }]);
    expect(reads().filter(({ roles }) => roles.length > 0)).toEqual([]);
    await user.clear(field);
    await tick(20);
    const released = views.sockets
      .latest()
      .unsubscribes()
      .map(({ sub }) => sub);
    expect(released).toContain(everySession()[0]?.sub);
    // The page names one more session: its chunk's read names the set as it stands now.
    rerender({
      beside: (
        <>
          <PageNames sessions={["A"]} />
          <PageNames sessions={["Z"]} />
        </>
      ),
    });
    await tick(20);
    expect(reads().at(-1)).toEqual({ roles: [], sessions: ["A", "Z"] });
  } finally {
    realClock();
    view.unmount();
    states.mockRestore();
  }
});

// A party pasted and sent at once: the view of every session the composer holds for it has not
// answered yet, so Send waits rather than going in Send, the mode a draft whose party no row lists
// would take. The composer says so and holds the draft as a send that is out holds it, and once
// the view answers, the press goes by itself, once, in the mode the answer's rows give.
test("Send pressed before the view of every session answers waits, then goes once in the mode its rows give, never in Send", async () => {
  const user = userEvent.setup();
  const views = serveListViews();
  views.agents.serve([{ ...planner, capabilities: ["aside", "btw"] }]);
  views.agents.hold();
  const listAgents = spyOn(api, "listAgents");
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("[@Planner](dispatch://agent/A) please look");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(COMPOSER_WORDS.waitingForSessions);
    expect(composerHeld()).toBe(true);
    expect(createComment).not.toHaveBeenCalled();

    await views.agents.release();
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        { body: "[@Planner](dispatch://agent/A) please look", delivery: "aside" },
        keyedAttempt
      )
    );
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(screen.queryByText(COMPOSER_WORDS.waitingForSessions)).toBeNull();
    expect(listAgents).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

// The view of every session held again over the rows its last hold left in its read: a send that
// named Planner held the view until the draft named nobody, and the view went. Builder started
// since, so those rows do not list it. A draft that pastes Builder and is sent before the view's
// new answer waits for that answer, and goes in the mode its rows give, Aside, never in Send, the
// mode of a draft whose party no row lists.
test("Send pressed while the view of every session is held again waits for its new answer, not the rows its last hold left", async () => {
  const user = userEvent.setup();
  const asidePlanner: Agent = { ...planner, capabilities: ["aside", "btw"] };
  const builder: Agent = { ...worker, capabilities: ["aside"], session_id: "C", title: "Builder" };
  const views = serveListViews();
  views.agents.serve([asidePlanner]);
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { queryClient, view } = renderComposer();
  const everySession = () =>
    views.agents
      .subscribes()
      .filter(({ view }) => view.kind === "agents" && "all" in view && view.seen !== true);

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("[@Planner](dispatch://agent/A) first");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        { body: "[@Planner](dispatch://agent/A) first", delivery: "aside" },
        keyedAttempt
      )
    );
    // The sent draft named its party, and the emptied one names nobody: the view goes.
    await waitFor(() => expect(field.value).toBe(""));
    const first = everySession()[0];
    if (first === undefined) throw new Error("the composer held no view of every session");
    await waitFor(() =>
      expect(views.sockets.latest().unsubscribes()).toContainEqual({
        type: "unsubscribe",
        sub: first.sub,
      })
    );
    await waitFor(() =>
      expect(queryClient.getQueryState(["live", "agents", "all"])).toBeUndefined()
    );

    views.agents.serve([asidePlanner, builder]);
    views.agents.hold();
    await user.click(field);
    await user.paste("[@Builder](dispatch://agent/C) second");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(COMPOSER_WORDS.waitingForSessions);
    expect(everySession()).toHaveLength(2);
    expect(createComment).toHaveBeenCalledTimes(1);

    await views.agents.release();
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    expect(createComment).toHaveBeenLastCalledWith(
      "CORE-1",
      { body: "[@Builder](dispatch://agent/C) second", delivery: "aside" },
      keyedAttempt
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

// A process of an older build refuses the view of every session (`INVALID_FRAME`); the page keeps
// the socket open, and the list reads `GET /api/v1/agents` once in the view's place
// (`api/live-list-projection.ts`): that read's answer ends a waiting press as the view's first
// frame would, and the press goes in the mode its rows give, though those rows read as not current.
test("Send pressed before a refused view of every session answers goes once the route read in its place answers, in the mode its rows give", async () => {
  const user = userEvent.setup();
  const views = serveListViews();
  views.agents.hold();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([
    { ...planner, capabilities: ["aside", "btw"] },
  ]);
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("[@Planner](dispatch://agent/A) please look");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(COMPOSER_WORDS.waitingForSessions);
    const full = views.agents
      .subscribes()
      .find(({ view }) => view.kind === "agents" && "all" in view && view.seen !== true);
    if (full === undefined) throw new Error("the composer held no view of every session");
    expect(createComment).not.toHaveBeenCalled();

    await act(async () =>
      views.sockets.latest().receive({
        type: "error",
        sub: full.sub,
        code: "INVALID_FRAME",
        message: "view kind agents is unknown",
      })
    );
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        { body: "[@Planner](dispatch://agent/A) please look", delivery: "aside" },
        keyedAttempt
      )
    );
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(listAgents).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

// A process of an older build refuses the view of every session, and the one route read in its
// place answers that no session runs. That answer is the list's, though it lists nobody: a press
// that waited for it goes once, in the mode of a party no row lists, and nothing is read again.
test("Send pressed before a refused view of every session goes once when the route read in its place lists no session", async () => {
  const user = userEvent.setup();
  const views = serveListViews();
  views.agents.hold();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer();
  const body = "[@reviewer](dispatch://role/reviewer) please look";

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste(body);
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(COMPOSER_WORDS.waitingForSessions);
    const full = views.agents
      .subscribes()
      .find(({ view }) => view.kind === "agents" && "all" in view && view.seen !== true);
    if (full === undefined) throw new Error("the composer held no view of every session");

    await act(async () =>
      views.sockets.latest().receive({
        type: "error",
        sub: full.sub,
        code: "INVALID_FRAME",
        message: "view kind agents is unknown",
      })
    );
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        { body, delivery: "steer" },
        keyedAttempt
      )
    );
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(listAgents).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

// The route read in a refused view's place answers the composer's list though it lists nobody: a
// press made once it has landed goes at once, in the mode that answer gives, and reads no other
// view first - not the page's view with `seen`, which has not answered.
test("Send pressed after a refused view of every session's route read lists no session goes at once, reading no other view first", async () => {
  const user = userEvent.setup();
  const views = serveListViews();
  views.agents.hold();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { queryClient, view } = renderComposer({ beside: <EverySessionSeen /> });
  const body = "[@reviewer](dispatch://role/reviewer) please look";

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste(body);
    const full = await waitFor(() => {
      const subscribed = views.agents
        .subscribes()
        .find(({ view }) => view.kind === "agents" && "all" in view && view.seen !== true);
      if (subscribed === undefined) throw new Error("the composer held no view of every session");
      return subscribed;
    });
    await act(async () =>
      views.sockets.latest().receive({
        type: "error",
        sub: full.sub,
        code: "INVALID_FRAME",
        message: "view kind agents is unknown",
      })
    );
    await waitFor(() =>
      expect(queryClient.getQueryState(["agent-states", "all"])).toMatchObject({
        data: { complete: false, rows: [] },
        fetchStatus: "idle",
        status: "error",
      })
    );

    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        { body, delivery: "steer" },
        keyedAttempt
      )
    );
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(listAgents).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

// Dispatch, which serves the view of every session, refuses it with another code - it could not
// read the reader's viewer - and its list reads `GET /api/v1/agents` once in its place, with no
// timer and no next socket: that one read's answer ends a waiting press too, and the press goes in
// the mode its rows give, though those rows read as not current.
test("Send pressed before a view of every session Dispatch refuses with INTERNAL_ERROR goes once the one route read answers, in the mode its rows give", async () => {
  const user = userEvent.setup();
  const views = serveListViews();
  views.agents.hold();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([
    { ...planner, capabilities: ["aside", "btw"] },
  ]);
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("[@Planner](dispatch://agent/A) please look");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(COMPOSER_WORDS.waitingForSessions);
    const full = views.agents
      .subscribes()
      .find(({ view }) => view.kind === "agents" && "all" in view && view.seen !== true);
    if (full === undefined) throw new Error("the composer held no view of every session");
    const socket = views.sockets.latest();
    const opened = views.sockets.sockets.length;
    expect(createComment).not.toHaveBeenCalled();

    await act(async () =>
      socket.receive({
        type: "error",
        sub: full.sub,
        code: "INTERNAL_ERROR",
        message: "the viewer of the socket's credential could not be read",
      })
    );
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        { body: "[@Planner](dispatch://agent/A) please look", delivery: "aside" },
        keyedAttempt
      )
    );
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(listAgents).toHaveBeenCalledTimes(1);
    // It went with no next socket: none opened, the refusal closed none (the 4000 a refused frame
    // of an older build closes with), and the view was not sent again.
    expect(views.sockets.sockets).toHaveLength(opened);
    expect(socket.closedWith).not.toBe(4000);
    expect(views.agents.subscribes().filter(({ sub }) => sub === full.sub)).toHaveLength(1);
  } finally {
    view.unmount();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

// A host that moves the composer to another address while a press waits - a Reply on another
// comment - ends the wait with nothing sent: the press was for the address it left, so once the
// view answers, nothing goes to the address the composer shows now, though its draft names a
// party there too.
test("a press that waits for the view of every session sends nothing once its host moves the composer to another address", async () => {
  const user = userEvent.setup();
  const views = serveListViews();
  views.agents.serve([{ ...planner, capabilities: ["aside", "btw"] }]);
  views.agents.hold();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { queryClient, rerender, view } = renderComposer();

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("[@Planner](dispatch://agent/A) please look");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(COMPOSER_WORDS.waitingForSessions);

    rerender({
      replyTo: {
        actor: plannerAuthor,
        excerpt: "And the deploy?",
        id: "comment-2",
        mentions: [{ target: "session:A", title: "Planner" }],
      },
    });
    await waitFor(() => expect(screen.queryByText(COMPOSER_WORDS.waitingForSessions)).toBeNull());
    expect(composerHeld()).toBe(false);

    await views.agents.release();
    await waitFor(() =>
      expect(queryClient.getQueryState(["agent-states", "all"])?.status).toBe("success")
    );
    await act(async () => {});
    // A press that went would hold Send busy from its own commit on.
    expect(screen.getByRole("button", { name: "Send" })).toBeTruthy();
    expect(createComment).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

// Opening a picker takes a fresh snapshot even when a cached projected read is still fresh.
test("opening the picker takes the live agents snapshot without refetching a route", async () => {
  const user = userEvent.setup();
  const { listAgents, views } = answerRegistry([planner, worker]);
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(["agents"], { complete: true, rows: [planner] });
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
    await screen.findByRole("option", { name: /Worker/ });
    expect(
      views.agents
        .subscribes()
        .some(({ view }) => view.kind === "agents" && "all" in view && view.seen)
    ).toBe(true);
    expect(listAgents).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

// A session's last activity is a relative `<Timestamp>`, as every other surface shows a time,
// with the exact time on its `title`.
test("the mention picker shows a session's last activity as a relative timestamp", async () => {
  const user = userEvent.setup();
  const listAgents = answerRegistry([planner]).listAgents;
  const { view } = renderComposer({ agents: [planner] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("@");
    const option = await screen.findByRole("option", { name: /^Planner\b/ });
    const seen = new Date(planner.last_seen);
    const shown = option.querySelector("time");
    expect(shown?.getAttribute("datetime")).toBe(seen.toISOString());
    expect(shown?.getAttribute("title")).toBe(seen.toLocaleString());
    expect(shown?.textContent).toBe(relativeTimeLabel(seen, Date.now()));
    expect(option.textContent).toContain("/workspaces/planner");
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

// The folder stays in the text the filter reads once the detail line splits the time out of it:
// typing a session's directory still finds that session and nothing else.
test("typing a session's folder finds it in the mention picker", async () => {
  const user = userEvent.setup();
  const listAgents = answerRegistry([planner, worker]).listAgents;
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

// A reader typing Chinese, Japanese or Korean drops a candidate with Escape: that Escape is the
// input method's, marked `isComposing`, or sent unmarked with keyCode 229 after the composition's
// end, as Safari sends it (WebKit bug 165004). With the picker open it closes nothing: the field
// leaves it to the host (`MentionField.test.tsx`), and the composer reads it as the input
// method's too, so it asks no Discard either. A plain Escape after it closes the picker alone.
test("an input method's Escape leaves the open mention picker open, and a plain Escape closes it", async () => {
  const user = userEvent.setup();
  const listAgents = answerRegistry([planner]).listAgents;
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

// The reference list shows while the field holds the focus, drawn in the flow above Send. A press
// of Send takes the focus as any button's does, and the list stays open while the press is held
// (`MentionField`): closed by the press's own blur, it would move Send out from under the pointer.
// The press is let go over Send, so its click sends, and the list closes at that click.
test("a press of Send with the picker open leaves the list open while it is held, and on release sends and the list closes", async () => {
  const user = userEvent.setup();
  const listAgents = answerRegistry([planner]).listAgents;
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({ agents: [planner] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("hello @pla");
    await screen.findByTestId("ref-picker");
    const send = screen.getByRole("button", { name: "Send" });
    await user.pointer({ keys: "[MouseLeft>]", target: send });
    expect({
      focus: focusedName(),
      picker: screen.queryByTestId("ref-picker") !== null,
    }).toEqual({ focus: "Send", picker: true });
    await user.pointer({ keys: "[/MouseLeft]", target: send });
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith("CORE-1", { body: "hello @pla" }, keyedAttempt)
    );
    await waitFor(() => expect(screen.queryByTestId("ref-picker")).toBeNull());
  } finally {
    view.unmount();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

// A tap moves the focus only once the finger is up: the browser sends its pointerdown and its
// pointerup, then the mousedown that moves the focus onto Send, then the click. The list stays open
// through that blur, which comes after the pointerup, and closes at the click (`MentionField`).
// user-event sends a tap's release, its focus move and its click in one call, so the tap is made
// here one step at a time.
test("a tap on Send with the picker open leaves the list open through the blur after its pointerup, and its click sends and closes the list", async () => {
  const user = userEvent.setup();
  const listAgents = answerRegistry([planner]).listAgents;
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({ agents: [planner] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste("hello @pla");
    await screen.findByTestId("ref-picker");
    const send = screen.getByRole("button", { name: "Send" });
    const touch = { bubbles: true, pointerType: "touch" };
    act(() => {
      send.dispatchEvent(new PointerEvent("pointerdown", touch));
      send.dispatchEvent(new PointerEvent("pointerup", touch));
    });
    act(() => send.focus());
    expect({
      focus: focusedName(),
      picker: screen.queryByTestId("ref-picker") !== null,
    }).toEqual({ focus: "Send", picker: true });
    act(() => send.click());
    expect(screen.queryByTestId("ref-picker")).toBeNull();
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith("CORE-1", { body: "hello @pla" }, keyedAttempt)
    );
  } finally {
    view.unmount();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

// A reader typing Chinese, Japanese or Korean confirms a word with Enter: that Enter is the input
// method's, marked `isComposing`, or sent unmarked with keyCode 229 after the composition's end, as
// Safari sends it (WebKit bug 165004). With the picker open and a row highlighted it picks
// nothing; a plain Enter after it takes the row.
test("the Enter that confirms an input method's word picks no mention, and a plain Enter does", async () => {
  const user = userEvent.setup();
  const listAgents = answerRegistry([planner]).listAgents;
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

// The ask builder's option label adds an option on Enter, and not on the Enter that confirms an
// input method's word in it, marked or sent with keyCode 229 as above.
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

test("a mention survives its target going offline before Send", async () => {
  const user = userEvent.setup();
  const registry = answerRegistry([planner]);
  const listAgents = registry.listAgents;
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={queryClient}>
        <AgentRegistryViews />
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
    await registry.views.agents.send([]);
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

/** One collaborators answer in the order the server sends it (the contract's: the registry's
 *  agents by role in workflow order and then newest first, then the rest newest first) - the
 *  planner, the reviewer role's newest session and the one it replaced, then a session with no
 *  registry entry. */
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

/** The naming the picker does outside React: no stopped session is in the registry cache, so each
 *  name falls back to the title the collaborators read stamped on it. */
const storedNames: Pick<AgentText["cached"], "sessionText"> = {
  sessionText: (_sessionId, storedTitle) => storedTitle ?? "",
};

// An ask option's Enter adds the next option, and the picker's Enter takes the row under it:
// the field's own listener is in front of the box's handler, so one key cannot do both.
test("Enter in an ask option takes the picker's row, and adds an option once it is closed", async () => {
  const user = userEvent.setup();
  const listAgents = answerRegistry([planner]).listAgents;
  const { view } = renderComposer({ agents: [planner], kind: "ask" });

  try {
    const label = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Option 1 label" });
    await user.click(label);
    await user.paste("@");
    await screen.findByTestId("ref-picker");
    await screen.findByRole("option", { name: /^Planner\b/ });
    // The row Enter takes with no arrow pressed is the first the list drew, the live agent:
    // this issue's collaborators name no person.
    await user.keyboard("{Enter}");
    await waitFor(() => expect(label.value).toBe("[@Planner](dispatch://agent/A)"));
    // The option row the picker's Enter did not add.
    expect(screen.queryByRole("textbox", { name: "Option 2 label" })).toBeNull();

    // With the list closed the same key is the box's own, as it always was.
    await user.keyboard("{Enter}");
    await screen.findByRole("textbox", { name: "Option 2 label" });
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

// The rule the "Not running" options follow is the renderer's (`role-holders.ts`): a role a live
// agent holds is the live options' (never offered twice), every other role the collaborators
// record is offered, once, by its newest session whatever replaced it - the replaced session is
// never an option of its own. A live list whose state is unknown offers no stopped role at all,
// which `useRefPicker` holds to where it builds the picker's party rows.
test("stopped role options leave out held roles and name each role once", () => {
  const answerAgents = collaboratorsAnswer.agents ?? [];
  const reviewerOnly = stoppedRoleOptions([planner], answerAgents, storedNames);
  expect(reviewerOnly.map((option) => [option.target, option.sessionId, option.detail])).toEqual([
    ["role:legion-p-core-1-reviewer", "new-reviewer", "reviewer · not running, not told"],
  ]);
  // The holder the filter matches and the detail tooltip names: that session's own name.
  expect(reviewerOnly.map((option) => option.holder)).toEqual(["New reviewer"]);
  // Nobody live holds either role: both, in the order the server sent them (planner, reviewer).
  expect(
    stoppedRoleOptions([worker], answerAgents, storedNames).map((option) => option.target)
  ).toEqual(["role:legion-planner", "role:legion-p-core-1-reviewer"]);
  // A role whose newest session the live list names but which claims no role is held by nobody,
  // so it is offered as not running, by that session, as the renderer links it.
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

/** The detail the picker draws on the stopped reviewer's row in a composer of CORE-1 drawn with
 *  `options`, opened at the end of its field named `label`: the issue's collaborators record the
 *  reviewer, and no live agent holds its role. An edit's field takes its words once the editor has
 *  read the comment's body, so the picker is opened after that read. */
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

/** A message of CORE-1 the planner wrote, which a reply answers: in a thread aimed at a session
 *  (`thread`), or in one aimed at nobody. */
function plannersMessage(thread?: ReplyTarget["thread"]): NonNullable<ComposerOptions["replyTo"]> {
  return {
    actor: plannerAuthor,
    excerpt: "Status?",
    id: "message-9",
    parentKind: "message",
    ...(thread === undefined ? {} : { thread }),
  };
}

// Each write of an issue's composer says of a role nobody holds what that write does with its
// mention. A comment of the issue keeps its mention of the issue's own role for the role's next
// session within the listener's hour (`keptForIssueRole` in the Go API), and so do a reply to a
// comment and a suggestion's reason, which are comments of the issue. A reply to a message is a
// message, which reaches its one target alone (`messages.go`); an ask keeps its mentions as
// references and delivers to nobody (`asks.go`); an edit of a comment changes its words and
// delivers nothing (`editCommentAs`); and a suggestion's replacement is words for the document,
// whose parties nobody is told (its writing row delivers nothing). So those say `not told`, the
// words a message box says (`pickerWordsFor`, which the field applies to its writing row).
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
    "not told",
  ],
  [
    "a reply to a message in a thread aimed at nobody",
    { replyTo: plannersMessage() },
    "Comment",
    "not told",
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

// A token the answer records only by replaced sessions - its newest one gone from the registry's
// record - is offered where the answer names it, between the tokens around it, not after all of
// them: the "Not running" rows keep the server's order.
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

// The roles the picker offers, live and not running, are the roles the renderer links
// (`role-holders.ts`), whichever sessions run: the two can never differ, so a role offered is
// one its mention links and a role its mention reads plain is never offered.
test("the roles offered are the roles a reader is shown as known", () => {
  const answerAgents = collaboratorsAnswer.agents ?? [];
  for (const live of [[planner], [worker], [{ ...worker, session_id: "new-reviewer" }], []]) {
    const offered = [
      ...mentionOptions(live, storedNames),
      ...stoppedRoleOptions(live, answerAgents, storedNames),
    ].flatMap((option) =>
      option.target.startsWith("role:") ? [option.target.slice("role:".length)] : []
    );
    expect(offered).toHaveLength(new Set(offered).size);
    expect(new Set(offered)).toEqual(
      new Set([...roleHolders(live).keys(), ...recordedRoles(answerAgents).keys()])
    );
  }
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
  // The editor reads the comment's body when it opens: this comment carries no blocks, and is
  // read under ETag "3", which the save sends as If-Match.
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

/** The two blocks of `Alpha\n\nBeta`. */
const ALPHA_BETA: CommentBodyBlockV2[] = [
  { from: 0, id: "b1", text: "Alpha", to: 5 },
  { from: 7, id: "b2", text: "Beta", to: 11 },
];

/** What the editor's read of a comment's body answers (`api.getCommentBody`). */
interface BodyAnswer {
  readonly answer: CommentBodyV2;
  readonly etag: string;
}

/** The editor's read of comment-1's body: `body`, indexed with `blocks` where it gives some, under
 *  `etag`. */
function bodyRead(body: string, blocks?: CommentBodyBlockV2[], etag = '"3"'): BodyAnswer {
  return {
    answer: { blocks: blocks ?? [], body, id: "comment-1", indexed: blocks !== undefined },
    etag,
  };
}

/** Opens the edit of `Alpha\n\nBeta` once its body read answers `read`, types a word at the end of
 *  `Beta`, saves, and hands back what the save sent: the request and its bounds. */
async function saveEditOfAlphaBeta(read: BodyAnswer): Promise<unknown[]> {
  const user = userEvent.setup();
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(read);
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(createdComment);
  const { view } = renderComposer({ edit: { body: "Alpha\n\nBeta", id: "comment-1" } });
  try {
    await waitFor(() => expect(getCommentBody).toHaveBeenCalledWith("comment-1"));
    await act(async () => {});
    // user-event has no form for this: its own `beforeinput` would replace the one the field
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
  // A comment not indexed is still read under an ETag, which the save is held to.
  expect(await saveEditOfAlphaBeta(bodyRead("Alpha\n\nBeta"))).toEqual([
    commentBodyRequest("comment-1", { body: "Alpha\n\nBeta gamma" }, '"3"'),
    keyedAttempt,
  ]);
});

/** The records of composer sends the tab keeps (`dispatch.write:`), each as its keep wrote it. */
function keptComposerRecords(): { detail: { request: Record<string, unknown> } }[] {
  const records: { detail: { request: Record<string, unknown> } }[] = [];
  for (let at = 0; at < window.sessionStorage.length; at++) {
    const name = window.sessionStorage.key(at);
    if (name?.startsWith("dispatch.write:") !== true) continue;
    const kept = JSON.parse(window.sessionStorage.getItem(name) ?? "{}") as {
      detail?: { request?: Record<string, unknown> };
    };
    if (kept.detail?.request !== undefined) {
      records.push(kept as { detail: { request: Record<string, unknown> } });
    }
  }
  return records;
}

// An edit with whitespace at its ends is saved trimmed, with each block's id at its start in the
// trimmed text, as the build before this one saves it: that build takes the tab's record of the
// save up after a reload in the same tab - a rollback, or a page of it served during the roll -
// and makes the save again from the record, its text trimmed and the ids the record keeps. The
// record therefore keeps no mark of a send that goes as written, and the save that build makes of
// it is the request this page made.
test("an edit with whitespace at its ends saves it trimmed with each block id at its start in the trimmed text, which the build before makes again from the record as the same request", async () => {
  const user = userEvent.setup();
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(
    bodyRead("Alpha\n\nBeta", ALPHA_BETA)
  );
  // Refused, so the tab keeps the save's record for its Retry.
  const saveCommentBody = spyOn(api, "saveCommentBody").mockRejectedValue(
    new ApiError(422, { code: "INVALID", error: "no" })
  );
  // Signed in: the tab keeps a send's record under the reader's login.
  const { view } = renderComposer({
    edit: { body: "Alpha\n\nBeta", id: "comment-1" },
    queryClient: signedInAsReader(newQueryClient()),
  });
  try {
    await waitFor(() => expect(getCommentBody).toHaveBeenCalledWith("comment-1"));
    await act(async () => {});
    // A word and two spaces typed at Beta's end, then three characters before Alpha: each change
    // one stretch of the text, so the field follows each block through it.
    const field = screen.getByLabelText("Edit comment");
    fireEvent.change(field, { target: { value: "Alpha\n\nBeta gamma  " } });
    fireEvent.change(field, { target: { value: "  \nAlpha\n\nBeta gamma  " } });
    await user.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByRole("button", { name: "Retry" });
    expect(saveCommentBody).toHaveBeenCalledTimes(1);
    const sent = commentBodyRequest(
      "comment-1",
      {
        blocks: [
          { from: 0, id: "b1" },
          { from: 7, id: "b2" },
        ],
        body: "Alpha\n\nBeta gamma",
      },
      '"3"'
    );
    expect(saveCommentBody.mock.calls[0]?.[0]).toEqual(sent);
    const [record, ...others] = keptComposerRecords();
    expect(others).toEqual([]);
    const request = record?.detail.request as {
      asWritten?: true;
      draft: { body: string };
      editSave: { blocks: { from: number; id: string }[]; ifMatch: string };
    };
    // What the build before sends from the record: the draft trimmed, with the ids the record
    // keeps, held to its If-Match.
    expect({
      asWritten: request.asWritten,
      madeAgain: commentBodyRequest(
        "comment-1",
        { blocks: request.editSave.blocks, body: request.draft.body.trim() },
        request.editSave.ifMatch
      ),
    }).toEqual({ asWritten: undefined, madeAgain: sent });
  } finally {
    view.unmount();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

// No save goes out without the ETag of the body its editor read. While the read fails - an older
// process during a rolling release has no route for it - the line says so with a Retry that only
// reads, and the reader's text stays in the field; a press of Save reads the comment again and
// sends no save. Once a read answers, Save is held to it.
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

// A save Dispatch refused because the comment changed sends the editor to read the comment
// again. Its host here gives the older body throughout, as an ask's thread can. A read that fails
// says so with a Retry, keeps the edit, and offers no Use my edit until a read gives the newer
// body and its ETag.
test("a refused save over a newer body whose read of the comment fails offers Retry, and Use my edit only once the read answers", async () => {
  const user = userEvent.setup();
  const saveCommentBody = spyOn(api, "saveCommentBody").mockRejectedValue(
    new ApiError(409, { code: "PRECONDITION_FAILED", error: "the comment changed" })
  );
  // The read as the editor opens answers the body it opened on; the save's own read after the
  // refusal finds another body than it sent; the editor's read after the refused save fails once,
  // then answers the newer body.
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

// The read can answer a body that differs from the one the editor opened on only in the
// whitespace between blocks, after the reader has typed: each block's text still matches, but
// the read's ETag names the newer body, so nothing is saved over it and the edit waits beside it.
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

// The read of a comment's body as its edit opens is the person's, whose Save waits on it. A host
// can give the open editor a newer body of the same comment while that read is out, as Threads
// does once a refresh of its list lands: the editor lets that read go, since it was of a body the
// field no longer shows, and reads the comment again. No read holds the edit yet, so Save waits
// on this read too, and it goes as the person's past a budget of background starts that hands
// out none, as where the browser's storage refused the budget. The answer of the read let go,
// landing last, changes neither the field nor the read Save is held to, and the page's own
// background read waits throughout.
test("read ownership: an editor whose host gives a newer body while its first read is out reads the comment again as the person's while admission stays shut", async () => {
  const user = userEvent.setup();
  // Each read that reached the network, by its path and what it named itself for
  // (`Dispatch-Web-Read`). A read of the comment's body answers only once the row says.
  const bodyPath = "/api/v2/comments/comment-1/body";
  const statePath = "/api/v1/me/state";
  const sent: { path: string; read: string | null }[] = [];
  const bodyAnswers: ((answer: Response) => void)[] = [];
  answerRequests(
    http.get(bodyPath, ({ request }) => {
      sent.push({ path: bodyPath, read: request.headers.get("Dispatch-Web-Read") });
      const answer = Promise.withResolvers<Response>();
      bodyAnswers.push(answer.resolve);
      return answer.promise;
    }),
    http.get(statePath, ({ request }) => {
      sent.push({ path: statePath, read: request.headers.get("Dispatch-Web-Read") });
      return Response.json({});
    })
  );
  const bodyReads = () => sent.filter(({ path }) => path === bodyPath);
  // A spy that lets each read of the body go on to the page's own client, so that the row can
  // take each answer inside `act`.
  const getCommentBody = spyOn(api, "getCommentBody");
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(createdComment);
  /** Answers the editor's body read number `index` with `body` under `etag`, and settles once
   *  that read has, the editor having taken its answer before then. */
  const answerBodyRead = async (index: number, body: string, etag: string): Promise<void> => {
    bodyAnswers[index]?.(
      Response.json(bodyRead(body, undefined, etag).answer, { headers: { ETag: etag } })
    );
    const made = getCommentBody.mock.results[index];
    if (made?.type !== "return") throw new Error(`the editor made no body read ${index}`);
    await made.value.then(
      () => undefined,
      () => undefined
    );
  };
  const { queryClient, rerender, view } = renderComposer({
    edit: { body: "Original", id: "comment-1" },
  });
  let admit: { mockRestore(): void } | undefined;
  try {
    await waitFor(() => expect(bodyReads()).toHaveLength(1));
    // From here the budget hands out no start: a background read waits until it is called off.
    let starts = 0;
    admit = spyOn(backgroundAdmission, "admit").mockImplementation(({ signal }) => {
      starts += 1;
      const { promise, reject } = Promise.withResolvers<Admission>();
      if (signal?.aborted === true) reject(signal.reason);
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    });
    act(() => {
      readInBackground(queryClient, () => {
        void queryClient.prefetchQuery(userStateQuery());
      });
    });
    await waitFor(() =>
      expect(starts, "the page's own read asked for no start").toBeGreaterThan(0)
    );

    // The host's list is read again with the comment as another save left it, and the same
    // editor is given that newer body.
    rerender({ edit: { body: "Newer words", id: "comment-1" } });
    await waitFor(() =>
      expect(bodyReads(), "the read of the newer body never reached the network").toHaveLength(2)
    );
    const saveBeforeAnswer = screen.queryByRole("button", { name: "Save" }) !== null;
    await act(async () => {
      await answerBodyRead(1, "Newer words", '"4"');
    });
    const field = screen.getByLabelText<HTMLTextAreaElement>("Edit comment");
    const answered = {
      field: field.value,
      save: screen.queryByRole("button", { name: "Save" }) !== null,
    };
    await act(async () => {
      await answerBodyRead(0, "Original", '"3"');
    });
    expect({
      afterLetGo: field.value,
      answered,
      reads: bodyReads(),
      saveBeforeAnswer,
    }).toEqual({
      afterLetGo: "Newer words",
      answered: { field: "Newer words", save: true },
      reads: [
        { path: bodyPath, read: "interactive" },
        { path: bodyPath, read: "interactive" },
      ],
      saveBeforeAnswer: false,
    });

    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("My edit");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saveCommentBody).toHaveBeenCalledTimes(1));
    expect({
      automatic: queryClient.getQueryState(userStateQuery().queryKey)?.fetchStatus,
      automaticSent: sent.filter(({ path }) => path === statePath),
      saved: saveCommentBody.mock.calls[0]?.[0],
    }).toEqual({
      automatic: "fetching",
      automaticSent: [],
      saved: commentBodyRequest("comment-1", { body: "My edit" }, '"4"'),
    });
  } finally {
    await act(async () => {
      for (const answer of bodyAnswers) {
        answer(Response.json(bodyRead("Original").answer, { headers: { ETag: '"3"' } }));
      }
      view.unmount();
      queryClient.clear();
    });
    admit?.mockRestore();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

// The build before this one saved an edit trimmed, and its kept refusal comes back after a reload
// with that rule (`trimsBody`). While the editor holds it, another writer saves the reader's text
// as the build before would have saved it, without the whitespace at its ends: the field takes
// the comment and offers nothing beside it. A remount over that comment offers nothing beside it
// either (`mountDraft`), and keeps the reader's text in the field.
test("an open edit holding a refusal the build before kept takes a comment that reads as its text trimmed", async () => {
  const user = userEvent.setup();
  const mutationKey: MutationKey = ["comment-edit", "comment-1"];
  const written = "  T2 \n";
  const saveCommentBody = spyOn(api, "saveCommentBody").mockRejectedValue(
    new ApiError(422, { code: "INVALID", error: "no" })
  );
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue(bodyRead("B"));
  const options = {
    edit: { body: "B", id: "comment-1" },
    mutationKey,
  };
  const before = renderComposer({ ...options, queryClient: signedInAsReader(newQueryClient()) });
  let unmountAfter = () => {};
  try {
    await waitFor(() => expect(getCommentBody).toHaveBeenCalledWith("comment-1"));
    await act(async () => {});
    await user.click(screen.getByLabelText("Edit comment"));
    await user.keyboard("{Control>}a{/Control}");
    await user.paste(written);
    await user.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByRole("button", { name: "Retry" });
    // The tab's record of the refused save, as the build before kept it: without the mark of a
    // send that goes as written.
    for (let at = 0; at < window.sessionStorage.length; at++) {
      const name = window.sessionStorage.key(at);
      if (name?.startsWith("dispatch.write:") !== true) continue;
      const kept = JSON.parse(window.sessionStorage.getItem(name) ?? "{}") as {
        detail: { request: Record<string, unknown> };
      };
      const { asWritten: _mark, ...request } = kept.detail.request;
      window.sessionStorage.setItem(
        name,
        JSON.stringify({ ...kept, detail: { ...kept.detail, request } })
      );
    }
    endAsAReload(() => before.view.unmount());
    const queryClient = signedInAsReader(newQueryClient());
    const after = renderComposer({ ...options, queryClient });
    unmountAfter = () => after.view.unmount();
    await waitFor(() =>
      expect(screen.getByLabelText<HTMLTextAreaElement>("Edit comment").value).toBe(written)
    );
    after.rerender({ ...options, edit: { body: "T2", id: "comment-1" }, queryClient });
    await waitFor(() =>
      expect(screen.getByLabelText<HTMLTextAreaElement>("Edit comment").value).toBe("T2")
    );
    expect(screen.queryByRole("button", { name: "Use my edit" })).toBeNull();
  } finally {
    unmountAfter();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

// This build saves an edit trimmed (`composeRequest`). While the editor holds the reader's text,
// another writer saves the comment as that text trimmed - what a save of it would save: the field
// takes the comment and offers nothing beside it. Saved as other words, the reader's text waits
// beside the comment.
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

// A browser's textarea holds LF where the value it was given had CR LF, as the followed spans do,
// while the composer's own draft keeps the comment's stored text. A save made without typing
// works out its ids from the body it sends, the field's text, so it carries them.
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

// The field reads each edit's type from the browser's own `beforeinput`, which a cut and a paste
// fire and React's `onBeforeInput` (the `textInput` event) never carries.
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
    // Cut `Alpha` with the blank line after it, then paste it after `Beta`.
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

// Safari sends the Enter that ends an input method's composition with `isComposing` false and
// keyCode 229. A Ctrl+Enter so marked is the input method's, and sends nothing; a plain Ctrl+Enter
// after it sends.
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
    // A send's mutation function runs a task after the press (`pressSend`).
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

// A key an input method takes - one marked `isComposing`, or the one that ends a composition,
// which Safari sends with `isComposing` false and keyCode 229 - is the input method's. An Enter in
// an ask option's label adds no option then, and a plain Enter still does.
test.each([
  ["isComposing", { isComposing: true }],
  ["keyCode 229", { isComposing: false, keyCode: 229 }],
] as const)(
  "an Enter that ends an IME composition in an ask option's label, marked by %s, adds no option",
  async (_mark, composing) => {
    const user = userEvent.setup();
    const { view } = renderComposer({ kind: "ask" });

    try {
      const label = screen.getByLabelText<HTMLInputElement>("Option 1 label");
      await user.click(label);
      await user.keyboard("Yes");
      // user-event has no form for this: it cannot mark a key as an IME composition.
      fireEvent.keyDown(label, { ...composing, key: "Enter" });
      expect(screen.queryAllByLabelText(/^Option \d+ label$/)).toHaveLength(1);

      await user.keyboard("{Enter}");
      expect(screen.queryAllByLabelText(/^Option \d+ label$/)).toHaveLength(2);
      expect(focusedName()).toBe("Option 2 label");
    } finally {
      view.unmount();
    }
  }
);

// The same for Escape: one that ends an input method's composition raises no `Discard draft?`
// over the draft, and a plain Escape still does.
test.each([
  ["isComposing", { isComposing: true }],
  ["keyCode 229", { isComposing: false, keyCode: 229 }],
] as const)(
  "an Escape that ends an IME composition in the box, marked by %s, asks nothing",
  async (_mark, composing) => {
    const user = userEvent.setup();
    const { view } = renderComposer();

    try {
      const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
      await user.click(field);
      await user.paste("a draft");
      // user-event has no form for this: it cannot mark a key as an IME composition.
      fireEvent.keyDown(field, { ...composing, key: "Escape" });
      expect(screen.queryByRole("button", { name: "Discard" })).not.toBeInTheDocument();

      await user.keyboard("{Escape}");
      expect(screen.getByRole("button", { name: "Discard" })).toBeTruthy();
    } finally {
      view.unmount();
    }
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
    // The host holds the post the reply answers, standing: the quote gives its words only then.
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
    // The author is drawn outside the quote's link, which holds the quoted body.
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

// An Escape that ends an IME composition is the input method's too, marked `isComposing`, or sent
// unmarked with keyCode 229 after the composition's end, as Safari sends it (WebKit bug 165004):
// it cancels no reply and raises no `Discard draft?` over the reader's words, and a plain Escape
// after it does each.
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

// The chip quotes a stored parent, whose host read it with its tree: the chip draws that tree
// (`excerptTree`) rather than a parse of the parent's markdown. The tree reads differently from
// the markdown beside it, so a chip drawn from a parse would read `— Once the build is green.`.
test("the Replying-to chip draws its parent from the tree the reply's host read", async () => {
  const { view } = renderComposer({
    // The host has read the parent: until it has, the chip draws none of its words (#3512).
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

// A session listing only capabilities that are no delivery mode takes none, as one listing none
// does: it gets the warning that it takes no message, not one naming Send as the mode it lacks.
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

// A session that refuses Send but takes Aside gets a plain message as an Aside, and the composer
// says so instead of warning that the Send would fail.
for (const capabilities of [["aside"], ["aside", "btw"]]) {
  test(`a plain message to a session advertising ${capabilities.join(" and ")} goes as an Aside`, async () => {
    const user = userEvent.setup();
    const createAgentMessage = spyOn(api, "createAgentMessage").mockResolvedValue(createdMessage);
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
        expect(createAgentMessage).toHaveBeenCalledWith(
          "B",
          { body: "Ship it.", delivery: "aside" },
          keyedAttempt,
          undefined
        )
      );
    } finally {
      view.unmount();
      createAgentMessage.mockRestore();
    }
  });
}

// BTW is never picked for the reader: a session that takes only BTW is still warned, and the
// warning's way out names only a mode the session takes.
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
    expect(screen.getByText("Sending as Aside: Planner does not advertise Send.")).toBeTruthy();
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

// Only a send to one session keeps its refused request for an unedited Retry, since its key must
// survive. A comment carries no key, so its Retry is sent as the composer shows it then: a
// mentioned session that stopped advertising Send after the refusal gets the Aside the composer
// says it gets, not the Send the refused comment asked for.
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
    // The session that takes none gets its own warning, not the Aside line.
    expect(screen.getByText("Sending as Aside: Planner does not advertise Send.")).toBeTruthy();
    expect(screen.getByText(/Worker advertises no delivery mode/)).toBeTruthy();
  } finally {
    view.unmount();
  }
});

// A mentioned session listing only capabilities that are no delivery mode takes none, so it leaves
// the plain mode to the session that takes one, and the Aside line leaves it out too.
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
    expect(screen.getByText("Sending as Aside: Planner does not advertise Send.")).toBeTruthy();
    expect(screen.getByText(/Worker advertises no delivery mode/).textContent).toBe(
      "Worker advertises no delivery mode, so sending it records a failed attempt. None of the capabilities it lists is a delivery mode this Dispatch knows."
    );
    expect(screen.queryByText(/while its plugin cannot reach/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

// A warning naming several sessions gives each cause once, of the sessions it is true of: an
// empty list, the plugin that cannot reach its conversation; a list of capabilities that are no
// mode, that none is one - said of `they` when it is every session named, else of their names.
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
      expect(screen.getByText(/advertise no delivery mode/).textContent).toBe(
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
    expect(screen.getByText(/Planner and Worker do not advertise Send/)).toBeTruthy();
  } finally {
    view.unmount();
  }
});

const plannerMention = { target: "session:A", title: "Planner" };
const workerMention = { target: "session:B", title: "Worker" };
/** What each of those two seeds writes into a draft: the mention that names the party. A seed
 *  follows each mention with one space, so a draft holding the seed alone reads `${link} `. */
const plannerLink = "[@Planner](dispatch://agent/A)";
const workerLink = "[@Worker](dispatch://agent/B)";
const createdMessage: Message = {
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
};

// The seed is the one branch these seven call sites share, so its cases live here rather than
// in one host's e2e: what a mount seeds, what a draft entering a seeded channel gets, what a
// draft that already holds the channel's mention gets, where a mention seeded afterwards
// lands, and what leaves with a channel. Each asserts the wire as well as the field.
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

// An Agents row changes the composer's owner and seed when the reader picks an issue, and the
// live draft takes the new seed in place, by the rules a mount applies.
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
    // The channel now owes the worker as well; the planner it already holds is left where it is.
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

// A message this channel already addresses needs no mention of its own recipient: the text
// still names it as the last channel seeded it, so the mention goes with that channel.
test("the owner's own untouched mention leaves with the channel that seeded it", async () => {
  const createAgentMessage = spyOn(api, "createAgentMessage").mockResolvedValue(createdMessage);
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
      expect(createAgentMessage).toHaveBeenCalledWith(
        "A",
        { body: "hello", delivery: "steer" },
        keyedAttempt,
        undefined
      )
    );
  } finally {
    view.unmount();
    createAgentMessage.mockRestore();
  }
});

test("an owner mention the reader edited is their prose and stays", async () => {
  const user = userEvent.setup();
  const { rerender, view } = renderComposer({ seedMentions: [plannerMention] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    // The text names no party now, so there is no mention of this session to take away.
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("@Plannr hello");
    rerender({ owner: { kind: "session", sessionId: "A" } });
    await waitFor(() => expect(field.value).toBe("@Plannr hello"));
  } finally {
    view.unmount();
  }
});

// "Discard draft?" means the draft is gone, in every host. Where `onClose` unmounts the composer
// that was true by accident; on the Agents page it only moves focus, so the reset has to be the
// composer's own - the same one a successful send runs. What it leaves is what a mount shows: the
// channel's own mention, seeded again, or the next message would not reach it.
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

// A refusal is about the draft it turned down: Retry sends the draft as it stands, so it offers
// only what Send would, and Discard, which drops the draft, drops the notice with it.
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

    // Nothing Send would send, so nothing Retry may: the button goes, the notice stays.
    await user.clear(field);
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(screen.getByText(`Couldn't send — ${COMMENT_REFUSED}`)).toBeDefined();

    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("@Planner hello");
    // `@` keeps the space in its query, and the picker shuts once nothing it lists matches it:
    // Escape is the box's again.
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

// While a send is out the composer is held, never disabled: the browser takes the focus off a
// control that turns disabled (`emulateChromiumFocusFixup` does so here), which would leave a
// reader who sent by Ctrl+Enter on the page's body. The box keeps the focus through the send and
// takes no typing, a second Ctrl+Enter sends nothing, and Tab still leaves it for Send, which is
// held as well: Enter or a click on it sends nothing, and it keeps the focus.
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

// While a send holds the box, a key the hold stops reaches no handler of the composer's, and the
// browser keeps its own action for every key the composer neither acts on nor types with: Ctrl+C
// copies from the held draft, Ctrl+F finds in the page and F5 reloads it. A character, Backspace,
// Escape and Ctrl+Enter are the composer's, and the hold takes them from the browser too: the draft
// takes no character, Escape raises no Discard prompt, and Ctrl+Enter sends nothing more.
test("while a send is out, Ctrl+C, Ctrl+F and F5 in the box reach the browser, and a character, Escape and Ctrl+Enter do nothing", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const answer = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(answer.promise);
  const { view } = renderComposer();
  // Each key but Control, read from the window's capture phase, before the composer's own capture
  // can stop it. Whether a handler cancelled the browser's action is read once the press is over.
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

// Offline a send can be out longer than the write deadline (`SEND_DEADLINE_MS`). The box the
// reader sent from never loses the focus: the focus is on the box past that deadline, and still
// there once the send lands.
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

// A file pasted or dropped into the box while a send is out goes into no draft: the send holds the
// box, and its paste and its drop upload nothing until the send answers.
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

// A message on its way is the server's until it answers, so its draft is not the reader's to
// discard: sending takes a `Discard draft?` already up with it, and Escape raises none while the
// send is out - from the held box, which keeps taking the focus then. The outcome then lands on
// the draft that was sent: a refusal hands it back with its notice.
test("a send takes the Discard prompt with it and Escape raises none until the server answers", async () => {
  const refused = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(refused.promise);
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { view } = renderComposer({ seedMentions: [plannerMention] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    expect(screen.getByRole("region", { name: "References" })).toBeInTheDocument();
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("@Planner hello");
    // The pills read the draft once the typing rests (`useSettled`), so the seed's pill goes when
    // the clock moves: the clock is the test's, and it moves here, inside `act`, not during a
    // later press or wait.
    await settleRefPickerSearch("fake");
    await tick(20);
    expect(screen.queryByRole("region", { name: "References" })).not.toBeInTheDocument();
    // `@` keeps the space in its query, and the picker shuts once nothing it lists matches it:
    // Escape is the box's again.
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

    await act(async () => {
      refused.reject(commentRefused);
      await refused.promise.catch(() => {});
    });
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    expect(field.value).toBe("@Planner hello");
    expect(screen.getByRole("button", { name: "Retry" })).toBeDefined();
    expect(screen.queryByRole("button", { name: "Discard" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    realClock();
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
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { view } = renderComposer({ seedMentions: [plannerMention] });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    expect(screen.getByRole("region", { name: "References" })).toBeInTheDocument();
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("@Planner hello");
    // The clock is the test's: the paste rests and the seed's pill goes here, inside `act`.
    await settleRefPickerSearch("fake");
    await tick(20);
    expect(screen.queryByRole("region", { name: "References" })).not.toBeInTheDocument();
    act(() => {
      // One React batch: user-event renders between its own interactions.
      fireEvent.click(screen.getByRole("button", { name: "Send" }));
      // The same batch: the key reaches the field in Send's own task.
      fireEvent.keyDown(field, { key: "Escape" });
    });

    expect(screen.queryByRole("button", { name: "Discard" })).not.toBeInTheDocument();
    await act(async () => {
      refused.reject(commentRefused);
      await refused.promise.catch(() => {});
    });
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    expect(field.value).toBe("@Planner hello");
  } finally {
    view.unmount();
    realClock();
    createComment.mockRestore();
  }
});

// The picker writes into the draft too: a list open when the message goes would put a reference
// into a draft its refusal then replaces. Sending closes it.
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

// A reply is part of the message's address. The composer that started it holds that address until
// the answer, so Cancel reply cannot rewrite a send while it is on the wire.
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

// A send is the request it started as. TanStack calls `mutationFn` only once `onMutate` has
// resolved, with the options of the latest render, so a host that re-addresses the composer in
// Send's own task - before React re-renders, with no guard of its own - changes only what the
// composer shows next. Here the owner, the kind, the anchor and a reply into a message thread all
// change at once, and the comment still goes as it was sent, to where it was sent.
test("a host that re-addresses the composer in Send's task cannot re-address the send", async () => {
  const refused = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(refused.promise);
  const createMessage = spyOn(api, "createMessage").mockResolvedValue(createdMessage);
  const createAgentMessage = spyOn(api, "createAgentMessage").mockResolvedValue(createdMessage);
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
      // One React batch: user-event renders between its own interactions, so the press and the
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
    expect(createMessage).not.toHaveBeenCalled();
    expect(createAgentMessage).not.toHaveBeenCalled();
    expect(createAsk).not.toHaveBeenCalled();

    refused.reject(commentRefused);
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);
    expect(field.value).toBe("Status please");
  } finally {
    view.unmount();
    createComment.mockRestore();
    createMessage.mockRestore();
    createAgentMessage.mockRestore();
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
    // The kind is the host's: a refused pick leaves the pressed button where it was.
    expect(pressed("Comment")).toBe("true");
    expect(pressed("Suggest")).toBe("false");

    await user.click(within(kinds).getByRole("button", { name: "Ask" }));
    expect(picks).toEqual(["suggestion", "ask"]);
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
    // ...and an accepted pick shows only once the host answers through `kind`.
    expect(pressed("Comment")).toBe("true");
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
  const queryClient = new DispatchQueryClient({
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

/** A host's two holds on the composer's send: a Reply's, which lasts until the server answers,
 *  and a Back's, which lets go at the send's deadline. */
function HostHolds(): ReactNode {
  const reply = useSending(hostKey).sending;
  const back = useSending(hostKey, { untilDeadline: true }).sending;
  return (
    <output data-testid="host-holds">{`Reply ${reply ? "held" : "free"}, Back ${back ? "held" : "free"}`}</output>
  );
}

function renderHostedComposer() {
  const queryClient = new DispatchQueryClient({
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

/** What every send says once it is past its deadline: it is still being tried under its key. */
const stillSending = KEYED_SEND_LATE_TEXT;

// Past its deadline a send is still the server's: a Retry would post it a second time. The
// composer keeps the draft and the host keeps its Reply, and only the host's Back lets go, so a
// request the server never answers cannot keep the reader in front of it.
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
    // Ctrl+Enter is Send's other way in, and the send is still out.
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

// The answer that follows a deadline is the send's outcome whatever it is: a refusal hands the
// draft back with Retry, as one inside the deadline does.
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

// A press that waits for the first answer of the view of every session holds the host as a send
// that is out holds it, and lets the host's Back go at the send's deadline as a send does: a view
// that does not answer while the socket reconnects through a deploy cannot keep the reader in
// front of the composer. The press still goes once the view answers, once.
test("a press waiting for the view of every session lets the host's Back go at the send's deadline, keeps its Reply, and goes once the view answers", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const {
    listAgentStates: states,
    listAgents,
    views,
  } = answerRegistry([{ ...planner, capabilities: ["aside", "btw"] }]);
  views.agents.hold();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({ beside: <HostHolds />, mutationKey: hostKey });
  const holds = () => screen.getByTestId("host-holds").textContent;
  const body = "[@Planner](dispatch://agent/A) please look";

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste(body);
    await user.click(screen.getByRole("button", { name: "Send" }));
    await act(settle);
    expect(screen.getByText(COMPOSER_WORDS.waitingForSessions)).toBeTruthy();
    expect(holds()).toBe("Reply held, Back held");

    await jump(SEND_DEADLINE_MS);
    expect(holds()).toBe("Reply held, Back free");
    expect(composerHeld()).toBe(true);
    expect(screen.getByText(COMPOSER_WORDS.waitingForSessions)).toBeTruthy();
    expect(createComment).not.toHaveBeenCalled();

    await views.agents.release();
    await tick(200);
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(createComment).toHaveBeenCalledWith("CORE-1", { body, delivery: "aside" }, keyedAttempt);
    expect(listAgents).not.toHaveBeenCalled();
    expect(states).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    realClock();
    states.mockRestore();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

/** A reader of every session's full rows beside the composer, as the Agents page or a picker
 *  holds them: the view with `seen`, which a press that reads its parties' states reads first. */
function EverySessionSeen(): null {
  useAgentRows();
  return null;
}

// A press that reads its parties' states before its write - the composer's view of every session
// failed with no rows to read a mode from, and the page's view with `seen` has not answered - holds
// the host as a send that is out holds it, and lets the host's Back go at the send's deadline as a
// send does. The read goes on, and the press goes once it answers, once.
test("a press reading its parties' states lets the host's Back go at the send's deadline, keeps its Reply, and goes once the read answers", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const {
    listAgentStates: states,
    listAgents,
    views,
  } = answerRegistry([{ ...planner, capabilities: ["aside", "btw"] }]);
  views.agents.hold();
  const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
  const { view } = renderComposer({
    beside: (
      <>
        <HostHolds />
        <EverySessionSeen />
      </>
    ),
    mutationKey: hostKey,
  });
  const holds = () => screen.getByTestId("host-holds").textContent;
  const body = "[@Planner](dispatch://agent/A) please look";

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.paste(body);
    await act(settle);
    const everySession = views.agents
      .subscribes()
      .find(({ view }) => view.kind === "agents" && "all" in view && view.seen !== true);
    if (everySession === undefined) throw new Error("the composer held no view of every session");
    const unreachable = agentsLiveBody(
      [],
      { kind: "agents", all: true },
      { complete: true, listener: "unreachable" }
    );
    await act(async () =>
      views.sockets.latest().receive(listSnapshotFrame(everySession.sub, unreachable))
    );
    await user.click(screen.getByRole("button", { name: "Send" }));
    await act(settle);
    expect(screen.queryByText(COMPOSER_WORDS.waitingForSessions)).toBeNull();
    expect(holds()).toBe("Reply held, Back held");

    await jump(SEND_DEADLINE_MS);
    expect(holds()).toBe("Reply held, Back free");
    expect(composerHeld()).toBe(true);
    expect(createComment).not.toHaveBeenCalled();

    await views.agents.release();
    await tick(200);
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(createComment).toHaveBeenCalledWith("CORE-1", { body, delivery: "aside" }, keyedAttempt);
    expect(listAgents).not.toHaveBeenCalled();
    expect(states).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    realClock();
    states.mockRestore();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

/** The key each send to a session carried (`Idempotency-Key`), in order. */
function sentKeys(createAgentMessage: Mock<typeof api.createAgentMessage>): string[] {
  return createAgentMessage.mock.calls.map(([, , bounds]) => bounds.key);
}

const SEND_KEY = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

/** Dispatch's verdict on a message to a session, which a Retry of the same message meets again. */
const messageRefused = new ApiError(400, {
  code: "MESSAGE_INPUT",
  error: "Dispatch refused the message",
});

// A message to one session names itself to Dispatch with a key minted when Send builds it, so a
// repeat of the request is the same message there; the next message is another send, with a key
// of its own, even in the same words.
test("a send to one session carries a key", async () => {
  const createAgentMessage = spyOn(api, "createAgentMessage").mockResolvedValue(createdMessage);
  const user = userEvent.setup();
  const { view } = renderComposer({ owner: { kind: "session", sessionId: "A" } });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Status please");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(1));
    expect(createAgentMessage).toHaveBeenCalledWith(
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
    await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(2));
    const [first, second] = sentKeys(createAgentMessage);
    expect(second).toMatch(SEND_KEY);
    expect(second).not.toBe(first);
  } finally {
    view.unmount();
    createAgentMessage.mockRestore();
  }
});

// Dispatch's refusal is its verdict on the key, which it would answer the same way for a day, so
// a Retry - even of the same text to the same session - is the reader's new action, under a key
// of its own. (A Retry after Stop trying, which ended without a verdict, keeps the key: below.)
test("a Retry after Dispatch's refusal goes under a new key, even of the same text", async () => {
  const createAgentMessage = spyOn(api, "createAgentMessage")
    .mockRejectedValueOnce(messageRefused)
    .mockResolvedValueOnce(createdMessage);
  const user = userEvent.setup();
  const { view } = renderComposer({ owner: { kind: "session", sessionId: "A" } });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Status please");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText("Couldn't send — Dispatch refused the message");
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(2));

    const [first, retried] = sentKeys(createAgentMessage);
    expect(first).toMatch(SEND_KEY);
    expect(retried).toMatch(SEND_KEY);
    expect(retried).not.toBe(first);
    await waitFor(() => expect(field.value).toBe(""));
  } finally {
    view.unmount();
    createAgentMessage.mockRestore();
  }
});

// After Dispatch's refusal every Retry is a new action: another body, another mode, and the same
// message again, each under a key of its own. Another reply the host moves the composer onto is
// another address, which the refused message was not written for: from there it has no Retry at
// all.
test("after Dispatch's refusal every Retry, edited or not, gets a key of its own", async () => {
  const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(messageRefused);
  const direct = { kind: "session" as const, sessionId: "A" };
  const user = userEvent.setup();
  const { rerender, view } = renderComposer({ owner: direct });
  const refusedText = "Couldn't send — Dispatch refused the message";
  /** Once the last attempt's refusal hands its draft back, `edit`s it and retries the draft as
   *  it then stands. */
  const retry = async (calls: number, edit?: () => Promise<void>) => {
    await screen.findByText(refusedText);
    await edit?.();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(calls));
  };

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Status please");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(1));

    await retry(2, async () => {
      // Another body.
      await user.click(field);
      await user.keyboard("{Control>}a{/Control}");
      await user.paste("Status please, now");
    });
    await retry(3, async () => {
      // Another mode.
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
    // And nothing changed since: the same message, under a key of its own all the same.
    await retry(4);

    const keys = sentKeys(createAgentMessage);
    expect(new Set(keys).size).toBe(4);
    expect(createAgentMessage.mock.calls.map(([, input]) => input)).toEqual([
      { body: "Status please", delivery: "steer" },
      { body: "Status please, now", delivery: "steer" },
      { body: "Status please, now", delivery: "aside" },
      { body: "Status please, now", delivery: "aside" },
    ]);
  } finally {
    view.unmount();
    createAgentMessage.mockRestore();
  }
});

// Past its deadline a message to one session is still being tried under its key, so the composer
// says so instead of offering a Retry, and the message lands once when Dispatch answers.
test("a send to one session past its deadline says it keeps trying, and lands once", async () => {
  const answer = Promise.withResolvers<Message>();
  const createAgentMessage = spyOn(api, "createAgentMessage").mockReturnValueOnce(answer.promise);
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { view } = renderComposer({ owner: { kind: "session", sessionId: "A" } });

  try {
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Slow but sure");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await act(async () => {
      jest.advanceTimersByTime(SEND_DEADLINE_MS);
    });
    expect(screen.getByText(KEYED_SEND_LATE_TEXT)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(field.value).toBe("Slow but sure");

    await act(async () => {
      answer.resolve(createdMessage);
    });
    expect(createAgentMessage).toHaveBeenCalledTimes(1);
    expect(field.value).toBe("");
    expect(screen.queryByText(KEYED_SEND_LATE_TEXT)).not.toBeInTheDocument();
  } finally {
    realClock();
    view.unmount();
    createAgentMessage.mockRestore();
  }
});

/** A send that keeps failing, from its press to its 30 s deadline: five attempts, at 0, 1, 3, 7
 *  and 15 s. */
async function failToTheDeadline(): Promise<void> {
  for (const wait of [1_000, 2_000, 4_000, 8_000]) await jump(wait);
  expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
  await jump(15_000);
}

const stoppedText = new SendStoppedError().message;

// A lasting outage would hold a message to one session, its draft and its Send, for good. Once it
// is late the composer offers Stop trying: no attempt follows, the draft comes back with what a
// Retry does - send it again under the same key, so it is delivered at most once - and Discard
// drops it.
test.each([false, true])(
  "a send kept failing shows Stop trying once late, which stops it for Retry or Discard (Inbox: %s)",
  async (inbox) => {
    const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(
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
      expect(createAgentMessage).toHaveBeenCalledTimes(5);

      await user.click(screen.getByRole("button", { name: "Stop trying" }));
      await tick(0);
      expect(screen.getByText(stoppedText)).toBeTruthy();
      expect(screen.queryByText(KEYED_SEND_LATE_TEXT)).not.toBeInTheDocument();
      expect(field.value).toBe("Status please");
      expect(composerHeld()).toBe(false);
      expect(screen.getByRole("button", { name: "Discard draft" })).toBeTruthy();
      await jump(30 * 60_000);
      expect(createAgentMessage).toHaveBeenCalledTimes(5);

      // Retry: the same message, under the same key.
      await user.click(screen.getByRole("button", { name: "Retry" }));
      await tick(0);
      expect(createAgentMessage).toHaveBeenCalledTimes(6);
      expect(new Set(sentKeys(createAgentMessage)).size).toBe(1);

      // Still down: stopped again, and this time dropped.
      await failToTheDeadline();
      await user.click(screen.getByRole("button", { name: "Stop trying" }));
      await tick(0);
      const tried = createAgentMessage.mock.calls.length;
      await user.click(screen.getByRole("button", { name: "Discard draft" }));
      expect(field.value).toBe("");
      expect(screen.queryByText(stoppedText)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      await jump(30 * 60_000);
      expect(createAgentMessage).toHaveBeenCalledTimes(tried);
    } finally {
      realClock();
      view.unmount();
      createAgentMessage.mockRestore();
    }
  }
);

// A stopped send waits for the reader, and a day later Dispatch has forgotten the key its
// attempts went out under: the Retry sends nothing under that key. The composer says what
// happened in the refusal's own words - a Retry is a new message, delivered a second time if the
// first one was - and keeps the draft, Retry and Discard draft. As `api.createAgentMessage` does,
// each attempt tells its request before anything goes out: that is how the key is known to have
// carried one, and the Retry is a press of its own whose entry has sent nothing yet.
test("a stopped send the reader comes back to a day later says its key has run out", async () => {
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    (sessionID, input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: `/api/v1/agents/${sessionID}/messages` });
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
    const tried = createAgentMessage.mock.calls.length;

    // One jump of the key's whole life: the stopped send leaves no timer in it to step to.
    await jump(IDEMPOTENCY_KEY_TTL_MS);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(createAgentMessage).toHaveBeenCalledTimes(tried);
    expect(screen.getByText(new SendExpiredError().message)).toBeTruthy();
    expect(field.value).toBe("Status please");
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Discard draft" })).toBeTruthy();
  } finally {
    realClock();
    view.unmount();
    createAgentMessage.mockRestore();
  }
});

// A comment a reload interrupted before any request of it went out never reached Dispatch: the
// spy on `api.createComment` never tells the page a request went out (`WriteBounds.sent`) and
// never answers. Pressed longer ago than a page makes it again on its own, the page the reload
// loads draws it refused, and a comment's composer says the comment was not sent and what its
// Retry does, in a comment's words and never a message's, with Retry and Discard draft.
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

/** Where each kind of send goes, and what its composer says once a reload interrupted it after
 *  its request went out, as the reader reads it: Dispatch has not confirmed it, in the words of
 *  what it is, and what its Retry does. */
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

// A send a reload interrupted after its request went out may have landed: the spy on its route
// tells the page the request went out (`WriteBounds.sent`) and never answers. Pressed longer ago
// than a page makes it again on its own, the page the reload loads draws it refused, and its
// composer says Dispatch has not confirmed it and what its Retry does, in the words of what it
// is - a comment may have been posted, and a message delivered - never that it was not sent.
for (const kind of ["comment", "message"] as const) {
  test(`unknown outcome: a ${kind} a reload interrupted after its request went out says Dispatch has not confirmed the ${kind}`, async () => {
    const createComment = spyOn(api, "createComment").mockImplementation((key, input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: `/api/v1/issues/${key}/comments` });
      return new Promise<Comment>(() => {});
    });
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      (sessionID, input, bounds) => {
        bounds.sent?.({
          body: input,
          method: "POST",
          path: `/api/v1/agents/${sessionID}/messages`,
        });
        return new Promise<Message>(() => {});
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
      createAgentMessage.mockRestore();
    }
  });
}

/** A question of Planner's in its direct thread, whose replies go as BTW. */
const plannerQuestion: ReplyTarget = {
  actor: plannerAuthor,
  excerpt: "Question",
  id: "message-9",
  parentKind: "message",
  thread: { delivery: "btw", target: "session:A" },
};

/**
 * One composer answering `plannerQuestion` in a direct message, whose address moves to one place
 * - the session itself, the reply ended - by either of two controls: the composer's own Cancel
 * reply, and `Host move`, a control of the host's, as another row or another thread takes a
 * composer elsewhere. Only who moved the address differs, and that decides where a refused or
 * stopped draft goes.
 */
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
          new DispatchQueryClient({
            defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
          })
        }
      >
        <Host />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** Writes the reply and sends it, and answers the field it was written in. */
async function sendReply(user: UserEvent): Promise<HTMLTextAreaElement> {
  const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
  await user.click(field);
  await user.paste("Status please");
  await user.click(screen.getByRole("button", { name: "Send" }));
  return field;
}

/** What Send says while the host has moved the composer off the reply its held draft answers. */
const WRITTEN_AS_REPLY =
  "This message was written as a reply. Reply to that message again to send it, or discard it.";

/** What a stopped reply - a message, in answer to one - says once the reader has taken its draft
 *  off the reply. */
const STOPPED_AS_REPLY = movedNote("message", "as a reply");

/** The first send of a message the server keeps failing, Stop trying pressed once it is late;
 *  answers how many attempts `createAgentMessage` saw go out under its key. */
async function stopReply(
  user: UserEvent,
  createAgentMessage: Mock<typeof api.createAgentMessage>
): Promise<number> {
  await sendReply(user);
  await failToTheDeadline();
  await user.click(screen.getByRole("button", { name: "Stop trying" }));
  await tick(0);
  expect(screen.getByText(stoppedText)).toBeTruthy();
  return createAgentMessage.mock.calls.length;
}

// Who moved the address decides, refused. The host moving the composer off the reply leaves the
// draft with the reply it was written for: no Retry, Send says where it was written, and nothing
// goes from the new address.
test("a refused reply the host moves off its question stays held for that question", async () => {
  const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(messageRefused);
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
    expect(createAgentMessage).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    createAgentMessage.mockRestore();
  }
});

// The same refusal and the same move, made with the composer's own Cancel reply: the draft goes
// with it, and its Retry sends it from the session itself, under a key of its own.
test("a refused reply the reader cancels goes with them, and its Retry goes from there", async () => {
  const createAgentMessage = spyOn(api, "createAgentMessage")
    .mockRejectedValueOnce(messageRefused)
    .mockResolvedValueOnce(createdMessage);
  const user = userEvent.setup();
  const view = renderMovingReply();

  try {
    const field = await sendReply(user);
    await screen.findByText("Couldn't send — Dispatch refused the message");
    await user.click(screen.getByRole("button", { name: "Cancel reply" }));

    expect(field.value).toBe("Status please");
    expect(sendRefusal().title).toBeNull();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(2));
    expect(createAgentMessage.mock.calls.map(([, input]) => input)).toEqual([
      { body: "Status please", delivery: "btw", in_reply_to: "message-9" },
      { body: "Status please", delivery: "steer" },
    ]);
    const [first, retried] = sentKeys(createAgentMessage);
    expect(retried).toMatch(SEND_KEY);
    expect(retried).not.toBe(first);
  } finally {
    view.unmount();
    createAgentMessage.mockRestore();
  }
});

// Who moved the address decides, stopped: the reply may have been delivered as a reply. The host
// moving the composer off it holds it there as it holds a refusal, so its key goes nowhere else:
// no Retry from the new address, and Send sends nothing.
test("a stopped reply the host moves off its question stays held for that question", async () => {
  const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
  );
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const view = renderMovingReply();

  try {
    const tried = await stopReply(user, createAgentMessage);
    await user.click(screen.getByRole("button", { name: "Host move" }));

    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(sendRefusal().title).toBe(WRITTEN_AS_REPLY);
    expect(screen.getByText(stoppedText)).toBeTruthy();
    const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    expect(field.value).toBe("Status please");
    await pressSend(user, field);
    expect(createAgentMessage).toHaveBeenCalledTimes(tried);
  } finally {
    realClock();
    view.unmount();
    createAgentMessage.mockRestore();
  }
});

// The same stopped reply and the same move, made with Cancel reply: the draft goes with it. The
// first write may have been delivered as the reply, so the composer says so, and its Retry sends
// a new message from the session itself, under a key none of the reply's attempts went out under.
test("a stopped reply the reader cancels is sent anew from there, saying the first may have gone", async () => {
  const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
  );
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const view = renderMovingReply();

  try {
    const tried = await stopReply(user, createAgentMessage);
    await user.click(screen.getByRole("button", { name: "Cancel reply" }));

    expect(screen.getByText(STOPPED_AS_REPLY)).toBeTruthy();
    expect(screen.queryByText(stoppedText)).not.toBeInTheDocument();
    createAgentMessage.mockResolvedValueOnce(createdMessage);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(createAgentMessage).toHaveBeenCalledTimes(tried + 1);
    expect(createAgentMessage.mock.calls.at(-1)?.[1]).toEqual({
      body: "Status please",
      delivery: "steer",
    });
    const keys = sentKeys(createAgentMessage);
    expect(new Set(keys.slice(0, tried)).size).toBe(1);
    expect(keys.at(-1)).toMatch(SEND_KEY);
    expect(keys.slice(0, tried)).not.toContain(keys.at(-1));
  } finally {
    realClock();
    view.unmount();
    createAgentMessage.mockRestore();
  }
});

// The composer writes what the reader types over a refusal into its held send a short wait after
// each edit (`KEEP_DRAFT_MS`, 300 ms). A host that moves a composer with no look - the
// Conversation tab's reply - off the refused reply to one that keeps nothing writes the field into
// the held send as it goes, and the field holds it as the reader left it: the words typed since
// the last keep stay, where the held send's last kept draft would lose them.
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
    // A send's mutation function runs a task after the press (`pressSend`).
    await tick(20);
    expect(screen.getByText(`Couldn't send — ${COMMENT_REFUSED}`)).toBeTruthy();

    await user.click(field);
    await user.paste(" and the logs");
    // The keep wait runs out, and the held send keeps the field as it stands.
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

// A closed issue takes comments: its composer shows and sends one, and a refusal still shows,
// with Retry, as on an open issue. It refuses suggestions and asks, so the kind switch offers
// neither there.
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

// A suggestion is a proposed edit a closed issue refuses. Its composer stays mounted for a send it
// still has out and for that send's refusal - Send refused, Discard draft in place of Retry - and
// shows nothing else.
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

// An upload carries its target from the paste that starts it: a host move that re-addresses the
// composer in the paste's own task - before React re-renders, and with no count in `ownMoves` -
// moves where the next upload goes, never this one, and the reference names where the file went.
// That reference belongs to the draft the file was pasted into, which the host move leaves where
// it was: it waits, and the composer says so, while the composer is on CORE-2, and joins the
// message once the composer is back on CORE-1.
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
      // user-event's paste carries text, never files, and this one lands in one React batch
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

// A draft the reader carried here from another composer goes in the field only while this
// composer holds nothing of its own (`DraftIntake`): a refusal it holds is a send of its own,
// even once the reader has emptied the field over it, so the carried draft is turned down and
// the field stays as the reader left it. The phone thread composer's Cancel reply puts its draft
// away instead (`usePhoneThread`), and its refusal is never carried in over this one.
test("a composer holding a refused send of its own takes no carried draft, even over an empty field", async () => {
  const createComment = spyOn(api, "createComment").mockRejectedValueOnce(
    new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
  );
  const user = userEvent.setup();
  const intake = createRef<DraftIntake>();
  const owner: ComposerOwner = { issueKey: "CORE-1", kind: "issue" };
  const queryClient = new DispatchQueryClient({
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

// Dispatch committed the upload's key before the route kept a recovery point (`409 KEY_COMMITTED`):
// there is no version to name, and the composer says the file was stored and its reference was
// not added. Nothing is written into the draft and the upload is not made a second time.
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

/** The issue page's look (`OutlineLook`) in a host's words, whose Retry says "Try again": a word
 *  of the host's own, which the composer's own Retry never says. What the composer says in answer
 *  to a send it takes as its own words (`COMPOSER_WORDS`). */
const hostLook: OutlineLook = {
  cancelReply: "Write on the issue",
  discardDraft: "Drop the draft",
  end: () => {},
  endMark: "×",
  kinds: [],
  placeholder: "Write a comment",
  retry: "Try again",
  send: "Post",
  sending: "Posting…",
  uploadedUnanswered: "The file was stored, and its reference was not added.",
  uploading: "Uploading the file…",
};

// The issue page's box says each word its host gives it (`OutlineLook`), its Retry among them:
// the Retry beside a refused upload and the one beside a refused send both say the host's word,
// and neither says the composer's own.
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

// The issue page's box sends on Enter (`sendOnEnter`). A reader typing Chinese, Japanese or Korean
// confirms a word with Enter: that Enter is the input method's, marked `isComposing`, or sent
// unmarked with keyCode 229 after the composition's end, as Safari sends it (WebKit bug 165004),
// and it sends nothing. A plain Enter after it sends the words.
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

// The issue page's box sends on Enter (`sendOnEnter`). With the reference picker open the field
// hands Ctrl/Cmd+Enter to the box (`MentionField`), which sends, and a plain Enter the picker
// leaves - no row under it - is the field's own newline, which sends nothing.
test("in the issue page's box, Ctrl+Enter with the reference picker open sends the draft, and a plain Enter with it open sends nothing", async () => {
  const listAgents = answerRegistry([planner]).listAgents;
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

/** The server's answer to an upload of `name` as `slug`, at `version`. */
function uploaded(slug: string, name: string, version: number) {
  return {
    artifact: { kind: "image", name, slug } as never,
    version: { number: version } as never,
  };
}

// A pasted picture is part of what is sent: the composer writes the image syntax at the version
// the upload made, so the message shows the picture inline. Any other file stays a reference
// (the test above).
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

// A picture still uploading is not yet in the draft, so a send then would go without it: Send
// names the upload and takes no press, Ctrl+Enter sends nothing, and the send once it lands
// carries the picture.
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
    await act(async () => {
      fireEvent.paste(field, { clipboardData: { files: [file] } });
    });

    const send = await screen.findByRole("button", { name: "Uploading file…" });
    expect(send).toHaveAttribute("aria-disabled", "true");
    expect(send).not.toHaveAttribute("disabled");
    await user.click(send);
    act(() => field.focus());
    await user.keyboard("{Control>}{Enter}{/Control}");
    // A send's mutation function runs a task after the press (`pressSend`).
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

// A direct message on the Agents page belongs to no issue: its pictures belong to the agent's
// conversation, and are addressed under the agent's session.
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
    // A bracket in the file name would end the caption, so it is escaped.
    await waitFor(() =>
      expect(field.value).toBe("![face \\[1\\].png](dispatch://agent/ses-1/artifact/face-png@v1)")
    );
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

// The server stores a picture only for PNG, JPEG, GIF and WebP bytes, and a model is shown those
// four; an SVG is a file to both, so the composer writes it as a plain reference rather than a
// picture the artifact page would not draw.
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

/** A host that takes its reply composer off the page and puts it back, as a thread collapsing and
 *  opening again does: the composer unmounts and a new one mounts under the same send name. */
function renderRemountedReply(user: UserEvent) {
  const queryClient = new DispatchQueryClient({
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

// A composer holds its send whatever unmounts it: one that mounts under the name of a send still
// out shows that send, held, and one that mounts after the send was refused shows the draft it
// sent beside the refusal, whose Retry sends it to the same reply.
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

// A send that lands while its composer is off the page has landed: what it wrote is refreshed,
// and the composer that mounts next starts empty, holding nothing.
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

const remountedDraftKey: MutationKey = ["conversation-composer", "CORE-1", "remounted-draft"];

/** A host that takes its composer off the page and puts it back over one cache, as leaving the
 *  issue and coming back does: the composer unmounts and a new one mounts, under `mutationKey`
 *  where the row needs a refused send's draft to come back with it. No issue is found, so the
 *  read of which document CORE-1's spec is fails. */
function renderLeavableComposer(mutationKey?: MutationKey) {
  summaryRead.mockImplementation(() =>
    Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "no such issue" }))
  );
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  function Host(): ReactNode {
    const [shown, setShown] = useState(true);
    return (
      <>
        <button onClick={() => setShown((current) => !current)} type="button">
          {shown ? "Leave the page" : "Come back"}
        </button>
        {shown ? (
          <MentionComposer
            box="conversation-composer"
            mutationKey={mutationKey}
            onClose={() => {}}
            onSent={() => {}}
            owner={{ issueKey: "CORE-1", kind: "issue" }}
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
  return { specRead: () => queryClient.getQueryState(["issue-summary", "CORE-1"]), view };
}

// The read of which document an issue's spec is belongs to a reference (`useReferenceQuery`):
// once it has failed, a composer that mounts again with the draft that asked for it reads the
// failure that is there. The draft comes back with the composer because its send was refused.
test("a spec summary read that failed is not asked again when the composer mounts again with its draft", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockRejectedValue(commentRefused);
  const { specRead, view } = renderLeavableComposer(remountedDraftKey);

  try {
    await user.click(screen.getByLabelText("Comment"));
    await user.paste("See #q2 here.");
    await waitFor(() => expect(specRead()?.status).toBe("error"));
    expect(summaryRead).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(`Couldn't send — ${COMMENT_REFUSED}`);

    await user.click(screen.getByRole("button", { name: "Leave the page" }));
    await user.click(screen.getByRole("button", { name: "Come back" }));
    expect(screen.getByLabelText<HTMLTextAreaElement>("Comment").value).toBe("See #q2 here.");
    // A mount that asks starts its read as it subscribes, inside the render's own `act`, so the
    // read stands idle after one that asks nothing.
    expect(specRead()?.fetchStatus).toBe("idle");
    expect(summaryRead).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

/** Pastes `draft` into the composer on the page and lets the pills read it: the typing rests,
 *  and whatever that asks is answered. The rows that call it hold the clock. */
async function draftRested(user: UserEvent, draft: string): Promise<void> {
  await user.click(screen.getByLabelText("Comment"));
  await user.paste(draft);
  await settleRefPickerSearch("fake");
  await tick(20);
}

// A draft comes to name a `#id` after its composer mounted, which is when the read is first
// wanted. Here it is the same composer's draft, which loses its `#id` and names one again: the
// read that failed is not asked again.
test("a draft that names a #id again does not ask a failed spec summary read again", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { specRead, view } = renderLeavableComposer();

  try {
    await draftRested(user, "See #q2 here.");
    expect(specRead()?.status).toBe("error");
    expect(summaryRead).toHaveBeenCalledTimes(1);
    await user.clear(screen.getByLabelText("Comment"));
    await draftRested(user, "See #q2 again.");
    expect(summaryRead).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    view.unmount();
  }
});

// And here it is a new composer's draft, empty when it mounts, which names a `#id` once the
// reader types it: the read that failed for the composer before it is not asked again.
test("a new composer's draft that comes to name a #id does not ask a failed spec summary read again", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { specRead, view } = renderLeavableComposer();

  try {
    await draftRested(user, "See #q2 here.");
    expect(specRead()?.status).toBe("error");
    expect(summaryRead).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole("button", { name: "Leave the page" }));
    await user.click(screen.getByRole("button", { name: "Come back" }));
    await draftRested(user, "See #q2 here.");
    expect(summaryRead).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    view.unmount();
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
  const read = Promise.withResolvers<MyRepliesResponse>();
  const mutationKey = threadSendKey("comment-thread");
  const { queryClient, rerender, view } = renderComposer({ mutationKey });
  const reason = `The Inbox has not refreshed. ${requestTimeoutMessage(REQUEST_DEADLINE_MS)}.`;
  // A composer's Send on a thread is held through the Inbox's threads read (`readInboxAfterSend`).
  const noThreads: MyRepliesResponse = {
    as_of: "2026-10-12T00:00:00Z",
    limit: 0,
    offset: 0,
    rows: [],
    total: 0,
  };
  const threads = new QueryObserver(queryClient, {
    queryKey: inboxThreadsQuery().queryKey,
    initialData: noThreads,
    queryFn: () => read.promise,
    staleTime: Infinity,
  });
  const stop = threads.subscribe(() => {});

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
    await act(async () => read.resolve(noThreads));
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

// Compose holds focus through its write without starting an Inbox read.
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

test.each([
  ["session", "[@Planner](dispatch://agent/A)"],
  ["role", "[@legion-planner](dispatch://role/legion-planner)"],
])(
  "a %s mention typed and sent at once waits for its live state and delivers in Aside",
  async (_, mention) => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const {
      listAgentStates: states,
      listAgents,
      views,
    } = answerRegistry([{ ...planner, capabilities: ["aside"], roles: ["legion-planner"] }]);
    views.agents.hold();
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
      expect(views.agents.subscribes().map(({ view }) => view)).toContainEqual({
        kind: "agents",
        all: true,
      });
      await views.agents.release();
      await tick(200);
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        { body, delivery: "aside" },
        keyedAttempt
      );
      expect(listAgents).not.toHaveBeenCalled();
      expect(states).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      realClock();
      states.mockRestore();
      listAgents.mockRestore();
      createComment.mockRestore();
    }
  }
);

test("a failed live capability answer keeps an immediately sent mention as a draft and writes nothing", async () => {
  const user = userEvent.setup();
  const { listAgentStates: states, listAgents } = answerRegistry(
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
    await screen.findByText("Couldn't send — Envoy listener unreachable");
    expect(createComment).not.toHaveBeenCalled();
    expect(field.value).toBe(body);
    expect(states).not.toHaveBeenCalled();
    expect(listAgents).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    states.mockRestore();
    listAgents.mockRestore();
    createComment.mockRestore();
  }
});

test.each([0, 200])(
  "offline, a mention sent after %i ms refuses preparation and releases the composer and host",
  async (draftWait) => {
    const online = onlineManager.isOnline();
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const { listAgentStates: states, listAgents, views } = answerRegistry([]);
    views.agents.hold();
    const createComment = spyOn(api, "createComment").mockResolvedValue(createdComment);
    const { queryClient, view } = renderComposer({ beside: <HostHolds />, mutationKey: hostKey });
    const body = "[@Planner](dispatch://agent/A) please look.";
    try {
      act(() => onlineManager.setOnline(false));
      const field = screen.getByLabelText<HTMLTextAreaElement>("Comment");
      await user.click(field);
      await user.paste(body);
      await tick(draftWait);
      // Offline, preparation is refused a few turns after the press, with no request whose answer
      // the row could hold: on the held clock user-event's own wait ends before then, and the
      // refusal would land outside `act`. So the press goes inside an `act` that waits for it.
      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: "Send" }));
        await settle();
      });
      await tick(200);
      expect(screen.getByText("Couldn't send — network error")).toBeInTheDocument();
      expect(states).not.toHaveBeenCalled();
      expect(listAgents).not.toHaveBeenCalled();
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
      listAgents.mockRestore();
      createComment.mockRestore();
    }
  }
);
