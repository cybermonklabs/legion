import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Comment, InboxRow } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the Inbox motion hold reads bare pointermove and pointerleave.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ApiError, api } from "../api/client";
import { focusLost } from "../components/focus-place";
import {
  installInboxApiMocks,
  issueAsk,
  mockAskReads,
  postedComment,
  threadsAnswer,
} from "../features/inbox/inbox-fixture";
import {
  address,
  inboxIssue,
  mockIssueReads,
  PHONE_LAYOUT_WIDTH,
  renderInbox,
  rowIds,
  selectedIds,
  setInboxViewport,
  shortRow,
  widenToReadingPane,
} from "../features/inbox/inbox-page-fixture";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { replyRow } from "../features/threads/replies-fixture";
import { afterFrameAndTasks } from "./frames";
import { watchMoves } from "./laid-out-rows";
import { permutations } from "./permutations";
import { answerAskAnswers, answerIssueComments } from "./send-answers";

export type OwnSendSize = "one row" | "two rows";

type OwnSendKind = "Answer" | "Change of an answer" | "Reply";

export function heldOwnSend(
  send: OwnSendKind,
  layout: "column" | "view" = "column",
  size: OwnSendSize = "two rows"
) {
  const user = userEvent.setup();
  const narrow =
    layout === "column" ? widenToReadingPane() : setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const asked = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }],
  });
  const next = inboxIssue("ask-b", "CORE-2", "Which format?");
  const settled = issueAsk({
    answer: {
      at: "2026-09-11T03:00:00Z",
      selected: [],
      text: "Ship it.",
      user: send === "Change of an answer" ? "alice" : "bob",
    },
    id: "ask-done",
    issue: { assignee: "bob", key: "CORE-3", title: "Bob's issue" },
    issue_key: "CORE-3",
    question: "Which approach?",
    state: "answered",
  });
  const thread = replyRow("ask-done", {
    issue: { key: "CORE-3", title: "Bob's issue" },
    kind: "ask",
    ref: "/issues/CORE-3/asks/ask-done",
    subject: "Which approach?",
  });
  const sent = send === "Answer" ? asked.id : "reply:ask-done";
  const getAsk = mockAskReads([asked, next, settled]);
  const getIssue = mockIssueReads();
  const answer = Promise.withResolvers<InboxRow>();
  const answerAsk = answerAskAnswers().mockReturnValue(answer.promise);
  const reply = Promise.withResolvers<Comment>();
  const createComment = answerIssueComments().mockReturnValue(reply.promise);
  let unmount = () => {};
  const withoutX = size === "two rows" ? [next] : [];
  return {
    asks: send === "Answer" ? [asked, ...withoutX] : withoutX,
    land: async () => {
      if (send === "Answer") {
        answer.resolve({
          ...asked,
          answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
          state: "answered",
        });
        await answer.promise;
      } else if (send === "Change of an answer") {
        answer.resolve({
          ...settled,
          answer: { at: "2026-09-11T04:00:00Z", selected: [], text: "Hold it.", user: "alice" },
        });
        await answer.promise;
      } else {
        reply.resolve(postedComment("CORE-3", "ask-done", "Thanks, shipping it."));
        await reply.promise;
      }
    },
    next,
    pickAndSend: async (): Promise<string[]> => {
      if (layout === "column") await screen.findByTestId("inbox-pane");
      await waitFor(() => {
        expect(rowIds()).toContain(sent);
        if (size === "two rows") expect(rowIds()).toContain("ask-b");
      });
      const listed = rowIds();
      await user.click(shortRow(sent));
      await waitFor(() => expect(selectedIds()).toEqual([sent]));
      const pane = within(await screen.findByTestId("inbox-pane"));
      if (send === "Answer") {
        await user.click(await pane.findByRole("radio", { name: "Ship" }));
        await user.click(pane.getByRole("button", { name: "Answer" }));
        await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      } else if (send === "Change of an answer") {
        await user.click(await pane.findByRole("button", { name: "Change answer" }));
        const words = await pane.findByLabelText("Your answer");
        await user.clear(words);
        await user.type(words, "Hold it.");
        await user.click(pane.getByRole("button", { name: "Save answer" }));
        await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      } else {
        await user.click(await pane.findByRole("textbox", { name: "Reply" }));
        await user.paste("Thanks, shipping it.");
        await user.click(pane.getByRole("button", { name: "Reply" }));
        await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
      }
      return listed;
    },
    refuse: async () => {
      const refusal = new ApiError(400, { error: "Dispatch refused this send." });
      if (send !== "Reply") {
        answer.reject(refusal);
        await answer.promise.catch(() => undefined);
      } else {
        reply.reject(refusal);
        await reply.promise.catch(() => undefined);
      }
    },
    render: ({ main = false }: { main?: boolean } = {}) => {
      const rendered = renderInbox("/", { main });
      unmount = rendered.unmount;
      return rendered.queryClient;
    },
    restore: () => {
      unmount();
      narrow();
      createComment.mockRestore();
      answerAsk.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
    },
    sent,
    threads: send === "Answer" ? [] : [thread],
    user,
    withoutX,
  };
}
type OwnSendStep =
  | "pick Y"
  | "pick X"
  | "Escape"
  | "Back"
  | "read"
  | "land"
  | "land dropping X"
  | "answer"
  | "read-back dropping X";

