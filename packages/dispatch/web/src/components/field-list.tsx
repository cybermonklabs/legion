import {
  Listbox,
  ListboxFoot,
  ListboxNote,
  ListboxOption,
  type ListboxOptionProps,
  type ListboxProps,
} from "@legion/design/ui";
import { type MouseEvent, type ReactNode, type Ref, useState } from "react";

import { heldPress } from "./held-press";
import { TruncatedText } from "./TruncatedText";
import { useTooltips } from "./tooltips";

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
  readonly unmarked?: string | undefined;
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
  unmarked,
  values,
  whole,
}: ChoiceRowsProps): ReactNode {
  return (
    <Listbox {...list}>
      {held === undefined ? null : (
        <FieldChoice
          active={false}
          aria-disabled="true"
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
            mark={value === unmarked ? "none" : mark}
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
      {note === undefined ? null : <ListboxNote>{note}</ListboxNote>}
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
  const noun = label.toLocaleLowerCase();
  return (
    <ListboxFoot
      disabled={disabled}
      {...heldPress(picked === 0, onPress)}
      footRef={footRef}
      inline={inline}
      onClickCapture={onClickCapture}
      onMouseDown={(event: MouseEvent) => event.preventDefault()}
    >
      {picked === 0 ? `No ${noun} picked` : `Clear ${noun}`}
    </ListboxFoot>
  );
}
