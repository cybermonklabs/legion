import {
  ListboxAction,
  ListboxHead,
  ListboxNote,
  ListboxSearch,
  nearestClip,
  useListbox,
} from "@legion/design/ui";
import {
  type FocusEvent,
  type KeyboardEvent,
  type ReactNode,
  useContext,
  useLayoutEffect,
  useRef,
} from "react";

import { foldPerson } from "../lib/fold-person";
import { ChoiceRows, FieldClear, useKeptFoot } from "./field-list";
import type { PickManyField, PickOneField } from "./field-menu";
import { PeopleReads } from "./people-read";

const ROW_KEYS: readonly string[] = ["ArrowDown", "ArrowUp", "Enter"];

function fold(value: string): string {
  return value.trim().toLocaleLowerCase();
}

interface Listed {
  readonly error: string | null;
  readonly loading: string | undefined;
  readonly normalize: (value: string) => string;
  readonly options: readonly string[];
  readonly retry: (() => void) | undefined;
}

function withChosen(
  options: readonly string[],
  chosen: readonly string[],
  normalize: (value: string) => string
): readonly string[] {
  const drawn = new Set(options.map(normalize));
  const missing = chosen.filter((value) => {
    const key = normalize(value);
    if (drawn.has(key)) return false;
    drawn.add(key);
    return true;
  });
  return missing.length === 0 ? options : [...options, ...missing];
}

function useListed(field: PickManyField | PickOneField): Listed {
  const rows = field.kind === "many" ? field.people : undefined;
  const usePeople = useContext(PeopleReads);
  const people = usePeople(rows !== undefined);
  if (field.kind === "one") {
    return {
      error: null,
      loading: undefined,
      normalize: fold,
      options: field.options.map(({ value }) => value),
      retry: undefined,
    };
  }
  if (rows === undefined) {
    return {
      error: field.error ?? null,
      loading: field.loadingMessage,
      normalize: fold,
      options: withChosen(field.options, field.selected, fold),
      retry: undefined,
    };
  }
  return {
    error: people.failed ? "Could not load the people list." : null,
    loading: people.logins === undefined && !people.failed ? "Loading people…" : undefined,
    normalize: foldPerson,
    options: withChosen(rows(people.logins ?? []), field.selected, foldPerson),
    retry: people.retry,
  };
}

function showRow(id: string | undefined, list: Element | null, head: HTMLElement | null): void {
  const row = id === undefined ? null : document.getElementById(id);
  if (row === null) return;
  const box = list === null ? null : nearestClip(list);
  if (box !== null) box.style.scrollPaddingTop = `${head?.offsetHeight ?? 0}px`;
  row.scrollIntoView({ block: "nearest" });
}

