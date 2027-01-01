import type { KeyBinding, ShortcutEffect } from "../../features/shell/keymap";
import { loadWholePage } from "../../lib/page-address";
import { readsThePage } from "../../lib/page-main";

export const ROW_OWNER_SELECTOR = "[data-inbox-owner]";

const IN_DOCUMENT = { inDocument: true } as const;

export function asksForDocument(state: unknown): boolean {
  return (
    typeof state === "object" &&
    state !== null &&
    "inDocument" in state &&
    state.inDocument === true
  );
}

type Act = Required<Pick<KeyBinding, "run" | "when">>;

export interface RowsBesidePane {
  readonly acts: {
    readonly back: Act;
    readonly leaveReading: Act;
    readonly leaveSearch: Act;
    readonly readPane: Act;
    readonly search: Act;
  };
  readonly backFromText: boolean;
  readonly copyControl: string;
  readonly copyOpensRow: () => boolean;
  readonly documentAddress: () => string | undefined;
  readonly focusInList: () => boolean;
  readonly focusedRow: () => HTMLElement | null;
  readonly hand: () => HTMLElement | null;
  readonly hasRows: () => boolean;
  readonly navigate: (address: string, state: unknown) => void;
  readonly noteScroll: (scroller: HTMLElement) => void;
  readonly openRow: (event: KeyboardEvent, target?: "copy-ref" | "reply") => void;
  readonly opensRow: () => boolean;
  readonly ownPage?: () => string | undefined;
  readonly reply: {
    readonly box: string;
    readonly opensRow: boolean;
    readonly takes: () => boolean;
  };
  readonly scroller: () => HTMLElement | null;
  readonly searchLabel: string;
  readonly showsRow: boolean;
  readonly step: (delta: 1 | -1, event: KeyboardEvent, letter: boolean) => void;
}

export interface RowPaneKeys {
  readonly arrows: KeyBinding;
  readonly back: KeyBinding;
  readonly copyRef: KeyBinding;
  readonly leaveReading: KeyBinding;
  readonly leaveSearch: KeyBinding;
  readonly next: KeyBinding;
  readonly open: KeyBinding;
  readonly openRow: KeyBinding;
  readonly previous: KeyBinding;
  readonly readPane: KeyBinding;
  readonly reply: KeyBinding;
  readonly scroll: readonly KeyBinding[];
  readonly search: KeyBinding;
}

const SCROLLED_SHARE = 0.875;

const SCROLLS: readonly {
  readonly id: string;
  readonly keys: string;
  readonly label: string;
  readonly overControls: boolean;
  readonly to: (scroller: HTMLElement) => number;
}[] = [
  {
    id: "scroll-down",
    keys: "Space",
    label: "Scroll the reading pane down",
    overControls: false,
    to: ({ clientHeight, scrollTop }) => scrollTop + clientHeight * SCROLLED_SHARE,
  },
  {
    id: "scroll-up",
    keys: "Shift+Space",
    label: "Scroll the reading pane up",
    overControls: false,
    to: ({ clientHeight, scrollTop }) => scrollTop - clientHeight * SCROLLED_SHARE,
  },
  {
    id: "scroll-top",
    keys: "g g",
    label: "Scroll to the start of the reading pane",
    overControls: true,
    to: () => 0,
  },
  {
    id: "scroll-end",
    keys: "Shift+G",
    label: "Scroll to the end of the reading pane",
    overControls: true,
    to: ({ scrollHeight }) => scrollHeight,
  },
];

const PRESSED_BY_SPACE = "button, a[href], summary, input, [aria-haspopup]";

