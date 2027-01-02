import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { Artifact, Ask, AskRead, InboxRow } from "@legion/contracts";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { api } from "../../api/client";
import { appKeymap, type KeymapScope } from "../../hooks/keymap";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { answerEntry, answeringV2, answersPage, SHIP_ANSWER, threadsV2Of } from "./done-fixture";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  renderInbox,
  setInboxViewport,
  shortRow,
} from "./inbox-page-fixture";
import { layDismissedRows } from "./inbox-window-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const restores: { mockRestore: () => void }[] = [];

beforeEach(() => {
  restores.push({ mockRestore: layDismissedRows("inbox-list", false) });
});

afterEach(() => {
  for (const mock of restores.splice(0).reverse()) mock.mockRestore();
});

type Binding = readonly [scope: KeymapScope, id: string];

const DONE_PAIRS = {
  a: [
    ["inbox", "approve"],
    ["inbox", "agree"],
  ],
  r: [
    ["ask", "rewrite"],
    ["inbox", "change-answer"],
  ],
  "Shift+R": [
    ["ask", "rewrite-with-instructions"],
    ["inbox", "request-changes"],
  ],
} as const satisfies Record<string, readonly [upper: Binding, lower: Binding]>;

function pushedScopes(): Set<KeymapScope> {
  const drops = (["inbox", "ask"] as const).map((scope) =>
    appKeymap.register(scope, [
      {
        effect: "moves nothing",
        id: `pushed-${scope}`,
        keys: "F19",
        label: `Scope ${scope} is pushed`,
        palette: true,
        run: () => undefined,
      },
    ])
  );
  try {
    return new Set(
      appKeymap
        .actions()
        .filter(({ id }) => id.startsWith("pushed-"))
        .map(({ scope }) => scope)
    );
  } finally {
    for (const drop of drops) drop();
  }
}

function acting(): Record<keyof typeof DONE_PAIRS, readonly [upper: boolean, lower: boolean]> {
  const pushed = pushedScopes();
  const described = appKeymap.describe();
  const live = ([scope, id]: Binding) =>
    pushed.has(scope) &&
    described.some((each) => each.scope === scope && each.id === id && each.enabled);
  return {
    a: [live(DONE_PAIRS.a[0]), live(DONE_PAIRS.a[1])],
    r: [live(DONE_PAIRS.r[0]), live(DONE_PAIRS.r[1])],
    "Shift+R": [live(DONE_PAIRS["Shift+R"][0]), live(DONE_PAIRS["Shift+R"][1])],
  };
}

function answeredQuestion(): Ask {
  return {
    anchor: null,
    answer: SHIP_ANSWER,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-10-08T00:00:00Z",
    edited_at: null,
    id: "ask-1",
    issue_key: "CORE-1",
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Which release path?",
    state: "answered",
    urgency: "med",
  };
}

function openDone(width: number) {
  const read: AskRead = {
    answers: [SHIP_ANSWER],
    ask: answeredQuestion(),
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
  restores.push(
    { mockRestore: setInboxViewport({ width }) },
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "listMyThreadsV2").mockResolvedValue(
      threadsV2Of({ as_of: "2026-10-12T00:00:00Z", limit: 200, offset: 0, rows: [], total: 0 })
    ),
    spyOn(api, "listMyAgreements").mockResolvedValue({ limit: 200, offset: 0, rows: [], total: 0 }),
    mockIssueReads(),
    spyOn(api, "listMyAnswersV2").mockImplementation(
      answeringV2(async () => answersPage([answerEntry({ event_id: 101 })]))
    ),
    spyOn(api, "getAsk").mockResolvedValue(read),
    spyOn(api, "listComments").mockResolvedValue([])
  );
  const { unmount } = renderInbox("/?show=done");
  restores.push({ mockRestore: unmount });
  return userEvent.setup();
}

async function doneRowDrawn(): Promise<HTMLElement> {
  return waitFor(() => shortRow("ask-1"));
}

test("in Done beside the column, Approve and Agree never both hold a, nor the card's Rewrite and Change answer r, nor Rewrite with instructions and Request changes Shift+R, from the row, the card's Change answer, the change form's option, or the body", async () => {
  const user = openDone(1440);
  const row = await doneRowDrawn();
  const pane = await screen.findByTestId("inbox-pane");
  const change = await within(pane).findByRole("button", { name: "Change answer" });
  const seen: [string, ReturnType<typeof acting>][] = [];

  act(() => row.focus());
  seen.push(["the Done row", acting()]);
  act(() => change.focus());
  seen.push(["the card's Change answer", acting()]);
  await user.click(change);
  const option = await within(pane).findByRole("radio", { name: "Ship" });
  await afterFrameAndTasks();
  act(() => option.focus());
  seen.push(["an option of the change form", acting()]);
  act(() => option.blur());
  seen.push(["the body", acting()]);
  await afterFrameAndTasks();

  expect(seen).toEqual([
    ["the Done row", { a: [false, true], r: [false, true], "Shift+R": [false, false] }],
    [
      "the card's Change answer",
      { a: [false, false], r: [false, false], "Shift+R": [false, false] },
    ],
    [
      "an option of the change form",
      { a: [false, false], r: [false, false], "Shift+R": [false, false] },
    ],
    ["the body", { a: [false, true], r: [false, true], "Shift+R": [false, false] }],
  ]);
});

