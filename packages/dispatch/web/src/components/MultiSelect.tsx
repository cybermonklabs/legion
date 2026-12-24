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
import { pageHairBorder, pagePaperBg } from "../theme/classes";
import {
  borderDefault,
  card,
  focusVisibleRing,
  pageLineBorder,
  pageMutedText,
  surfaceMutedBg,
  textSecondaryOnCanvas,
} from "../theme/shell-classes";
import { AnchoredPanel, type PanelDismissal, scrollToShow, shownSpan } from "./AnchoredPanel";
import { type ControlName, type ControlSize, controlPadding } from "./control-names";
import { ChevronIcon } from "./DisclosureToggle";
import {
  FieldChoice,
  FieldClear,
  FieldEmpty,
  FieldFailure,
  FieldMark,
  FieldRowFace,
  FieldSearch,
  FieldValue,
  fieldRowClass,
} from "./field-list";
import { armPickFrom, focusLost } from "./focus-place";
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
  panel: `${pageHairBorder} ${pagePaperBg}`,
  trigger: `min-h-11 rounded-lg border px-3 py-2 text-sm font-semibold ${pageLineBorder} ${pagePaperBg} ${pageMutedText}`,
} as const;

interface SharedProps {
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
  readonly look?: "field" | "trigger";
  readonly onRetry?: () => void;
  readonly placement?: "inline" | "popover";
  readonly searchInvalid?: boolean;
  readonly searchLabel: string;
  readonly searchable?: boolean;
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
    look = "trigger",
    onRetry,
    placement = "popover",
    searchable = true,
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
  const inline = placement === "inline";
  const field = look === "field";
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
  const listboxRef = useRef<HTMLDivElement>(null);
  const inlineRef = useRef<HTMLDivElement>(null);
  const focusKeys = () => (searchable ? inputRef.current : listboxRef.current)?.focus();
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
      trigger?.focus();
      if (trigger !== null) armPickFrom(trigger);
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
      trigger?.focus();
      if (trigger !== null) armPickFrom(trigger);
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
    if (!open && wasOpen.current && focusLost()) triggerRef.current?.focus();
    wasOpen.current = open;
  }, [open]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: an inline list has no anchored panel to hand the focus in as it opens, so it takes the focus itself (`focusKeys`) unless the host hands it in (`focusOnOpen`), as it opens alone; `focusKeys` is a new function each render, and `inline` and `focusOnOpen` are read as they stand at the opening, so a render or a change of either while the list is open never moves the focus again.
  useLayoutEffect(() => {
    if (open && inline && focusOnOpen) focusKeys();
  }, [open]);
  useEffect(() => {
    if (!open || !inline) return;
    const closeOnEscape = (event: globalThis.KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      const target = event.target;
      if (!(target instanceof Node) || inlineRef.current?.contains(target) !== true) return;
      event.preventDefault();
      event.stopPropagation();
      triggerRef.current?.focus();
      onOpenChange(false, "escape");
    };
    window.addEventListener("keydown", closeOnEscape, true);
    return () => window.removeEventListener("keydown", closeOnEscape, true);
  }, [inline, onOpenChange, open]);

  const handleTriggerKeyDown = (event: KeyboardEvent<HTMLButtonElement>) => {
    if (open || disabled || ariaDisabled || event.ctrlKey || event.metaKey) return;
    const arrow = field
      ? event.key === "ArrowRight"
      : event.key === "ArrowDown" || event.key === "ArrowUp";
    const typed = searchable && !event.altKey && event.key.length === 1 && event.key !== " ";
    if (!arrow && !typed) return;
    event.preventDefault();
    if (typed) {
      opensWith.current = event.key;
      onQueryChange?.(event.key);
    }
    onOpenChange(true);
  };

  const focusSearchFirst = (event: { readonly currentTarget: EventTarget }) => {
    if (event.currentTarget === document.activeElement) focusKeys();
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
    if (focusLost()) focusKeys();
  });

  const [footKept, setFootKept] = useState(false);
  const drawsFoot = open && !single && (selected.length > 0 || footKept);
  if (drawsFoot !== footKept) setFootKept(drawsFoot);
  const headRef = useRef<HTMLLabelElement>(null);
  const footRef = useRef<HTMLDivElement>(null);
  const listBox = () => headRef.current?.parentElement ?? listboxRef.current?.parentElement ?? null;
  const rowsShown = () => {
    if (inline) {
      const box = listboxRef.current;
      if (box === null) return null;
      const { bottom, top } = shownSpan(box);
      return { bottom, box, top };
    }
    const box = listBox();
    if (box === null) return null;
    const top = headRef.current?.getBoundingClientRect().bottom ?? shownSpan(box).top;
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
  // biome-ignore lint/correctness/useExhaustiveDependencies: runs as the list opens and closes alone; `listBox` and `showOption` are new functions each render that read the current boxes through refs, and a run on each render would replace the observer and the listeners this keeps for the one opening.
  useEffect(() => {
    const head = headRef.current;
    const box = listBox();
    const kept = opening.current;
    if (!open || kept === null || box === null) return;
    const resized = new ResizeObserver(() => showOption(kept.value));
    resized.observe(box);
    kept.resized = resized;
    const moved = () => letGo(opening);
    const outsideHead = (event: Event) => {
      if (!(event.target instanceof Node && head?.contains(event.target) === true)) moved();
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

  const handleKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    if (inputMethodKey(event)) return;
    if (
      (event.key === "Enter" || event.key === " ") &&
      event.target instanceof HTMLElement &&
      event.target !== event.currentTarget &&
      event.target.getAttribute("role") === "option"
    )
      return;
    if (!searchable && event.key === " " && activeRow !== undefined && activeRow !== createValue) {
      event.preventDefault();
      choose(activeRow, false);
      return;
    }
    if (inline && !searchable && event.key === "ArrowLeft") {
      event.preventDefault();
      triggerRef.current?.focus();
      onOpenChange(false, "escape");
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

  const mark = (picked: boolean) => <FieldMark checked={picked} multiple={!single} />;
  const list = (
    <>
      {searchable ? (
        <FieldSearch
          headRef={headRef}
          input={{
            "aria-activedescendant": activeRow === undefined ? undefined : optionId(activeRow),
            "aria-autocomplete": "list",
            "aria-controls": listboxId,
            "aria-describedby": error === null ? undefined : errorId,
            "aria-expanded": true,
            "aria-invalid": searchInvalid || undefined,
            "aria-label": searchLabel,
            ...marks?.search,
            disabled,
            onChange: (event) => {
              letGo(opening);
              awaiting.current = { query: event.target.value };
              setQuery(event.target.value);
              setActiveValue(undefined);
              onQueryChange?.(event.target.value);
            },
            onKeyDown: handleKeyDown,
            placeholder: searchPlaceholder,
            role: "combobox",
            type: "search",
            value: query,
          }}
          inputRef={inputRef}
          sticky={!inline}
        />
      ) : null}
      <div
        aria-activedescendant={
          searchable || activeRow === undefined ? undefined : optionId(activeRow)
        }
        aria-label={`${label} options`}
        aria-multiselectable={single ? undefined : "true"}
        className={
          inline
            ? `flex flex-col rounded-md outline-none focus-visible:ring-2 ${focusVisibleRing} ${
                searchable ? "max-h-[196px] overflow-y-auto pointer-coarse:max-h-[252px]" : ""
              }`
            : undefined
        }
        id={listboxId}
        onKeyDown={searchable ? undefined : handleKeyDown}
        ref={listboxRef}
        role="listbox"
        tabIndex={searchable ? undefined : 0}
      >
        {visibleDisabledOption === undefined ? null : (
          <FieldChoice
            active={false}
            aria-disabled="true"
            aria-selected={isPicked(visibleDisabledOption.value)}
            held
            mark={mark(isPicked(visibleDisabledOption.value))}
            onMouseDown={(event) => event.preventDefault()}
            role="option"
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
              aria-label={spokenDetail === undefined ? undefined : `${words}, ${spokenDetail}`}
              aria-selected={isPicked(option)}
              detail={detail}
              disabled={disabled}
              id={optionId(option)}
              key={option}
              mark={mark(isPicked(option))}
              onClick={(event) => choose(option, event.detail > 0)}
              onClickCapture={(event) => noteFocusedRow(event, option)}
              onMouseDown={(event) => event.preventDefault()}
              role="option"
              tabIndex={inline ? -1 : undefined}
              words={words}
            />
          );
        })}
        {showsEmpty ? <FieldEmpty>{emptyMessage}</FieldEmpty> : null}
        {createValue === undefined ? null : (
          <FieldChoice
            active={activeRow === createValue}
            aria-selected="false"
            disabled={disabled}
            id={optionId(createValue)}
            mark={
              <span aria-hidden="true" className="text-center">
                +
              </span>
            }
            onClick={() => create(createValue)}
            onClickCapture={focusSearchFirst}
            onMouseDown={(event) => event.preventDefault()}
            role="option"
            words={createLabel(createValue)}
          />
        )}
      </div>
      {props.afterOptions}
      {error === null ? null : (
        <FieldFailure
          id={errorId}
          message={error}
          onRetry={onRetry}
          onRetryCapture={focusSearchFirst}
        />
      )}
      {props.mode === "single" || !drawsFoot ? null : (
        <FieldClear
          disabled={disabled}
          footRef={footRef}
          {...heldPress(selected.length === 0, () => {
            if (activeRow !== undefined) setActiveValue(activeRow);
            awaiting.current = { cleared: true };
            props.onChange([]);
          })}
          onClickCapture={selected.length === 0 ? undefined : focusSearchFirst}
          onMouseDown={(event) => event.preventDefault()}
          sticky={!inline}
          words={
            selected.length === 0
              ? `No ${label.toLocaleLowerCase()} picked`
              : `Clear ${label.toLocaleLowerCase()}`
          }
        />
      )}
    </>
  );

  return (
    <>
      {single ? (
        <span hidden id={nameId}>
          {triggerName}
        </span>
      ) : null}
      <button
        aria-controls={open ? panelId : undefined}
        aria-describedby={triggerDescribedBy}
        aria-disabled={ariaDisabled || undefined}
        aria-expanded={open}
        aria-haspopup="listbox"
        aria-label={single ? undefined : triggerAriaLabel}
        aria-labelledby={namedBy}
        className={field ? fieldRowClass(open) : trigger}
        data-control={control}
        {...(single ? { [CONTROL_NAME_ATTRIBUTE]: triggerName } : {})}
        data-field-row={field ? "" : undefined}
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
        {field ? (
          <FieldRowFace
            label={label}
            mark={<ChevronIcon expanded={open} />}
            value={children ?? <FieldValue values={selected.map(labelOf)} />}
          />
        ) : chevron ? (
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
      {!open ? null : inline ? (
        <div className="flex flex-col pb-1" data-field-choices="" id={panelId} ref={inlineRef}>
          {list}
        </div>
      ) : (
        <AnchoredPanel
          anchorRef={triggerRef}
          className={`max-h-72 w-[294px] max-w-[calc(100vw-1rem)] overflow-auto rounded-lg border p-1 shadow-lg ${tooltips ? `${card} ${borderDefault}` : ON_PAGE.panel}`}
          focusOnOpen={focusOnOpen}
          id={panelId}
          onDismiss={(how) => onOpenChange(false, how)}
          onScrollEnd={props.onScrollEnd}
          overflowAnchor={single ? undefined : "none"}
        >
          {list}
        </AnchoredPanel>
      )}
    </>
  );
}
