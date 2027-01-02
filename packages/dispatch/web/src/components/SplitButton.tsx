import { Icon } from "@legion/design/ui";
import { Fragment, type ReactNode, useEffect, useId, useRef } from "react";
import { ariaKeyshortcuts, keyTokens, useKeymap, useKeymapScope } from "../hooks/keymap";
import {
  menuItemActiveBg,
  menuItemRefusedText,
  menuRule,
  pageHairBorder,
  pageInkBorder,
  pagePaneBg,
  pagePaperBg,
  splitButtonLiveFrame,
  splitButtonRefusedAction,
  splitButtonRefusedFrame,
  splitButtonRefusedLive,
  splitButtonRule,
  splitButtonRuleRefused,
} from "../theme/classes";
import {
  borderDefault,
  card,
  kbdHint,
  pageInkFill,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { AnchoredPanel } from "./AnchoredPanel";
import { CONTROL } from "./control-names";
import { dsControlBox } from "./design-controls";
import { refusableLook } from "./RefusableButton";
import { useTooltips } from "./tooltips";

const ON_PAGE = {
  frame: `${pageLineBorder} ${pagePaperBg}`,
  item: `${pageInkText} not-refused:hover:bg-page-mark focus-visible:bg-page-mark refused:cursor-default refused:text-page-quiet`,
  key: `${pagePaneBg} ${pageMutedText}`,
  live: pageInkFill,
  liveFrame: pageInkBorder,
  menu: `${pageHairBorder} ${pagePaperBg}`,
  menuRule: "bg-page-line",
  refusedAction: "refused:cursor-not-allowed refused:text-page-quiet",
  refusedLive: `${pageMutedText} hover:bg-page-mark`,
  rule: "bg-page-paper/35",
  ruleRefused: "bg-page-line",
} as const;

export interface SplitButtonItem {
  id: string;
  label: string;
  refused?: string;
  run: () => void;
  shortcuts?: readonly string[];
}

interface DrawnShortcut {
  shifted: boolean;
  text: string;
}

function drawnShortcut(shortcut: string): DrawnShortcut {
  const letter = /^Shift\+([A-Za-z])$/.exec(shortcut.trim())?.[1];
  return letter === undefined
    ? { shifted: false, text: keyTokens(shortcut).join(" ") }
    : { shifted: true, text: letter.toUpperCase() };
}

function namedShortcuts(shortcuts: readonly string[]): string {
  return shortcuts
    .map((shortcut) => shortcut.trim())
    .map((shortcut) => (/^[a-z0-9]$/.test(shortcut) ? shortcut : ariaKeyshortcuts([shortcut])))
    .filter((named) => named !== "")
    .join(" ");
}

const HALF = "min-h-[42px]";

const SIZES = {
  regular: { action: `${HALF} pr-3.5 pl-4 text-sm`, chevron: `${HALF} px-2.5` },
  small: { action: "min-h-[26px] px-2 text-xs", chevron: "min-h-[26px] px-1" },
} as const;
const MENU_ITEMS = "[data-ask-menu] [role=menuitem]";
const menuItems = () => [...document.querySelectorAll<HTMLElement>(MENU_ITEMS)];

export function SplitButton({
  action,
  actionBusy,
  actionForm,
  actionHeld = false,
  actionMark,
  actionRefusal = null,
  actionRefusalShownBy,
  groups,
  look,
  menuOpen,
  onActionRefusedPress,
  onMenuOpenChange,
  size = "regular",
  wordsMark,
}: {
  action?: string;
  actionBusy?: string;
  /** The id of the form the action submits, for an action drawn outside that form. */
  actionForm?: string;
  actionHeld?: boolean;
  actionMark?: Readonly<Record<string, string>>;
  actionRefusal?: string | null;
  actionRefusalShownBy?: string;
  groups: readonly (readonly SplitButtonItem[])[];
  look?: "card";
  menuOpen: boolean;
  onActionRefusedPress?: () => void;
  onMenuOpenChange: (open: boolean) => void;
  size?: keyof typeof SIZES;
  wordsMark?: Readonly<Record<string, string>>;
}): ReactNode {
  const tooltips = useTooltips();
  const reasonId = useId();
  const ownActionReasonId = useId();
  const groupRef = useRef<HTMLDivElement>(null);
  const chevronRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const shown = groups.filter((group) => group.length > 0);
  const close = () => onMenuOpenChange(false);
  const run = (item: SplitButtonItem) => {
    if (item.refused !== undefined) return;
    chevronRef.current?.focus();
    close();
    item.run();
  };
  useKeymapScope(menuOpen ? "dialog" : null);
  useKeymap(
    "dialog",
    menuOpen
      ? shown
          .flat()
          .filter((item) => item.shortcuts?.length)
          .map((item) => ({
            effect: "moves nothing" as const,
            inEditable: true,
            id: `split-menu-${item.id}`,
            keys: item.shortcuts ?? [],
            label: item.label,
            palette: false,
            run: () => run(item),
            suppressRepeat: true,
            when: () => menuRef.current?.contains(document.activeElement) === true,
          }))
      : []
  );
  useEffect(() => {
    if (!menuOpen) return;
    menuItems()
      .find((item) => item.getAttribute("aria-disabled") !== "true")
      ?.focus();
  }, [menuOpen]);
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
  const actionLook = tooltips
    ? cannotPress
      ? splitButtonRefusedAction
      : `${primaryButtonBg} ${primaryButtonEnabledHoverBg}`
    : cannotPress
      ? ON_PAGE.refusedAction
      : ON_PAGE.live;
  const ruleLook = tooltips
    ? cannotPress
      ? splitButtonRuleRefused
      : splitButtonRule
    : cannotPress
      ? ON_PAGE.ruleRefused
      : ON_PAGE.rule;
  const chevronLook = tooltips
    ? cannotPress
      ? splitButtonRefusedLive
      : `${primaryButtonBg} ${primaryButtonEnabledHoverBg}`
    : cannotPress
      ? ON_PAGE.refusedLive
      : ON_PAGE.live;
  return (
    <div
      className={`relative inline-flex shrink-0 ${look === "card" ? "rounded-md" : "rounded-lg border shadow-xs"} ${action === undefined ? "" : frameLook}`}
      data-control={CONTROL.splitButton}
      ref={groupRef}
    >
      {action === undefined ? null : (
        <>
          {/* biome-ignore lint/plugin/native-control: main's action half of the split control, now drawn only when there is an action; the design Button takes no className, so it cannot draw this half unchanged */}
          <button
            aria-describedby={actionReasonId}
            aria-disabled={cannotPress ? true : undefined}
            // biome-ignore lint/plugin/literal-style: main's page look of this half, kept as is, with its size from SIZES; the card look is the shared dsControlBox
            className={`${look === "card" ? `${dsControlBox} rounded-r-none` : `${SIZES[size].action} rounded-l-[7px]`} font-semibold ${actionLook}`}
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
            form={actionForm}
            type="submit"
            {...wordsMark}
            {...actionMark}
          >
            {actionBusy ?? action}
          </button>
          {!isRefused || actionRefusalShownBy !== undefined ? null : (
            <span className="sr-only" id={ownActionReasonId} {...wordsMark}>
              {actionRefusal}
            </span>
          )}
          <span aria-hidden="true" className={`w-px self-stretch ${ruleLook}`} />
        </>
      )}
      <button
        aria-expanded={menuOpen}
        aria-haspopup="menu"
        aria-label="More actions"
        className={
          look === "card"
            ? action === undefined
              ? refusableLook("card-secondary", tooltips)
              : `${dsControlBox} rounded-l-none ${chevronLook}`
            : // biome-ignore lint/plugin/literal-style: main's page look of the chevron half, kept as is; only the size moved to SIZES
              `${SIZES[size].chevron} flex items-center rounded-r-[7px] ${chevronLook}`
        }
        data-ask-menu-button=""
        onClick={() => onMenuOpenChange(!menuOpen)}
        onKeyDown={(event) => {
          if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
          event.preventDefault();
          onMenuOpenChange(true);
        }}
        onMouseDown={(event) => event.preventDefault()}
        ref={chevronRef}
        title={tooltips ? "More actions" : undefined}
        type="button"
      >
        <Icon name={menuOpen ? "chevron-up" : "chevron-down"} />
      </button>
      {menuOpen ? (
        <AnchoredPanel
          anchorRef={groupRef}
          className={`z-50 w-68 max-w-[calc(100vw-1rem)] rounded-lg border p-1 shadow-lg outline-none ${tooltips ? `${card} ${borderDefault}` : ON_PAGE.menu}`}
          label="More actions"
          onDismiss={close}
          returnFocusRef={chevronRef}
          role="menu"
        >
          {/* biome-ignore lint/a11y/noStaticElementInteractions: the keys of the menu around it (the panel is its `role="menu"`): arrows walk its items and each item's key runs it; the items are its buttons */}
          <div
            data-ask-menu=""
            onKeyDown={(event) => {
              const list = menuItems();
              const at = event.target instanceof HTMLElement ? list.indexOf(event.target) : -1;
              if (event.key === "ArrowDown" || event.key === "ArrowUp") {
                event.preventDefault();
                const step = event.key === "ArrowDown" ? 1 : -1;
                list[(at + step + list.length) % list.length]?.focus();
                return;
              }
              const bare = !(event.altKey || event.ctrlKey || event.metaKey || event.shiftKey);
              if (bare && (event.key === "Home" || event.key === "End")) {
                event.preventDefault();
                (event.key === "Home" ? list[0] : list.at(-1))?.focus();
                return;
              }
              if (event.key === "Tab") {
                event.preventDefault();
                chevronRef.current?.focus();
                close();
              }
            }}
            ref={menuRef}
          >
            {shown.map((group, index) => (
              <div key={group[0]?.id ?? index}>
                {index === 0 ? null : (
                  <div
                    aria-hidden="true"
                    className={`mx-1 my-1 h-px ${tooltips ? menuRule : ON_PAGE.menuRule}`}
                  />
                )}
                {group.map((item) => {
                  const described = !tooltips && item.refused !== undefined;
                  const shortcuts = item.shortcuts ?? [];
                  const key = {
                    drawn: shortcuts.map((shortcut) => ({ shortcut, ...drawnShortcut(shortcut) })),
                    named: namedShortcuts(shortcuts),
                  };
                  return (
                    <button
                      aria-describedby={described ? `${reasonId}-${item.id}` : undefined}
                      aria-disabled={item.refused !== undefined}
                      aria-keyshortcuts={key.named || undefined}
                      aria-label={item.label}
                      // biome-ignore lint/plugin/literal-style: main's menu item inset (px-2.5), kept as is; the card look changes only the item's height, and the drawn Shift only the gap before the key
                      className={`group flex ${look === "card" ? "ds-control h-7 max-md:h-9 touch-floor:h-[44px]" : "min-h-11 sm:min-h-9"} w-full items-center justify-between gap-4 rounded-md px-2.5 text-left text-sm outline-none ${tooltips ? `${textSecondaryOnSurface} ${menuItemActiveBg} ${menuItemRefusedText}` : ON_PAGE.item}`}
                      data-ask-menu-item={item.id}
                      key={item.id}
                      onClick={() => run(item)}
                      role="menuitem"
                      title={tooltips ? item.refused : undefined}
                      type="button"
                    >
                      <span {...wordsMark}>{item.label}</span>
                      {key.drawn.length > 0 ? (
                        <kbd
                          className={`inline-flex min-h-5 min-w-5 items-center justify-center rounded-md px-1 font-mono text-xs font-medium group-aria-disabled:opacity-50 ${tooltips ? kbdHint : ON_PAGE.key}`}
                        >
                          {key.drawn.map(({ shortcut, shifted, text }, index) => (
                            <Fragment key={shortcut}>
                              {index === 0 ? null : <span className="px-1">/</span>}
                              {shifted ? (
                                <span className="flex items-center justify-center [&>svg]:size-3">
                                  <Icon name="shift" />
                                  {text}
                                </span>
                              ) : (
                                text
                              )}
                            </Fragment>
                          ))}
                        </kbd>
                      ) : null}
                      {described ? (
                        <span className="sr-only" id={`${reasonId}-${item.id}`} {...wordsMark}>
                          {item.refused}
                        </span>
                      ) : null}
                    </button>
                  );
                })}
              </div>
            ))}
          </div>
        </AnchoredPanel>
      ) : null}
    </div>
  );
}
