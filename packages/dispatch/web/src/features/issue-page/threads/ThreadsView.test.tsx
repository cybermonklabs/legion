import { describe, expect, spyOn, test } from "bun:test";
import type { CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, getConfig, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { answerRequests } from "../../../__tests__/network";
import { dashboardRepliesQuery } from "../../dashboard/useWaitingItems";
import * as readersPlace from "../../doc/readers-place";
import { userPreferenceStorageKey } from "../../shell/userPreference";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  PRESET_NAMES,
  THREADS_WORDS,
} from "../page-words";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentsBareBody from "./fixtures/comments-bare.json";
import commentsInBody from "./fixtures/comments-in.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneAuthorBody from "./fixtures/messages-none-author.json";
import type { EntryFocus } from "./thread-address";
import { routePagesQuery, threadEventsQuery } from "./thread-reads";
import {
  answerThreads,
  drawThreads,
  KEY,
  stubColumn,
  stubWindow,
  threadsAt,
} from "./threads-view-fixture";

/**
 * The Threads view over the server's answers captured at the stack base (`fixtures/README.md`),
 * with a query client: the widths (dispatch://INFRA-6935, content LS-4, sections 14 and 15) and
 * load, failure, an older build and empty.
 */

/** The newest thread of All's first pages, the reader's comment: a record a page holds. */
const FIRST = (commentsInBody as unknown as CommentThreadPage).threads?.[0]?.comment.id ?? "";

/** A message thread of All's first pages with four replies: the reader's question, which the
 *  planner answers. The record folds its two oldest replies and shows its two newest. */
const MESSAGES = (messagesInBody as unknown as MessageThreadPage).threads ?? [];
const QUESTION = MESSAGES.find((row) => row.message.body.startsWith("Can the list show"));

/** The window the cases draw at, which the view's stage asks its media queries of. */
const DESKTOP_WIDTH = 1440;

/** The columns the page leaves Threads at R1's widths (content section 15): 968 px at 1440 px
 *  beside the Issue properties, under the split's 1,304 px; 2,088 px at 2560 px and 3,368 px at
 *  3840 px, from it. */
const ONE_COLUMN = 968;
const SPLIT = 2088;
const WIDEST = 3368;

const listPath = `${threadsAt()}?choice=all`;
const recordPath = threadsAt(FIRST);

const list = () => document.querySelector("[data-thread-list]");
const main = () => document.querySelector<HTMLElement>("[data-thread-main]");
const record = () => document.querySelector("[data-thread-record]");
const rows = () => [...document.querySelectorAll<HTMLElement>("[data-thread-row]")];
const rowIds = () => rows().map((row) => row.getAttribute("data-thread-row") ?? "");
const marked = () =>
  rows()
    .filter((row) => row.getAttribute("aria-current") === "true")
    .map((row) => row.getAttribute("data-thread-row"));
const strip = (name: string) => screen.queryByRole("button", { name });
const divider = () => screen.queryByRole("separator", { name: THREADS_WORDS.divider });

/** Threads at `path` in a column `width` px wide, every read answered. */
function drawIn(width: number, path: string) {
  const window = stubWindow(DESKTOP_WIDTH);
  const column = stubColumn(width);
  answerThreads();
  const drawn = drawThreads(path);
  return {
    ...drawn,
    column,
    done(): void {
      drawn.done();
      column.restore();
      window.restore();
    },
  };
}

