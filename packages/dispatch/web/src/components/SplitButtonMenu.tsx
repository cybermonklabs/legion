import { Kbd, MenuGroup, MenuItem, MenuSeparator } from "@legion/design/ui";
import { Fragment, type ReactNode, type RefObject, useId, useState } from "react";

import { MoreMenuBody } from "./MoreMenuBody";
import { useTooltips } from "./tooltips";

const MARKS = { "data-ask-menu": "" } as const;

export interface SplitButtonItem {
  id: string;
  label: string;
  hotkey: string;
  refused?: string;
  run: () => void;
}

export interface SplitButtonMenuProps {
  readonly anchorRef: RefObject<HTMLButtonElement | null>;
  readonly groups: readonly (readonly SplitButtonItem[])[];
  readonly label: string;
  readonly onClose: () => void;
  readonly onRun: (item: SplitButtonItem) => void;
  readonly under: RefObject<HTMLElement | null>;
  readonly wordsMark?: Readonly<Record<string, string>>;
}

export function SplitButtonMenu({
  anchorRef,
  groups,
  label,
  onClose,
  onRun,
  under,
  wordsMark,
}: SplitButtonMenuProps): ReactNode {
  const tooltips = useTooltips();
  const reasonId = useId();
  const items = groups.flat();
  const [entry] = useState(() => ({
    row: Math.max(
      0,
      items.findIndex(({ refused }) => refused === undefined)
    ),
  }));
  return (
    <MoreMenuBody
      anchorRef={anchorRef}
      entry={entry}
      label={label}
      marks={MARKS}
      onClose={onClose}
      onKey={(event) => {
        if (event.key === "Tab") {
          anchorRef.current?.focus();
          onClose();
          return true;
        }
        const item = items.find(({ hotkey }) => hotkey === event.key);
        if (item === undefined || event.metaKey || event.ctrlKey || event.altKey) return false;
        onRun(item);
        return true;
      }}
      under={under}
    >
      {groups.map((group, index) => (
        <Fragment key={group[0]?.id ?? index}>
          {index === 0 ? null : <MenuSeparator />}
          <MenuGroup>
            {group.map((item) => {
              const held = item.refused !== undefined;
              const reason = held && !tooltips ? `${reasonId}-${item.id}` : undefined;
              const shifted = /^[A-Z]$/u.test(item.hotkey);
              return (
                <MenuItem
                  aria-describedby={reason}
                  aria-keyshortcuts={shifted ? `Shift+${item.hotkey}` : item.hotkey}
                  aria-label={item.label}
                  data-ask-menu-item={item.id}
                  disabled={held}
                  key={item.id}
                  label={item.label}
                  onClick={(event) => {
                    event.preventBaseUIHandler();
                    onRun(item);
                  }}
                  onClickCapture={
                    held
                      ? ({ currentTarget }) => currentTarget.focus({ preventScroll: true })
                      : undefined
                  }
                  title={tooltips ? item.refused : undefined}
                >
                  <span className="min-w-0 flex-1 wrap-anywhere" {...wordsMark}>
                    {item.label}
                  </span>
                  <Kbd shift={shifted}>{item.hotkey}</Kbd>
                  {reason === undefined ? null : (
                    <span className="sr-only" id={reason} {...wordsMark}>
                      {item.refused}
                    </span>
                  )}
                </MenuItem>
              );
            })}
          </MenuGroup>
        </Fragment>
      ))}
    </MoreMenuBody>
  );
}
