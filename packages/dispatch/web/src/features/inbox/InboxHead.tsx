import { Button } from "@legion/design/ui";
import type { ReactNode, RefObject } from "react";
import { BarAction, type BarActionProps } from "../../components/BarAction";
import type { DisplayMenuProps } from "../../components/DisplayMenu";
import { ControlRow, type FilterFields } from "../../components/list/ControlRow";
import { BAR_STEPS_LIST_WIDTH } from "../../components/list-pane/useInboxLayout";
import { SearchBox, type SearchBoxProps } from "../../components/SearchBox";
import type { SegmentedControlProps } from "../../components/SegmentedControl";
import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import { DIALOG_SCOPE, type KeymapScope } from "../shell/keymap";
import { DoneControl } from "./DoneControls";
import { DONE_WORDS } from "./done-words";
import type { InboxListPane } from "./inbox-list-pane";
import { MARK_ALL_REFUSED_TEXT, type MarkAllRead } from "./mark-all";
import { PhoneInboxBar } from "./PhoneInboxBar";
import type { InboxView } from "./useInboxView";
import type { PhoneSearch } from "./usePhoneSearch";

/** **Mark all read**'s glyph, drawn before its words where **More** lists it. */
const MARK_ALL_GLYPH = "check";

/** **New message**'s glyph, drawn before its words and alone below 640 px of the bar's width,
 *  where its words stay its name. */
const NEW_MESSAGE_GLYPH = "pencil";

/**
 * What the Inbox's header line holds around its search box, by where the Inbox stands. On the
 * page, the title is the page's `h1` and the line ends in the **Done** control (`DoneControl`).
 * In the drawer, the title heads the dialog and the line ends in the Done control and then its
 * close button, which the drawer hands `useDialog` as the dialog's first focus
 * (`initialFocusRef`), so the ref is the drawer's and the button is drawn here.
 */
export type InboxHeader =
  | { readonly kind: "page" }
  | {
      readonly closeRef: RefObject<HTMLButtonElement | null>;
      readonly kind: "drawer";
      readonly onClose: () => void;
    };

/** The Inbox page's header line, which an Inbox given none draws. */
export const PAGE_HEADER: InboxHeader = { kind: "page" };

function pageSearch(
  list: InboxListPane,
  search: PhoneSearch,
  { filter, typeQuery }: InboxView
): SearchBoxProps {
  return {
    hint: list.phonePage || list.tightHead ? undefined : "f",
    label: "Search asks",
    onChange: typeQuery,
    placeholder: "Search",
    ref: search.field,
    value: filter.q ?? "",
  };
}

export function InboxHeaderLine({
  children,
  header,
  list,
  search,
  view,
}: {
  readonly children?: ReactNode;
  readonly header: InboxHeader;
  readonly list: InboxListPane;
  readonly search: PhoneSearch;
  readonly view: InboxView;
}): ReactNode {
  const { done, filter, toggleDone, typeQuery } = view;
  const doneControl = <DoneControl done={done} onPress={toggleDone} />;
  return header.kind === "page" ? (
    list.columns ? (
      <div
        className={
          list.tightHead ? "col-start-1 row-start-2 mb-2 pr-3" : "col-span-full row-start-1 mb-4"
        }
        data-inbox-head=""
      >
        <h1 className="sr-only">Inbox</h1>
        {children ?? (
          <ControlRow search={pageSearch(list, search, view)} searchGivesWay>
            {(place) => (place === "lead" && !list.tightHead ? doneControl : null)}
          </ControlRow>
        )}
      </div>
    ) : list.phonePage ? null : (
      <h1 className="sr-only">Inbox</h1>
    )
  ) : (
    <div className="mb-2 flex flex-nowrap justify-between gap-3" data-inbox-header-line="">
      <h2 className={`flex shrink-0 items-center text-sm font-semibold ${textPrimaryOnSurface}`}>
        Inbox
      </h2>
      <SearchBox
        className="flex-1"
        hint="f"
        inBar
        label="Search asks"
        // `capSearchQuery` again here, over the box's own `maxLength`: a paste the box takes
        // whole is still cut to what the address and the list agree on (`typeQuery`).
        onChange={typeQuery}
        placeholder="Search"
        ref={search.field}
        value={filter.q ?? ""}
      />
      <span className="flex shrink-0 items-center gap-2">
        <DoneControl done={done} onPress={toggleDone} />
        <Button onClick={header.onClose} ref={header.closeRef} variant="ghost">
          Close
        </Button>
      </span>
    </div>
  );
}

export function MarkAllFailure({ markAll }: { readonly markAll: MarkAllRead }): ReactNode {
  return markAll.refused ? (
    <p className={`text-sm ${dangerText}`} data-inbox-mark-all-refused="" role="alert">
      {MARK_ALL_REFUSED_TEXT}
    </p>
  ) : markAll.doubt === undefined ? null : (
    <p className={`text-sm ${dangerText}`} data-inbox-mark-all-stopped="" role="alert">
      {markAll.doubt}
    </p>
  );
}

