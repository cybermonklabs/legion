import {
  Listbox,
  ListboxAction,
  ListboxOption,
  type ListboxOptionProps,
  type ListboxProps,
  ListboxSearch,
  type ListboxSearchProps,
} from "@legion/design/ui";
import { type MouseEvent, type ReactNode, type Ref, useId, useState } from "react";

import {
  focusBorder,
  pageFailedText,
  pageHairBorder,
  pageMarkBg,
  pagePaperBg,
  pageRowHoverBg,
  selectedCardBg,
  surfaceMutedHoverBg,
  textSecondaryOnSurfaceMuted,
} from "../theme/classes";
import {
  borderDefault,
  borderStrong,
  card,
  dangerText,
  focusVisibleRing,
  pageInkText,
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../theme/shell-classes";
import { heldPress } from "./held-press";
import { TruncatedText } from "./TruncatedText";
import { useTooltips } from "./tooltips";

const ON_PAGE = {
  active: `${pageMarkBg} ring-1 ring-page-ink ring-inset`,
  choice: `${pageInkText} ${pageRowHoverBg}`,
  failure: pageFailedText,
  muted: pageMutedText,
  panel: `${pageHairBorder} ${pagePaperBg}`,
  quiet: pageQuietText,
  search: `${pageHairBorder} ${pageInkText} placeholder:text-page-quiet`,
} as const;

const ROW = `field-control w-full rounded-md px-3 text-left outline-none focus-visible:ring-2 ${focusVisibleRing}`;

const FIELD_CHOICE_SHAPE = `${ROW} grid grid-cols-[20px_minmax(0,1fr)_auto] items-center gap-x-2 text-sm`;

const FIELD_NOTE = "grid grid-cols-[20px_minmax(0,1fr)] gap-x-2 px-3 py-1 text-sm";

function FieldNote({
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

function breakingAfterAt(words: string): ReactNode {
  const at = words.indexOf("@") + 1;
  return at === 0 ? (
    words
  ) : (
    <>
      {words.slice(0, at)}
      <wbr />
      {words.slice(at)}
    </>
  );
}

export function FieldChoice({
  active,
  held = false,
  whole = false,
  words,
  ...option
}: Omit<ListboxOptionProps, "children" | "className"> & {
  held?: boolean;
  whole?: boolean;
  words: string;
}): ReactNode {
  const tooltips = useTooltips();
  const colours = tooltips
    ? `${held ? textMutedOnSurface : textSecondaryOnSurfaceMuted} ${surfaceMutedHoverBg} ${active ? selectedCardBg : ""}`
    : `${held ? ON_PAGE.quiet : ON_PAGE.choice} ${active ? ON_PAGE.active : ""}`;
  return (
    <ListboxOption
      {...(whole ? { "aria-label": words } : {})}
      {...option}
      active={active}
      className={`${FIELD_CHOICE_SHAPE} ${colours}`}
    >
      {tooltips && !whole ? (
        <TruncatedText className="min-w-0" title={words}>
          {words}
        </TruncatedText>
      ) : (
        <span className="min-w-0 [overflow-wrap:anywhere]">
          {whole ? breakingAfterAt(words) : words}
        </span>
      )}
    </ListboxOption>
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
  inline = false,
  input,
}: {
  headRef?: Ref<HTMLLabelElement>;
  inline?: boolean;
  input: ListboxSearchProps;
}): ReactNode {
  const tooltips = useTooltips();
  const boxId = useId();
  return (
    <label
      className={`field-search ${FIELD_NOTE} ${inline ? "relative" : "sticky -top-1 z-(--layer-popup) -mt-1"} items-center any-pointer-coarse:pointer-fine:py-2 ${tooltips ? card : ON_PAGE.panel}`}
      htmlFor={boxId}
      ref={headRef}
    >
      <SearchMark />
      <ListboxSearch
        {...input}
        className={`bar-control block w-full border-b text-sm outline-none [&::-webkit-search-cancel-button]:ml-3 ${focusBorder} ${tooltips ? borderStrong : ON_PAGE.search}`}
        id={boxId}
      />
    </label>
  );
}

export function FieldFailure({ id, message }: { id: string; message: string }): ReactNode {
  const tooltips = useTooltips();
  return (
    <FieldNote className={tooltips ? dangerText : ON_PAGE.failure} id={id} role="alert">
      {message}
    </FieldNote>
  );
}

export function choicesMatching(
  values: readonly string[],
  labelOf: (value: string) => string,
  normalize: (value: string) => string,
  typed: string
): string[] {
  const needle = normalize(typed.trim());
  return values.filter((value) => normalize(labelOf(value)).includes(needle));
}

export function useKeptFoot(allowed: boolean, picked: number): boolean {
  const [kept, setKept] = useState(false);
  const draws = allowed && (picked > 0 || kept);
  if (draws !== kept) setKept(draws);
  return draws;
}

export interface ChoiceRowsProps {
  readonly active: string | undefined;
  readonly children?: ReactNode;
  readonly detailOf?: (value: string) => string | undefined;
  readonly disabled?: boolean;
  readonly held?: { readonly selected: boolean; readonly words: string };
  readonly labelOf: (value: string) => string;
  readonly list: ListboxProps;
  readonly mark: "box" | "check";
  readonly note: string | undefined;
  readonly onChoose: (value: string, event: MouseEvent<HTMLButtonElement>) => void;
  readonly onChooseCapture?: (value: string, event: MouseEvent<HTMLButtonElement>) => void;
  readonly optionId: (value: string) => string;
  readonly optionTabIndex?: number;
  readonly picked: (value: string) => boolean;
  readonly shortcutOf?: (value: string) => string | undefined;
  readonly spokenDetailOf?: (value: string) => string | undefined;
  readonly values: readonly string[];
  readonly whole?: boolean;
}

export function ChoiceRows({
  active,
  children,
  detailOf,
  disabled,
  held,
  labelOf,
  list,
  mark,
  note,
  onChoose,
  onChooseCapture,
  optionId,
  optionTabIndex,
  picked,
  shortcutOf,
  spokenDetailOf,
  values,
  whole,
}: ChoiceRowsProps): ReactNode {
  return (
    <Listbox {...list}>
      {held === undefined ? null : (
        <FieldChoice
          active={false}
          aria-disabled="true"
          held
          mark={mark}
          onMouseDown={(event) => event.preventDefault()}
          selected={held.selected}
          words={held.words}
        />
      )}
      {values.map((value) => {
        const words = labelOf(value);
        const detail = detailOf?.(value);
        const spoken = spokenDetailOf?.(value) ?? detail;
        return (
          <FieldChoice
            active={active === value}
            {...(spoken === undefined ? {} : { "aria-label": `${words}, ${spoken}` })}
            detail={detail}
            disabled={disabled}
            id={optionId(value)}
            key={value}
            mark={mark}
            onClick={(event) => onChoose(value, event)}
            onClickCapture={
              onChooseCapture === undefined ? undefined : (event) => onChooseCapture(value, event)
            }
            onMouseDown={(event) => event.preventDefault()}
            selected={picked(value)}
            shortcut={shortcutOf?.(value)}
            tabIndex={optionTabIndex}
            whole={whole}
            words={words}
          />
        );
      })}
      {note === undefined ? null : <FieldEmpty>{note}</FieldEmpty>}
      {children}
    </Listbox>
  );
}

export function FieldClear({
  disabled,
  footRef,
  inline = false,
  label,
  onClickCapture,
  onPress,
  picked,
}: {
  disabled: boolean;
  footRef?: Ref<HTMLDivElement>;
  inline?: boolean;
  label: string;
  onClickCapture: ((event: { readonly currentTarget: EventTarget }) => void) | undefined;
  onPress: () => void;
  picked: number;
}): ReactNode {
  const tooltips = useTooltips();
  const held = picked === 0;
  const noun = label.toLocaleLowerCase();
  const words = held ? `No ${noun} picked` : `Clear ${noun}`;
  const frame = inline
    ? ""
    : `sticky -bottom-1 -mb-1 border-t pt-1 pb-1 any-pointer-coarse:pointer-fine:py-2 ${tooltips ? `${borderDefault} ${card}` : ON_PAGE.panel}`;
  return (
    <div className={frame} ref={footRef}>
      <ListboxAction
        className={`${FIELD_CHOICE_SHAPE} ${tooltips ? `${textMutedOnSurfaceMuted} ${surfaceMutedHoverBg}` : ON_PAGE.choice}`}
        disabled={disabled}
        {...heldPress(held, onPress)}
        onClickCapture={onClickCapture}
        onMouseDown={(event: MouseEvent) => event.preventDefault()}
      >
        <span />
        {words}
      </ListboxAction>
    </div>
  );
}