test("in Done below the split width, Approve and Agree never both hold a, nor the card's Rewrite and Change answer r, from the row or the reading view's change form", async () => {
  const user = openDone(900);
  const row = await doneRowDrawn();
  const seen: [string, ReturnType<typeof acting>][] = [];

  act(() => row.focus());
  seen.push(["the Done row", acting()]);
  await user.keyboard("r");
  const view = await screen.findByTestId("inbox-reading-view");
  const option = await within(view).findByRole("radio", { name: "Ship" });
  await afterFrameAndTasks();
  act(() => option.focus());
  seen.push(["an option of the change form", acting()]);
  await afterFrameAndTasks();

  expect(seen).toEqual([
    ["the Done row", { a: [false, true], r: [false, true], "Shift+R": [false, false] }],
    [
      "an option of the change form",
      { a: [false, false], r: [false, false], "Shift+R": [false, false] },
    ],
  ]);
});

const SPEC: Artifact = {
  approval: { carries_version: null, latest_version: 4, state: "awaiting" },
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-3",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "CORE-3/spec",
  session_id: null,
  slug: "spec",
  versions: [
    {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-09-10T00:00:00Z",
      named: false,
      number: 4,
      summary: null,
    },
  ],
};

const APPROVAL: InboxRow = inboxIssue("ask-c", "CORE-3", "Approve spec.md (version 4)?", {
  approval: {
    artifact_id: "artifact-1",
    documents: null,
    name: "spec.md",
    requested_version: 4,
    version: 4,
  },
  approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
  kind: "approval",
  options: [{ label: "Approve" }, { label: "Request changes" }],
});

const QUESTION: InboxRow = inboxIssue("ask-a", "CORE-1", "Which approach?");

function openInbox(item: string) {
  const rows = [QUESTION, APPROVAL];
  restores.push(
    { mockRestore: setInboxViewport({ width: 1440 }) },
    spyOn(api, "getInbox").mockResolvedValue(rows),
    mockAskReads(rows),
    mockIssueReads(),
    spyOn(api, "getArtifactWithVersions").mockResolvedValue(SPEC),
    spyOn(api, "getArtifactVersion").mockReturnValue(new Promise<never>(() => {}))
  );
  const { unmount } = renderInbox(`/?group=none&item=${item}`);
  restores.push({ mockRestore: unmount });
}

test("in the Inbox beside the column, an approval request's Approve holds a and its Request changes Shift+R, where Agree and Rewrite with instructions hold neither, from the row, the column and the body", async () => {
  openInbox("ask-c");
  const pane = await screen.findByTestId("inbox-pane");
  const approve = await within(pane).findByRole("button", { name: "Approve" });
  await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled", "true"));
  const seen: [string, ReturnType<typeof acting>][] = [];

  act(() => shortRow("ask-c").focus());
  seen.push(["the row", acting()]);
  act(() => screen.getByTestId("inbox-pane-scroller").focus());
  seen.push(["the column", acting()]);
  act(() => (document.activeElement as HTMLElement | null)?.blur());
  seen.push(["the body", acting()]);

  expect(seen).toEqual([
    ["the row", { a: [true, false], r: [false, false], "Shift+R": [false, true] }],
    ["the column", { a: [true, false], r: [false, false], "Shift+R": [false, true] }],
    ["the body", { a: [true, false], r: [false, false], "Shift+R": [false, true] }],
  ]);
});

test("in the Inbox beside the column, a question draws no Approve, so a is nobody's there and Shift+R is Rewrite with instructions alone", async () => {
  openInbox("ask-a");
  const pane = await screen.findByTestId("inbox-pane");
  await within(pane).findByText("Which approach?");
  await afterFrameAndTasks();
  const seen: [string, ReturnType<typeof acting>][] = [];

  act(() => shortRow("ask-a").focus());
  seen.push(["the row", acting()]);
  act(() => screen.getByTestId("inbox-pane-scroller").focus());
  seen.push(["the column", acting()]);

  expect(seen).toEqual([
    ["the row", { a: [false, false], r: [true, false], "Shift+R": [true, false] }],
    ["the column", { a: [false, false], r: [true, false], "Shift+R": [true, false] }],
  ]);
});
