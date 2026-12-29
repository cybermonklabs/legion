import { IconButton } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";
import { flushSync } from "react-dom";

import {
  PhoneRowMain,
  PhoneRowSearch,
  usePhoneRowControls,
} from "../../components/list/ControlRow";
import { ShellNavigationButton } from "../shell/shell-navigation";
import { DONE_WORDS } from "./done-words";
import { InboxCountBadge } from "./InboxCountBadge";
import { phoneControl } from "./phone-controls";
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
    <header
      className="flex h-11 min-w-0 items-center gap-2 md:any-pointer-coarse:gap-4"
      data-inbox-phone-bar=""
    >
      <ShellNavigationButton className={phoneControl} />
      {searching ? (
        <>
          <div className="flex min-w-0 flex-1">{searchBox}</div>
          <IconButton
            icon="close"
            label="Close search"
            onClick={() => {
              flushSync(onCloseSearch);
              searchButton.current?.focus();
            }}
          />
        </>
      ) : (
        <>
          <h1
            className="min-w-0 flex-1 truncate text-xl font-semibold"
            data-inbox-count-pending={(!done && inbox.pending) || undefined}
          >
            {done ? DONE_WORDS.name : "Inbox"}
            {done || count === 0 ? null : " "}
            {done ? null : <InboxCountBadge count={count} onScale />}
          </h1>
          <IconButton
            icon="search"
            label="Inbox search"
            onClick={onOpenSearch}
            ref={searchButton}
          />
        </>
      )}
      <IconButton
        {...options}
        count={{
          unit: narrowingCount === 1 ? "active filter" : "active filters",
          value: narrowingCount,
        }}
        icon="sliders"
        label="Inbox options"
      />
      {main == null ? null : <span className="flex shrink-0">{main}</span>}
    </header>
  );
}
