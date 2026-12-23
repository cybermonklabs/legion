import { beforeAll, expect, spyOn, test } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the Inbox motion hold reads bare pointermove and pointerleave.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ApiError, api } from "../api/client";
import type { Comment, InboxRow } from "../api/types";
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

/** How many rows the list holds as X is sent: X alone (`one row`), or X and the other row Y
 *  (`two rows`). */
export type OwnSendSize = "one row" | "two rows";

/** An own Send on row X, alone in the list or beside the other row Y (`size`), its write held
 *  until `land` answers it or `refuse` refuses it: an own Answer on the ask X, whose write takes X
 *  out of the Inbox, or an own Reply on X, the thread of an answered ask, which Dispatch keeps in
 *  the Inbox. `layout` is where it is sent from: the reading column beside the list from the split
 *  width (`column`), or the reading view a pick of X opens in the list's place below it (`view`).
 *  The case puts up its own `getInbox` and `listMyReplies` from what Dispatch lists at first
 *  (`asks`, `threads`; `withoutX` once X has left) before `render` draws the Inbox inside the page's
 *  `main` (`renderInbox`). `pickAndSend` waits for the rows, picks X, sends and answers the rows
 *  listed before that pick. `restore` unmounts the Inbox first. */
export function heldOwnSend(
  send: "Answer" | "Reply",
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
    answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "Ship it.", user: "bob" },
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
      if (send === "Answer") {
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
    threads: send === "Reply" ? [thread] : [],
    user,
    withoutX,
  };
}
/** A step of the reader's after an own Send from row X in the reading column or view, its write
 *  held: a pick of the other row Y; a way back to X, a pick of its row or Escape from its pane;
 *  below the split width, Back to the Inbox list from X's view (`Back`); a live read that leaves
 *  X out; and the write's answer, at which the server drops nothing itself (`land`), or whose
 *  read-back leaves X out as the server's own dismissal at the write does (`land dropping X`), or
 *  whose read-back is held (`answer`) until it answers without X (`read-back dropping X`). */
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

/** A step after an own Send that no table's order takes, only rows of their own: the write's
 *  refusal before it answers (`refuse`), `j` with the focus in the column, which steps it on to Y,
 *  and a live read that leaves Y out, another session having withdrawn it (`Y withdrawn`). */
type OwnSendRowStep = "refuse" | "j" | "Y withdrawn";

/** Whether `step` brings a read that leaves X out. */
function readDropsX(step: OwnSendStep | OwnSendRowStep): boolean {
  return step === "read" || step === "land dropping X" || step === "read-back dropping X";
}

/** What the rules say a step of an order leaves (`ownSendListing`), for a way back to X what the
 *  reader does at it, for a read taken in after a press where that press goes down, and whether
 *  the reader's hand is where their own press between the rows put it. */
interface OwnSendAfter {
  /** Whether the list holds X, or `"either"` where the rules allow both: X the only row, under the
   *  reader's hand at a read once the write has answered (`ownSendListing`). */
  readonly listed: boolean | "either";
  /** For a way back to X, what the reader does: `"taken"`, they come back to X's row; `"nothing"`,
   *  they press Escape in X's column once X's row has gone, which finds no row to go back to and
   *  does nothing; `"no input"`, the way back is none the reader can make, so they press nothing.
   *  Each of the last two leaves the focus where it was and the list as it was. Absent for every
   *  other step. */
  readonly back?: "taken" | "nothing" | "no input";
  /** For a read the list takes in after a press (`after a press`), where the press goes down
   *  (`pressOverList`): `"on a row"`, on the row that holds the focus; `"between rows"`, on the
   *  rows' root. Absent for every step with no press. */
  readonly press?: "on a row" | "between rows";
  /** Whether the reader's hand is on the press's own spot, where their own press between the rows
   *  put the focus (`pressOverList`), and no step of theirs has moved it since: a pick, or a way
   *  back to X's row. */
  readonly atPress: boolean;
}

