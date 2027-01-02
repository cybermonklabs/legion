import type { KeyBinding, KeymapBinding, ShortcutEffect } from "../../hooks/keymap";
import type { KeymapActionId } from "../../hooks/keymap-catalogue";
import { loadWholePage } from "../../lib/page-address";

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
  readonly arrows: KeymapBinding;
  readonly back: KeymapBinding;
  readonly copyRef: KeymapBinding;
  readonly leaveReading: KeymapBinding;
  readonly leaveSearch: KeymapBinding;
  readonly next: KeymapBinding;
  readonly open: KeymapBinding;
  readonly openNewTab: KeymapBinding;
  readonly openRow: KeymapBinding;
  readonly previous: KeymapBinding;
  readonly readPane: KeymapBinding;
  readonly reply: KeymapBinding;
  readonly scroll: readonly KeymapBinding[];
  readonly search: KeymapBinding;
}

const SCROLLED_SHARE = 0.875;

const SCROLLS: readonly {
  readonly action: KeymapActionId;
  readonly label: string;
  readonly overControls: boolean;
  readonly to: (scroller: HTMLElement) => number;
}[] = [
  {
    action: "inbox.scroll-down",
    label: "Scroll the reading pane down",
    overControls: false,
    to: ({ clientHeight, scrollTop }) => scrollTop + clientHeight * SCROLLED_SHARE,
  },
  {
    action: "inbox.scroll-up",
    label: "Scroll the reading pane up",
    overControls: false,
    to: ({ clientHeight, scrollTop }) => scrollTop - clientHeight * SCROLLED_SHARE,
  },
  {
    action: "inbox.scroll-top",
    label: "Scroll to the start of the reading pane",
    overControls: true,
    to: () => 0,
  },
  {
    action: "inbox.scroll-end",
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
  const pageAddress = (): string | undefined => {
    const own = page.documentAddress() ?? page.ownPage?.();
    if (own !== undefined || page.ownPage === undefined) return own;
    const owner = inHand(ROW_OWNER_SELECTOR);
    return owner instanceof HTMLAnchorElement ? owner.href : undefined;
  };
  return {
    next: {
      action: "inbox.next",
      effect: "moves the reader",
      palette: false,
      run: (event) => page.step(1, event, true),
      when: page.hasRows,
    },
    previous: {
      action: "inbox.previous",
      effect: "moves the reader",
      palette: false,
      run: (event) => page.step(-1, event, true),
      when: page.hasRows,
    },
    arrows: {
      action: "inbox.arrows",
      effect: "moves the reader",
      label: `Next / previous row while ${showsRow ? "the focus is in the list" : "a row is focused"}`,
      run: (event) => page.step(event.key === "ArrowDown" ? 1 : -1, event, false),
      when: () => (showsRow ? page.focusInList() : page.focusedRow() !== null),
    },
    scroll: SCROLLS.map(({ action, label, overControls, to }) => ({
      action,
      effect: "moves the reader",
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
        (page.focusInList() || document.activeElement === document.body) &&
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
      action: "inbox.reply",
      effect: "moves the reader",
      label: "Put the cursor in the thread's reply box",
      run: (event) => {
        if (page.reply.opensRow) page.openRow(event, "reply");
        else inHand(page.reply.box)?.focus();
      },
      when: () => page.reply.takes() && (page.reply.opensRow || inHand(page.reply.box) !== null),
    },
    open: {
      action: "inbox.open",
      effect: "moves the reader",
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
    openNewTab: {
      action: "inbox.open-new-tab",
      effect: "moves the reader",
      run: () => {
        const address = pageAddress();
        if (address !== undefined) window.open(address, "_blank", "noopener");
      },
      when: () => pageAddress() !== undefined,
    },
    copyRef: {
      action: "inbox.copy-ref",
      get effect(): ShortcutEffect {
        return copyOpens() ? "moves the reader" : "moves nothing";
      },
      label: `Copy the ${acted} row's reference`,
      run: (event) => {
        if (copyOpens()) page.openRow(event, "copy-ref");
        else inHand(page.copyControl)?.click();
      },
      when: () => inHand(page.copyControl) !== null || page.copyOpensRow(),
    },
    back: {
      action: "inbox.back",
      effect: "moves the reader",
      inEditable: page.backFromText,
      ...acts.back,
    },
    leaveReading: {
      action: "inbox.leave-reading",
      effect: "moves the reader",
      inEditable: page.backFromText,
      palette: false,
      ...acts.leaveReading,
    },
    readPane: {
      action: "inbox.read-pane",
      effect: "moves the reader",
      ...acts.readPane,
    },
    search: {
      action: "inbox.search",
      effect: "moves the reader",
      label: page.searchLabel,
      ...acts.search,
    },
    leaveSearch: {
      action: "inbox.leave-search",
      effect: "moves the reader",
      inEditable: true,
      ...acts.leaveSearch,
    },
  };
}