type OwnSendRowStep = "refuse" | "j" | "Y withdrawn";

function readDropsX(step: OwnSendStep | OwnSendRowStep): boolean {
  return step === "read" || step === "land dropping X" || step === "read-back dropping X";
}

interface OwnSendAfter {
  readonly listed: boolean | "either";
  readonly back?: "taken" | "nothing" | "no input";
  readonly press?: "on a row" | "between rows";
  readonly atPress: boolean;
}

function ownSendListing(
  order: readonly OwnSendStep[],
  size: OwnSendSize,
  layout: "column" | "view",
  timing: OwnSendTiming
): OwnSendAfter[] | null {
  let hand: "pane" | "X" | "Y" | "press's spot" = "pane";
  let shown: "X" | "Y" | undefined = "X";
  let inSight = layout === "column";
  let read = false;
  let kept = false;
  let underHand: boolean | "either" = false;
  let landed = false;
  const listed = (): boolean | "either" => !read || (landed ? underHand : kept);
  const after: OwnSendAfter[] = [];
  for (const step of order) {
    let back: OwnSendAfter["back"];
    let press: OwnSendAfter["press"];
    if (
      timing === "after a press" &&
      (step === "land" || readDropsX(step)) &&
      inSight &&
      (size === "two rows" || listed() === true)
    ) {
      press = hand === "Y" || (hand === "X" && listed() === true) ? "on a row" : "between rows";
      if (press === "between rows") hand = "press's spot";
    }
    if (step === "pick Y") {
      hand = "Y";
      shown = "Y";
      underHand = false;
    } else if (step === "pick X") {
      back = listed() ? "taken" : "no input";
    } else if (step === "Escape") {
      back = hand !== "pane" ? "no input" : listed() ? "taken" : landed ? "no input" : "nothing";
    } else if (step === "Back") {
      hand = "X";
      shown = undefined;
      inSight = true;
    } else if (step === "read") {
      read = true;
      if (landed) underHand = hand !== "X" ? false : size === "two rows" ? true : "either";
      else kept = shown !== "X";
    } else if (step === "land" || step === "answer") {
      landed = true;
    } else {
      if (step === "read-back dropping X" && !landed) return null;
      read = true;
      landed = true;
    }
    if (back === "taken") {
      hand = "X";
      shown = "X";
    }
    after.push({
      atPress: hand === "press's spot",
      listed: listed(),
      ...(back === undefined ? {} : { back }),
      ...(press === undefined ? {} : { press }),
    });
  }
  return after;
}

const OWN_SEND_ENDS = [
  ["read", "land"],
  ["land dropping X"],
  ["answer", "read-back dropping X"],
] as const satisfies readonly (readonly OwnSendStep[])[];

export const OWN_SEND_SIZES = ["one row", "two rows"] as const satisfies readonly OwnSendSize[];

type OwnSendTiming = "at once" | "later" | "after a press";

export const OWN_SEND_TIMINGS = [
  "at once",
  "later",
  "after a press",
] as const satisfies readonly OwnSendTiming[];

