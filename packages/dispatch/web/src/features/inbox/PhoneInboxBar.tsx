import { PressButton } from "@legion/design/ui/button";
import { type ReactNode, useRef } from "react";
import { flushSync } from "react-dom";

import { badged } from "../../components/bar-look";
import {
  PhoneRowMain,
  PhoneRowSearch,
  usePhoneRowControls,
} from "../../components/list/ControlRow";
import { ShellNavigationButton } from "../shell/shell-navigation";
import { DONE_WORDS } from "./done-words";
import { InboxCountBadge } from "./InboxCountBadge";
import { PhoneShape, phoneControl } from "./phone-controls";
import { useDrawnInboxCount } from "./useInboxCount";

export function PhoneInboxBar({
  done = false,
  narrowingCount,
  onCloseSearch,
  onOpenSearch,
  searching,
}: {
  done?: boolean;
  narrowingCount: number;
  onCloseSearch: () => void;
  onOpenSearch: () => void;
  searching: boolean;
}): ReactNode {
  const searchButton = useRef<HTMLButtonElement>(null);
  const inbox = useDrawnInboxCount();
  const count = inbox.count ?? 0;
  const { hasMain, options } = usePhoneRowControls();
  const main = hasMain ? <PhoneRowMain /> : null;
  const searchBox = <PhoneRowSearch />;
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
