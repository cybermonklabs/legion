import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { Ask, AskRead } from "@legion/contracts";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { api } from "../../api/client";
import { appKeymap, type KeymapScope } from "../../hooks/keymap";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { answerEntry, answeringV2, answersPage, SHIP_ANSWER, threadsV2Of } from "./done-fixture";
import { installInboxApiMocks } from "./inbox-fixture";
import { mockIssueReads, renderInbox, setInboxViewport, shortRow } from "./inbox-page-fixture";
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
    ["ask", "hand-on"],
    ["inbox", "agree"],
  ],
  r: [
    ["ask", "rewrite"],
    ["inbox", "change-answer"],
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

test("in Done beside the column, the card's Hand on and Agree never both hold a, nor its Rewrite and Change answer r, from the row, the card's Change answer, the change form's option, or the body", async () => {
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
    ["the Done row", { a: [false, true], r: [false, true] }],
    ["the card's Change answer", { a: [false, false], r: [false, false] }],
    ["an option of the change form", { a: [false, false], r: [false, false] }],
    ["the body", { a: [false, true], r: [false, true] }],
  ]);
});

test("in Done below the split width, the card's Hand on and Agree never both hold a, nor its Rewrite and Change answer r, from the row or the reading view's change form", async () => {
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
    ["the Done row", { a: [false, true], r: [false, true] }],
    ["an option of the change form", { a: [false, false], r: [false, false] }],
  ]);
});