export async function holdListReads(
  timing: OwnSendTiming,
  queryClient: QueryClient
): Promise<(() => Promise<void>) | null> {
  if (timing === "at once") return null;
  return timing === "later" ? travelOverList() : pressOverList(queryClient);
}

function ownSendCase<Send extends OwnSendKind>(
  send: Send,
  layout: "column" | "view",
  size: OwnSendSize,
  timing: OwnSendTiming,
  order: readonly OwnSendStep[]
) {
  const after = ownSendListing(order, size, layout, timing);
  return after === null || (size === "one row" && order.includes("pick Y"))
    ? []
    : [[send, size, timing, order.join(", "), order, after] as const];
}

const ownSendOrders = OWN_SEND_SIZES.flatMap((size) =>
  OWN_SEND_TIMINGS.flatMap((timing) =>
    OWN_SEND_ENDS.flatMap((ends) =>
      (["pick X", "Escape"] as const).flatMap((back) =>
        [
          ...permutations<OwnSendStep>([back, ...ends]),
          ...permutations<OwnSendStep>(["pick Y", back, ...ends]),
        ].flatMap((order) => ownSendCase("Answer", "column", size, timing, order))
      )
    )
  )
);

export function testOwnSendOrders(readTiming: OwnSendTiming): void {
  beforeAll(async () => {
    await warmMarkdownRenderer();
  });
  installInboxApiMocks();
  test.each(ownSendOrders.filter(([, , timing]) => timing === readTiming))(
    "an own %s from the reading column with %s listed, its reads adopted %s, places the focus and lists its row by the rules through %s",
    async (send, size, timing, _title, order, expected) => {
      await ownSendThrough("column", size, send, timing, order, expected);
    }
  );
}

export const viewOwnSendOrders = OWN_SEND_SIZES.flatMap((size) =>
  OWN_SEND_TIMINGS.flatMap((timing) =>
    OWN_SEND_ENDS.flatMap((ends) => [
      ...(timing === "at once" ? permutations<OwnSendStep>(ends) : []),
      ...[...permutations<OwnSendStep>(["Back", ...ends])].filter(
        (order) => order.indexOf("Back") < order.findIndex(readDropsX)
      ),
    ]).flatMap((order) => ownSendCase("Answer", "view", size, timing, order))
  )
);

export const answerChangeOrders = (["column", "view"] as const).flatMap((layout) =>
  OWN_SEND_SIZES.flatMap((size) =>
    OWN_SEND_ENDS.flatMap((order) =>
      ownSendCase("Change of an answer", layout, size, "at once", order).map(
        (row) => [...row, layout] as const
      )
    )
  )
);

const MOTION_HOLD_SETTLE_MS = 400;

async function travelOverList(): Promise<() => Promise<void>> {
  const realTimeout = window.setTimeout.bind(window);
  let held = 0;
  await act(async () => {
    const settleTimer = spyOn(window, "setTimeout").mockImplementation(((
      handler: TimerHandler,
      delay?: number,
      ...rest: unknown[]
    ) => {
      if (delay !== MOTION_HOLD_SETTLE_MS) return realTimeout(handler, delay, ...rest);
      held += 1;
      return -held;
    }) as typeof window.setTimeout);
    try {
      travel();
    } finally {
      settleTimer.mockRestore();
    }
  });
  if (held === 0) throw new Error("the pointer's move armed no motion hold over the list");
  return async () => {
    await act(async () => rest());
  };
}

