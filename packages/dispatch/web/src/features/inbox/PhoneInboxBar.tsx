import { type ReactNode, type RefObject, useEffect, useId, useState } from "react";

import {
  focusVisibleRing,
  linkHoverText,
  linkText,
  railNeedsYouBadgeBg,
  railNeedsYouBadgeText,
} from "../../theme/classes";
import { useShellNavigation } from "../issue-page/shell-navigation";

/** A square control of the bar: 44 px, a shape and no word. */
const iconControl = `inline-flex size-11 shrink-0 items-center justify-center rounded-lg outline-none focus-visible:ring-2 ${focusVisibleRing} ${linkText} ${linkHoverText}`;

/** A 16 px shape for a control, drawn as strokes so that no typeface decides its width. */
function Shape({ d }: { d: string }): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="size-5"
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeWidth="1.5"
      viewBox="0 0 16 16"
    >
      <path d={d} />
    </svg>
  );
}

const MENU_STROKES = "M2.5 4h11M2.5 8h11M2.5 12h11";
const SEARCH_STROKES = "M7 12a5 5 0 1 0 0-10 5 5 0 0 0 0 10zM10.5 10.5 14 14";
const OPTIONS_STROKES = "M2 4h12M2 12h12M5 2.5v3M11 10.5v3";
const CLOSE_STROKES = "M4 4l8 8M12 4l-8 8";

/**
 * The Inbox page's one bar on a phone, one line of 44 px that scrolls away with the list. In
 * this order: the shell's navigation (`☰`, where the shell draws no bar of its own), the page's
 * name with its count in the badge the navigation draws it in, Inbox search, and Options. Inbox
 * search opens the search box in the name's place, and its close control empties the box and
 * puts the name back; a search the address already holds opens with the box. Options opens
 * `options` under the bar: Answered by you, Filter, Mark all read and View.
 */
export function PhoneInboxBar({
  count,
  onClearSearch,
  options,
  query,
  searchBox,
  searchRef,
}: {
  /** The shell's one Inbox number. */
  count: number;
  /** Empties the search, which the close control does before it puts the name back. */
  onClearSearch: () => void;
  options: ReactNode;
  /** What the search box holds now. */
  query: string;
  searchBox: ReactNode;
  searchRef: RefObject<HTMLInputElement | null>;
}): ReactNode {
  const navigation = useShellNavigation();
  const optionsId = useId();
  const [searching, setSearching] = useState(query !== "");
  const [optionsOpen, setOptionsOpen] = useState(false);
  // The box takes the focus as it opens, so the reader types at once.
  useEffect(() => {
    if (searching) searchRef.current?.focus();
  }, [searching, searchRef]);
  return (
    <>
      <header className="flex h-11 min-w-0 items-center gap-1" data-inbox-phone-bar="">
        {navigation === undefined ? null : (
          <button
            aria-expanded={navigation.open}
            aria-haspopup="dialog"
            aria-label="Open navigation"
            className={`-ml-2.5 ${iconControl}`}
            onClick={navigation.onOpen}
            type="button"
          >
            <Shape d={MENU_STROKES} />
          </button>
        )}
        {searching ? (
          <>
            <div className="flex min-w-0 flex-1">{searchBox}</div>
            <button
              aria-label="Close search"
              className={iconControl}
              onClick={() => {
                onClearSearch();
                setSearching(false);
              }}
              type="button"
            >
              <Shape d={CLOSE_STROKES} />
            </button>
          </>
        ) : (
          <>
            <h1 className="min-w-0 flex-1 truncate text-base font-semibold">
              Inbox
              {count === 0 ? null : (
                <>
                  {" "}
                  <span
                    className={`rounded-full px-1.5 py-0.5 text-xs ${railNeedsYouBadgeBg} ${railNeedsYouBadgeText}`}
                  >
                    {count}
                  </span>
                </>
              )}
            </h1>
            <button
              aria-label="Inbox search"
              className={iconControl}
              onClick={() => setSearching(true)}
              type="button"
            >
              <Shape d={SEARCH_STROKES} />
            </button>
          </>
        )}
        <button
          aria-controls={optionsId}
          aria-expanded={optionsOpen}
          aria-label="Inbox options"
          className={`-mr-2.5 ${iconControl}`}
          onClick={() => setOptionsOpen(!optionsOpen)}
          type="button"
        >
          <Shape d={OPTIONS_STROKES} />
        </button>
      </header>
      <div
        className="space-y-3 pb-3"
        data-inbox-phone-options=""
        hidden={!optionsOpen}
        id={optionsId}
      >
        {options}
      </div>
    </>
  );
}