export function FieldChoices({
  close,
  field,
  listId,
  typed,
}: {
  readonly close: () => void;
  readonly field: PickManyField | PickOneField;
  readonly listId: string;
  readonly typed?: string;
}): ReactNode {
  const listed = useListed(field);
  const many = field.kind === "many";
  const single = field.kind === "one" || field.single === true;
  const searchable = many && field.searchLabel !== undefined;
  const optionLabel = (value: string): string =>
    field.kind === "one"
      ? (field.options.find((option) => option.value === value)?.label ?? value)
      : (field.optionLabel?.(value) ?? value);
  const typedRow = (words: string): string | undefined => {
    if (field.kind !== "many" || field.typed === undefined || words === "") return undefined;
    const typed = listed.normalize(words);
    const listedAlready = listed.options.some(
      (option) =>
        listed.normalize(option) === typed || listed.normalize(optionLabel(option)) === typed
    );
    return listedAlready ? undefined : words;
  };
  const chosen = (value: string): boolean =>
    field.kind === "one"
      ? field.value === value
      : field.selected.some((picked) => listed.normalize(picked) === listed.normalize(value));
  const optionId = (value: string) => `${listId}-option-${encodeURIComponent(value)}`;
  const startQuery = searchable ? typed : undefined;
  const input = useRef<HTMLInputElement>(null);
  const head = useRef<HTMLLabelElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const {
    active,
    extra,
    keys: walk,
    query,
    rows,
    search,
    setActive,
  } = useListbox({
    extraRow: typedRow,
    labelOf: optionLabel,
    normalize: listed.normalize,
    onMark: (value) => showRow(optionId(value), list.current, head.current),
    onPick: (value) => pick(value),
    options: listed.options,
    startOn: startQuery === undefined ? listed.options.find(chosen) : undefined,
    startQuery,
  });
  const labelOf = (value: string): string =>
    value === extra && field.kind === "many" && field.typed !== undefined
      ? field.typed(value)
      : optionLabel(value);
  const heldRow = useRef<Element | null>(null);
  const shown = useRef<string | undefined>(undefined);
  shown.current = active === undefined ? undefined : optionId(active);
  useLayoutEffect(() => {
    (input.current ?? list.current)?.focus({ preventScroll: true });
    const view = list.current === null ? null : nearestClip(list.current);
    const room = view?.style.scrollPaddingTop ?? "";
    const showActive = () => showRow(shown.current, list.current, head.current);
    showActive();
    if (view === null) return;
    const placed = new ResizeObserver(showActive);
    const acts = ["keydown", "pointerdown", "touchmove", "wheel"] as const;
    const acted = () => {
      placed.disconnect();
      for (const type of acts) document.removeEventListener(type, acted, true);
    };
    placed.observe(view);
    for (const type of acts)
      document.addEventListener(type, acted, { capture: true, passive: true });
    return () => {
      acted();
      view.style.scrollPaddingTop = room;
    };
  }, []);
  useLayoutEffect(() => {
    const held = heldRow.current;
    if (held === null || held.isConnected) return;
    heldRow.current = null;
    if (document.activeElement !== null && document.activeElement !== document.body) return;
    (input.current ?? list.current)?.focus({ preventScroll: true });
  });
  const noteFocus = ({ target }: FocusEvent<HTMLDivElement>) => {
    heldRow.current = target.getAttribute("role") === "option" ? target : null;
  };
  const pick = (value: string) => {
    setActive(value);
    if (field.kind === "one") {
      if (field.value === value) field.onChosenPress?.(value);
      else field.onChange(value);
      close();
      return;
    }
    if (single) {
      field.onChange(chosen(value) ? [] : [value]);
      close();
      return;
    }
    field.onChange(
      chosen(value)
        ? field.selected.filter((picked) => listed.normalize(picked) !== listed.normalize(value))
        : [...field.selected, value]
    );
  };
  const picked = field.kind === "many" ? field.selected.length : 0;
  const drawsFoot = useKeptFoot(many, picked);
  const keys = (event: KeyboardEvent<HTMLElement>) => {
    if (event.altKey || event.ctrlKey || event.metaKey) return;
    const typing = event.currentTarget === input.current;
    if (walk(event, { ends: !typing, space: !typing })) return;
    if (event.key === "ArrowLeft") {
      if (typing && query !== "") return;
      event.preventDefault();
      close();
      return;
    }
    if (ROW_KEYS.includes(event.key) || (!typing && event.key === " ")) event.preventDefault();
  };
  const note =
    listed.error !== null
      ? undefined
      : (listed.loading ??
        (rows.length === 0 && field.kind === "many" ? field.emptyMessage : undefined));
  const errorId = `${listId}-error`;
  return (
    <div className="pb-1" id={listId}>
      {searchable ? (
        <ListboxHead htmlFor={`${listId}-search`} inline ref={head}>
          <ListboxSearch
            aria-activedescendant={active === undefined ? undefined : optionId(active)}
            aria-controls={`${listId}-options`}
            aria-describedby={listed.error === null ? undefined : errorId}
            aria-label={field.searchLabel ?? field.label}
            id={`${listId}-search`}
            onChange={(event) => {
              search(event.target.value);
              if (field.kind === "many") field.onQueryChange?.(event.target.value);
            }}
            onKeyDown={keys}
            placeholder={field.searchLabel}
            ref={input}
            value={query}
          />
        </ListboxHead>
      ) : null}
      <ChoiceRows
        active={active}
        detailOf={field.kind === "many" ? field.optionDetail : undefined}
        labelOf={labelOf}
        list={{
          "aria-activedescendant":
            searchable || active === undefined ? undefined : optionId(active),
          "aria-label": `${field.label} options`,
          className: "outline-none",
          id: `${listId}-options`,
          multiple: !single,
          onFocus: noteFocus,
          onKeyDown: searchable ? undefined : keys,
          ref: list,
          tabIndex: searchable ? undefined : 0,
        }}
        mark={single ? "check" : "box"}
        note={note}
        onChoose={pick}
        optionId={optionId}
        optionTabIndex={-1}
        picked={chosen}
        spokenDetailOf={field.kind === "many" ? field.optionDetailLabel : undefined}
        values={rows}
        whole={field.kind === "many" && field.people !== undefined}
      />
      {listed.error === null ? null : (
        <>
          <ListboxNote failed id={errorId}>
            {listed.error}
          </ListboxNote>
          {listed.retry === undefined ? null : (
            <ListboxAction
              afterMark
              onClick={listed.retry}
              onFocus={({ currentTarget }) => {
                heldRow.current = currentTarget;
              }}
            >
              Retry
            </ListboxAction>
          )}
        </>
      )}
      {field.kind !== "many" || !drawsFoot ? null : (
        <FieldClear
          disabled={false}
          label={field.label}
          onClickCapture={undefined}
          onPress={field.onClear ?? (() => field.onChange([]))}
          picked={picked}
        />
      )}
    </div>
  );
}
