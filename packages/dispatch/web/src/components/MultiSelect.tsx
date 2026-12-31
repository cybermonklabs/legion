import {
  type IconName,
  Listbox,
  type ListboxSearchProps,
  PaletteEnd,
  PaletteScope,
  type RestoreFocus,
  scrollToShow,
  shownSpan,
  ToolbarButton,
} from "@legion/design/ui";
import {
  type FocusEvent,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useEffectEvent,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { REQUEST_DEADLINE_MS } from "../api/client";
import { appKeymap } from "../features/shell/keymap";
import { watchFocusLeaving } from "../features/shell/roving";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { pageHairBorder, pagePaperBg } from "../theme/classes";
import {
  borderDefault,
  pageLineBorder,
  pageMutedText,
  surfaceMutedBg,
  textSecondaryOnCanvas,
} from "../theme/shell-classes";
import { type ControlName, type ControlSize, controlPadding } from "./control-names";
import { ChevronIcon } from "./DisclosureToggle";
import { FieldChoice, FieldClear, FieldEmpty, FieldFailure, FieldSearch } from "./field-list";
import { armHeldControl, armPickFrom, focusLost } from "./focus-place";
import { PanelPopover } from "./PanelPopover";
import type { PanelDismissal } from "./PanelPopoverBody";
import { abortOnReaderAct } from "./reader-acts";
import { TruncatedText } from "./TruncatedText";
import { useTooltips } from "./tooltips";

function fold(value: string | undefined): string {
  return (value ?? "").trim().toLocaleLowerCase();
}

interface Opening {
  among: readonly string[] | null;
  readonly query: string;
  resized: ResizeObserver | null;
  readonly value: string;
}

function letGo(opening: { current: Opening | null }): void {
  opening.current?.resized?.disconnect();
  opening.current = null;
}

function dropRepeats(key: string): void {
  const heard = (event: globalThis.KeyboardEvent) => {
    if (event.key === key && event.repeat) {
      event.preventDefault();
      event.stopImmediatePropagation();
      return;
    }
    if (event.type === "keyup" && event.key !== key) return;
    window.removeEventListener("keydown", heard, true);
    window.removeEventListener("keyup", heard, true);
  };
  window.addEventListener("keydown", heard, true);
  window.addEventListener("keyup", heard, true);
}

function placesAround(control: Element): Element[] {
  const places: Element[] = [];
  for (let at = control.parentElement; at !== null && at !== document.body; at = at.parentElement) {
    places.push(at);
  }
  return places;
}

function drawnAgain(control: Element, places: readonly Element[]): HTMLElement | null {
  const name = control.getAttribute(CONTROL_NAME_ATTRIBUTE);
  if (name === null) return null;
  for (const place of places) {
    if (!place.isConnected) continue;
    const again = place.querySelector<HTMLElement>(
      `[${CONTROL_NAME_ATTRIBUTE}="${CSS.escape(name)}"]`
    );
    if (again !== null) return again;
  }
  return null;
}

function whenDrawnAgain(first: Element, page: string, found: (again: HTMLElement) => void): void {
  let control = first;
  let places = placesAround(first);
  const follows = () => {
    if (control.isConnected) return true;
    if (!focusLost() || window.location.pathname !== page) return false;
    const again = drawnAgain(control, places);
    if (again === null) return true;
    control = again;
    places = placesAround(again);
    found(again);
    return document.activeElement === again;
  };
  queueMicrotask(() => {
    if (control.isConnected || !follows()) return;
    const waiting = abortOnReaderAct();
    const stop = () => waiting.abort();
    const watcher = new MutationObserver(() => {
      if (!follows()) stop();
    });
    const forgetFocus = watchFocusLeaving((into) => into === control, stop);
    waiting.signal.addEventListener("abort", () => {
      watcher.disconnect();
      forgetFocus();
    });
    AbortSignal.timeout(REQUEST_DEADLINE_MS).addEventListener("abort", stop);
    watcher.observe(document.body, { childList: true, subtree: true });
  });
}

type Awaiting =
  | { readonly query: string }
  | { readonly picked: boolean; readonly pointer: boolean; readonly value: string }
  | { readonly cleared: true };

export type ListClosing = PanelDismissal | "pick" | "trigger";

export interface MenuControl {
  readonly onOpenChange?: (open: boolean) => void;
  readonly open?: boolean;
  readonly restoreFocusTo?: RestoreFocus;
}

export function useMenuOpen({
  onOpenChange,
  open: controlled,
}: MenuControl): readonly [boolean, (open: boolean) => void] {
  const [own, setOwn] = useState(false);
  return [
    controlled ?? own,
    (next) => {
      if (controlled === undefined) setOwn(next);
      onOpenChange?.(next);
    },
  ];
}

export interface ListMarks {
  readonly search?: Readonly<Record<`data-${string}`, string>>;
  readonly trigger?: Readonly<Record<`data-${string}`, string>>;
}

export const CONTROL_NAME_ATTRIBUTE = "data-control-name";

const ON_PAGE = {
  panel: pageHairBorder,
  trigger: `min-h-11 rounded-lg border px-3 py-2 text-sm font-semibold ${pageLineBorder} ${pagePaperBg} ${pageMutedText}`,
} as const;

interface SharedProps {
  readonly afterOptions?: ReactNode;
  readonly anchorRef?: RefObject<HTMLElement | null>;
  readonly canCreate?: (value: string) => boolean;
  readonly children?: ReactNode;
  readonly chevron?: boolean;
  readonly createLabel?: (value: string) => string;
  readonly disabledOption?: { readonly label: string; readonly value: string };
  readonly control?: ControlName;
  readonly ariaDisabled?: boolean;
  readonly error?: string | null;
  readonly emptyMessage: string;
  readonly focusOnOpen?: boolean;
  readonly label: string;
  readonly loadingMessage?: string;
  readonly marks?: ListMarks;
  readonly normalizeValue?: (value: string) => string;
  readonly onOpenChange: (open: boolean, closedBy?: ListClosing) => void;
  readonly onQueryChange?: (query: string) => void;
  readonly onScrollEnd?: (() => void) | undefined;
  readonly onTriggerFocus?: (from: Element | null) => void;
  readonly open: boolean;
  readonly options: readonly string[];
  readonly optionLabel?: (value: string) => string | undefined;
  readonly optionDetail?: (value: string) => string | undefined;
  readonly optionDetailLabel?: (value: string) => string | undefined;
  readonly searchInvalid?: boolean;
  readonly searchLabel: string;
  readonly searchPlaceholder?: string;
  readonly size?: ControlSize;
  readonly staysPut?: boolean;
  readonly triggerAriaLabel?: string;
  readonly triggerClassName?: string;
  readonly triggerDescribedBy?: string;
  readonly triggerTextClassName?: string;
  readonly triggerTitle?: string;
  readonly wholeWords?: boolean;
}

interface MultipleProps extends SharedProps {
  readonly clearable?: boolean;
  readonly mode?: "multiple";
  readonly onChange: (selected: string[]) => void;
  readonly onCreate?: (value: string) => void;
  readonly selected: readonly string[];
}

interface SingleProps extends SharedProps {
  readonly mode: "single";
  readonly menuKeys?: boolean;
  readonly onCreate?: (value: string) => boolean;
  readonly onPick: (value: string) => void;
  readonly optionShortcut?: (value: string) => string | undefined;
  readonly restoreFocusTo?: RestoreFocus;
  readonly value?: string;
}

type TriggerFace =
  | { readonly disabled?: boolean; readonly triggerGlyph?: undefined }
  | {
      readonly disabled?: undefined;
      readonly triggerGlyph: { readonly icon: IconName; readonly tinted: boolean };
    };

export type MultiSelectProps = (MultipleProps | SingleProps) & TriggerFace;

export function MultiSelect(props: MultiSelectProps): ReactNode {
  const {
    anchorRef,
    ariaDisabled = false,
    canCreate = () => true,
    children,
    chevron = true,
    control,
    createLabel = (value: string) => `Create "${value}"`,
    disabled = false,
    disabledOption,
    emptyMessage,
    error = null,
    focusOnOpen = true,
    label,
    loadingMessage,
    marks,
    normalizeValue = fold,
    onOpenChange,
    onQueryChange,
    onScrollEnd,
    onTriggerFocus,
    open,
    options,
    optionDetail,
    optionDetailLabel,
    optionLabel = (value: string) => value,
    searchInvalid,
    searchLabel,
    searchPlaceholder = searchLabel,
    size,
    staysPut,
    triggerAriaLabel,
    triggerClassName,
    triggerDescribedBy,
    triggerGlyph,
    triggerTextClassName = "",
    triggerTitle,
    wholeWords,
  } = props;
  const single = props.mode === "single";
  const { menuKeys, optionShortcut, restoreFocusTo }: Partial<SingleProps> =
    props.mode === "single" ? props : {};
  const optionOfKey = (key: string) =>
    optionShortcut === undefined
      ? undefined
      : options.find((option) => optionShortcut(option) === key);
  const clearable = props.mode !== "single" && (props.clearable ?? true);
  const selected =
    props.mode !== "single" ? props.selected : props.value === undefined ? [] : [props.value];
  const id = useId();
  const panelId = `${id}-panel`;
  const tooltips = useTooltips();
  const trigger =
    triggerClassName === undefined
      ? tooltips
        ? `rounded-lg border text-sm font-semibold ${controlPadding[size ?? "comfortable"]} ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnCanvas}`
        : ON_PAGE.trigger
      : size === undefined
        ? triggerClassName
        : `${controlPadding[size]} ${triggerClassName}`;
  const listboxId = `${id}-options`;
  const errorId = `${id}-error`;
  const nameId = `${id}-name`;
  const shownId = `${id}-shown`;
  const optionId = (value: string) => `${id}-option-${encodeURIComponent(value)}`;
  const [query, setQuery] = useState("");
  const [activeValue, setActiveValue] = useState<string | null | undefined>(undefined);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const openerRef = useRef<HTMLElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const wasOpen = useRef(false);
  const opensOn = useRef<string | undefined>(undefined);
  const opensAt = useRef<string | undefined>(undefined);
  const opensWith = useRef("");
  const givingBack = useRef(false);
  const opening = useRef<Opening | null>(null);
  const awaiting = useRef<Awaiting | null>(null);

  const searchText = query.trim();
  const needle = normalizeValue(searchText);
  const labelOf = (option: string) => optionLabel(option) ?? option;
  const visibleOptions = open
    ? options.filter((option) => normalizeValue(labelOf(option)).includes(needle))
    : [];
  const visibleDisabledOption =
    open && disabledOption !== undefined && normalizeValue(disabledOption.label).includes(needle)
      ? disabledOption
      : undefined;
  const createValue =
    open &&
    props.onCreate !== undefined &&
    searchText !== "" &&
    canCreate(searchText) &&
    !options.some(
      (option) => normalizeValue(option) === needle || normalizeValue(labelOf(option)) === needle
    )
      ? searchText
      : undefined;
  const rows = createValue === undefined ? visibleOptions : [...visibleOptions, createValue];
  const activeRow =
    activeValue === null
      ? undefined
      : ((activeValue === undefined
          ? undefined
          : (rows.find((row) => row === activeValue) ??
            rows.find((row) => normalizeValue(row) === normalizeValue(activeValue)))) ?? rows[0]);
  useLayoutEffect(() => {
    if (open && activeValue === undefined && activeRow !== undefined) {
      setActiveValue(activeRow);
    }
  });
  const note =
    error !== null
      ? undefined
      : (loadingMessage ??
        (rows.length === 0 && visibleDisabledOption === undefined ? emptyMessage : undefined));

  const giveBack = (): HTMLElement | null => {
    const named = restoreFocusTo?.();
    if (named === false) return null;
    givingBack.current = true;
    try {
      if (named?.isConnected && named.closest("[hidden]") === null) {
        named.focus({ preventScroll: true });
        if (document.activeElement === named) return named;
      }
      const opener = anchorRef === undefined ? triggerRef.current : openerRef.current;
      opener?.focus({ preventScroll: true });
      return opener;
    } finally {
      givingBack.current = false;
    }
  };
  const returnLost = useRef<() => void>(giveBack);
  returnLost.current = () => {
    if (restoreFocusTo === undefined) triggerRef.current?.focus({ preventScroll: true });
    else giveBack();
  };
  const followMoved = useRef<(control: HTMLElement) => void>(() => undefined);
  followMoved.current = (control) => {
    const named = restoreFocusTo?.();
    if (named === false) return;
    if (named?.isConnected) named.focus();
    if (focusLost()) control.focus();
  };
  useLayoutEffect(() => {
    const trigger = triggerRef.current;
    if (!open || !menuKeys || trigger === null) return;
    const page = window.location.pathname;
    return () => whenDrawnAgain(trigger, page, (moved) => followMoved.current(moved));
  }, [menuKeys, open]);
  const changeFromPanel = (next: boolean, how: PanelDismissal) => {
    if (!givingBack.current) onOpenChange(next, how);
  };
  const isPicked = (value: string) =>
    selected.some((current) => normalizeValue(current) === normalizeValue(value));
  const armPick = (opener: HTMLElement | null) => {
    if (anchorRef === undefined) {
      for (const held of new Set([opener, triggerRef.current])) {
        if (held !== null) armPickFrom(held);
      }
    } else if (opener !== null) {
      const panel = inputRef.current?.closest<HTMLElement>('[role="dialog"]') ?? null;
      if (panel !== null) armHeldControl(opener, panel);
      armHeldControl(opener);
    }
  };
  opensOn.current =
    open && props.mode === "single"
      ? (options.find((option) => option === props.value) ?? options.find(isPicked) ?? props.value)
      : undefined;
  const choose = (value: string, pointer: boolean) => {
    setActiveValue(value);
    if (props.mode === "single") {
      onOpenChange(false, "pick");
      const opener = giveBack();
      armPick(opener);
      props.onPick(value);
      return;
    }
    const picked = isPicked(value);
    awaiting.current = { picked, pointer, value };
    props.onChange(
      picked
        ? selected.filter((current) => normalizeValue(current) !== normalizeValue(value))
        : [...selected, value]
    );
  };
  const create = (value: string) => {
    setActiveValue(value);
    if (props.mode !== "single") {
      props.onCreate?.(value);
      setQuery("");
      awaiting.current = { query: "" };
    } else if (props.onCreate?.(value) === true) {
      onOpenChange(false, "pick");
      const opener = giveBack();
      armPick(opener);
    }
  };

  useLayoutEffect(() => {
    if (!open) {
      letGo(opening);
      awaiting.current = null;
      openerRef.current = null;
      return;
    }
    if (openerRef.current === null) {
      openerRef.current =
        document.activeElement instanceof HTMLElement ? document.activeElement : null;
    }
    const value = opensAt.current ?? opensOn.current;
    opensAt.current = undefined;
    setQuery(opensWith.current);
    setActiveValue(value);
    opening.current =
      value === undefined ? null : { among: null, query: opensWith.current, resized: null, value };
    opensWith.current = "";
  }, [open]);
  useEffect(() => {
    if (!open && wasOpen.current && focusLost()) {
      returnLost.current();
    }
    wasOpen.current = open;
  }, [open]);

  const search = (text: string) => {
    letGo(opening);
    awaiting.current = { query: text };
    setQuery(text);
    setActiveValue(undefined);
    onQueryChange?.(text);
  };

  const handleTriggerKeyDown = (event: KeyboardEvent<HTMLButtonElement>) => {
    if (disabled || ariaDisabled || event.ctrlKey || event.metaKey) return;
    const arrow = event.key === "ArrowDown" || event.key === "ArrowUp";
    const typed = !event.altKey && event.key.length === 1 && event.key !== " ";
    if (open || (!arrow && !typed)) return;
    if (menuKeys && typed && appKeymap.effectOf(event.nativeEvent) !== undefined) return;
    event.preventDefault();
    const keyed = typed ? optionOfKey(event.key) : undefined;
    if (keyed !== undefined) {
      opensAt.current = keyed;
    } else if (typed) {
      opensWith.current = event.key;
      onQueryChange?.(event.key);
    }
    onOpenChange(true);
  };

  const focusSearchFirst = (event: { readonly currentTarget: EventTarget }) => {
    if (event.currentTarget === document.activeElement) inputRef.current?.focus();
  };
  const focusedPress = useRef<{ readonly picked: boolean; readonly value: string } | null>(null);
  const noteFocusedRow = (event: { readonly currentTarget: EventTarget }, value: string) => {
    focusedPress.current =
      event.currentTarget === document.activeElement ? { picked: isPicked(value), value } : null;
  };
  useEffect(() => {
    const pressed = focusedPress.current;
    if (pressed === null) return;
    if (!open) {
      focusedPress.current = null;
      return;
    }
    if (isPicked(pressed.value) === pressed.picked) return;
    focusedPress.current = null;
    if (focusLost()) inputRef.current?.focus();
  });

  const [footKept, setFootKept] = useState(false);
  const drawsFoot = open && clearable && (selected.length > 0 || footKept);
  if (drawsFoot !== footKept) setFootKept(drawsFoot);
  const [head, setHead] = useState<HTMLLabelElement | null>(null);
  const footRef = useRef<HTMLDivElement>(null);
  const rowsShown = () => {
    const box = head?.parentElement ?? null;
    if (head === null || box === null) return null;
    const top = head.getBoundingClientRect().bottom;
    const bottom = footRef.current?.getBoundingClientRect().top ?? shownSpan(box).bottom;
    return { bottom, box, top };
  };
  const showOption = (value: string) => {
    const option = document.getElementById(optionId(value));
    if (option === null) return;
    const shown = rowsShown();
    if (shown !== null) scrollToShow(shown.box, option.getBoundingClientRect(), shown);
  };
  const markActive = (value: string) => {
    letGo(opening);
    awaiting.current = null;
    setActiveValue(value);
    showOption(value);
  };
  useLayoutEffect(() => {
    const awaited = awaiting.current;
    if (awaited === null) return;
    const answered =
      "query" in awaited
        ? awaited.query === query
        : "value" in awaited
          ? isPicked(awaited.value) !== awaited.picked
          : selected.length === 0;
    if (!answered) return;
    awaiting.current = null;
    if (activeRow === undefined) return;
    if (!("pointer" in awaited && awaited.pointer)) {
      showOption(activeRow);
      return;
    }
    const shown = rowsShown();
    if (shown === null) return;
    const whole = (row: string) => {
      const drawn = document.getElementById(optionId(row))?.getBoundingClientRect();
      return drawn !== undefined && drawn.top >= shown.top && drawn.bottom <= shown.bottom;
    };
    if (!whole(activeRow)) setActiveValue(rows.find(whole) ?? null);
  });
  useLayoutEffect(() => {
    const opened = opening.current;
    if (opened === null || head === null || opened.query !== query) return;
    const drawn = rows.map((row) =>
      JSON.stringify(
        row === createValue ? [row, createLabel(row)] : [row, labelOf(row), optionDetail?.(row)]
      )
    );
    const { among } = opened;
    if (among?.length === drawn.length && among.every((row, at) => row === drawn[at])) return;
    opened.among = drawn;
    if (rows.includes(opened.value)) showOption(opened.value);
  });
  const showOnResize = useEffectEvent(showOption);
  useEffect(() => {
    const box = head?.parentElement ?? null;
    const kept = opening.current;
    if (!open || kept === null || head === null || box === null) return;
    const resized = new ResizeObserver(() => showOnResize(kept.value));
    resized.observe(box);
    kept.resized = resized;
    const moved = () => letGo(opening);
    const outsideHead = (event: Event) => {
      if (!(event.target instanceof Node && head.contains(event.target))) moved();
    };
    const keyed = (event: globalThis.KeyboardEvent) => {
      const paging = event.key === "PageUp" || event.key === "PageDown";
      if (paging || event.target !== inputRef.current) moved();
    };
    const heard = { capture: true, passive: true };
    box.addEventListener("wheel", moved, heard);
    box.addEventListener("touchmove", moved, heard);
    box.addEventListener("pointerdown", outsideHead, heard);
    box.addEventListener("focusin", outsideHead, heard);
    box.addEventListener("keydown", keyed, heard);
    return () => {
      resized.disconnect();
      box.removeEventListener("wheel", moved, true);
      box.removeEventListener("touchmove", moved, true);
      box.removeEventListener("pointerdown", outsideHead, true);
      box.removeEventListener("focusin", outsideHead, true);
      box.removeEventListener("keydown", keyed, true);
    };
  }, [head, open]);

  const chooseByKey = (value: string) => {
    const drawn = document.getElementById(optionId(value));
    if (drawn !== null) drawn.click();
    else if (visibleOptions.includes(value)) choose(value, false);
  };

  const handleKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (inputMethodKey(event)) return;
    const modified = event.altKey || event.ctrlKey || event.metaKey;
    const keyed = modified ? undefined : optionOfKey(event.key);
    if (keyed !== undefined) {
      event.preventDefault();
      if (event.repeat) return;
      dropRepeats(event.key);
      chooseByKey(keyed);
      return;
    }
    const toEnd = event.key === "End";
    if (menuKeys && (toEnd || event.key === "Home") && !modified && !event.shiftKey) {
      event.preventDefault();
      const row = toEnd ? rows.at(-1) : rows[0];
      if (row !== undefined) markActive(row);
      return;
    }
    if (event.key === "ArrowDown" && rows.length > 0) {
      event.preventDefault();
      const index = activeRow === undefined ? -1 : rows.indexOf(activeRow);
      markActive(rows[(index + 1) % rows.length]);
      return;
    }
    if (event.key === "ArrowUp" && rows.length > 0) {
      event.preventDefault();
      const index = activeRow === undefined ? 0 : rows.indexOf(activeRow);
      markActive(rows[(index - 1 + rows.length) % rows.length]);
      return;
    }
    if (event.key === "Enter" && activeRow !== undefined) {
      event.preventDefault();
      if (menuKeys) dropRepeats(event.key);
      if (activeRow === createValue) {
        create(activeRow);
      } else {
        choose(activeRow, false);
      }
      return;
    }
    if (event.key === "Tab") {
      event.preventDefault();
      if (anchorRef !== undefined || restoreFocusTo !== undefined) giveBack();
      onOpenChange(false, "tab");
    }
  };

  const searchBox: ListboxSearchProps = {
    "aria-activedescendant": activeRow === undefined ? undefined : optionId(activeRow),
    "aria-controls": listboxId,
    "aria-describedby": error === null ? undefined : errorId,
    "aria-invalid": searchInvalid || undefined,
    "aria-label": searchLabel,
    ...marks?.search,
    disabled,
    onChange: (event) => search(event.target.value),
    onKeyDown: handleKeyDown,
    placeholder: searchPlaceholder,
    ref: inputRef,
    value: query,
  };

  const pickedLabel = single && selected[0] !== undefined ? labelOf(selected[0]) : undefined;
  const triggerText = single
    ? (children ?? pickedLabel ?? label)
    : (children ?? (selected.length === 0 ? label : `${label} · ${selected.length}`));
  const triggerName = triggerAriaLabel ?? label;
  const namedBy = !single
    ? undefined
    : triggerText === triggerName
      ? nameId
      : `${nameId} ${shownId}`;

  const pressed = {
    "aria-controls": open ? panelId : undefined,
    "aria-describedby": triggerDescribedBy,
    "aria-disabled": ariaDisabled || undefined,
    "aria-expanded": open,
    "aria-haspopup": "listbox",
    "aria-label": single ? undefined : triggerAriaLabel,
    "aria-labelledby": namedBy,
    "data-control": control,
    ...(single ? { [CONTROL_NAME_ATTRIBUTE]: triggerName } : {}),
    ...marks?.trigger,
    onClick: () => {
      if (!open) {
        onOpenChange(true);
        return;
      }
      onOpenChange(false, "trigger");
      if (restoreFocusTo !== undefined) giveBack();
    },
    onFocus: (event: FocusEvent<HTMLButtonElement>) => {
      if (!wasOpen.current) onTriggerFocus?.(event.relatedTarget);
    },
    onKeyDown: handleTriggerKeyDown,
    ref: triggerRef,
  } as const;
  const ownTrigger =
    triggerGlyph !== undefined ? (
      <ToolbarButton
        {...pressed}
        glyph={triggerGlyph.icon}
        glyphOnly
        label={label}
        size={size}
        tone={triggerGlyph.tinted ? "tint" : "quiet"}
      />
    ) : (
      <>
        {single ? (
          <span hidden id={nameId}>
            {triggerName}
          </span>
        ) : null}
        {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control for a trigger that shows its value and takes a class of its own from each caller; the design package has no part with those looks */}
        <button {...pressed} className={trigger} disabled={disabled} type="button">
          {chevron ? (
            <span
              className="flex min-w-0 grow items-center gap-1"
              id={single ? shownId : undefined}
            >
              {tooltips ? (
                <TruncatedText
                  className={`min-w-0 grow ${triggerTextClassName}`}
                  title={triggerTitle ?? pickedLabel}
                >
                  {triggerText}
                </TruncatedText>
              ) : (
                <span className={`min-w-0 grow [overflow-wrap:anywhere] ${triggerTextClassName}`}>
                  {triggerText}
                </span>
              )}
              <ChevronIcon expanded={open} />
            </span>
          ) : single ? (
            <span
              className={triggerTextClassName === "" ? undefined : triggerTextClassName}
              id={shownId}
            >
              {triggerText}
            </span>
          ) : (
            triggerText
          )}
        </button>
      </>
    );

  return (
    <>
      {anchorRef === undefined ? ownTrigger : null}
      <PaletteScope name={tooltips ? null : "page"}>
        {open ? (
          <PanelPopover
            anchorRef={anchorRef ?? triggerRef}
            className={`max-h-[min(18rem,var(--available-height))] w-[294px] ${single ? "" : "[overflow-anchor:none]"} ${tooltips ? "" : ON_PAGE.panel}`}
            childrenAtOnce
            dialog={anchorRef !== undefined}
            focusOnOpen={focusOnOpen}
            giveBack={restoreFocusTo === undefined ? undefined : giveBack}
            id={panelId}
            label={anchorRef === undefined ? undefined : label}
            onOpenChange={changeFromPanel}
            onScroll={({ currentTarget }) => {
              const { clientHeight, scrollHeight, scrollTop } = currentTarget;
              if (scrollHeight - clientHeight - scrollTop <= 1) onScrollEnd?.();
            }}
            open
            returnFocusRef={anchorRef === undefined ? triggerRef : openerRef}
            staysPut={staysPut}
          >
            <PaletteEnd>
              <FieldSearch headRef={setHead} input={searchBox} />
              <Listbox aria-label={`${label} options`} id={listboxId} multiple={!single}>
                {visibleDisabledOption === undefined ? null : (
                  <FieldChoice
                    active={false}
                    aria-disabled="true"
                    held
                    mark={single ? "check" : "box"}
                    onMouseDown={(event) => event.preventDefault()}
                    selected={isPicked(visibleDisabledOption.value)}
                    words={visibleDisabledOption.label}
                  />
                )}
                {visibleOptions.map((option) => {
                  const words = labelOf(option);
                  const detail = optionDetail?.(option);
                  const spokenDetail = optionDetailLabel?.(option) ?? detail;
                  return (
                    <FieldChoice
                      active={activeRow === option}
                      {...(spokenDetail === undefined
                        ? {}
                        : { "aria-label": `${words}, ${spokenDetail}` })}
                      detail={detail}
                      disabled={disabled}
                      id={optionId(option)}
                      key={option}
                      mark={single ? "check" : "box"}
                      onClick={(event) => choose(option, event.detail > 0)}
                      onClickCapture={(event) => noteFocusedRow(event, option)}
                      onMouseDown={(event) => event.preventDefault()}
                      selected={isPicked(option)}
                      shortcut={optionShortcut?.(option)}
                      whole={wholeWords}
                      words={words}
                    />
                  );
                })}
                {note === undefined ? null : <FieldEmpty>{note}</FieldEmpty>}
                {createValue === undefined ? null : (
                  <FieldChoice
                    active={activeRow === createValue}
                    disabled={disabled}
                    id={optionId(createValue)}
                    mark="plus"
                    onClick={() => create(createValue)}
                    onClickCapture={focusSearchFirst}
                    onMouseDown={(event) => event.preventDefault()}
                    selected={false}
                    whole={wholeWords}
                    words={createLabel(createValue)}
                  />
                )}
              </Listbox>
              {props.afterOptions}
              {error === null ? null : <FieldFailure id={errorId} message={error} />}
              {props.mode === "single" || !drawsFoot ? null : (
                <FieldClear
                  disabled={disabled}
                  footRef={footRef}
                  held={selected.length === 0}
                  onClickCapture={selected.length === 0 ? undefined : focusSearchFirst}
                  onPress={() => {
                    if (activeRow !== undefined) setActiveValue(activeRow);
                    awaiting.current = { cleared: true };
                    props.onChange([]);
                  }}
                  words={
                    selected.length === 0
                      ? `No ${label.toLocaleLowerCase()} picked`
                      : `Clear ${label.toLocaleLowerCase()}`
                  }
                />
              )}
            </PaletteEnd>
          </PanelPopover>
        ) : null}
      </PaletteScope>
    </>
  );
}