/** What the rules say each step of `order` leaves with the list of `size`, sent from X's reading
 *  column or view (`layout`) and its reads taken in by `timing`, or null for an order in which the
 *  read-back answers before the write it reads back. Before the read the list holds X. At the
 *  read, X leaves while the column or the reading view shows it; while it shows Y, or nothing
 *  once Back has closed X's reading view, the list keeps X past the read, and from then on until
 *  the write answers, whichever row the reader picks. Once the write has answered and the read has
 *  left X out, X is gone, but for the hand rule beside the read: the reader's hand keeps X where
 *  its band holds another row, and with X the only row the rules allow either outcome (`"either"`):
 *  the hand keeps X, or X leaves with its band. The first read after the write's answer, its
 *  read-back, leaves X out whoever's hand is on it. The reader's hand is where their focus is: the
 *  pane, or the row they came to; a pick of Y puts it on Y's row and the column on Y. A pick of X
 *  comes back to X's row while the list holds it; with the row gone there is nothing to click.
 *  Escape comes back to X's row only from X's pane, while the list holds the row. From the pane
 *  with the row gone and the write out, the column still shows X (`ownSendHeld`), and Escape finds
 *  no row to go back to. Elsewhere Escape is no way back to X, so the reader presses nothing: with
 *  the write answered and the row gone the column shows Y, whose row Escape would come back to,
 *  with the hand on Y's row Escape would clear the focus, and from the spot a press between the
 *  rows put the hand on, it has no row or column to go back from. Back comes before every read
 *  that leaves X out, so the list holds X then: it closes the view, which then shows nothing, and
 *  the return to the list puts the reader's hand on X's row. After a press (`after a press`), the
 *  list takes in every read but the answer whose read-back it holds (`answer`) after a press of
 *  the reader's, made while the list is in sight, beside the column or once Back has closed the
 *  view, and holds a row (`press`): on the row the hand is on, Y's, or X's while the list holds
 *  it, where the hand stays; else between the rows, which takes the hand off the pane, or off
 *  wherever the focus went as X's row left, and puts it on the press's own spot, where
 *  `pressOverList` says that press puts the focus (`atPress`). */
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
    // The press goes down before the step's read answers, on the list as the last step left it.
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
      // A write answered first, its read-back still listing X, left X a plain row: a hand keeps it
      // where its band holds another row, and with X the only row either outcome stands.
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

/** The ways the write's answer and the reads around it go, each mixed in with the reader's steps:
 *  a live read and a write's answer at which the server drops nothing itself, a write's answer
 *  whose read-back is the read that leaves X out, and that read-back held past the answer. */
const OWN_SEND_ENDS = [
  ["read", "land"],
  ["land dropping X"],
  ["answer", "read-back dropping X"],
] as const satisfies readonly (readonly OwnSendStep[])[];

/** Both sizes of the list as X is sent (`OwnSendSize`). */
export const OWN_SEND_SIZES = ["one row", "two rows"] as const satisfies readonly OwnSendSize[];

/** How a table of own Sends has the list take in each read: as it settles (`at once`); by a commit
 *  after it settled, the pointer travelling over the list meanwhile, the motion hold keeping the
 *  old rows until the pointer leaves (`later`, `travelOverList`); or by a commit a task after the
 *  reader lets go of a press they made on the list during that travel and held until the read
 *  settled, the hold keeping the old rows through the press (`after a press`, `pressOverList`,
 *  which says where that press goes down and where it puts the focus). */
type OwnSendTiming = "at once" | "later" | "after a press";

/** Every timing of the list's reads (`OwnSendTiming`). */
export const OWN_SEND_TIMINGS = [
  "at once",
  "later",
  "after a press",
] as const satisfies readonly OwnSendTiming[];

/** Holds the list's reads as `timing` says (`OwnSendTiming`), from before a read answers: by
 *  nothing (`at once`), by the pointer's travel over the list (`later`, `travelOverList`), or by a
 *  press during that travel (`after a press`, `pressOverList`). Answers the call that ends the
 *  hold, or null where nothing holds them. */