describe("the widths (content LS-4, sections 14 and 15)", () => {
  test("with nothing open the list takes the whole column at every width, with no record column and no line beside it", async () => {
    for (const width of [ONE_COLUMN, SPLIT]) {
      const drawn = drawIn(width, listPath);
      try {
        await waitFor(() => expect(rows().length, `the list draws no row at ${width} px`).toBe(20));
        expect(main(), `a record column stands with nothing open at ${width} px`).toBeNull();
        expect(divider(), `a divider stands with nothing open at ${width} px`).toBeNull();
        expect(strip(THREADS_WORDS.back_to_list)).toBeNull();
      } finally {
        drawn.done();
      }
    }
  });

  test("under a 1,304 px column a record opens in the list's place under Back to the list, Previous thread and Next thread, which step through the list's page", async () => {
    const drawn = drawIn(ONE_COLUMN, listPath);
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rows().length).toBe(20));
      const [first = "", second = ""] = rowIds();
      const row = rows()[0];
      if (row === undefined) throw new Error("The list draws no row.");
      await user.click(within(row).getByRole("link"));
      await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", first));
      expect(list(), "the list stands beside the record in one column").toBeNull();
      expect(divider()).toBeNull();
      expect(
        strip(THREADS_WORDS.previous_thread),
        "a step before the page's first row is offered"
      ).toHaveAttribute("aria-disabled", "true");
      const next = strip(THREADS_WORDS.next_thread);
      expect(next).toHaveAttribute("aria-disabled", "false");
      if (next !== null) await user.click(next);
      await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", second));
      expect(drawn.address()).toBe(threadsAt(second));
      const previous = strip(THREADS_WORDS.previous_thread);
      if (previous !== null) await user.click(previous);
      await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", first));
      expect(drawn.address()).toBe(threadsAt(first));
    } finally {
      drawn.done();
    }
  });

  test("under a 1,304 px column Back to the list returns to the list with the record's row marked", async () => {
    const drawn = drawIn(ONE_COLUMN, recordPath);
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(record(), "no record opened in one column").not.toBeNull());
      expect(list()).toBeNull();
      const back = strip(THREADS_WORDS.back_to_list);
      expect(back, "an opened record draws no control back to the list").not.toBeNull();
      if (back !== null) await user.click(back);
      await waitFor(() => expect(rows().length, "the list did not return").toBe(20));
      expect(drawn.address()).toBe(threadsAt());
      expect(record(), "the record stays open once the list returns").toBeNull();
      expect(marked(), "the record's row is not marked").toEqual([FIRST]);
    } finally {
      drawn.done();
    }
  });

  test("under a 1,304 px column the list comes back at the page's scroll it had, given back once its rows stand at the width the list measured (content PH-4)", async () => {
    // A column under the split's 1,304 px whose list is measured 1,290 px wide, so its rows take
    // the age column of a list 1,280 px wide or more (`w-56`) once the list has measured itself,
    // and draw without it before. happy-dom answers neither the list's width nor a canvas.
    const width = 1290;
    const drawn = drawIn(width, listPath);
    const canvas = spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(
      () => ({ font: "", measureText: (text: string) => ({ width: text.length * 7 }) }) as never
    );
    // The view stands 200 px down the page, under the issue's head, so its top on the screen is
    // that less the page's scroll: a list scrolled 640 px puts the view's top above the window.
    const header = document.createElement("header");
    header.setAttribute("data-issue-header", "");
    header.setAttribute("data-condensed", "false");
    const identity = document.createElement("div");
    identity.setAttribute("data-identity-block", "");
    header.append(identity);
    document.body.prepend(header);
    let headerLayoutPending = false;
    let scrolled = 0;
    const viewTop = 200;
    const box = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      if (this === identity) {
        if (headerLayoutPending) {
          headerLayoutPending = false;
          if (document.documentElement.style.overflowAnchor !== "none") scrolled -= 26;
        }
        return new DOMRect(0, 0, width, header.getAttribute("data-condensed") === "true" ? 40 : 66);
      }
      if (this.matches(`section[aria-label="${PRESET_NAMES.threads}"]`)) {
        return new DOMRect(0, viewTop - scrolled, 0, 0);
      }
      return new DOMRect(0, 0, this.hasAttribute("data-thread-list") ? width : 0, 0);
    });
    const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
    const scrollTo = window.scrollTo;
    // Each scroll the view gives the page, with whether its rows stood at the measured width.
    const given: { readonly top: number; readonly measured: boolean }[] = [];
    Object.defineProperty(window, "scrollY", { configurable: true, get: () => scrolled });
    window.scrollTo = ((options?: ScrollToOptions) => {
      scrolled = options?.top ?? 0;
      given.push({
        measured: document.querySelector("[data-thread-row] .w-56") !== null,
        top: scrolled,
      });
    }) as typeof window.scrollTo;
    const user = userEvent.setup();
    try {
      // The list draws again under the measuring spies, as a list comes back over a record.
      drawn.go(recordPath);
      await waitFor(() => expect(record()).not.toBeNull());
      drawn.go(listPath);
      await waitFor(() => expect(rows().length).toBe(20));
      await waitFor(() => expect(document.querySelector("[data-thread-row] .w-56")).not.toBeNull());
      // The reader scrolls the list to its sixteenth row and opens it.
      scrolled = 640;
      act(() => {
        window.dispatchEvent(new Event("scroll"));
        header.setAttribute("data-condensed", "true");
      });
      const row = rows()[15];
      if (row === undefined) throw new Error("The list draws fewer than 16 rows.");
      await user.click(within(row).getByRole("link"));
      await waitFor(() => expect(record()).not.toBeNull());
      // A record opened over a list scrolled past the view's top starts at the page's top.
      expect(
        given.map((one) => one.top),
        "the record opened away from the page's top"
      ).toEqual([0]);
      header.setAttribute("data-condensed", "false");
      given.length = 0;
      const back = strip(THREADS_WORDS.back_to_list);
      if (back === null) throw new Error("An opened record draws no Back to the list.");
      await user.click(back);
      await waitFor(() => expect(rows().length).toBe(20));
      expect(given, "the list came back at another scroll, or over rows not yet measured").toEqual([
        { measured: true, top: 640 },
      ]);
      await act(async () => {
        const drawn = Promise.withResolvers<void>();
        requestAnimationFrame(() => requestAnimationFrame(() => drawn.resolve()));
        await drawn.promise;
      });
      // The header's scroll-priority render can commit after both frames of the restore's own
      // rendering update. The restore keeps the browser's own anchoring off until that commit has
      // been laid out, so the header's new height leaves the page at the place it gave back.
      expect(document.documentElement.style.overflowAnchor).toBe("none");
      headerLayoutPending = true;
      act(() => header.setAttribute("data-condensed", "true"));
      await waitFor(() => expect(document.documentElement.style.overflowAnchor).toBe(""));
      identity.getBoundingClientRect();
      expect(scrolled, "native anchoring moved the restored page after the header changed").toBe(
        640
      );
      expect(document.documentElement.style.overflowAnchor).toBe("");
    } finally {
      window.scrollTo = scrollTo;
      if (scrollY === undefined) Reflect.deleteProperty(window, "scrollY");
      else Object.defineProperty(window, "scrollY", scrollY);
      box.mockRestore();
      canvas.mockRestore();
      drawn.done();
      header.remove();
    }
  });

  test("under a 1,304 px column the strip stays under what stays of the page with its rule: Back to the list with its mark at its left, then each step's mark with its words, named by them", async () => {
    const drawn = drawIn(ONE_COLUMN, recordPath);
    try {
      await waitFor(() => expect(record()).not.toBeNull());
      const band = document.querySelector<HTMLElement>("[data-thread-strip]");
      if (band === null) throw new Error("An opened record draws no strip.");
      // Pinned at the larger of the band's and the view row's heights, never their sum, which
      // let the card's head show above the strip on a phone; over the card, with its rule.
      expect(band).toHaveClass(
        "sticky",
        "top-[max(var(--issue-identity-height,0px),var(--issue-view-row-height,0px))]",
        "z-[5]",
        "border-b"
      );
      expect(band.compareDocumentPosition(record() as Node)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
      const controls = within(band).getAllByRole("button");
      expect(
        controls.map((control) => control.getAttribute("aria-label") ?? control.textContent)
      ).toEqual([
        THREADS_WORDS.back_to_list,
        THREADS_WORDS.previous_thread,
        THREADS_WORDS.next_thread,
      ]);
      for (const control of controls) {
        // The mark leads each control: Back's in the kind mark's 20 px slot, each step's alone.
        const lead = control.firstElementChild;
        const mark = lead?.tagName.toLowerCase() === "svg" ? lead : lead?.firstElementChild;
        expect(mark?.tagName.toLowerCase(), "a strip control draws no mark").toBe("svg");
      }
      // A spacer stands between Back to the list and the steps, so the steps end the line.
      expect(controls[0]?.nextElementSibling).toHaveClass("flex-1");
      for (const step of controls.slice(1)) {
        // The words beside the mark from 768 px; the mark alone on a phone, the words its name.
        expect(step.querySelector("span")).toHaveClass("max-md:sr-only");
        expect(step).toHaveClass("max-md:w-9");
      }
      expect(strip(THREADS_WORDS.previous_thread)).toBe(controls[1] ?? null);
      expect(strip(THREADS_WORDS.next_thread)).toBe(controls[2] ?? null);
      // An entry's Reply carries its mark beside its word, the mark alone on a phone.
      const reply = within(record() as HTMLElement).getAllByRole("button", {
        name: CONTROL_LABELS.reply,
      })[0];
      expect(reply?.firstElementChild?.tagName.toLowerCase()).toBe("svg");
      expect(reply?.querySelector("span")).toHaveClass("max-md:sr-only");
    } finally {
      drawn.done();
    }
  });

  test("from a 1,304 px column the record stands beside the list, split by Threads' divider at its default: 904 px, or a third of a wider column", async () => {
    const drawn = drawIn(SPLIT, recordPath);
    try {
      await waitFor(() => expect(record(), "no record opened in the split").not.toBeNull());
      expect(list(), "the list leaves when a record opens in the split").not.toBeNull();
      expect(main()?.contains(record()), "the record is not in the record column").toBe(true);
      expect(main()).toHaveAttribute("id", "threads-record");
      const line = divider();
      expect(line, "no divider stands between the list and the record").not.toBeNull();
      expect(line).toHaveAttribute("aria-controls", "threads-record");
      expect(line).toHaveAttribute("aria-valuemin", "632");
      expect(line).toHaveAttribute("aria-valuenow", "904");
      expect(strip(THREADS_WORDS.back_to_list), "the strip stands in the split").toBeNull();
      await waitFor(() => expect(marked(), "the record's row is not marked").toEqual([FIRST]));
      drawn.column.resize(WIDEST);
      expect(divider()).toHaveAttribute("aria-valuenow", String(Math.round(WIDEST / 3)));
    } finally {
      drawn.done();
    }
  });

  test("opening a record in the split leaves the outer page still before the split's height is measured", async () => {
    const widths = stubWindow(2560);
    const column = stubColumn(SPLIT);
    answerThreads();
    // The first split commit has its scroll ownership but no constrained height yet.
    // Its content fits its own column, while nearest placement in the window would move it.
    const sheet = document.createElement("style");
    sheet.textContent = "[data-thread-main] { overflow-y: auto; }";
    document.head.append(sheet);
    const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      return this.matches("[data-thread-record], [data-thread-main]")
        ? new DOMRect(0, 100, 1166, 1800)
        : new DOMRect();
    });
    const rects = spyOn(Element.prototype, "getClientRects").mockImplementation(function (
      this: Element
    ) {
      const boxes = this.hasAttribute("data-thread-record") ? [this.getBoundingClientRect()] : [];
      return boxes as unknown as DOMRectList;
    });
    const clientHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
    const scrollHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
    Object.defineProperty(HTMLElement.prototype, "clientHeight", {
      configurable: true,
      get(this: HTMLElement) {
        return this.hasAttribute("data-thread-main") ? 1800 : 0;
      },
    });
    Object.defineProperty(HTMLElement.prototype, "scrollHeight", {
      configurable: true,
      get(this: HTMLElement) {
        return this.hasAttribute("data-thread-main") ? 1800 : 0;
      },
    });
    const by = spyOn(window, "scrollBy").mockImplementation(() => {});
    const to = spyOn(window, "scrollTo").mockImplementation(() => {});
    const drawn = drawThreads(listPath);
    try {
      await waitFor(() => expect(rows()).toHaveLength(20));
      drawn.go(recordPath);
      await waitFor(() => expect(record()).not.toBeNull());
      expect(main()).toHaveAttribute("id", "threads-record");
      expect(by, "opening the split scrolled the outer page").not.toHaveBeenCalled();
      expect(to, "opening the split reset the outer page").not.toHaveBeenCalled();
    } finally {
      drawn.done();
      by.mockRestore();
      to.mockRestore();
      rects.mockRestore();
      rect.mockRestore();
      if (clientHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
      else Object.defineProperty(HTMLElement.prototype, "clientHeight", clientHeight);
      if (scrollHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "scrollHeight");
      else Object.defineProperty(HTMLElement.prototype, "scrollHeight", scrollHeight);
      sheet.remove();
      column.restore();
      widths.restore();
    }
  });

  test("an entry the address focuses in the split takes the focus with no scroll, and the record's own column brings it in once the column has its height, once for each opening: not again across 1,304 px and back, and again once Back and then Forward open the record anew, leaving the page where it is", async () => {
    const widths = stubWindow(2560);
    const column = stubColumn(SPLIT);
    answerThreads();
    const sheet = document.createElement("style");
    sheet.textContent = "[data-thread-main] { overflow-y: auto; }";
    document.head.append(sheet);
    // The focused entry stands 2,600 px down the window: inside the column's whole content while
    // the split has no height yet, and below its view of 1,340 px from 100 px once it has one.
    const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      if (this.matches(`[data-thread-entry="${FIRST}"]`)) return new DOMRect(0, 2600, 1166, 100);
      if (this.matches("[data-thread-main]")) return new DOMRect(0, 100, 1166, 3000);
      return new DOMRect();
    });
    const clientHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
    Object.defineProperty(HTMLElement.prototype, "clientHeight", {
      configurable: true,
      get(this: HTMLElement) {
        if (!this.hasAttribute("data-thread-main")) return 0;
        return this.parentElement?.style.height === "" ? 3000 : 1340;
      },
    });
    const moves = spyOn(readersPlace, "moveTheBox");
    const focus = spyOn(HTMLElement.prototype, "focus");
    const by = spyOn(window, "scrollBy").mockImplementation(() => {});
    const to = spyOn(window, "scrollTo").mockImplementation(() => {});
    // The moves of the record's column since the moves were last cleared, and whether one of them
    // moved the page.
    const columnMoves = () =>
      moves.mock.calls.filter(([box]) => box === main()).map(([, moved]) => moved);
    const pageMoved = () => moves.mock.calls.some(([box]) => box === null);
    const drawn = drawThreads(listPath);
    try {
      await waitFor(() => expect(rows()).toHaveLength(20));
      // The list's pages are held, so the record opens in the commit that first draws the split,
      // before the split's height is measured.
      const state: EntryFocus = { threadEntry: FIRST };
      drawn.go(recordPath, { state });
      await waitFor(() => expect(record()).not.toBeNull());
      const entry = document.querySelector(`[data-thread-entry="${FIRST}"]`);
      expect(document.activeElement, "the focused entry does not hold the focus").toBe(entry);
      expect(focus).toHaveBeenCalledWith({ preventScroll: true });
      expect(
        columnMoves(),
        "the record's column did not bring the focused entry into its view"
      ).toContain(1260);
      expect(pageMoved(), "the page around the split moved").toBe(false);
      // Across 1,304 px and back the record stays open, and its column keeps the entry's place.
      moves.mockClear();
      column.resize(ONE_COLUMN);
      column.resize(SPLIT);
      await waitFor(() => expect(rows()).toHaveLength(20));
      expect(
        columnMoves(),
        "the record's column brought the entry in again while the record stayed open"
      ).not.toContain(1260);
      expect(pageMoved(), "the page around the split moved across 1,304 px").toBe(false);
      // Back to the list, then Forward to the same address and history state: the record opens
      // anew, its entry takes the focus again, and its column brings the entry in again.
      drawn.back();
      await waitFor(() => expect(record()).toBeNull());
      moves.mockClear();
      focus.mockClear();
      drawn.forward();
      await waitFor(() => expect(record()).not.toBeNull());
      const reopened = document.querySelector(`[data-thread-entry="${FIRST}"]`);
      expect(document.activeElement, "the reopened entry does not hold the focus").toBe(reopened);
      expect(focus).toHaveBeenCalledWith({ preventScroll: true });
      expect(
        columnMoves(),
        "the record's column did not bring the entry in once Forward opened the record again"
      ).toContain(1260);
      expect(pageMoved(), "the page around the split moved on Forward").toBe(false);
      expect(by, "the page around the split scrolled").not.toHaveBeenCalled();
      expect(to, "the page around the split was put elsewhere").not.toHaveBeenCalled();
    } finally {
      drawn.done();
      to.mockRestore();
      by.mockRestore();
      focus.mockRestore();
      moves.mockRestore();
      if (clientHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
      else Object.defineProperty(HTMLElement.prototype, "clientHeight", clientHeight);
      rect.mockRestore();
      sheet.remove();
      column.restore();
      widths.restore();
    }
  });

  test("a record that stays open gives each new entry the address focuses the focus with no scroll of the page, Back's and Forward's too, and opens the fold that hides one, while a fold press, a scroll and a resize leave the fold and the caret where the reader put them", async () => {
    if (QUESTION === undefined) throw new Error("The captured messages hold no question.");
    const replies = QUESTION.replies ?? [];
    // The oldest reply is one the record folds and the newest one it shows: the case reads both
    // as the record draws them, so a capture that folded them otherwise fails it.
    const folded = replies[0]?.id ?? "";
    const shown = replies.at(-1)?.id ?? "";
    const questionPath = threadsAt(QUESTION.message.id);
    const widths = stubWindow(2560);
    const column = stubColumn(SPLIT);
    const sent = answerThreads();
    const sheet = document.createElement("style");
    sheet.textContent = "[data-thread-main] { overflow-y: auto; }";
    document.head.append(sheet);
    const focus = spyOn(HTMLElement.prototype, "focus");
    const by = spyOn(window, "scrollBy").mockImplementation(() => {});
    const to = spyOn(window, "scrollTo").mockImplementation(() => {});
    const entryOf = (id: string) => document.querySelector(`[data-thread-entry="${id}"]`);
    const drawn = drawThreads(listPath);
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rows()).toHaveLength(20));
      const first: EntryFocus = { threadEntry: shown };
      await act(async () => {
        drawn.go(questionPath, { state: first });
      });
      await waitFor(() => expect(document.activeElement).toBe(entryOf(shown)));
      const opened = document.querySelector<HTMLElement>("[data-thread-record]");
      if (opened === null) throw new Error("The question's record did not open.");
      expect(entryOf(folded), "the record opened at an entry hid its oldest reply").not.toBeNull();
      // The reader folds the earlier replies: the press keeps the focus, and the oldest reply goes.
      const fold = within(opened).getByRole("button", { name: "Show fewer replies" });
      await user.click(fold);
      expect(entryOf(folded), "the fold press left the oldest reply drawn").toBeNull();
      expect(entryOf(shown)).not.toBeNull();
      expect(document.activeElement, "the fold press gave the focus back to the entry").toBe(fold);
      // The reader writes in the box at the record's foot. A scroll, and a resize across 1,304 px
      // and back, draw the record again round the caret.
      const foot = opened.querySelector<HTMLElement>('[data-thread-box="foot"]');
      if (foot === null) throw new Error("The question's record draws no box at its foot.");
      const field = await within(foot).findByRole("textbox", { name: CONTROL_LABELS.reply });
      await user.type(field, "Kept words");
      act(() => {
        main()?.dispatchEvent(new Event("scroll"));
        window.dispatchEvent(new Event("scroll"));
      });
      column.resize(ONE_COLUMN);
      column.resize(SPLIT);
      await waitFor(() => expect(rows()).toHaveLength(20));
      expect(document.activeElement, "a scroll or a resize took the caret").toBe(field);
      expect(entryOf(folded), "a scroll or a resize opened the fold the reader closed").toBeNull();
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      const beforeReads = { ...sent };
      // A new address of the same record, at the folded reply: the fold opens and the reply takes
      // the focus with no scroll, while the record and the box's words stay.
      focus.mockClear();
      by.mockClear();
      to.mockClear();
      const second: EntryFocus = { threadEntry: folded };
      // The focus change blurs the typed field. Keep user-event's resulting change in the
      // address action's event scope.
      getConfig().eventWrapper(() => {
        drawn.go(questionPath, { state: second });
      });
      await waitFor(() => expect(document.activeElement).toBe(entryOf(folded)));
      expect(record(), "the record was drawn anew").toBe(opened);
      expect(focus).toHaveBeenCalledWith({ preventScroll: true });
      expect(fold).toHaveAttribute("aria-expanded", "true");
      expect(opened.querySelector('[data-thread-box="foot"]')).toBe(foot);
      expect(field.isConnected, "opening the fold unmounted the box at the foot").toBe(true);
      expect(field).toHaveValue("Kept words");
      const foldedEntry = entryOf(folded);
      const shownEntry = entryOf(shown);
      // Back, then Forward, move the focus between the two entries of the record that stays open.
      focus.mockClear();
      await act(async () => {
        drawn.back();
      });
      await waitFor(() => expect(document.activeElement).toBe(entryOf(shown)));
      expect(focus).toHaveBeenCalledWith({ preventScroll: true });
      expect(record(), "Back mounted the record anew").toBe(opened);
      expect(entryOf(shown), "Back mounted the shown entry anew").toBe(shownEntry);
      expect(entryOf(folded), "Back mounted the folded entry anew").toBe(foldedEntry);
      expect(entryOf(folded), "Back folded the replies again").not.toBeNull();
      await act(async () => {
        drawn.forward();
      });
      await waitFor(() => expect(document.activeElement).toBe(entryOf(folded)));
      expect(record(), "the record was drawn anew").toBe(opened);
      expect(entryOf(folded), "Forward mounted the folded entry anew").toBe(foldedEntry);
      expect(entryOf(shown), "Forward mounted the shown entry anew").toBe(shownEntry);
      expect(field.isConnected, "history unmounted the box at the foot").toBe(true);
      expect(field).toHaveValue("Kept words");
      // An entry's open reply box and draft also belong to the kept record, not to its address.
      const root = entryOf(QUESTION.message.id);
      if (!(root instanceof HTMLElement)) throw new Error("The record draws no root entry.");
      await user.click(within(root).getByRole("button", { name: CONTROL_LABELS.reply }));
      const box = opened.querySelector(`[data-thread-box="${QUESTION.message.id}"]`);
      if (!(box instanceof HTMLElement)) throw new Error("The root's reply box did not open.");
      const reply = await within(box).findByRole("textbox", { name: CONTROL_LABELS.reply });
      await user.type(reply, "Kept reply");
      getConfig().eventWrapper(() => {
        drawn.back();
      });
      await waitFor(() => expect(document.activeElement).toBe(entryOf(shown)));
      expect(record(), "changing the address mounted the record anew").toBe(opened);
      expect(opened.querySelector(`[data-thread-box="${QUESTION.message.id}"]`)).toBe(box);
      expect(reply.isConnected, "changing the address closed the reply box").toBe(true);
      expect(reply).toHaveValue("Kept reply");
      await user.click(reply);
      column.resize(WIDEST);
      expect(document.activeElement, "a rerender stole the reply box's caret").toBe(reply);
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      expect(sent, "addressed entries or incidental renders sent extra reads").toEqual(beforeReads);
      expect(by, "the page around the split scrolled").not.toHaveBeenCalled();
      expect(to, "the page around the split was put elsewhere").not.toHaveBeenCalled();
    } finally {
      drawn.done();
      to.mockRestore();
      by.mockRestore();
      focus.mockRestore();
      sheet.remove();
      column.restore();
      widths.restore();
    }
  });

  test("a double-click puts the divider back at the column's default and keeps no width, so the list follows a wider column to a third of it", async () => {
    const user = userEvent.setup();
    const drawn = drawIn(SPLIT, recordPath);
    try {
      await waitFor(() => expect(divider(), "no divider stands in the split").not.toBeNull());
      const line = divider() as HTMLElement;
      line.focus();
      await user.keyboard("{ArrowRight}");
      expect(divider()).toHaveAttribute("aria-valuenow", String(904 + 24));
      await user.dblClick(divider() as HTMLElement);
      expect(divider()).toHaveAttribute("aria-valuenow", "904");
      drawn.column.resize(WIDEST);
      expect(divider(), "the reset kept the narrower column's default").toHaveAttribute(
        "aria-valuenow",
        String(Math.round(WIDEST / 3))
      );
    } finally {
      drawn.done();
      // The reset wrote Threads' preference empty; the next file finds none kept.
      window.localStorage.removeItem(userPreferenceStorageKey("alice", "issue.threads-list-width"));
    }
  });

  test("a record open in one column stands beside the list once the column widens past 1,304 px, and alone again once it narrows", async () => {
    const drawn = drawIn(ONE_COLUMN, recordPath);
    try {
      await waitFor(() => expect(record(), "no record opened in one column").not.toBeNull());
      expect(list()).toBeNull();
      drawn.column.resize(SPLIT);
      expect(record(), "the record leaves as the column widens").toHaveAttribute(
        "data-thread-record",
        FIRST
      );
      await waitFor(() => expect(rows().length, "no list beside the record").toBe(20));
      expect(marked(), "the record's row is not marked").toEqual([FIRST]);
      expect(strip(THREADS_WORDS.back_to_list)).toBeNull();
      drawn.column.resize(ONE_COLUMN);
      expect(record(), "the record leaves as the column narrows").not.toBeNull();
      expect(list(), "the list stays beside the record in one column").toBeNull();
      expect(strip(THREADS_WORDS.back_to_list)).not.toBeNull();
    } finally {
      drawn.done();
    }
  });
});

