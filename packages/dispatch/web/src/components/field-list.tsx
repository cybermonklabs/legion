import {
  type ButtonHTMLAttributes,
  type InputHTMLAttributes,
  type KeyboardEvent,
  type ReactNode,
  type Ref,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import {
  focusBorder,
  pageFailedText,
  pageHairBorder,
  pageInkBorder,
  pageMarkBg,
  pagePaperBg,
  pageRowHoverBg,
  selectedCardBg,
  surfaceMutedHoverBg,
  textPrimaryOnSurfaceMuted,
  textSecondaryOnSurfaceMuted,
} from "../theme/classes";
import {
  borderDefault,
  borderStrong,
  borderTransparent,
  card,
  dangerText,
  focusVisibleRing,
  linkText,
  pageInkFill,
  pageInkText,
  pageMutedText,
  pageQuietText,
  primaryButtonBg,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../theme/shell-classes";
import { TruncatedText } from "./TruncatedText";
import { useTooltips } from "./tooltips";

const ON_PAGE = {
  active: `${pageMarkBg} ring-1 ring-page-ink ring-inset`,
  checked: `${pageInkBorder} ${pageInkFill}`,
  choice: `${pageInkText} ${pageRowHoverBg}`,
  failure: pageFailedText,
  muted: pageMutedText,
  panel: `${pageHairBorder} ${pagePaperBg}`,
  quiet: pageQuietText,
  search: `${pageHairBorder} ${pageInkText} placeholder:text-page-quiet`,
} as const;

const FIELD_TRACKS = "grid grid-cols-[88px_140px_16px] items-center gap-x-2";

const ROW = `field-control w-full rounded-md px-3 text-left outline-none focus-visible:ring-2 ${focusVisibleRing}`;

export function fieldRowClass(open: boolean): string {
  return `${ROW} shrink-0 ${FIELD_TRACKS} ${surfaceMutedHoverBg} ${open ? surfaceMutedBg : ""}`;
}

export const FIELD_STILL_ROW = `field-control w-full shrink-0 ${FIELD_TRACKS} px-3`;

const FIELD_CHOICE_SHAPE = `${ROW} grid grid-cols-[20px_minmax(0,1fr)_auto] items-center gap-x-2 text-sm`;

export const FIELD_CHOICE = `${FIELD_CHOICE_SHAPE} ${surfaceMutedHoverBg}`;

export const FIELD_NOTE = "grid grid-cols-[20px_minmax(0,1fr)] gap-x-2 px-3 py-1 text-sm";

const FIELD_ANY = "Any";

export function FieldNote({
  children,
  className,
  id,
  role,
}: {
  children: ReactNode;
  className: string;
  id?: string;
  role?: "alert";
}): ReactNode {
  return (
    <p className={`${FIELD_NOTE} ${className}`} id={id} role={role}>
      <span />
      {children}
    </p>
  );
}

export function FieldEmpty({ children }: { children: ReactNode }): ReactNode {
  const tooltips = useTooltips();
  return (
    <FieldNote className={tooltips ? textMutedOnSurface : ON_PAGE.quiet}>{children}</FieldNote>
  );
}

export function FieldRowFace({
  label,
  mark,
  value,
}: {
  label: string;
  mark: ReactNode;
  value: ReactNode;
}): ReactNode {
  return (
    <>
      <span className={`truncate text-xs ${textMutedOnSurfaceMuted}`}>{label}</span>
      {value}
      <span aria-hidden="true" className="flex size-4 items-center justify-center">
        {mark}
      </span>
    </>
  );
}

export function FieldValue({
  empty = FIELD_ANY,
  noun,
  values,
}: {
  empty?: string;
  noun?: readonly [string, string];
  values: readonly string[];
}): ReactNode {
  const whole = values.join(", ");
  const forms = [whole];
  if (values.length > 1) forms.push(`${values[0]} +${values.length - 1}`);
  if (values.length > 1 && noun !== undefined) forms.push(`${values.length} ${noun[1]}`);
  const [state, setState] = useState({ form: 0, whole });
  if (state.whole !== whole) setState({ form: 0, whole });
  const form = state.whole === whole ? Math.min(state.form, forms.length - 1) : 0;
  const box = useRef<HTMLSpanElement>(null);
  useLayoutEffect(() => {
    const span = box.current;
    if (span === null || form >= forms.length - 1) return;
    if (span.scrollWidth > span.clientWidth + 0.5) setState({ form: form + 1, whole });
  });
  if (values.length === 0) {
    return <span className={`truncate text-sm ${textMutedOnSurfaceMuted}`}>{empty}</span>;
  }
  return (
    <span
      className={`truncate text-sm font-medium ${textPrimaryOnSurfaceMuted}`}
      data-field-value=""
      ref={box}
      title={whole}
    >
      {forms[form]}
    </span>
  );
}

export function FieldGroup({
  children,
  heading,
  id,
  rule,
}: {
  children: ReactNode;
  heading: string | undefined;
  id: string;
  rule: boolean;
}): ReactNode {
  if (heading === undefined) return <div className="flex flex-col">{children}</div>;
  return (
    <fieldset aria-labelledby={id} className="flex min-w-0 flex-col">
      <div
        className={`flex h-7 items-end px-3 pb-1 text-xs font-semibold ${textMutedOnSurface} ${
          rule ? `mt-1 border-t ${borderDefault}` : ""
        }`}
        id={id}
      >
        {heading}
      </div>
      {children}
    </fieldset>
  );
}

export function FieldMark({
  checked,
  multiple,
}: {
  checked: boolean;
  multiple: boolean;
}): ReactNode {
  const tooltips = useTooltips();
  if (!multiple) {
    return (
      <span aria-hidden="true" className={`size-4 text-center leading-4 ${linkText}`}>
        {checked ? "✓" : ""}
      </span>
    );
  }
  return (
    <span
      aria-hidden="true"
      className={`grid size-4 place-items-center rounded border text-xs leading-none ${
        checked
          ? tooltips
            ? `${borderTransparent} ${primaryButtonBg}`
            : ON_PAGE.checked
          : tooltips
            ? borderStrong
            : pageHairBorder
      }`}
    >
      {checked ? "✓" : ""}
    </span>
  );
}

export function FieldChoice({
  active,
  detail,
  held = false,
  mark,
  words,
  ...button
}: ButtonHTMLAttributes<HTMLButtonElement> & {
  active: boolean;
  detail?: string;
  held?: boolean;
  mark: ReactNode;
  words: ReactNode;
}): ReactNode {
  const tooltips = useTooltips();
  const colours = tooltips
    ? `${held ? textMutedOnSurface : textSecondaryOnSurfaceMuted} ${surfaceMutedHoverBg} ${active ? selectedCardBg : ""}`
    : `${held ? ON_PAGE.quiet : ON_PAGE.choice} ${active ? ON_PAGE.active : ""}`;
  return (
    <button {...button} className={`${FIELD_CHOICE_SHAPE} ${colours}`} type="button">
      {mark}
      {typeof words !== "string" ? (
        <span className="min-w-0">{words}</span>
      ) : tooltips ? (
        <TruncatedText className="min-w-0" title={words}>
          {words}
        </TruncatedText>
      ) : (
        <span className="min-w-0 [overflow-wrap:anywhere]">{words}</span>
      )}
      <span
        className={`text-xs tabular-nums ${tooltips ? textMutedOnSurfaceMuted : ON_PAGE.muted}`}
      >
        {detail}
      </span>
    </button>
  );
}

function SearchMark(): ReactNode {
  const tooltips = useTooltips();
  return (
    <svg
      aria-hidden="true"
      className={`mx-auto size-4 ${tooltips ? textMutedOnSurfaceMuted : ON_PAGE.muted}`}
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeWidth={1.5}
      viewBox="0 0 16 16"
    >
      <circle cx={7} cy={7} r={4.25} />
      <path d="m10.25 10.25 3 3" />
    </svg>
  );
}

export function FieldSearch({
  headRef,
  input,
  inputRef,
  sticky,
}: {
  headRef: Ref<HTMLLabelElement>;
  input: InputHTMLAttributes<HTMLInputElement>;
  inputRef: Ref<HTMLInputElement>;
  sticky: boolean;
}): ReactNode {
  const tooltips = useTooltips();
  return (
    <label
      className={`field-search ${FIELD_NOTE} items-center py-0 ${sticky ? `sticky top-0 z-10 ${tooltips ? card : ON_PAGE.panel}` : "relative"}`}
      ref={headRef}
    >
      <SearchMark />
      <input
        {...input}
        className={`bar-control block w-full border-b text-sm outline-none ${focusBorder} ${tooltips ? borderStrong : ON_PAGE.search}`}
        ref={inputRef}
      />
    </label>
  );
}

export function FieldFailure({
  id,
  message,
  onRetry,
  onRetryCapture,
}: {
  id: string;
  message: string;
  onRetry: (() => void) | undefined;
  onRetryCapture?: (event: { readonly currentTarget: EventTarget }) => void;
}): ReactNode {
  const tooltips = useTooltips();
  return (
    <>
      <FieldNote className={tooltips ? dangerText : ON_PAGE.failure} id={id} role="alert">
        {message}
      </FieldNote>
      {onRetry === undefined ? null : (
        <button
          className={`${FIELD_CHOICE} ${linkText}`}
          onClick={onRetry}
          onClickCapture={onRetryCapture}
          type="button"
        >
          <span />
          Retry
        </button>
      )}
    </>
  );
}

export function FieldClear({
  footRef,
  sticky,
  words,
  ...button
}: ButtonHTMLAttributes<HTMLButtonElement> & {
  footRef: Ref<HTMLDivElement>;
  sticky: boolean;
  words: string;
}): ReactNode {
  const tooltips = useTooltips();
  return (
    <div
      className={`border-t ${tooltips ? borderDefault : pageHairBorder} ${sticky ? `sticky -bottom-1 -mb-1 pt-1 pb-1 ${tooltips ? card : ON_PAGE.panel}` : ""}`}
      ref={footRef}
    >
      <button
        {...button}
        className={`${FIELD_CHOICE_SHAPE} ${tooltips ? `${textMutedOnSurfaceMuted} ${surfaceMutedHoverBg}` : ON_PAGE.choice}`}
        type="button"
      >
        <span />
        {words}
      </button>
    </div>
  );
}

export function FieldFoot({
  children,
  label,
  onPress,
}: {
  children: ReactNode;
  label?: string;
  onPress: () => void;
}): ReactNode {
  return (
    <div className={`mt-1 border-t pt-1 ${borderDefault}`}>
      <button
        aria-label={label}
        className={`${ROW} flex items-center text-sm ${textMutedOnSurfaceMuted} ${surfaceMutedHoverBg}`}
        data-field-row=""
        onClick={onPress}
        type="button"
      >
        {children}
      </button>
    </div>
  );
}

const WALKED = "[data-field-row]";

const WALK_STEPS: Readonly<Record<string, number | "first" | "last">> = {
  ArrowDown: 1,
  ArrowUp: -1,
  End: "last",
  Home: "first",
};

export function walkFieldList(event: KeyboardEvent<HTMLElement>, root: HTMLElement | null): void {
  if (root === null || event.defaultPrevented) return;
  const { key, target } = event;
  const step = WALK_STEPS[key];
  if (step === undefined) return;
  if (!(target instanceof HTMLElement) || !target.matches(WALKED)) return;
  const rows = Array.from(root.querySelectorAll<HTMLElement>(WALKED)).filter(
    (row) => !row.closest("[hidden]")
  );
  const at = rows.indexOf(target);
  if (at === -1) return;
  let next: HTMLElement | undefined;
  if (step === "first") next = rows[0];
  else if (step === "last") next = rows.at(-1);
  else next = rows[at + step];
  if (next === undefined) return;
  event.preventDefault();
  next.focus();
}