export async function holdListReads(
  timing: OwnSendTiming,
  queryClient: QueryClient
): Promise<(() => Promise<void>) | null> {
  if (timing === "at once") return null;
  return timing === "later" ? travelOverList() : pressOverList(queryClient);
}

/** An order's case for a table of own Sends: the Send, the list's size as X is sent, how its reads
 *  are adopted, the order's title, the order, and what the rules say each step leaves
 *  (`ownSendListing`, from X's reading column or view as `layout` says); none for an order the
 *  rules exclude, nor for an order that picks Y where X is the only row. */
function ownSendCase(
  send: "Answer",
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

/** Every order of the reader's steps beside the column, each way back to X, with a pick of Y and
 *  without one, with what the rules say each step leaves (`ownSendListing`), for an own Answer,
 *  the own Send whose write takes its row out of the Inbox (an own Reply keeps its row), with each
 *  end of `OWN_SEND_ENDS`, X the only row or beside Y (`OWN_SEND_SIZES`): an order that picks Y
 *  runs only beside Y. Each order runs with each timing of `OWN_SEND_TIMINGS`: each read adopted as
 *  it settles (`at once`); adopted by a commit after it settled (`later`), the motion hold keeping
 *  the old rows meanwhile; and adopted a task after the reader lets go of a press they made on the
 *  list during that travel (`after a press`), the hold keeping the old rows through the press.
 *  That press goes down, and puts the focus, where `pressOverList` says (`OwnSendAfter.press`),
 *  and the focus stays there until the reader's next step moves it (`ownSendThrough`). */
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

/** Register one timing of the send-order matrix in this file's worker. */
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

/** Every order of the reader's steps below the split width, where X is sent from its view, with
 *  what the rules say each step leaves (`ownSendListing`), for an own Answer, with each end of
 *  `OWN_SEND_ENDS`, X the only row or beside Y (`OWN_SEND_SIZES`): the reader stays in the view,
 *  or presses Back to the Inbox list before every read that leaves X out. A read adopted later or
 *  after a press (`ownSendOrders`) needs the pointer on the list, which the view hides, so only
 *  the orders with Back run with those timings, the pointer travelling over the list, and pressing
 *  the row that holds the focus, once the reader is back on it. */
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

/** The motion hold's settle time, `useMotionHold`'s default `settleMs`: a timer of this length that
 *  a pointer move over the list sets is the hold's own. */
const MOTION_HOLD_SETTLE_MS = 400;

/** The pointer travelling over the list, inside the rows' own root, until the returned call leaves
 *  it. Its one move arms the motion hold (`useMotionHold`), and the test holds the settle timer
 *  that move sets in place of the clock: that timer never runs, so the hold keeps the rows it drew
 *  however long a step takes, under any load, and takes in the read it kept exactly when the
 *  returned call leaves the list. Only the timers of the settle time that the move itself sets are
 *  held; every other timer stays real. No interval runs, so nothing is left to clear. */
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
      // An id no real timer has, so the hold's own clear of it clears nothing else.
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

/** The pointer pressed on the list during its travel (`travelOverList`), held down until the
 *  returned call lets it go. A press made while the pointer travels keeps the list's read until
 *  after `pointerup` (`useMotionHold`): the hold keeps the rows it drew while the press is held,
 *  however long, and takes in the read it kept a task after the window's `pointerup`. The press
 *  goes down where the travelling pointer is, on the list, and moves the focus as a mouse press
 *  does (`pressDown`): onto the element it goes down on, or the nearest one around it, that takes
 *  the focus (`PRESS_FOCUSABLE`). Where the focus is on a row or on a control in one, inside the
 *  rows' own root (`rowsRoot`), it goes down on that element, and the focus stays on it. Anywhere
 *  else, in the reading column, the reading view or the page around the list, it goes down on
 *  that root, between the rows, a spot that takes no focus, so the focus moves onto the list
 *  where a hand-off has given the list a stop of its own (`focusOwnStop`), else onto the page's
 *  `main`, which the app draws around the Inbox (`renderInbox`'s `main`), and onto the body only
 *  where neither takes it. It selects nothing and opens nothing: the pointer moves on before it
 *  lets go, so the returned call lets go with the window's `pointerup` and no click, waits for
 *  the hold's task and for the reads to settle (`queryClient`), and then leaves the list. Like any
 *  press of the reader's off the control of a press still armed, it ends that press
 *  (`focus-place.ts`); a press on that control, an own Send that holds the focus, keeps it live. */
export async function pressOverList(queryClient: QueryClient): Promise<() => Promise<void>> {
  const leave = await travelOverList();
  const root = rowsRoot();
  const focused = document.activeElement;
  const pressed = focused !== null && root.contains(focused) ? focused : root;
  pressDown(pressed, pressed.closest<HTMLElement>(PRESS_FOCUSABLE));
  return async () => {
    await act(async () => {
      window.dispatchEvent(new PointerEvent("pointerup"));
      // The hold's own `setTimeout(…, 0)`, queued at that release, runs before this task does.
      await afterTask();
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await afterFrameAndTasks();
    await leave();
  };
}

/** Whether the loss at step `at` of `order` is the reader's (`focusEmptyList`), after an own
 *  `send`. A Reply keeps its row, so every loss after one comes from another write, such as
 *  another tab's Dismiss of its thread, or from its refusal. An Answer's record stays armed from
 *  the press until the first read after its write is adopted or the write is refused, so every
 *  loss after an Answer is theirs but one at a live read once the write has answered with the
 *  server dropping nothing (`land`), at the refusal, and at another session's withdrawal of Y
 *  (`components/focus-place.ts`'s doc has the rule). */
function readerLoss(
  send: "Answer" | "Reply",
  order: readonly (OwnSendStep | OwnSendRowStep)[],
  at: number
): boolean {
  if (send === "Reply") return false;
  const step = order[at];
  if (step === "refuse" || step === "Y withdrawn") return false;
  return step !== "read" || !order.slice(0, at).includes("land");
}

/** Runs `order` after an own `send` from X's reading column or view (`heldOwnSend` in `layout`,
 *  with the list of `size`, inside the page's `main`), each read adopted as `timing` says
 *  (`OwnSendTiming`), and holds the page after every step to the rules: the list holds X where
 *  `expected` says, each press goes down where it says (`OwnSendAfter.press`), and the focus is off
 *  the body, but where the reader's own press between the rows put it, from that press until a step
 *  of theirs moves it (`pressOverList`, `OwnSendAfter.atPress`), and on the body, nothing moved or
 *  scrolled at that step, from a loss none of the reader's (`readerLoss`). A loss is the step that
 *  leaves X, the only row, no row and no column or view stop, after which a loss of the reader's
 *  has the focus on the list's own stop; beside Y, the step that last took the row the column or
 *  view showed away from the focus in it (`paneLostAt`); and the step that took X's row away from
 *  the focus on that row (`rowLostAt`). Where the rules allow either outcome (`"either"`), X stays
 *  listed with the focus on its row, or X leaves at that step with no column or view stop left, a
 *  loss none of the reader's (`components/focus-place.ts`'s doc has the rule). */
export async function ownSendThrough(
  layout: "column" | "view",
  size: OwnSendSize,
  send: "Answer" | "Reply",
  timing: OwnSendTiming,
  order: readonly (OwnSendStep | OwnSendRowStep)[],
  expected: readonly OwnSendAfter[]
): Promise<void> {
  const own = heldOwnSend(send, layout, size);
  const { sent, user } = own;
  let served = own.asks;
  let threadRows = own.threads;
  /** Whether the list is in sight, where the pointer can travel over its rows: beside the column,
   *  and below the split width once Back has closed the reading view. */
  let listShown = layout === "column";
  /** The reads the write's answer brings, held from `answer` to `read-back dropping X`. */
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
  /** The row the reading column or view shows, as the page's address names it (`item`), or
   *  undefined where neither is drawn. */
  const paneShows = (): string | undefined =>
    screen.queryByTestId("inbox-pane") === null
      ? undefined
      : (new URLSearchParams(address().split("?")[1]).get("item") ?? undefined);
  try {
    await own.pickAndSend();
    expect(screen.getByTestId("inbox-pane").contains(document.activeElement)).toBe(true);

    /** The step that left X the only row no row and no column or view stop, once one has. */
    let lostAt: number | undefined;
    /** Where the reader's last press between the rows put the focus (`pressOverList`). */
    let pressSpot: Element | null = null;
    /** Beside Y, the step that last took away, from the focus in the column or reading view, the
     *  row it showed as the step began (`paneShows`): X's, or Y's once `j` has stepped the column
     *  on to it. A pick, Escape or Back puts the focus on a row itself and takes none; a pick of Y
     *  clears it. */
    let paneLostAt: number | undefined;
    /** The step that took X's row away from the focus on that row, until a pick of Y puts the
     *  focus on Y's row. */
    let rowLostAt: number | undefined;
    for (const [at, step] of order.entries()) {
      const after = order.slice(0, at + 1).join(", ");
      const back = expected[at]?.back;
      /** Where the step's press went down, as the focus it left says (`pressOverList`). */
      let pressed: OwnSendAfter["press"];
      /** What the page has moved before the step, its focuses up to the end of the step's press
       *  where it has one: the focus that press moves is the reader's own. */
      const before = {
        focused: moves.focused.length,
        scrolled: moves.scrolled.length,
        scrollY: window.scrollY,
      };
      /** Whether the focus is in the column or reading view as the step starts, whichever row it
       *  shows, and the row it shows then. */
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
        // The server leaves X out from a live read on, and from the answer of a write it
        // dismissed X at: the reads after it read it so. Another session's withdrawal of Y leaves
        // Y out of the reads from then on.
        if (readDropsX(step)) {
          served = own.withoutX;
          threadRows = [];
        } else if (step === "Y withdrawn") {
          served = served.filter((row) => row.id !== own.next.id);
        }
        // A read adopted later: the pointer travels over the list from before the read answers
        // until it has settled, and then leaves the list. A read adopted after a press: the
        // pointer presses the list during that travel, on the row that holds the focus, else
        // between the rows, and holds the press until the read has settled, then lets go, and the
        // list takes the read in a task after that release, before the pointer leaves. A list
        // that draws no row, once X the only row has left, holds nothing back, so its read is
        // adopted at once. `answer` holds its read-back, which answers at `read-back dropping X`.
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
      // The focus is where the reader's own press between the rows put it, from that press until
      // they move it, else on the body from a loss none of the reader's on, and in either nothing
      // moves it or scrolls.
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
        // Where the rules allow either outcome, X kept has the focus on its row, and X gone leaves
        // no column or view stop at this very step.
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

/** What a pointer press focuses, at the spot it goes down on or the nearest element around that
 *  spot that matches: an element given a `tabindex`, or one an engine focuses of itself, a link, a
 *  disclosure's summary, a form control that is not disabled or an editable element. */
export const PRESS_FOCUSABLE = [
  "[tabindex]",
  "a[href]",
  "details > summary:first-of-type",
  ...["button", "input", "select", "textarea"].map((tag) => `${tag}:not(:disabled)`),
  '[contenteditable]:not([contenteditable="false"])',
].join(", ");

/** A pointer's press going down on `target` as an engine sends it: its `pointerdown` and the focus
 *  it moves, onto `focus`, or off what holds it onto the body where `focus` is null. */
export function pressDown(target: Element, focus: HTMLElement | null): void {
  act(() => {
    target.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    const focused = document.activeElement;
    if (focus !== null) focus.focus();
    else if (focused instanceof HTMLElement) focused.blur();
  });
}

/** Resolves after a task, once a `setTimeout(…, 0)` queued before it has run. */
export function afterTask(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  return promise;
}

/** The rows' own root inside the Inbox's list, which the motion hold hears the pointer on
 *  (`useMotionHold`). */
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