describe("load, failure, an older build and empty", () => {
  test("while one of All's three first pages is out All draws no row, and its 20 rows once it answers", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    const asks = Promise.withResolvers<void>();
    answerThreads();
    answerRequests(
      http.get("/api/v1/issues/:key/asks", async () => {
        await asks.promise;
        return Response.json(asksThreadBody);
      })
    );
    const drawn = drawThreads(listPath);
    try {
      const { client } = drawn;
      await waitFor(() => {
        for (const queryKey of [
          routePagesQuery(KEY, { route: "comments" }, { narrowing: {}, person: "in" }).queryKey,
          routePagesQuery(KEY, { route: "messages" }, { narrowing: {}, person: "in" }).queryKey,
          threadEventsQuery(KEY).queryKey,
          dashboardRepliesQuery(KEY).queryKey,
          ["user-state"],
        ]) {
          expect(client.getQueryData(queryKey), `${JSON.stringify(queryKey)} is out`).toBeDefined();
        }
      });
      expect(rows().length, "All drew rows with the asks' page out").toBe(0);
      await act(async () => asks.resolve());
      await waitFor(() => expect(rows().length, "All drew no row once the asks answered").toBe(20));
    } finally {
      asks.resolve();
      drawn.done();
      window.restore();
    }
  });

  test("a route that fails draws the page's failed-read line with Retry, which reads that route again", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    let lost = true;
    let messageReads = 0;
    answerThreads();
    answerRequests(
      http.get("/api/v1/issues/:key/messages", ({ request }) => {
        if (new URL(request.url).searchParams.get("person") === "none") {
          return Response.json(messagesNoneAuthorBody);
        }
        messageReads += 1;
        return lost ? Response.error() : Response.json(messagesInBody);
      })
    );
    const client = signedInAsReader(
      new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
    );
    const drawn = drawThreads(listPath, { client });
    try {
      await screen.findByText(ANSWER_LINES.threads_unreadable);
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(rows().length, "All drew rows with the messages' page failed").toBe(0);
      expect(
        screen.queryByText(EMPTY_STATE_LINES.threads),
        "All drew its empty line with a read failed"
      ).toBeNull();
      const before = messageReads;
      lost = false;
      await userEvent.setup().click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() => expect(rows().length, "Retry drew no row").toBe(20));
      expect(messageReads, "Retry did not read the messages' page once more").toBe(before + 1);
      expect(screen.queryByText(ANSWER_LINES.threads_unreadable)).toBeNull();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  // Content ST-8: the line holds a Retry, since the read does not try again by itself.
  test("a build that answers a route's bare list draws the older-build sentence with a Retry, and that route is read again only by it", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    const sent = answerThreads({ comments: () => commentsBareBody });
    const drawn = drawThreads(listPath);
    try {
      await screen.findByText(ANSWER_LINES.threads_older_build);
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(rows().length, "All drew rows with an older build's answer").toBe(0);
      expect(screen.queryByText(ANSWER_LINES.threads_unreadable)).toBeNull();
      expect(sent.comments, "the older build's route was read again").toBe(1);
      const retry = screen.getByRole("button", { name: CONTROL_LABELS.retry });
      await userEvent.setup().click(retry);
      await waitFor(() => expect(sent.comments, "Retry did not read the route again").toBe(2));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(screen.getByText(ANSWER_LINES.threads_older_build)).toBeTruthy();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a choice with no row draws its empty line, and reads its route only once the reader turns it on", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    const sent = answerThreads();
    const drawn = drawThreads(listPath);
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      expect(sent.agents, "Agents read its route before the reader turned it on").toBe(0);
      const agents = screen.getByRole("button", { name: THREADS_WORDS.choices.agents });
      await userEvent.setup().click(agents);
      expect(agents).toHaveAttribute("aria-pressed", "true");
      await screen.findByText(EMPTY_STATE_LINES.threads_agents);
      expect(rows().length, "Agents drew a row of an empty page").toBe(0);
      expect(sent.agents).toBe(1);
    } finally {
      drawn.done();
      window.restore();
    }
  });
});
