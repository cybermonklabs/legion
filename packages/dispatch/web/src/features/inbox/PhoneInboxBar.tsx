import { type ReactNode, useRef } from "react";
import { flushSync } from "react-dom";

import { badged } from "../../components/bar-look";
import type { PhoneRowParts } from "../../components/ControlRow";
import { ShellNavigationButton } from "../shell/shell-navigation";
import { InboxCountBadge } from "./InboxCountBadge";
import { PhoneShape, phoneControl } from "./phone-controls";
import { useInboxCount, useInboxCountPending } from "./useInboxCount";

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
 * panel over the list - Answered by you, the Inbox section switch, Filter, Mark all read and
 * View. Its badge counts the narrowings even when the panel is closed.
 *
 * The name's count is the shell's one Inbox number (`useInboxCount`), with no number while a read
 * it adds up has not answered, as the navigation's badge draws none then. The name is marked
 * `data-inbox-count-pending` while a read of that number is being fetched
 * (`useInboxCountPending`), as the shell's other Inbox entries are. The bar reads both itself, so
 * a fetch of those reads draws the bar again and not the Inbox around it.
 */
export function PhoneInboxBar({
  main,
  narrowingCount,
  onCloseSearch,
  onOpenSearch,
  options,
  searchBox,
  searching,
}: {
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
  const count = useInboxCount() ?? 0;
  const countPending = useInboxCountPending();
  return (
    <header className="flex h-11 min-w-0 items-center gap-1" data-inbox-phone-bar="">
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
            data-inbox-count-pending={countPending || undefined}
          >
            Inbox
            {count === 0 ? null : " "}
            <InboxCountBadge count={count} />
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
      <button
        {...options}
        aria-label="Inbox options"
        aria-description={
          narrowingCount === 0
            ? undefined
            : `${narrowingCount} active ${narrowingCount === 1 ? "filter" : "filters"}`
        }
        className={main == null ? `-mr-2.5 ${phoneControl}` : phoneControl}
        type="button"
      >
        {badged(<PhoneShape shape="options" />, narrowingCount)}
      </button>
      {main == null ? null : <span className="-mr-2.5 flex shrink-0">{main}</span>}
    </header>
  );
}
