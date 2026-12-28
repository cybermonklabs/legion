import {
  Combobox,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
  ComboboxPopup,
  ComboboxStatus,
} from "@legion/design/ui/combobox";
import { useQuery } from "@tanstack/react-query";
import { type RefObject, useRef, useState } from "react";

import { usersQuery } from "../api/queries";
import {
  focusBorder,
  pageFailedText,
  pageHairBorder,
  pagePaperBg,
  pageRowHoverBg,
} from "../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../theme/shell-classes";
import { CONTROL } from "./control-names";
import { armHeldControl, pressIsArmedOwn } from "./focus-place";
import { useTooltips } from "./tooltips";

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
}) {
  const tooltips = useTooltips();
  const people = useQuery(usersQuery());
  const [filter, setFilter] = useState("");
  const search = useRef<HTMLInputElement>(null);
  const [opener] = useState(() =>
    document.activeElement instanceof HTMLElement ? document.activeElement : null
  );
  const logins = (people.data ?? []).map((user) => user.login);
  const ordered = assignee === null ? logins : [assignee, ...logins.filter((login) => login !== assignee)];
  const needle = filter.trim().toLowerCase();
  const shown = people.isSuccess ? ordered.filter((login) => login.toLowerCase().includes(needle)) : [];

  function pick(login: string | null) {
    if (login === null) return;
    const panel = search.current?.closest<HTMLElement>('[role="dialog"]');
    opener?.focus();
    if (opener && panel && document.activeElement === opener) {
      armHeldControl(opener, panel);
      if (!pressIsArmedOwn(opener)) armHeldControl(opener);
    }
    onClose();
    // Another reader can hand it back before the check mark refreshes.
    onPick(login);
  }

  return (
    <Combobox<string>
      autoHighlight
      filter={null}
      inputValue={filter}
      items={shown}
      onInputValueChange={setFilter}
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
      onValueChange={pick}
      open
      restoreFocusTo={() => opener}
      value={null}
    >
      <ComboboxPopup
        align="end"
        anchor={anchorRef}
        aria-label={label}
        className={`w-64 gap-2 ${tooltips ? "" : `${pageHairBorder} ${pagePaperBg}`}`}
        initialFocus={search}
        role="dialog"
      >
        <ComboboxInput
          aria-label={label}
          className={tooltips ? undefined : `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`}
          data-control={CONTROL.peoplePicker}
          placeholder={`${label}…`}
          ref={search}
        />
        {people.isPending ? (
          <ComboboxStatus aria-label="Loading people" className={tooltips ? undefined : pageQuietText}>
            Loading…
          </ComboboxStatus>
        ) : people.isError ? (
          <p className={tooltips ? "text-danger" : pageFailedText} role="alert">
            Could not load the people list.
          </p>
        ) : shown.length === 0 ? (
          <ComboboxEmpty aria-label="No matching people">No matching people</ComboboxEmpty>
        ) : null}
        <ComboboxList aria-label={`${label} options`} className="max-h-64">
          {(login: string) => (
            <ComboboxItem
              className={tooltips ? undefined : `${pageInkText} ${pageRowHoverBg} data-[highlighted]:bg-page-mark`}
              data-ask-hand-on-person={login}
              key={login}
              value={login}
            >
              <span className={tooltips ? "min-w-0 flex-1 truncate" : "min-w-0 flex-1 wrap-anywhere"}>
                {login}
                {login === assignee ? (
                  <span className={tooltips ? "text-text-muted" : pageMutedText}> · assignee</span>
                ) : null}
              </span>
              {login === waitingOn ? (
                <span aria-label="Asked of now" className={tooltips ? "text-accent" : pageInkText} role="img">
                  ✓
                </span>
              ) : null}
            </ComboboxItem>
          )}
        </ComboboxList>
      </ComboboxPopup>
    </Combobox>
  );
}