// Everything above the list under the header line, the same whether or not any band has a row,
// and a sibling of the scrolling list rather than an item in it: the controls stay put while
// the rows move.
//
// The header line holds the search box and one bar holds the switch, the sorting and the
// filtering, **Mark all read** in its **More** and **New message** as its main action; nothing
// else between the title and the first row draws a search box, a panel trigger or a chip. The
// credential requests stand under the bar, above the list they wait beside, and so does what a
// refused or stopped **Mark all read** says. Nothing the reader can press here makes the
// header taller: the bar is one line that
// never wraps, and the filter panel, the display menu and **More** are
// portalled over the page (`AnchoredPanel`), and the selection bar is drawn over the list. The
// drawer's bar has no search box, so it takes the narrow layout at every width.
//
// On a phone the head is one bar of 44 px (`PhoneInboxBar`): the shell's navigation, the
// page's name with its count, Inbox search, which opens the row's search box in the bar,
// Inbox options, and **New message** last as its filled icon. Inbox options opens the row's
// panel over the list, which holds Answered by you, the switch, the Filter fields, the View
// fields and Mark all read. Opening it moves no row. The Options badge counts the narrowings
// even with the panel closed.
export function inboxControls({
  clear,
  displayMenu,
  filterCount,
  filterFields,
  filterOpen,
  inboxSwitch,
  keymapScope,
  list,
  markAll,
  onCompose,
  onPage,
  search,
  setBarItemControlsHost,
  setFilterOpen,
  view,
}: {
  readonly clear: (() => void) | undefined;
  readonly displayMenu: DisplayMenuProps;
  readonly filterCount: number;
  readonly filterFields: FilterFields["fields"];
  readonly filterOpen: boolean;
  readonly inboxSwitch: SegmentedControlProps | undefined;
  readonly keymapScope: KeymapScope;
  readonly list: InboxListPane;
  readonly markAll: MarkAllRead;
  readonly onCompose: (opener?: HTMLElement) => void;
  readonly onPage: boolean;
  readonly search: PhoneSearch;
  readonly setBarItemControlsHost: (host: HTMLSpanElement | null) => void;
  readonly setFilterOpen: (open: boolean) => void;
  readonly view: InboxView;
}): ReactNode {
  const { done, filter, toggleDone, typeQuery } = view;
  const blockedOnYou = filter.section === "needs-you";
  const doneControl = <DoneControl done={done} onPress={toggleDone} />;

  // The action kept in **More** at every width on the desktop page and in the drawer:
  // only while the list holds an unread Reply or Agent row. It asks nothing first: the rows go,
  // and a refusal brings them back; a press that ended in doubt may have marked them, so the
  // list is read again rather than brought back. What either says stands under the bar.
  const actions: readonly BarActionProps[] = markAll.offered
    ? [{ icon: MARK_ALL_GLYPH, label: "Mark all read", more: true, onPress: markAll.markAll }]
    : [];
  return (
    <ControlRow
      actions={
        list.tightHead
          ? [{ checked: done, label: DONE_WORDS.name, onPress: toggleDone }, ...actions]
          : actions
      }
      clear={clear}
      display={displayMenu}
      filter={{
        actionName: "Inbox filter",
        count: filterCount,
        fields: filterFields,
        onOpenChange: setFilterOpen,
        open: filterOpen,
        switch: list.tightHead ? inboxSwitch : undefined,
      }}
      keyScope={keymapScope === DIALOG_SCOPE ? "dialog" : "inbox"}
      main={{ icon: NEW_MESSAGE_GLYPH, label: "New message", onPress: onCompose }}
      narrowClearInMore
      narrowDisplayInMore
      phone={list.phonePage ? { label: "Inbox options" } : undefined}
      search={onPage ? pageSearch(list, search, view) : undefined}
      searchGivesWay={onPage}
      switch={list.tightHead ? undefined : inboxSwitch}
      wrap
    >
      {(place) =>
        place === "bar" ? (
          <PhoneInboxBar
            done={done}
            narrowingCount={filterCount}
            onCloseSearch={() => {
              typeQuery("");
              search.setSearching(false);
            }}
            onOpenSearch={search.open}
            searching={search.searching}
          />
        ) : list.tightHead ? (
          <>
            {inboxSwitch === undefined ? null : (
              <BarAction
                checked={blockedOnYou}
                filled={blockedOnYou}
                icon={{
                  count: inboxSwitch.parts[1].count,
                  words: inboxSwitch.parts[1].short ?? inboxSwitch.parts[1].label,
                }}
                iconOnly
                label={inboxSwitch.parts[1].title ?? inboxSwitch.parts[1].label}
                onPress={() => inboxSwitch.onChange(blockedOnYou ? "all" : "needs-you")}
                size="compact"
              />
            )}
            {list.listWidth < BAR_STEPS_LIST_WIDTH ? null : (
              <span
                className="flex shrink-0 items-center empty:hidden"
                ref={setBarItemControlsHost}
              />
            )}
          </>
        ) : onPage && !list.tightHead ? (
          doneControl
        ) : null
      }
    </ControlRow>
  );
}
