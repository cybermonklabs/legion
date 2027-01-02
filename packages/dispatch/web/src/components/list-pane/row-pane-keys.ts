import type { ActionBinding, ShortcutEffect } from "../../hooks/keymap";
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

type Act = Required<Pick<ActionBinding, "run" | "when">>;

export interface RowsBesidePane {
  readonly acts: {
    readonly back: Act;
    readonly leaveReading: Act;
    readonly leaveSearch: Act;
    readonly readPane: Act;
    readonly search: Act;
  };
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
  readonly showsRow: boolean;
  readonly table: "inbox" | "threads";
  readonly step: (delta: 1 | -1, event: KeyboardEvent, letter: boolean) => void;
}

export interface RowPaneKeys {
  readonly arrows: ActionBinding;
  readonly back: ActionBinding;
  readonly copyRef: ActionBinding;
  readonly leaveReading: ActionBinding;
  readonly leaveSearch: ActionBinding;
  readonly next: ActionBinding;
  readonly open: ActionBinding;
  readonly openRow: ActionBinding;
  readonly previous: ActionBinding;
  readonly readPane: ActionBinding;
  readonly reply: ActionBinding;
  readonly scroll: readonly ActionBinding[];
  readonly search: ActionBinding;
}

const SCROLLED_SHARE = 0.875;

const SCROLLS: readonly {
  readonly id: "scroll-down" | "scroll-end" | "scroll-top" | "scroll-up";
  readonly overControls: boolean;
  readonly to: (scroller: HTMLElement) => number;
}[] = [
  {
    id: "scroll-down",
    overControls: false,
    to: ({ clientHeight, scrollTop }) => scrollTop + clientHeight * SCROLLED_SHARE,
  },
  {
    id: "scroll-up",
    overControls: false,
    to: ({ clientHeight, scrollTop }) => scrollTop - clientHeight * SCROLLED_SHARE,
  },
  {
    id: "scroll-top",
    overControls: true,
    to: () => 0,
  },
  {
    id: "scroll-end",
    overControls: true,
    to: ({ scrollHeight }) => scrollHeight,
  },
];

const PRESSED_BY_SPACE = "button, a[href], summary, input, [aria-haspopup]";

export function rowAddress(
  page: Pick<RowsBesidePane, "documentAddress" | "hand" | "ownPage">
): string | undefined {
  const owner = page.hand()?.querySelector(ROW_OWNER_SELECTOR);
  return (
    page.documentAddress() ??
    page.ownPage?.() ??
    (owner instanceof HTMLAnchorElement ? owner.href : undefined)
  );
}

export function rowPaneKeys(page: RowsBesidePane): RowPaneKeys {
  const { acts, showsRow, table } = page;
  const acted = showsRow ? "selected" : "focused";
  const inHand = (selector: string) => page.hand()?.querySelector<HTMLElement>(selector) ?? null;
  const copyOpens = () => page.copyOpensRow() && inHand(page.copyControl) === null;
  return {
    next: {
      action: `${table}.next`,
      effect: "moves the reader",
      run: (event) => page.step(1, event, true),
      when: page.hasRows,
    },
    previous: {
      action: `${table}.previous`,
      effect: "moves the reader",
      run: (event) => page.step(-1, event, true),
      when: page.hasRows,
    },
    arrows: {
      action: `${table}.arrows`,
      effect: "moves the reader",
      label: `Next / previous row while ${showsRow ? "the focus is in the list" : "a row is focused"}`,
      run: (event) => page.step(event.key === "ArrowDown" ? 1 : -1, event, false),
      when: () => (showsRow ? page.focusInList() : page.focusedRow() !== null),
    },
    scroll: SCROLLS.map(({ id, overControls, to }) => ({
      action: `${table}.${id}`,
      effect: "moves the reader",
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
      action: `${table}.open-row`,
      effect: "moves the reader",
      run: (event) => page.openRow(event),
      when: page.opensRow,
    },
    reply: {
      action: `${table}.reply`,
      effect: "moves the reader",
      run: (event) => {
        if (page.reply.opensRow) page.openRow(event, "reply");
        else inHand(page.reply.box)?.focus();
      },
      when: () => page.reply.takes() && (page.reply.opensRow || inHand(page.reply.box) !== null),
    },
    open: {
      action: `${table}.open`,
      effect: "moves the reader",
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
      action: `${table}.copy-ref`,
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
      action: `${table}.back`,
      effect: "moves the reader",
      ...acts.back,
    },
    leaveReading: {
      action: `${table}.leave-reading`,
      effect: "moves the reader",
      ...acts.leaveReading,
    },
    readPane: {
      action: `${table}.read-pane`,
      effect: "moves the reader",
      ...acts.readPane,
    },
    search: {
      action: `${table}.search`,
      effect: "moves the reader",
      ...acts.search,
    },
    leaveSearch: {
      action: `${table}.leave-search`,
      effect: "moves the reader",
      ...acts.leaveSearch,
    },
  };
}
