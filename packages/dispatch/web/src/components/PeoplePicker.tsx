import { useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useRef, useState } from "react";

import { usersQuery } from "../api/queries";
import {
  focusBorder,
  menuItemActiveBg,
  pageFailedText,
  pageHairBorder,
  pagePaperBg,
  pageRowHoverBg,
} from "../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  inputClasses,
  linkText,
  pageInkText,
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { AnchoredPanel } from "./AnchoredPanel";
import { CONTROL } from "./control-names";
import { armHeldControl, movePageFocus, pressIsArmedOwn } from "./focus-place";
import { useTooltips } from "./tooltips";

const ON_PAGE = {
  failure: pageFailedText,
  field: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
  frame: `${pageHairBorder} ${pagePaperBg}`,
  loading: pageQuietText,
  person: `${pageInkText} ${pageRowHoverBg} focus-visible:bg-page-mark`,
  qualifier: pageMutedText,
  tick: pageInkText,
} as const;

export function PeoplePicker({
  anchorRef,
  assignee,
  label,
  onClose,
  onPick,
  waitingOn,
}: {
  anchorRef: RefObject<HTMLElement | null>;
  assignee: string | null;
  label: string;
  onClose: () => void;
  onPick: (login: string) => void;
  waitingOn: string;
}): ReactNode {
  const tooltips = useTooltips();
  const people = useQuery(usersQuery());
  const [filter, setFilter] = useState("");
  const logins = (people.data ?? []).map((user) => user.login);
  const ordered = [
    ...(assignee === null ? [] : [assignee]),
    ...logins.filter((login) => login !== assignee),
  ];
  const needle = filter.trim().toLowerCase();
  const shown = needle === "" ? ordered : ordered.filter((login) => login.includes(needle));
  const opener = useRef(
    document.activeElement instanceof HTMLElement ? document.activeElement : null
  );
  const pick = (login: string, from: Element) => {
    const back = opener.current;
    const panel = from.closest<HTMLElement>('[role="dialog"]');
    if (back !== null) movePageFocus(back);
    if (back !== null && panel !== null && document.activeElement === back) {
      armHeldControl(back, panel);
      if (!pressIsArmedOwn(back)) armHeldControl(back);
    }
    onClose();
    if (login !== waitingOn) onPick(login);
  };
  return (
    <AnchoredPanel
      anchorRef={anchorRef}
      // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
      className={`z-50 w-64 rounded-lg border p-1 shadow-lg outline-none ${tooltips ? `${card} ${borderDefault}` : ON_PAGE.frame}`}
      label={label}
      onDismiss={onClose}
      returnFocusRef={opener}
      role="dialog"
    >
      {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
      <input
        aria-label={label}
        data-control={CONTROL.peoplePicker}
        // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
        className={`mb-1 block min-h-9 w-full rounded-md border px-2.5 text-sm outline-none ${tooltips ? inputClasses(true) : ON_PAGE.field}`}
        onChange={(event) => setFilter(event.target.value)}
        onKeyDown={(event) => {
          const first = shown[0];
          if (event.key !== "Enter" || first === undefined) return;
          event.preventDefault();
          pick(first, event.currentTarget);
        }}
        placeholder={`${label}…`}
        value={filter}
      />
      {people.isPending ? (
        // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
        <p className={`px-2.5 py-2 text-sm ${tooltips ? textMutedOnSurface : ON_PAGE.loading}`}>
          Loading…
        </p>
      ) : people.isError ? (
        <p
          // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
          className={`px-2.5 py-2 text-sm ${tooltips ? dangerText : ON_PAGE.failure}`}
          role="alert"
        >
          Could not load the people list.
        </p>
      ) : (
        <ul className="max-h-64 overflow-auto">
          {shown.map((login) => (
            <li key={login}>
              {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
              <button
                // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
                className={`flex min-h-11 w-full items-center justify-between gap-3 rounded-md px-2.5 text-left text-sm outline-none sm:min-h-9 ${tooltips ? `${textSecondaryOnSurface} ${menuItemActiveBg}` : ON_PAGE.person}`}
                data-ask-hand-on-person={login}
                onClick={(event) => pick(login, event.currentTarget)}
                type="button"
              >
                <span
                  className={tooltips ? "min-w-0 truncate" : "min-w-0 [overflow-wrap:anywhere]"}
                >
                  {login}
                  {login === assignee ? (
                    <span className={tooltips ? textMutedOnSurface : ON_PAGE.qualifier}>
                      {" "}
                      · assignee
                    </span>
                  ) : null}
                </span>
                {login === waitingOn ? (
                  <span
                    aria-label="Asked of now"
                    className={`font-semibold ${tooltips ? linkText : ON_PAGE.tick}`}
                    role="img"
                  >
                    ✓
                  </span>
                ) : null}
              </button>
            </li>
          ))}
        </ul>
      )}
    </AnchoredPanel>
  );
}
