import {
  IconButton,
  Menu,
  MenuItem,
  MenuPopup,
  MenuTrigger,
  PaletteScope,
} from "@legion/design/ui";
import { type ReactNode, useRef, useState } from "react";

import { useButtonKeys } from "../../components/menu-item-keys";
import { usePanelNesting } from "../../components/panel-nesting";
import { pageMenu, pageMenuItem } from "../../theme/classes";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

export const ISSUE_ACTIONS_BUTTON = `button[aria-label="${CONTROL_LABELS.issue_actions}"]`;

export function IssueActionsMenu({ actions }: { actions: readonly IssueAction[] }): ReactNode {
  const [open, setOpen] = useState(false);
  const [popup, setPopup] = useState<HTMLDivElement | null>(null);
  const wrapper = useRef<HTMLDivElement>(null);
  const control = useRef<HTMLButtonElement>(null);
  const openField = useRef<(() => void) | null>(null);
  const keys = useButtonKeys();
  usePanelNesting(popup, control, () => setOpen(false));
  return (
    <div className="relative flex shrink-0" ref={wrapper}>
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
            onBlur={({ relatedTarget }) => {
              if (relatedTarget !== null && wrapper.current?.contains(relatedTarget) === false) {
                setOpen(false);
              }
            }}
            ref={setPopup}
          >
            {actions.map(({ disabled, id, opensField, refused, run, text }) => (
              <MenuItem
                {...keys}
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
