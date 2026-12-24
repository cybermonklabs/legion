import {
  type KeyboardEvent,
  type ReactNode,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
import {
  cardHoverBorder,
  focusBorder,
  pageFailedText,
  pageHairBorder,
  pageMarkBg,
  pagePaneBg,
  pagePaperBg,
  pageRowHoverBg,
  selectedCardBg,
  selectedCardBorder,
} from "../theme/classes";
import {
  borderDefault,
  borderStrong,
  card,
  dangerText,
  inputClasses,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  surfaceMutedBg,
  textMutedOnSurface,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { AnchoredPanel, type PanelDismissal, scrollToShow, shownSpan } from "./AnchoredPanel";
import { type ControlName, type ControlSize, controlPadding } from "./control-names";
import { ChevronIcon } from "./DisclosureToggle";
import { armPickFrom, focusLost, movePageFocus } from "./focus-place";
import { heldPress } from "./held-press";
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

type Awaiting =
  | { readonly query: string }
  | { readonly picked: boolean; readonly pointer: boolean; readonly value: string }
  | { readonly cleared: true };

export type ListClosing = PanelDismissal | "pick" | "trigger";

export interface ListMarks {
  readonly search?: Readonly<Record<`data-${string}`, string>>;
  readonly trigger?: Readonly<Record<`data-${string}`, string>>;
}

export const CONTROL_NAME_ATTRIBUTE = "data-control-name";

const ON_PAGE = {
  checkbox: pageHairBorder,
  clear: `${pagePaneBg} ${pageMutedText}`,
  detail: pageMutedText,
  empty: pageQuietText,
  failure: `${pageLineBorder} ${pageFailedText}`,
  panel: `${pageHairBorder} ${pagePaperBg}`,
  search: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
  trigger: `min-h-11 rounded-lg border px-3 py-2 text-sm font-semibold ${pageLineBorder} ${pagePaperBg} ${pageMutedText}`,
} as const;

interface SharedProps {
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  readonly afterOptions?: ReactNode;
  readonly children?: ReactNode;
  readonly chevron?: boolean;
  readonly createLabel?: (value: string) => string;
  readonly disabled?: boolean;
  readonly disabledOption?: { readonly label: string; readonly value: string };
  readonly control?: ControlName;
  readonly ariaDisabled?: boolean;
  readonly error?: string | null;
  readonly emptyMessage: string;
  readonly focusOnOpen?: boolean;
  readonly label: string;
  readonly marks?: ListMarks;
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
  readonly triggerAriaLabel?: string;
  readonly triggerClassName?: string;
  readonly triggerDescribedBy?: string;
  readonly triggerTextClassName?: string;
  readonly triggerTitle?: string;
}

interface MultipleProps extends SharedProps {
  readonly mode?: "multiple";
  readonly onChange: (selected: string[]) => void;
  readonly onCreate?: (value: string) => void;
  readonly selected: readonly string[];
}

interface SingleProps extends SharedProps {
  readonly mode: "single";
  readonly onCreate?: (value: string) => boolean;
  readonly onPick: (value: string) => void;
  readonly value?: string;
}

export type MultiSelectProps = MultipleProps | SingleProps;

export function MultiSelect(props: MultiSelectProps): ReactNode {
  const {
    ariaDisabled = false,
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
    marks,
    onOpenChange,
    onQueryChange,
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
    triggerAriaLabel,
    triggerClassName,
    triggerDescribedBy,
    triggerTextClassName = "",
    triggerTitle,
  } = props;
  const single = props.mode === "single";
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
  const inputRef = useRef<HTMLInputElement>(null);
  const wasOpen = useRef(false);
  const opensOn = useRef<string | undefined>(undefined);
  const opensWith = useRef("");
  const opening = useRef<Opening | null>(null);
  const awaiting = useRef<Awaiting | null>(null);

  const searchText = query.trim();
  const needle = fold(searchText);
  const labelOf = (option: string) => optionLabel(option) ?? option;
  const visibleOptions = open
    ? options.filter((option) => fold(labelOf(option)).includes(needle))
    : [];
  const visibleDisabledOption =
    open && disabledOption !== undefined && fold(disabledOption.label).includes(needle)
      ? disabledOption
      : undefined;
  const createValue =
    open &&
    props.onCreate !== undefined &&
    searchText !== "" &&
    !options.some((option) => fold(option) === needle || fold(labelOf(option)) === needle)
      ? searchText
      : undefined;
  const rows = createValue === undefined ? visibleOptions : [...visibleOptions, createValue];
  const activeRow =
    activeValue === null
      ? undefined
      : activeValue !== undefined && rows.includes(activeValue)
        ? activeValue
        : rows[0];
  const showsEmpty =
    visibleOptions.length === 0 &&
    visibleDisabledOption === undefined &&
    (single || createValue === undefined);

  const isPicked = (value: string) => selected.some((current) => fold(current) === fold(value));
  opensOn.current =
    open && props.mode === "single" ? (options.find(isPicked) ?? props.value) : undefined;
  const choose = (value: string, pointer: boolean) => {
    setActiveValue(value);
    if (props.mode === "single") {
      onOpenChange(false, "pick");
      const trigger = triggerRef.current;
      if (trigger !== null) {
        movePageFocus(trigger);
        armPickFrom(trigger);
      }
      props.onPick(value);
      return;
    }
    const picked = isPicked(value);
    awaiting.current = { picked, pointer, value };
    props.onChange(
      picked ? selected.filter((current) => fold(current) !== fold(value)) : [...selected, value]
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
      const trigger = triggerRef.current;
      if (trigger !== null) {
        movePageFocus(trigger);
        armPickFrom(trigger);
      }
    }
  };

  useLayoutEffect(() => {
    if (!open) {
      letGo(opening);
      awaiting.current = null;
      return;
    }
    const value = opensOn.current;
    setQuery(opensWith.current);
    setActiveValue(value);
    opening.current =
      value === undefined ? null : { among: null, query: opensWith.current, resized: null, value };
    opensWith.current = "";
  }, [open]);
  useEffect(() => {
    if (!open && wasOpen.current && focusLost() && triggerRef.current !== null) {
      movePageFocus(triggerRef.current);
    }
    wasOpen.current = open;
  }, [open]);

  const handleTriggerKeyDown = (event: KeyboardEvent<HTMLButtonElement>) => {
    if (open || disabled || ariaDisabled || event.ctrlKey || event.metaKey) return;
    const arrow = event.key === "ArrowDown" || event.key === "ArrowUp";
    const typed = !event.altKey && event.key.length === 1 && event.key !== " ";
    if (!arrow && !typed) return;
    event.preventDefault();
    if (typed) {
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
  const drawsFoot = open && !single && (selected.length > 0 || footKept);
  if (drawsFoot !== footKept) setFootKept(drawsFoot);
  const headRef = useRef<HTMLDivElement>(null);
  const footRef = useRef<HTMLDivElement>(null);
  const rowsShown = () => {
    const head = headRef.current;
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
    if (opened === null || opened.query !== query) return;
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
  // biome-ignore lint/correctness/useExhaustiveDependencies: `showOption` reads refs and the list's own id alone, so the open's copy shows the option as any later render's would; with it the effect would watch and listen anew at every render.
  useEffect(() => {
    const head = headRef.current;
    const box = head?.parentElement ?? null;
    const kept = opening.current;
    if (!open || kept === null || head === null || box === null) return;
    const resized = new ResizeObserver(() => showOption(kept.value));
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
  }, [open]);

  const handleKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (inputMethodKey(event)) return;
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
      if (activeRow === createValue) {
        create(activeRow);
      } else {
        choose(activeRow, false);
      }
      return;
    }
    if (event.key === "Tab") {
      event.preventDefault();
      onOpenChange(false, "tab");
    }
  };

  const rowShapeClassName =
    "flex min-h-11 w-full items-center gap-2 border-b px-3 py-2 text-left text-sm last:border-b-0";
  const rowBaseClassName = `${rowShapeClassName} ${tooltips ? borderDefault : pageLineBorder}`;
  const rowClassName = (active: boolean) =>
    tooltips
      ? `${rowShapeClassName} ${textSecondaryOnSurface} ${cardHoverBorder} ${
          active ? `${selectedCardBg} ${selectedCardBorder}` : borderDefault
        }`
      : `${rowBaseClassName} ${pageInkText} ${pageRowHoverBg} ${active ? pageMarkBg : ""}`;
  const rowWords = (picked: boolean, words: string) => (
    <>
      <span
        aria-hidden="true"
        className={
          single
            ? "w-4 shrink-0 text-center"
            : // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
              `grid size-4 shrink-0 place-items-center rounded border text-xs leading-none ${tooltips ? borderStrong : ON_PAGE.checkbox}`
        }
      >
        {picked ? "✓" : ""}
      </span>
      {tooltips ? (
        <TruncatedText className="min-w-0 flex-1" title={words}>
          {words}
        </TruncatedText>
      ) : (
        <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{words}</span>
      )}
    </>
  );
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

  return (
    <>
      {single ? (
        <span hidden id={nameId}>
          {triggerName}
        </span>
      ) : null}
      {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
      <button
        aria-controls={open ? panelId : undefined}
        aria-describedby={triggerDescribedBy}
        aria-disabled={ariaDisabled || undefined}
        aria-expanded={open}
        aria-haspopup="listbox"
        aria-label={single ? undefined : triggerAriaLabel}
        aria-labelledby={namedBy}
        className={trigger}
        data-control={control}
        {...(single ? { [CONTROL_NAME_ATTRIBUTE]: triggerName } : {})}
        {...marks?.trigger}
        disabled={disabled}
        onClick={() => {
          if (open) onOpenChange(false, "trigger");
          else onOpenChange(true);
        }}
        onFocus={(event) => {
          if (!wasOpen.current) onTriggerFocus?.(event.relatedTarget);
        }}
        onKeyDown={handleTriggerKeyDown}
        ref={triggerRef}
        type="button"
      >
        {chevron ? (
          <span className="flex min-w-0 grow items-center gap-1" id={single ? shownId : undefined}>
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
          <span id={shownId}>{triggerText}</span>
        ) : (
          triggerText
        )}
      </button>
      {open ? (
        <AnchoredPanel
          anchorRef={triggerRef}
          className={`max-h-72 w-64 max-w-[calc(100vw-1rem)] overflow-auto rounded-lg border shadow-lg ${tooltips ? `${card} ${borderDefault}` : ON_PAGE.panel}`}
          focusOnOpen={focusOnOpen}
          id={panelId}
          onDismiss={(how) => onOpenChange(false, how)}
          onScrollEnd={props.onScrollEnd}
          overflowAnchor={single ? undefined : "none"}
        >
          <div
            className={`sticky top-0 border-b p-2 ${tooltips ? card : ON_PAGE.panel}`}
            ref={headRef}
          >
            {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
            <input
              aria-activedescendant={activeRow === undefined ? undefined : optionId(activeRow)}
              aria-autocomplete="list"
              aria-controls={listboxId}
              aria-describedby={error === null ? undefined : errorId}
              aria-expanded="true"
              aria-invalid={searchInvalid || undefined}
              aria-label={searchLabel}
              {...marks?.search}
              className={`block min-h-11 w-full rounded-lg px-3 py-2 text-sm outline-none ${tooltips ? inputClasses(true) : ON_PAGE.search}`}
              disabled={disabled}
              onChange={(event) => {
                letGo(opening);
                awaiting.current = { query: event.target.value };
                setQuery(event.target.value);
                setActiveValue(undefined);
                onQueryChange?.(event.target.value);
              }}
              onKeyDown={handleKeyDown}
              placeholder={searchPlaceholder}
              ref={inputRef}
              role="combobox"
              type="search"
              value={query}
            />
          </div>
          {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
          <div
            aria-label={`${label} options`}
            aria-multiselectable={single ? undefined : "true"}
            id={listboxId}
            role="listbox"
          >
            {visibleDisabledOption === undefined ? null : (
              // biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged
              <button
                aria-disabled="true"
                aria-selected={isPicked(visibleDisabledOption.value)}
                className={`${rowBaseClassName} ${tooltips ? textMutedOnSurface : ON_PAGE.empty}`}
                onMouseDown={(event) => event.preventDefault()}
                role="option"
                type="button"
              >
                {rowWords(isPicked(visibleDisabledOption.value), visibleDisabledOption.label)}
              </button>
            )}
            {visibleOptions.map((option) => {
              const isSelected = isPicked(option);
              const label = labelOf(option);
              const detail = optionDetail?.(option);
              const spokenDetail = optionDetailLabel?.(option) ?? detail;
              return (
                // biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged
                <button
                  aria-label={spokenDetail === undefined ? undefined : `${label}, ${spokenDetail}`}
                  aria-selected={isSelected}
                  className={rowClassName(activeRow === option)}
                  disabled={disabled}
                  id={optionId(option)}
                  key={option}
                  onClick={(event) => choose(option, event.detail > 0)}
                  onClickCapture={(event) => noteFocusedRow(event, option)}
                  onMouseDown={(event) => event.preventDefault()}
                  role="option"
                  type="button"
                >
                  {rowWords(isSelected, label)}
                  {detail === undefined ? null : (
                    <span
                      className={`shrink-0 text-xs tabular-nums ${tooltips ? textMutedOnSurface : ON_PAGE.detail}`}
                    >
                      {detail}
                    </span>
                  )}
                </button>
              );
            })}
            {showsEmpty ? (
              <p className={`px-3 py-2 text-sm ${tooltips ? textMutedOnSurface : ON_PAGE.empty}`}>
                {emptyMessage}
              </p>
            ) : null}
            {createValue === undefined ? null : (
              // biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged
              <button
                aria-selected="false"
                className={rowClassName(activeRow === createValue)}
                disabled={disabled}
                id={optionId(createValue)}
                onClick={() => create(createValue)}
                onClickCapture={focusSearchFirst}
                onMouseDown={(event) => event.preventDefault()}
                role="option"
                type="button"
              >
                <span aria-hidden="true" className="w-4 shrink-0 text-center">
                  +
                </span>
                {createLabel(createValue)}
              </button>
            )}
          </div>
          {props.afterOptions}
          {error === null ? null : (
            <p
              className={`border-t px-3 py-2 text-sm ${tooltips ? `${borderDefault} ${dangerText}` : ON_PAGE.failure}`}
              id={errorId}
              role="alert"
            >
              {error}
            </p>
          )}
          {props.mode === "single" || !drawsFoot ? null : (
            <div
              className={`sticky bottom-0 border-t p-2 ${tooltips ? card : ON_PAGE.panel}`}
              ref={footRef}
            >
              {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
              <button
                className={`min-h-11 w-full rounded-lg px-3 py-2 text-sm font-medium ${tooltips ? `${surfaceMutedBg} ${textSecondaryOnSurface}` : ON_PAGE.clear}`}
                disabled={disabled}
                {...heldPress(selected.length === 0, () => {
                  if (activeRow !== undefined) setActiveValue(activeRow);
                  awaiting.current = { cleared: true };
                  props.onChange([]);
                })}
                onClickCapture={selected.length === 0 ? undefined : focusSearchFirst}
                onMouseDown={(event) => event.preventDefault()}
                type="button"
              >
                {selected.length === 0
                  ? `No ${label.toLocaleLowerCase()} picked`
                  : `Clear ${label.toLocaleLowerCase()}`}
              </button>
            </div>
          )}
        </AnchoredPanel>
      ) : null}
    </>
  );
}
