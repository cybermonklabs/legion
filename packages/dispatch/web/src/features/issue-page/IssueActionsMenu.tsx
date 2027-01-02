import {
  IconButton,
  Menu,
  MenuItem,
  MenuPopup,
  MenuTrigger,
  PaletteScope,
} from "@legion/design/ui";
import { type ReactNode, useRef, useState } from "react";

import { usePanelNesting } from "../../components/panel-nesting";
import { pageMenu, pageMenuItem } from "../../theme/classes";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

export const ISSUE_ACTIONS_BUTTON = "button[data-issue-actions]";

const MARK_UNIT = "failed";

export function IssueActionsMenu({ actions }: { actions: readonly IssueAction[] }): ReactNode {
  const [open, setOpen] = useState(false);
  const [popup, setPopup] = useState<HTMLDivElement | null>(null);
  const control = useRef<HTMLButtonElement>(null);
  const openField = useRef<(() => void) | null>(null);
  usePanelNesting(popup, control, () => setOpen(false));
  const marks = actions.filter((action) => action.marked === true).length;
  return (
    <div className="flex shrink-0">
      <PaletteScope name="page">
        <Menu
          onOpenChange={(next) => {
            if (next) openField.current = null;
            setOpen(next);
          }}
          onOpenChangeComplete={(next) => {
            const act = openField.current;
            if (next || act === null) return;
            control.current?.focus({ preventScroll: true });
            act();
          }}
          open={open}
          restoreFocusTo={() => (openField.current === null ? undefined : false)}
        >
          <MenuTrigger
            ref={control}
            render={
              <IconButton
                data-issue-actions=""
                icon="dots"
                label={CONTROL_LABELS.issue_actions}
                variant="ghost"
                {...(marks === 0 ? {} : { count: { unit: MARK_UNIT, value: marks } })}
              />
            }
          />
          <MenuPopup
            align="start"
            aria-label={CONTROL_LABELS.issue_actions}
            className={pageMenu}
            onBlur={({ relatedTarget }) => {
              if (relatedTarget === null || relatedTarget.matches("[data-base-ui-focus-guard]"))
                return;
              const inside =
                popup?.contains(relatedTarget) || control.current?.contains(relatedTarget);
              if (!inside) setOpen(false);
            }}
            ref={setPopup}
          >
            {actions.map(({ disabled, id, marked, opensField, refused, run, text }) => (
              <MenuItem
                aria-description={refused ?? (marked === true ? MARK_UNIT : undefined)}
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
  readonly id: "agents" | "check-in" | "copy" | "graph" | "parent" | "reopen";
  readonly marked?: boolean;
  readonly opensField?: boolean;
  readonly refused?: string;
  readonly run: () => void;
  readonly text: string;
}
