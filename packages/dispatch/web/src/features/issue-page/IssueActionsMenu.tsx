import {
  IconButton,
  Menu,
  MenuItem,
  MenuPopup,
  MenuTrigger,
  PaletteScope,
} from "@legion/design/ui";
import { type ReactNode, useRef, useState } from "react";

import { pageMenu, pageMenuItem } from "../../theme/classes";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

export const ISSUE_ACTIONS_BUTTON = `button[aria-label="${CONTROL_LABELS.issue_actions}"]`;

export function IssueActionsMenu({ actions }: { actions: readonly IssueAction[] }): ReactNode {
  const [open, setOpen] = useState(false);
  const wrapper = useRef<HTMLDivElement>(null);
  const openField = useRef<(() => void) | null>(null);
  return (
    <div
      className="relative flex shrink-0"
      onBlur={({ currentTarget, relatedTarget }) => {
        if (relatedTarget !== null && !currentTarget.contains(relatedTarget)) setOpen(false);
      }}
      ref={wrapper}
    >
      <PaletteScope name="page">
        <Menu
          onOpenChange={(next) => {
            if (next) openField.current = null;
            setOpen(next);
          }}
          onOpenChangeComplete={(next) => {
            if (!next) openField.current?.();
          }}
          open={open}
          restoreFocusTo={() => (openField.current === null ? undefined : false)}
        >
          <MenuTrigger
            render={
              <IconButton
                icon="dots"
                label={CONTROL_LABELS.issue_actions}
                variant="secondary-small"
              />
            }
          />
          <MenuPopup
            align="start"
            aria-label={CONTROL_LABELS.issue_actions}
            className={pageMenu}
            container={wrapper}
          >
            {actions.map(({ disabled, id, opensField, refused, run, text }) => (
              <MenuItem
                aria-description={refused}
                className={pageMenuItem}
                data-issue-action={id}
                disabled={disabled || refused !== undefined}
                key={id}
                onClick={() => {
                  if (opensField) openField.current = run;
                  else run();
                }}
                {...pageChrome}
              >
                {text}
              </MenuItem>
            ))}
          </MenuPopup>
        </Menu>
      </PaletteScope>
    </div>
  );
}

export interface IssueAction {
  readonly disabled?: boolean;
  readonly id: "pin" | "close" | "reopen" | "parent";
  readonly opensField?: boolean;
  readonly refused?: string;
  readonly run: () => void;
  readonly text: string;
}
