import { PressButton } from "@legion/design/ui/button";
import { type ReactNode, useRef } from "react";
import { flushSync } from "react-dom";

import { badged } from "../../components/bar-look";
import type { PhoneRowParts } from "../../components/ControlRow";
import { ShellNavigationButton } from "../shell/shell-navigation";
import { DONE_WORDS } from "./done-words";
import { InboxCountBadge } from "./InboxCountBadge";
import { PhoneShape, phoneControl } from "./phone-controls";
import { useDrawnInboxCount } from "./useInboxCount";

/**
 * The Inbox page's one bar on a phone, one line of 44 px that scrolls away with the list. In
 * this order: the shell's navigation (`ShellNavigationButton`, where the shell draws no bar of its
 * own), the page's name with its count in the navigation's own badge (`InboxCountBadge`), Inbox
 * search, Inbox options, and the main action as a filled icon. Inbox search opens the search box
 * in the name's place with the focus in it, and its close control empties the box, puts the name
 * back and gives the focus back to Inbox search. Whether the box is open is the Inbox's
 * (`searching`): its `f` opens it too.
 *
 * The bar is the Inbox's control row's head on a phone (`ControlRow`'s `phone`): the row hands it
 * its search box (`searchBox`) and the props of Inbox options (`options`), which opens the row's
 * panel over the list - Done, the Inbox section switch, Filter, Mark all read and View. Its badge
 * counts the narrowings even when the panel is closed. In Done the bar is titled Done, with no
 * count: the Done control that says where the reader is stands in the closed panel.
 *
 * The name's count is the shell's one Inbox number, with no number while a read it adds up has
 * not answered, as the navigation's badge draws none then. The bar reads the number itself, so a
 * fetch of it draws the bar again and not the Inbox page.
 */
export function PhoneInboxBar({
  done = false,
  main,
  narrowingCount,
  onCloseSearch,
  onOpenSearch,
  options,
  searchBox,
  searching,
}: {
  /** Whether the Inbox shows Done. */
  done?: boolean;
  /** The control row's main action, drawn last. */
  main: PhoneRowParts["main"];
  /** How many narrowings Filter lists, not counting the Inbox section switch. */
  narrowingCount: number;
  /** Empties the search and closes the box. */
  onCloseSearch: () => void;
  /** Opens the box with the focus in it. */
  onOpenSearch: () => void;
  /** What Inbox options carries: the control row's way to open and shut its panel. */
  options: PhoneRowParts["options"];
  searchBox: ReactNode;
  searching: boolean;
}): ReactNode {
  const searchButton = useRef<HTMLButtonElement>(null);
  const inbox = useDrawnInboxCount();
  const count = inbox.count ?? 0;
  return (
    // Compact row checkboxes extend their touch target beyond their row. The bar takes
    // precedence where those targets reach into its own 44px line.
    <header className="relative z-20 flex h-11 min-w-0 items-center gap-1" data-inbox-phone-bar="">
      <ShellNavigationButton className={`-ml-2.5 ${phoneControl}`} />
      {searching ? (
        <>
          <div className="flex min-w-0 flex-1">{searchBox}</div>
          <button
            aria-label="Close search"
            className={phoneControl}
            onClick={() => {
              flushSync(onCloseSearch);
              searchButton.current?.focus();
            }}
            type="button"
          >
            <PhoneShape shape="close" />
          </button>
        </>
      ) : (
        <>
          <h1
            className="min-w-0 flex-1 truncate text-base font-semibold"
            data-inbox-count-pending={(!done && inbox.pending) || undefined}
          >
            {done ? DONE_WORDS.name : "Inbox"}
            {done || count === 0 ? null : " "}
            {done ? null : <InboxCountBadge count={count} />}
          </h1>
          <button
            aria-label="Inbox search"
            className={phoneControl}
            onClick={onOpenSearch}
            ref={searchButton}
            type="button"
          >
            <PhoneShape shape="search" />
          </button>
        </>
      )}
      {/* Keep the 44px slot but let the shared button own the square face and touch target
          instead of inheriting the legacy ControlRow height, minimum width, and ::after. */}
      <span
        className={`flex size-11 shrink-0 items-center justify-center [&>button]:aspect-square [&>button]:border-0 [&>button]:h-auto! [&>button]:min-w-0! [&>button]:after:content-none!${main == null ? " -mr-2.5" : ""}`}
      >
        <PressButton
          {...options}
          aria-label="Inbox options"
          aria-description={
            narrowingCount === 0
              ? undefined
              : `${narrowingCount} active ${narrowingCount === 1 ? "filter" : "filters"}`
          }
          square
          variant="ghost"
        >
          <span className="flex text-xl">
            {badged(<PhoneShape shape="options" />, narrowingCount)}
          </span>
        </PressButton>
      </span>
      {main == null ? null : <span className="-mr-2.5 flex shrink-0">{main}</span>}
    </header>
  );
}
