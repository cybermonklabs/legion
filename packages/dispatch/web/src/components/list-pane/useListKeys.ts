import { innermostModal } from "@legion/design/ui";
import type { RefObject } from "react";
import { focusAnswerField } from "../../features/inbox/answer-place";
import { outsideAskCard } from "../../features/inbox/ask-card";
import { askCardActions, useAskCardKeys } from "../../features/inbox/ask-card-keys";
import { ROW_SELECTOR } from "../../features/inbox/inbox-row";
import { ASK_OPTION_KEYS, askOptionForKey, inOwnCard } from "../../features/inbox/option-digits";
import { PANE_DOCUMENT_LOADING_SELECTOR } from "../../features/inbox/PaneDocument";
import { PANE_READER_MOVE } from "../../features/inbox/pane-placement";
import { COPY_REF_SELECTOR } from "../../features/refs/CopyRefButton";
import {
  DIALOG_SCOPE,
  type KeyBinding,
  type KeymapScope,
  takesText,
  useKeymap,
  useKeymapScope,
} from "../../features/shell/keymap";
import { closestMatching } from "../../features/shell/roving";
import {
  defineSelectionKey,
  quotableSelection,
  quoteReplyKey,
  quoteSelection,
} from "../../features/threads/quote-reply";
import { useAddressNavigate } from "../../lib/page-address";
import type { PaneSelection } from "./pane-selection";
import { INBOX_REPLY_BOX, type ReadingViewTarget } from "./ReadingView";
import { rowPaneKeys } from "./row-pane-keys";
import type { ListRow } from "./selection-place";
import type { InboxMode } from "./useInboxLayout";
import { focusedRow, rowAround } from "./useListFocus";

export interface RowFacts {
  readonly answers: boolean;
  readonly copyOpens: boolean;
  readonly options: number;
  readonly replies: boolean;
}

