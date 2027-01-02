import { IconButton, PaletteScope, ToolbarButton } from "@legion/design/ui";
import { type ComponentProps, type ReactNode, useId, useRef } from "react";

import { CONTROL } from "./control-names";
import { usePanelParts } from "./panel-parts-store";
import type { SplitButtonItem } from "./split-button-item";
import { useTooltips } from "./tooltips";
import { WaitingPanel } from "./WaitingPanel";

const LABEL = "More actions";

export function SplitButton({
  action,
  actionBusy,
  actionForm,
  actionHeld = false,
  actionMark,
  actionRefusal = null,
  actionRefusalShownBy,
  groups,
  menuOpen,
  onActionRefusedPress,
  onMenuOpenChange,
  wordsMark,
}: {
  action?: string;
  actionBusy?: string;
  actionForm?: string;
  actionHeld?: boolean;
  actionMark?: Readonly<Record<string, string>>;
  actionRefusal?: string | null;
  actionRefusalShownBy?: string;
  groups: readonly (readonly SplitButtonItem[])[];
  menuOpen: boolean;
  onActionRefusedPress?: () => void;
  onMenuOpenChange: (open: boolean) => void;
  wordsMark?: Readonly<Record<string, string>>;
}): ReactNode {
  const tooltips = useTooltips();
  const parts = usePanelParts();
  const ownActionReasonId = useId();
  const groupRef = useRef<HTMLDivElement>(null);
  const chevronRef = useRef<HTMLButtonElement>(null);
  const close = () => onMenuOpenChange(false);
  const run = (item: SplitButtonItem) => {
    if (item.refused !== undefined) return;
    chevronRef.current?.focus();
    close();
    item.run();
  };
  const isBusy = actionBusy !== undefined;
  const isRefused = actionRefusal !== null;
  const cannotPress = isBusy || isRefused || actionHeld;
  const chevron = {
    "aria-expanded": menuOpen,
    "aria-haspopup": "menu",
    "data-ask-menu-button": "",
    label: LABEL,
    onClick: () => onMenuOpenChange(!menuOpen),
    onKeyDown: (event) => {
      if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
      event.preventDefault();
      onMenuOpenChange(true);
    },
    onMouseDown: (event) => event.preventDefault(),
    ref: chevronRef,
    title: LABEL,
  } satisfies Omit<ComponentProps<typeof ToolbarButton>, "glyph"> & { "data-ask-menu-button": "" };
  const Menu = parts?.SplitButtonMenu;
  const arrow = menuOpen ? "chevron-up" : "chevron-down";
  return (
    <PaletteScope name={tooltips ? null : "page"}>
      <div
        className="relative inline-flex shrink-0 gap-px"
        data-control={CONTROL.splitButton}
        ref={groupRef}
      >
        {action === undefined ? (
          <IconButton {...chevron} data-design-dense="" icon={arrow} variant="secondary" />
        ) : (
          <>
            <ToolbarButton
              aria-describedby={isRefused ? (actionRefusalShownBy ?? ownActionReasonId) : undefined}
              aria-disabled={cannotPress || undefined}
              data-ask-action=""
              form={actionForm}
              joined="left"
              label={actionBusy ?? action}
              onClick={(event) => {
                close();
                if (!cannotPress) return;
                event.preventDefault();
                if (!isBusy && isRefused) onActionRefusedPress?.();
              }}
              title={actionRefusal ?? undefined}
              tone="filled"
              type="submit"
              {...wordsMark}
              {...actionMark}
            />
            {!isRefused || actionRefusalShownBy !== undefined ? null : (
              <span className="sr-only" id={ownActionReasonId} {...wordsMark}>
                {actionRefusal}
              </span>
            )}
            <ToolbarButton
              {...chevron}
              glyph={arrow}
              glyphOnly
              joined="right"
              tone={cannotPress ? "quiet" : "filled"}
            />
          </>
        )}
      </div>
      {!menuOpen ? null : Menu === undefined ? (
        <WaitingPanel
          anchorRef={groupRef}
          label={LABEL}
          onOpenChange={close}
          returnFocusRef={chevronRef}
        />
      ) : (
        <Menu
          anchorRef={chevronRef}
          groups={groups.filter((group) => group.length > 0)}
          label={LABEL}
          onClose={close}
          onRun={run}
          under={groupRef}
          wordsMark={wordsMark}
        />
      )}
    </PaletteScope>
  );
}