export async function pressOverList(queryClient: QueryClient): Promise<() => Promise<void>> {
  const leave = await travelOverList();
  const root = rowsRoot();
  const focused = document.activeElement;
  const pressed = focused !== null && root.contains(focused) ? focused : root;
  pressDown(pressed, pressed.closest<HTMLElement>(PRESS_FOCUSABLE));
  return async () => {
    await act(async () => {
      window.dispatchEvent(new PointerEvent("pointerup"));
      await afterTask();
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await afterFrameAndTasks();
    await leave();
  };
}

function readerLoss(
  send: OwnSendKind,
  order: readonly (OwnSendStep | OwnSendRowStep)[],
  at: number
): boolean {
  if (send === "Reply") return false;
  const step = order[at];
  if (step === "refuse" || step === "Y withdrawn") return false;
  return step !== "read" || !order.slice(0, at).includes("land");
}

export async function ownSendThrough(
  layout: "column" | "view",
  size: OwnSendSize,
  send: OwnSendKind,
  timing: OwnSendTiming,
  order: readonly (OwnSendStep | OwnSendRowStep)[],
  expected: readonly OwnSendAfter[]
): Promise<void> {
  const own = heldOwnSend(send, layout, size);
  const { sent, user } = own;
  let served = own.asks;
  let threadRows = own.threads;
  let listShown = layout === "column";
  let readBack: ReturnType<typeof Promise.withResolvers<void>> | undefined;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => {
    await readBack?.promise;
    return served;
  });
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async () => {
    await readBack?.promise;
    return threadsAnswer(threadRows);
  });
  const queryClient = own.render({ main: true });
  const moves = watchMoves();
  const paneShows = (): string | undefined =>
    screen.queryByTestId("inbox-pane") === null
      ? undefined
      : (new URLSearchParams(address().split("?")[1]).get("item") ?? undefined);
  try {
    await own.pickAndSend();
    expect(screen.getByTestId("inbox-pane").contains(document.activeElement)).toBe(true);

    let lostAt: number | undefined;
    let pressSpot: Element | null = null;
    let paneLostAt: number | undefined;
    let rowLostAt: number | undefined;
    for (const [at, step] of order.entries()) {
      const after = order.slice(0, at + 1).join(", ");
      const back = expected[at]?.back;
      let pressed: OwnSendAfter["press"];
      const before = {
        focused: moves.focused.length,
        scrolled: moves.scrolled.length,
        scrollY: window.scrollY,
      };
      const inPane = screen.queryByTestId("inbox-pane")?.contains(document.activeElement) === true;
      const shownBefore = paneShows();
      const onRowX = document.activeElement?.getAttribute("data-inbox-row") === sent;
      if (step === "pick Y") {
        await user.click(shortRow("ask-b"));
        await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
      } else if (step === "Back") {
        const view = within(screen.getByTestId("inbox-reading-view"));
        await user.click(view.getByRole("button", { name: "Back to the Inbox list" }));
        await waitFor(() =>
          expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument()
        );
        listShown = true;
        expect(selectedIds()).toEqual([]);
        expect(shortRow(sent)).toHaveFocus();
      } else if (step === "pick X" || step === "Escape") {
        if (back === "taken") {
          if (step === "pick X") await user.click(shortRow(sent));
          else await user.keyboard("{Escape}");
          await afterFrameAndTasks();
          expect(selectedIds()).toEqual([sent]);
          expect(shortRow(sent)).toHaveFocus();
        } else {
          const focused = document.activeElement;
          const before = { rows: rowIds(), selected: selectedIds() };
          if (back === "nothing") await user.keyboard("{Escape}");
          await afterFrameAndTasks();
          expect({
            after,
            focusMoved: document.activeElement !== focused,
            rows: rowIds(),
            selected: selectedIds(),
          }).toEqual({ after, focusMoved: false, ...before });
        }
      } else if (step === "refuse") {
        await act(own.refuse);
      } else if (step === "j") {
        await user.keyboard("j");
        await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
      } else {
        if (readDropsX(step)) {
          served = own.withoutX;
          threadRows = [];
        } else if (step === "Y withdrawn") {
          served = served.filter((row) => row.id !== own.next.id);
        }
        const settle =
          step !== "answer" && listShown && rowIds().length > 0
            ? await holdListReads(timing, queryClient)
            : null;
        if (timing === "after a press" && settle !== null) {
          pressed = rowsRoot().contains(document.activeElement) ? "on a row" : "between rows";
          if (pressed === "between rows") pressSpot = document.activeElement;
          before.focused = moves.focused.length;
        }
        try {
          if (step === "read-back dropping X") {
            await act(async () => readBack?.resolve());
            readBack = undefined;
          } else {
            if (step === "answer") readBack = Promise.withResolvers<void>();
            const reads = getInbox.mock.calls.length;
            await act(async () => {
              if (step === "read" || step === "Y withdrawn") await queryClient.invalidateQueries();
              else await own.land();
            });
            await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(reads));
          }
          if (settle !== null) {
            await waitFor(() => expect(queryClient.isFetching()).toBe(0));
            await afterFrameAndTasks();
          }
        } finally {
          await settle?.();
        }
      }
      if (readBack === undefined) await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      await afterFrameAndTasks();
      const rule = expected[at]?.listed;
      const listed = rule === "either" ? rowIds().includes(sent) : rule;
      const alone = size === "one row" && listed === false;
      if (alone && lostAt === undefined && screen.queryByTestId("inbox-pane") === null) {
        lostAt = at;
      }
      if (step === "pick Y") {
        paneLostAt = undefined;
        rowLostAt = undefined;
      } else {
        if (
          size === "two rows" &&
          inPane &&
          !["pick X", "Escape", "Back"].includes(step) &&
          paneShows() !== shownBefore
        ) {
          paneLostAt = at;
        }
        if (onRowX && !rowIds().includes(sent)) rowLostAt = at;
      }
      const byReader =
        (lostAt === undefined || readerLoss(send, order, lostAt)) &&
        (paneLostAt === undefined || readerLoss(send, order, paneLostAt)) &&
        (rowLostAt === undefined || readerLoss(send, order, rowLostAt));
      const atPress = expected[at]?.atPress === true;
      const onBody = !atPress && !byReader;
      const quiet =
        atPress || ((lostAt === at || paneLostAt === at || rowLostAt === at) && !byReader);
      expect({
        after,
        focusLost: focusLost(),
        listed: rowIds().includes(sent),
        press: pressed,
        ...(atPress ? { onPressSpot: document.activeElement === pressSpot } : {}),
        ...(alone ? { rows: rowIds() } : {}),
        ...(rule === "either"
          ? {
              lostHere: lostAt === at,
              onRow: listed && document.activeElement === shortRow(sent),
            }
          : {}),
        ...(lostAt === undefined || atPress
          ? {}
          : { onListStop: document.activeElement === screen.getByTestId("inbox-list") }),
        ...(quiet
          ? {
              focused: moves.focused.length - before.focused,
              scrolled: moves.scrolled.length - before.scrolled,
              scrollY: window.scrollY,
            }
          : {}),
      }).toEqual({
        after,
        focusLost: onBody,
        listed,
        press: expected[at]?.press,
        ...(atPress ? { onPressSpot: true } : {}),
        ...(alone ? { rows: [] } : {}),
        ...(rule === "either" ? { lostHere: !listed, onRow: listed } : {}),
        ...(lostAt === undefined || atPress ? {} : { onListStop: byReader }),
        ...(quiet ? { focused: 0, scrolled: 0, scrollY: before.scrollY } : {}),
      });
    }
  } finally {
    own.restore();
    moves.restore();
    listMyReplies.mockRestore();
    getInbox.mockRestore();
  }
}

