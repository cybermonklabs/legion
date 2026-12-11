import { type KeyboardEvent, type ReactNode, useId, useRef } from "react";
import {
  splitButtonLiveFrame,
  splitButtonRefusedFrame,
  splitButtonRule,
  splitButtonRuleRefused,
} from "../theme/classes";
import { Button } from "./Button";
import { CONTROL } from "./control-names";
import { ChevronIcon } from "./DisclosureToggle";
import { Menu, MenuItem, MenuPopup, MenuTrigger } from "./Menu";
import { FOCUS_RING_CLASS } from "./recipes";
import { useSurface } from "./surface";

/** One of the other actions a split button's menu lists: what it is called, the key that runs it
 *  with its host in hand, and why it cannot run now, which the item's tooltip says (inside
 *  `NoTooltips`, its description). */
export interface SplitButtonItem {
  id: string;
  label: string;
  hotkey: string;
  /** Why the item cannot run now; set, the item is refused and says this as its tooltip, or
   *  inside `NoTooltips` as its accessible description. */
  refused?: string;
  run: () => void;
}

/** Each half is 42 px inside the frame's 1 px border: the 44 px tap target. */
const HALF = "min-h-[42px]";

/**
 * One control for what a host does: its action and, on the same button, a chevron that opens
 * every other action of the host in one menu, each with its key. It is a split button: two halves
 * of one shape with a thin light rule between them. The ask card draws it
 * (`ask-body/useAskCardMenu.tsx`): its action is Answer, or Ask back while the reader asks a question back.
 * While the action cannot be pressed (`actionBusy`, `actionRefusal` or `actionHeld`) the control
 * is an outline with the action in the refused shade and the chevron live, since the menu's
 * actions do not wait on an answer; it fills once the action can be pressed. Following
 * `RefusableButton`, the action (`Button`) uses `aria-disabled` rather than `disabled` so it stays
 * focusable: a press while busy or held is swallowed, and a press while refused calls
 * `onActionRefusedPress`. While refused, `actionRefusal` describes the action via
 * `actionRefusalShownBy` when the host draws the reason on screen, or a visually hidden span
 * otherwise; outside `NoTooltips` it is also the action's `title` and the chevron's is "More
 * actions", while inside `NoTooltips` neither draws a `title` and a refused menu item says why as
 * its description.
 *
 * The menu (`Menu`, Base UI's) groups its items (`groups`, each drawn under a rule from the one
 * before), is placed under the whole control, and is walked with the arrow keys; each item's own
 * key runs it from the open menu as well. Escape, Tab and a run item leave the focus on the
 * chevron, but for a run item that moved the focus on itself: Ask back puts it in the answer box.
 */
