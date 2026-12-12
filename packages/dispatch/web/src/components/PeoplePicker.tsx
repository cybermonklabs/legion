import { Button, FieldControl, Popover, PopoverPopup } from "@legion/design";
import { closeUnderDialogs } from "@legion/design/components/panel-nesting";
import { useTooltips } from "@legion/design/components/surface";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useRef, useState } from "react";
import { usersQuery } from "../api/queries";

const NO_INNER_PANELS: ReadonlySet<HTMLElement> = new Set();
/**
 * A list of the people who can be handed something, open under the control that opened it:
 * everyone who has signed in (`usersQuery`, read when the picker opens and kept for the session),
 * with `assignee` first, and the person `waitingOn` names ticked. Typing narrows the list; Enter
 * picks the first person left. The ask card's **Hand this question to…** opens it under its
 * split button (`ask-body/useAskCardMenu.tsx`), with the assignee of the ask's own
 * issue first, since handing it back to them is what lets the ask follow its issue again. Inside
 * `NoTooltips` a login breaks anywhere rather than being cut short, since no tooltip there gives
 * back what an ellipsis cut. A read of the people that failed says so in place of the list,
 * rather than offering the people it holds as if they were everyone. Escape, Tab out of it
 * and a pick each give
 * the focus back to the control that held it as the picker opened (the card's More actions, or
 * the card whose `a` opened it), as a dialog's close does (`useDialog`), so it never drops to the
 * page: the anchor is the frame around the split button, which takes no focus.
 */
export function PeoplePicker({
  anchorRef,
  assignee,
  label,
  onClose,
  onPick,
  waitingOn,
}: {
  anchorRef: RefObject<HTMLElement | null>;
  /** The person offered first, where the host has one (the ask card has it only for an Inbox
   *  row, the one read that carries the issue's assignee). */
  assignee: string | null;
  /** The picker's name, and its box's: what a pick does ("Hand this question to"). */
  label: string;
  onClose: () => void;
  onPick: (login: string) => void;
  waitingOn: string;
}): ReactNode {
  const tooltips = useTooltips();
  const people = useQuery(usersQuery());
  const [filter, setFilter] = useState("");
  const fieldRef = useRef<HTMLInputElement>(null);
  const logins = (people.data ?? []).map((user) => user.login);
  const ordered = [
    ...(assignee === null ? [] : [assignee]),
    ...logins.filter((login) => login !== assignee),
  ];
  const needle = filter.trim().toLowerCase();
  const shown = needle === "" ? ordered : ordered.filter((login) => login.includes(needle));
  // The control that held the focus as the picker opened, read in its first render, before the
  // panel moves the focus into its box.
  const opener = useRef(
    document.activeElement instanceof HTMLElement ? document.activeElement : null
  );
  const close = () => {
    opener.current?.focus();
    onClose();
  };
  const pick = (login: string) => {
    close();
    if (login !== waitingOn) onPick(login);
  };
  return (
    <Popover
      open
      restoreFocusTo={() => opener.current}
      onOpenChange={(next) => {
        if (!next) close();
      }}
    >
      <PopoverPopup
        anchor={anchorRef}
        align="start"
        aria-label={label}
        className="w-64 outline-none"
        closeOnOutsidePointerDown
        closeOnTabExit
        initialFocus={fieldRef}
        side="bottom"
        ref={(panel) => {
          if (panel === null) return;
          return closeUnderDialogs(panel, anchorRef, NO_INNER_PANELS, onClose);
        }}
      >
        <FieldControl
          aria-label={label}
          className="mb-1 block min-h-9"
          onChange={(event) => setFilter(event.target.value)}
          onKeyDown={(event) => {
            const first = shown[0];
            if (event.key !== "Enter" || first === undefined) return;
            event.preventDefault();
            pick(first);
          }}
          placeholder={`${label}…`}
          ref={fieldRef}
          value={filter}
        />
        {people.isPending ? (
          <p className="px-2 py-2 type-body text-text-muted">Loading…</p>
        ) : people.isError ? (
          <p className="px-2 py-2 type-body text-danger" role="alert">
            Could not load the people list.
          </p>
        ) : (
          <ul className="max-h-64 overflow-auto">
            {shown.map((login) => (
              <li key={login}>
                <Button
                  className="flex min-h-[var(--size-touch-target)] w-full items-center justify-between gap-3 rounded-control px-2 text-left type-body sm:min-h-9"
                  data-ask-hand-on-person={login}
                  onClick={() => pick(login)}
                  variant="ghost"
                >
                  <span
                    className={tooltips ? "min-w-0 truncate" : "min-w-0 [overflow-wrap:anywhere]"}
                  >
                    {login}
                    {login === assignee ? (
                      <span className="text-text-muted"> · assignee</span>
                    ) : null}
                  </span>
                  {login === waitingOn ? (
                    <span
                      aria-label="Asked of now"
                      className="font-semibold text-accent"
                      role="img"
                    >
                      ✓
                    </span>
                  ) : null}
                </Button>
              </li>
            ))}
          </ul>
        )}
      </PopoverPopup>
    </Popover>
  );
}