export const PRESS_FOCUSABLE = [
  "[tabindex]",
  "a[href]",
  "details > summary:first-of-type",
  ...["button", "input", "select", "textarea"].map((tag) => `${tag}:not(:disabled)`),
  '[contenteditable]:not([contenteditable="false"])',
].join(", ");

export function pressDown(target: Element, focus: HTMLElement | null): void {
  act(() => {
    target.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    const focused = document.activeElement;
    if (focus !== null) focus.focus();
    else if (focused instanceof HTMLElement) focused.blur();
  });
}

export function afterTask(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  return promise;
}

export function rowsRoot(): Element {
  const root = screen.getByTestId("inbox-list").firstElementChild;
  if (root === null) throw new Error("the list has no rows' root");
  return root;
}

/** The pointer travelling over the Inbox's list, as its motion hold hears it (`useMotionHold`): a
 *  move over the list of its rows, on no row. The hold keeps the read the list drew meanwhile. */
export function travel(): void {
  const items = screen.getByTestId("inbox-list").querySelector("ul");
  if (items === null) throw new Error("the list draws no rows");
  fireEvent.pointerMove(items);
}

/** The pointer leaving that list, so its motion hold adopts the read it was holding back. */
export function rest(): void {
  fireEvent.pointerLeave(rowsRoot());
}