export function SplitButton({
  action,
  actionBusy,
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
  action: string;
  /** The label while a press is in flight, or while an upload holds it: `aria-disabled`, and a
   *  press that does nothing (`RefusableButton`'s `busy`). */
  actionBusy?: string;
  /** `aria-disabled`, with the focus and the button's own label kept: a press does not reach the
   *  form's submit, while a press of a refused action still calls `onActionRefusedPress`
   *  (`RefusableButton`'s `held`). */
  actionHeld?: boolean;
  /** Attributes the action button alone carries, beside `wordsMark`: the host's name for the
   *  press in the browser's timings (`data-dd-action-name`, `data-timing-submit`), which no menu
   *  item takes. */
  actionMark?: Readonly<Record<string, string>>;
  /** Why the action cannot be pressed, or null while it can (`RefusableButton`'s `refusal`). */
  actionRefusal?: string | null;
  /** The id of the line on screen that already says `actionRefusal` (`AskAnswerArea`). */
  actionRefusalShownBy?: string;
  groups: readonly (readonly SplitButtonItem[])[];
  menuOpen: boolean;
  /** Told of a press the action's refusal swallowed, for a host whose line reads nothing until
   *  then (`AskAnswerArea`). */
  onActionRefusedPress?: () => void;
  onMenuOpenChange: (open: boolean) => void;
  /** The mark of the words each of its controls holds, where its host divides its own words
   *  from an author's (the ask body's `marks.pageChrome`,
   *  `packages/dispatch/web/src/features/ask-body/ask-text.tsx`):
   *  set on the action, on its own hidden reason, and on each menu item's label and hidden
   *  reason, never on a box that holds two of them - an item with its key among them - so no
   *  two read as one run. */
  wordsMark?: Readonly<Record<string, string>>;
}): ReactNode {
  const ON_PAGE = useSurface()?.splitButton ?? null;
  const tooltips = ON_PAGE === null;
  const reasonId = useId();
  const ownActionReasonId = useId();
  const groupRef = useRef<HTMLDivElement>(null);
  const chevronRef = useRef<HTMLButtonElement>(null);
  const shown = groups.filter((group) => group.length > 0);
  const close = () => onMenuOpenChange(false);
  const run = (item: SplitButtonItem) => {
    if (item.refused !== undefined) return;
    chevronRef.current?.focus();
    close();
    item.run();
  };
  /** Each item's own key runs it while the menu is open; Tab leaves the menu for the chevron. */
  const menuKeys = (event: KeyboardEvent<HTMLElement>) => {
    if (event.key === "Tab") {
      event.preventDefault();
      chevronRef.current?.focus();
      close();
      return;
    }
    const item = shown.flat().find((one) => one.hotkey === event.key);
    if (item !== undefined && !event.metaKey && !event.ctrlKey && !event.altKey) {
      event.preventDefault();
      event.stopPropagation();
      run(item);
    }
  };
  // Refused, busy or held, the action stays focusable (`aria-disabled`), says why it refuses,
  // and the control is drawn in its outline look while the chevron stays live.
  const isBusy = actionBusy !== undefined;
  const isRefused = actionRefusal !== null;
  const cannotPress = isBusy || isRefused || actionHeld;
  const actionReasonId = isRefused ? (actionRefusalShownBy ?? ownActionReasonId) : undefined;
  const frameLook = tooltips
    ? cannotPress
      ? splitButtonRefusedFrame
      : splitButtonLiveFrame
    : cannotPress
      ? ON_PAGE.frame
      : ON_PAGE.liveFrame;
  const ruleLook = tooltips
    ? cannotPress
      ? splitButtonRuleRefused
      : splitButtonRule
    : cannotPress
      ? ON_PAGE.ruleRefused
      : ON_PAGE.rule;
  // On the page the host supplies each half's look; otherwise `Button`'s variants draw them.
  const actionLook = tooltips ? "" : cannotPress ? ON_PAGE.refusedAction : ON_PAGE.live;
  const chevronLook = tooltips
    ? cannotPress
      ? "text-text hover:bg-surface-hover"
      : "bg-primary text-on-primary"
    : cannotPress
      ? ON_PAGE.refusedLive
      : ON_PAGE.live;
  return (
    <div
      className={`relative inline-flex shrink-0 rounded-control border ${frameLook}`}
      data-control={CONTROL.splitButton}
      ref={groupRef}
    >
      <Button
        {...wordsMark}
        {...actionMark}
        aria-describedby={actionReasonId}
        aria-disabled={cannotPress ? true : undefined}
        className={`${HALF} rounded-e-none px-4 font-semibold ${actionLook}`}
        data-ask-action=""
        onClick={(event) => {
          close();
          if (isBusy) {
            event.preventDefault();
            return;
          }
          if (isRefused) {
            event.preventDefault();
            onActionRefusedPress?.();
            return;
          }
          if (actionHeld) {
            event.preventDefault();
          }
        }}
        title={tooltips ? (actionRefusal ?? undefined) : undefined}
        type="submit"
        variant={tooltips && !cannotPress ? "primary" : "ghost"}
      >
        {actionBusy ?? action}
      </Button>
      {!isRefused || actionRefusalShownBy !== undefined ? null : (
        <span className="sr-only" id={ownActionReasonId} {...wordsMark}>
          {actionRefusal}
        </span>
      )}
      <span aria-hidden="true" className={`w-px self-stretch ${ruleLook}`} />
      <Menu
        modal={false}
        open={menuOpen}
        onOpenChange={(next) => onMenuOpenChange(next)}
        restoreFocusTo={() => {
          // The menu gives the focus back once its close completes, after the run item has run, so
          // a focus the item moved on outside the menu stays there; one the close left in the menu
          // or on the page's body goes to the chevron.
          const focused = document.activeElement;
          const movedOn =
            focused instanceof HTMLElement &&
            focused !== document.body &&
            focused.isConnected &&
            focused.closest('[role="menu"]') === null;
          return movedOn ? false : chevronRef.current;
        }}
      >
        <MenuTrigger
          aria-label="More actions"
          className={`${HALF} inline-flex items-center rounded-e-control px-2 ${FOCUS_RING_CLASS} ${chevronLook}`}
          data-ask-menu-button=""
          // A press here must not take the reader's selection of words, which Define reads.
          keepSelection
          onKeyDown={(event) => {
            if (menuOpen) menuKeys(event);
          }}
          ref={chevronRef}
          render={<button type="button" />}
          title={tooltips ? "More actions" : undefined}
        >
          <ChevronIcon expanded={menuOpen} />
        </MenuTrigger>
        <MenuPopup
          align="start"
          anchor={groupRef}
          aria-label="More actions"
          className={`w-60 ${tooltips ? "" : ON_PAGE.menu}`}
          data-anchored-panel=""
          onKeyDown={menuKeys}
          side="bottom"
        >
          <div className="flex flex-col gap-1" data-ask-menu="">
            {shown.map((group, index) => (
              <div className="flex flex-col gap-1" key={group[0]?.id ?? index}>
                {index === 0 ? null : (
                  <div
                    aria-hidden="true"
                    className={`mx-1 h-px ${tooltips ? "bg-border" : ON_PAGE.menuRule}`}
                  />
                )}
                {group.map((item) => {
                  // Inside `NoTooltips` why a refused item cannot run is its description, said
                  // after its name, in place of its tooltip.
                  const described = !tooltips && item.refused !== undefined;
                  return (
                    <MenuItem
                      aria-describedby={described ? `${reasonId}-${item.id}` : undefined}
                      aria-disabled={item.refused !== undefined}
                      // The key is drawn beside the label and told to a screen reader as the
                      // item's shortcut, so the item's name is its label alone.
                      aria-keyshortcuts={item.hotkey === "Esc" ? "Escape" : item.hotkey}
                      aria-label={item.label}
                      className={`group justify-between text-left aria-disabled:text-text-muted ${tooltips ? "" : ON_PAGE.item}`}
                      closeOnClick={false}
                      data-ask-menu-item={item.id}
                      key={item.id}
                      onClick={(event) => {
                        event.preventBaseUIHandler();
                        run(item);
                      }}
                      title={tooltips ? item.refused : undefined}
                    >
                      <span {...wordsMark}>{item.label}</span>
                      <kbd
                        className={`min-w-5 rounded-control px-1 text-center font-mono type-meta font-medium group-aria-disabled:opacity-50 ${tooltips ? "bg-surface-hover text-text-muted" : ON_PAGE.key}`}
                      >
                        {item.hotkey}
                      </kbd>
                      {described ? (
                        <span className="sr-only" id={`${reasonId}-${item.id}`} {...wordsMark}>
                          {item.refused}
                        </span>
                      ) : null}
                    </MenuItem>
                  );
                })}
              </div>
            ))}
          </div>
        </MenuPopup>
      </Menu>
    </div>
  );
}