export function useListKeys<Row extends ListRow>({
  active,
  answerKeysReach,
  BULK_PICKER_SELECTOR,
  bulkBarShown,
  composing,
  documentAddress,
  done,
  facts,
  focusInList,
  focusInPane,
  hand,
  handRow,
  inHand,
  keymapScope,
  keysOnShownRow,
  landOnRow,
  listRef,
  listScroller,
  mode,
  move,
  openFocused,
  openPhoneSearch,
  ownPage,
  paneIsBehind,
  paneRef,
  paneReturn,
  paneScroller,
  paneSelection,
  paneWayBack,
  phonePage,
  rowFocus,
  rowFocusPlace,
  rows,
  scroller,
  searchAvailable,
  searchField,
  searchLabel,
}: {
  active: boolean;
  answerKeysReach: "page" | "list";
  BULK_PICKER_SELECTOR: string;
  bulkBarShown: boolean;
  composing: boolean;
  documentAddress: (row: Row) => string | undefined;
  done: boolean;
  facts: (row: Row) => RowFacts;
  focusInList: () => boolean;
  focusInPane: () => boolean;
  hand: () => HTMLElement | null;
  handRow: () => Row | undefined;
  inHand: (selector: string) => HTMLElement | null;
  keymapScope: KeymapScope;
  keysOnShownRow: boolean;
  landOnRow: (id: string, target?: ReadingViewTarget) => void;
  listRef: RefObject<HTMLElement | null>;
  listScroller: RefObject<HTMLElement | null>;
  mode: InboxMode;
  move: (delta: 1 | -1, event: Event, onFocus?: (id: string) => void, deferPane?: boolean) => void;
  openFocused: (target?: ReadingViewTarget, event?: Event) => void;
  openPhoneSearch: () => void;
  ownPage: (() => string | undefined) | undefined;
  paneIsBehind: () => boolean;
  paneRef: RefObject<HTMLDivElement | null>;
  paneReturn: RefObject<string | null>;
  paneScroller: () => HTMLElement | null;
  paneSelection: PaneSelection<Row>;
  paneWayBack: () => (() => void) | null;
  phonePage: boolean;
  rowFocus: RefObject<HTMLElement | null>;
  rowFocusPlace: RefObject<number>;
  rows: () => HTMLElement[];
  scroller: RefObject<HTMLElement | null> | undefined;
  searchAvailable: () => boolean;
  searchField: () => HTMLElement | null;
  searchLabel: string;
}) {
  const handFacts = (): RowFacts | undefined => {
    const row = handRow();
    return row === undefined ? undefined : facts(row);
  };
  const focusedOptionCount = (): number => handFacts()?.options ?? 0;
  /** Where the answer keys - Enter and 1-9 - act: the selected question's own card, not the
   *  whole column. The column of a question written as a decision block draws the whole live
   *  document, and `ProofDocument` hosts an answerable card for every open block of it
   *  (`ProofDocument.tsx`), so the first `[data-ask-option]` under the column is the first open
   *  block's, which is another question than the one the reader selected. Null where the
   *  selected row has no card drawn for it: an approval, whose column is the document's
   *  version and whose answer is the Approve in its card's foot, a document whose block has not
   *  mounted its card yet, and every thread row, which asks nothing. Outside the column the
   *  keys act on the focused row, as all of them do. */
  const answerHand = () => {
    if (
      mode === "cards" &&
      document.activeElement?.matches("[data-ask-option], [data-ask-option-key]")
    ) {
      return closestMatching(document.activeElement, "[data-ask-card]");
    }
    if (!keysOnShownRow) return focusedRow();
    const id = paneSelection.selectedNow.current;
    if (id === undefined || paneIsBehind()) return null;
    return (
      paneRef.current?.querySelector<HTMLElement>(`[data-ask-card="${CSS.escape(id)}"]`) ?? null
    );
  };
  const inAnswerHand = (selector: string) => inOwnCard(answerHand(), selector);
  useKeymapScope(active ? keymapScope : null);
  // The selected question's card takes its keys first: the `ask` scope stands above the list's
  // own. The drawer is a dialog, which consults its own scope alone, so there the card's keys
  // go on the dialog's scope instead.
  const cardScope: KeymapScope = keymapScope === DIALOG_SCOPE ? keymapScope : "ask";
  useKeymapScope(active && cardScope === "ask" ? "ask" : null);
  const modalOverList = () => {
    const modal = innermostModal();
    return modal !== null && modal !== scroller?.current;
  };
  /** The card the Inbox's card keys act on: the selected question's (`answerHand`), but none
   *  while the focus is inside an ask card on a page that consults the `ask` scope, where that
   *  card's own keys act on it (`AskBody`) - so one key never has two bindings acting at once.
   *  In the drawer a card's own keys are never consulted, so the Inbox's act there, on the card
   *  holding the focus, else on the focused row's. None while the compose dialog is open, whose
   *  keys every key is (`listKeys`). */
  const cardHand = () =>
    composing
      ? null
      : cardScope === "ask"
        ? outsideAskCard()
          ? answerHand()
          : null
        : modalOverList()
          ? null
          : (closestMatching(document.activeElement, "[data-ask-card]") ?? answerHand());
  const pendingOptionAsk = () => {
    const id = paneSelection.paneId;
    const onSelectedStop =
      mode === "reading"
        ? document.activeElement === paneScroller()
        : mode === "columns" && focusedRow()?.dataset.inboxRow === id;
    return onSelectedStop &&
      !composing &&
      id !== undefined &&
      !paneIsBehind() &&
      inHand(PANE_DOCUMENT_LOADING_SELECTOR) !== null &&
      focusedOptionCount() > 0
      ? id
      : undefined;
  };
  /** Where `back` takes the reader one level out: from inside a row to the row, from a row off
   *  it, and from the reading column to the row it shows. Escape's order is inner first: this,
   *  then the selection the rows were marked with (`clear-selection`).
   *  Below 1280 px a row's reading view hides the list, so there is no row to come back to:
   *  `leave-reading` is that width's Escape, and this one stands down there. */
  const backApplies = () =>
    mode !== "reading" &&
    (rowAround(document.activeElement) !== null ||
      (mode === "columns" && focusInPane() && paneWayBack() !== null));
  /** The list's own keys. While the compose dialog is open every key is the dialog's: in the
   *  drawer this list's keys stand in the dialog scope beside the dialog's, where `j` or Escape
   *  would act on the list under it, so the list lets its keys go until the dialog closes. */
  const listKeys = (bindings: readonly KeyBinding[]): KeyBinding[] =>
    composing || !active
      ? []
      : keymapScope === DIALOG_SCOPE
        ? bindings.map((binding) => ({
            ...binding,
            when: () => !modalOverList() && binding.when?.() !== false,
          }))
        : [...bindings];
  // The card's own `1`–`9` and Enter, which act on the card the reading column or the focused
  // row shows. Below 1280 px with no row open the list's own `1`–`9` and Enter open the focused
  // row instead (`open-option`, `open-row`), so these stand down there.
  const cardLead: KeyBinding[] = [
    {
      effect: "moves nothing",
      id: "option",
      keys: ASK_OPTION_KEYS,
      label: "Pick an option",
      suppressRepeat: true,
      run: (event) => {
        const option = askOptionForKey(cardHand(), event.key);
        if (option !== null) {
          option.click();
          return;
        }
        const id = pendingOptionAsk();
        const offered = ASK_OPTION_KEYS.slice(0, focusedOptionCount() + 1);
        if (id !== undefined && offered.some((key) => key === event.key)) {
          landOnRow(id, { key: event.key, kind: "option" });
        }
      },
      when: () =>
        mode !== "list" &&
        (inOwnCard(cardHand(), "[data-ask-option]") !== null || pendingOptionAsk() !== undefined),
    },
    {
      effect: "moves the reader",
      id: "answer",
      keys: "Enter",
      label: "Put the cursor in the answer box",
      suppressRepeat: true,
      // The answer box stands in place in every ask body (`ask-body/AskBody.tsx`), the compact
      // one a decision block hosts among them, so Enter puts the caret in it.
      run: () => focusAnswerField(inAnswerHand("[data-ask-answer]")),
      // Enter is the list's key: it carries the reader from the row they are on into the
      // column's answer box. Everywhere else the key belongs to the control that holds the
      // focus - the card's own `Ask back instead` or an option inside the column, a row's owner
      // link, a band's fold, the bulk-snooze bar, a filter control - and the registry's handler
      // calls `preventDefault` for every binding that fires, so a binding that claimed the key
      // there would press nothing. It fires from a row itself, with the focus on nothing
      // (`document.body`), where a reader who has pressed no key yet stands, and from the
      // column's own focus stop, where the column's hand-off puts a focus its question took with
      // it, so the key opens the question shown next as it would from the body. `h` stands down
      // inside an ask card for the same reason (`outsideAskCard`). Below 1280 px the row is
      // hidden with the list once its view is open, and the view's scroller, where the pick
      // left the focus, stands in for it: the Inbox control beside it keeps its own Enter.
      when: () =>
        mode !== "list" &&
        (keysOnShownRow
          ? (focusedRow() !== null ||
              document.activeElement === document.body ||
              document.activeElement === paneScroller()) &&
            inAnswerHand("[data-ask-answer]") !== null
          : !composing && !modalOverList() && inAnswerHand("[data-ask-answer]") !== null),
    },
  ];
  // The lead goes in with the card's other keys, in the help's order.
  useAskCardKeys(() => (active ? cardHand() : null), cardLead, cardScope);
  // Quote reply and Define on words of a thread the list or the column shows
  // (`threads/quote-reply.ts`), the selection bar's two keys. The card in hand quotes and defines
  // its own question's words with its own `q` and `d`, and these stand down while the card's apply
  // (in the drawer all of them are the dialog's scope). An ask's card drawn in a thread row's body
  // is the card in hand while the reading column is hidden (the drawer, a page too narrow for it)
  // and the row itself holds the focus, where a press on the card's words leaves it. It is none
  // with the column shown, which finds its card by the selected row's id, the thread's and never
  // the ask's, and none with the focus off the row (the drawer's Close): there the bar's Define
  // over its question needs its `d` here.
  useKeymap(
    keymapScope,
    listKeys([
      quoteReplyKey(
        "Quote selected words in a reply",
        quoteSelection,
        () => askCardActions(cardHand())?.hasSelection() !== true && quotableSelection() !== null
      ),
      defineSelectionKey(
        () =>
          askCardActions(cardHand())?.canDefine() !== true &&
          quotableSelection()?.define !== undefined
      ),
    ])
  );
  const navigate = useAddressNavigate();
  const keys = rowPaneKeys({
    acts: {
      back: {
        run: () => {
          if (mode === "columns" && focusInPane()) {
            paneWayBack()?.();
            return;
          }
          const row = rowAround(document.activeElement);
          if (row === focusedRow()) {
            row?.blur();
            rowFocus.current = null;
            rowFocusPlace.current = -1;
          } else {
            row?.focus();
          }
        },
        when: backApplies,
      },
      leaveReading: {
        run: () => {
          if (outsideAskCard()) paneSelection.close();
          else paneScroller()?.focus();
        },
        when: () =>
          mode === "reading" &&
          !(document.activeElement !== null && takesText(document.activeElement)) &&
          document.activeElement?.matches(BULK_PICKER_SELECTOR) !== true &&
          (outsideAskCard() || paneScroller() !== null),
      },
      leaveSearch: {
        run: () => (paneSelection.selectedRow() ?? rows()[0])?.focus(),
        when: () => {
          const field = searchField();
          return field !== null && document.activeElement === field;
        },
      },
      readPane: {
        run: () => {
          if (paneReturn.current === null) {
            paneReturn.current =
              focusedRow()?.dataset.inboxRow ??
              paneSelection.selectedRow()?.dataset.inboxRow ??
              null;
          }
          paneScroller()?.focus();
        },
        when: () => keysOnShownRow && paneScroller() !== null,
      },
      search: {
        run: () => {
          const field = searchField();
          if (field === null) openPhoneSearch();
          else field.focus();
        },
        when: () =>
          (!phonePage || !bulkBarShown) &&
          (searchField() !== null || (phonePage && searchAvailable())) &&
          mode !== "reading",
      },
    },
    backFromText: true,
    copyControl: COPY_REF_SELECTOR,
    copyOpensRow: () => mode === "list" && handFacts()?.copyOpens === true,
    documentAddress: () => {
      const row = handRow();
      return row === undefined ? undefined : documentAddress(row);
    },
    focusInList,
    focusedRow,
    hand,
    hasRows: () => listRef.current?.querySelector(ROW_SELECTOR) != null,
    navigate: (address) => navigate(address, { replace: false }),
    noteScroll: (scroller) => scroller.dispatchEvent(new Event(PANE_READER_MOVE)),
    openRow: (event, target) => {
      if (target !== undefined) openFocused({ kind: target }, event);
      else if (handFacts()?.answers === true) openFocused({ kind: "answer" }, event);
      else openFocused(undefined, event);
    },
    opensRow: () => mode === "list" && focusedRow() !== null,
    ownPage,
    reply: {
      box: INBOX_REPLY_BOX,
      opensRow: mode === "list",
      takes: () => handFacts()?.replies === true,
    },
    scroller: paneScroller,
    searchLabel,
    showsRow: keysOnShownRow,
    step: (delta, event, letter) =>
      move(delta, event, undefined, letter && mode === "columns" && !done),
  });
  const openOption: KeyBinding = {
    // The short row has no option controls until its reading view opens.
    effect: "moves the reader",
    id: "open-option",
    keys: ASK_OPTION_KEYS,
    label: `Pick an option of the ${keysOnShownRow ? "selected" : "focused"} ask`,
    suppressRepeat: true,
    run: (event) => {
      const offered = ASK_OPTION_KEYS.slice(0, focusedOptionCount() + 1);
      if (offered.some((key) => key === event.key)) {
        openFocused({ key: event.key, kind: "option" }, event);
      }
    },
    when: () => mode === "list" && focusedOptionCount() > 0,
  };
  const onTheList = () => {
    const focused = document.activeElement;
    return (
      focused === null ||
      focused === document.body ||
      focusInList() ||
      focusInPane() ||
      listScroller.current?.contains(focused) === true
    );
  };
  const answerReach: readonly KeyBinding[] =
    answerKeysReach === "list"
      ? [
          {
            effect: "moves nothing",
            help: false,
            id: "option-reach",
            keys: ASK_OPTION_KEYS,
            label: "Pick an option of the open question",
            palette: false,
            suppressRepeat: true,
            run: (event) => askOptionForKey(cardHand(), event.key)?.click(),
            when: onTheList,
          },
        ]
      : [];
  return {
    answerReach,
    backApplies,
    cardHand,
    cardScope,
    keys: { ...keys, openOption },
    listKeys,
  };
}