export function rowPaneKeys(page: RowsBesidePane): RowPaneKeys {
  const { acts, showsRow } = page;
  const acted = showsRow ? "selected" : "focused";
  const inHand = (selector: string) => page.hand()?.querySelector<HTMLElement>(selector) ?? null;
  const copyOpens = () => page.copyOpensRow() && inHand(page.copyControl) === null;
  return {
    next: {
      effect: "moves the reader",
      id: "next",
      keys: "j",
      label: "Next row",
      palette: false,
      run: (event) => page.step(1, event, true),
      when: page.hasRows,
    },
    previous: {
      effect: "moves the reader",
      id: "previous",
      keys: "k",
      label: "Previous row",
      palette: false,
      run: (event) => page.step(-1, event, true),
      when: page.hasRows,
    },
    arrows: {
      effect: "moves the reader",
      id: "arrows",
      keys: ["ArrowDown", "ArrowUp"],
      label: `Next / previous row while ${showsRow ? "the focus is in the list" : "a row is focused"}`,
      run: (event) => page.step(event.key === "ArrowDown" ? 1 : -1, event, false),
      when: () => (showsRow ? page.focusInList() : page.focusedRow() !== null),
    },
    scroll: SCROLLS.map(({ id, keys, label, overControls, to }) => ({
      effect: "moves the reader",
      id,
      keys,
      label,
      palette: false,
      run: () => {
        const scroller = page.scroller();
        if (scroller === null) return;
        page.noteScroll(scroller);
        scroller.scrollTop = to(scroller);
      },
      when: () =>
        showsRow &&
        page.scroller() !== null &&
        (page.focusInList() || readsThePage()) &&
        (overControls || document.activeElement?.matches(PRESSED_BY_SPACE) !== true),
    })),
    openRow: {
      effect: "moves the reader",
      id: "open-row",
      keys: "Enter",
      label: "Open the focused row",
      suppressRepeat: true,
      run: (event) => page.openRow(event),
      when: page.opensRow,
    },
    reply: {
      effect: "moves the reader",
      id: "reply",
      keys: "r",
      label: "Put the cursor in the thread's reply box",
      suppressRepeat: true,
      run: (event) => {
        if (page.reply.opensRow) page.openRow(event, "reply");
        else inHand(page.reply.box)?.focus();
      },
      when: () => page.reply.takes() && (page.reply.opensRow || inHand(page.reply.box) !== null),
    },
    open: {
      effect: "moves the reader",
      id: "open",
      keys: "o",
      label:
        page.ownPage === undefined
          ? "Open its document at this item"
          : "Open its document at this item, or its issue",
      run: () => {
        const address = page.documentAddress();
        if (address !== undefined) {
          page.navigate(address, IN_DOCUMENT);
          return;
        }
        const own = page.ownPage?.();
        if (own === undefined) inHand(ROW_OWNER_SELECTOR)?.click();
        else loadWholePage(own);
      },
      when: () =>
        page.documentAddress() !== undefined ||
        (page.ownPage !== undefined &&
          (inHand(ROW_OWNER_SELECTOR) !== null || page.ownPage() !== undefined)),
    },
    copyRef: {
      get effect(): ShortcutEffect {
        return copyOpens() ? "moves the reader" : "moves nothing";
      },
      id: "copy-ref",
      keys: "y",
      label: `Copy the ${acted} row's reference`,
      run: (event) => {
        if (copyOpens()) page.openRow(event, "copy-ref");
        else inHand(page.copyControl)?.click();
      },
      when: () => inHand(page.copyControl) !== null || page.copyOpensRow(),
    },
    back: {
      effect: "moves the reader",
      id: "back",
      inEditable: page.backFromText,
      keys: "Escape",
      label: "Back to the row, then clear the focused row",
      ...acts.back,
    },
    leaveReading: {
      effect: "moves the reader",
      id: "leave-reading",
      inEditable: page.backFromText,
      keys: "Escape",
      label: "Back to the list",
      palette: false,
      ...acts.leaveReading,
    },
    readPane: {
      effect: "moves the reader",
      id: "read-pane",
      keys: "l",
      label: "Move the focus into the reading pane",
      ...acts.readPane,
    },
    search: {
      effect: "moves the reader",
      id: "search",
      keys: "f",
      label: page.searchLabel,
      ...acts.search,
    },
    leaveSearch: {
      effect: "moves the reader",
      id: "leave-search",
      inEditable: true,
      keys: "Escape",
      label: "Back to the list from the search box",
      ...acts.leaveSearch,
    },
  };
}
