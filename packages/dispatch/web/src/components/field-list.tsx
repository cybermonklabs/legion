import {
  Listbox,
  ListboxAction,
  ListboxNote,
  ListboxOption,
  type ListboxOptionProps,
  type ListboxProps,
} from "@legion/design/ui";
import { type MouseEvent, type ReactNode, type RefObject, useState } from "react";

import { heldPress } from "./held-press";
import { TruncatedText } from "./TruncatedText";
import { useTooltips } from "./tooltips";
import { type DrawnChoice, useDrawnChoices } from "./useDrawnChoices";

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
  whole = false,
  words,
  ...option
}: Omit<ListboxOptionProps, "children"> & {
  whole?: boolean;
  words: string;
}): ReactNode {
  const tooltips = useTooltips();
  return (
    <ListboxOption {...(whole ? { "aria-label": words } : {})} {...option}>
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

export function useKeptFoot(allowed: boolean, picked: number): boolean {
  const [kept, setKept] = useState(false);
  const draws = allowed && (picked > 0 || kept);
  if (draws !== kept) setKept(draws);
  return draws;
}

interface ExtraChoice {
  readonly value: string;
  readonly words: string;
}

export interface ChoiceRowsProps {
  readonly active: string | undefined;
  readonly created?: ExtraChoice & {
    readonly onPress: () => void;
    readonly onPressCapture: (event: MouseEvent<HTMLButtonElement>) => void;
  };
  readonly detailOf?: (value: string) => string | undefined;
  readonly disabled?: boolean;
  readonly held?: ExtraChoice;
  readonly labelOf: (value: string) => string;
  readonly list: ListboxProps & { readonly ref: RefObject<HTMLDivElement | null> };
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

const keepFocus = (event: MouseEvent) => event.preventDefault();

export function ChoiceRows({
  active,
  created,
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
  const { className, drawn, onBlur, onFocus } = useDrawnChoices({
    active,
    choices: [held?.value, ...values, created?.value].filter((value) => value !== undefined),
    list: list.ref,
  });
  const draw = ({ place, value }: DrawnChoice) => {
    const shared = { ...place, mark, onMouseDown: keepFocus, selected: picked(value) };
    if (value === held?.value) {
      return (
        <FieldChoice
          {...shared}
          active={false}
          aria-disabled="true"
          key={value}
          words={held.words}
        />
      );
    }
    const own = { ...shared, active: active === value, disabled, id: optionId(value), whole };
    if (value === created?.value) {
      return (
        <FieldChoice
          {...own}
          key={value}
          mark="plus"
          onClick={created.onPress}
          onClickCapture={created.onPressCapture}
          selected={false}
          words={created.words}
        />
      );
    }
    const words = labelOf(value);
    const detail = detailOf?.(value);
    const spoken = spokenDetailOf?.(value) ?? detail;
    return (
      <FieldChoice
        {...own}
        {...(spoken === undefined ? {} : { "aria-label": `${words}, ${spoken}` })}
        detail={detail}
        key={value}
        onClick={(event) => onChoose(value, event)}
        onClickCapture={
          onChooseCapture === undefined ? undefined : (event) => onChooseCapture(value, event)
        }
        shortcut={shortcutOf?.(value)}
        tabIndex={optionTabIndex}
        words={words}
      />
    );
  };
  return (
    <Listbox
      {...list}
      className={`${className} ${list.className ?? ""}`}
      onBlur={(event) => {
        onBlur();
        list.onBlur?.(event);
      }}
      onFocus={(event) => {
        onFocus(event);
        list.onFocus?.(event);
      }}
    >
      {drawn.filter(({ value }) => value !== created?.value).map(draw)}
      {note === undefined ? null : <ListboxNote>{note}</ListboxNote>}
      {drawn.filter(({ value }) => value === created?.value).map(draw)}
    </Listbox>
  );
}

export function FieldClear({
  disabled,
  label,
  onClickCapture,
  onPress,
  picked,
}: {
  disabled: boolean;
  label: string;
  onClickCapture: ((event: { readonly currentTarget: EventTarget }) => void) | undefined;
  onPress: () => void;
  picked: number;
}): ReactNode {
  const noun = label.toLocaleLowerCase();
  return (
    <ListboxAction
      afterMark
      disabled={disabled}
      {...heldPress(picked === 0, onPress)}
      onClickCapture={onClickCapture}
      onMouseDown={(event: MouseEvent) => event.preventDefault()}
    >
      {picked === 0 ? `No ${noun} picked` : `Clear ${noun}`}
    </ListboxAction>
  );
}
