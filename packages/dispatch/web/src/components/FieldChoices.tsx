import { ListboxAction, useListbox } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";

import { usersQuery } from "../api/queries";
import { ReferenceReadsHeld } from "../features/refs/reference-reads-held";
import { foldPerson } from "../lib/fold-person";
import { textMutedOnSurfaceMuted } from "../theme/shell-classes";
import { ChoiceRows, FieldClear, FieldFailure, FieldSearch, useKeptFoot } from "./field-list";
import type { PickManyField, PickOneField } from "./field-menu";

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

function useListed(field: PickManyField | PickOneField): Listed {
  const rows = field.kind === "many" ? field.people : undefined;
  const people = useQuery({
    ...usersQuery(),
    enabled: rows !== undefined,
    subscribed: !useContext(ReferenceReadsHeld),
  });
  const { refetch } = people;
  useEffect(() => {
    if (rows !== undefined) void refetch({ cancelRefetch: false });
  }, [refetch, rows]);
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
      options: field.options,
      retry: undefined,
    };
  }
  return {
    error: people.isError ? "Could not load the people list." : null,
    loading: people.isPending ? "Loading people…" : undefined,
    normalize: foldPerson,
    options: rows((people.data ?? []).map(({ login }) => login)),
    retry: () => void refetch(),
  };
}

export function FieldChoices({
  close,
  field,
  listId,
}: {
  readonly close: () => void;
  readonly field: PickManyField | PickOneField;
  readonly listId: string;
}): ReactNode {
  const listed = useListed(field);
  const many = field.kind === "many";
  const searchable = many && field.searchLabel !== undefined;
  const labelOf = (value: string): string =>
    field.kind === "one"
      ? (field.options.find((option) => option.value === value)?.label ?? value)
      : (field.optionLabel?.(value) ?? value);
  const chosen = (value: string): boolean =>
    field.kind === "one"
      ? field.value === value
      : field.selected.some((picked) => listed.normalize(picked) === listed.normalize(value));
  const optionId = (value: string) => `${listId}-${encodeURIComponent(value)}`;
  const {
    active,
    keys: walk,
    query,
    search,
    setActive,
    visible,
  } = useListbox({
    labelOf,
    normalize: listed.normalize,
    onMark: (value) =>
      document.getElementById(optionId(value))?.scrollIntoView({ block: "nearest" }),
    onPick: (value) => pick(value),
    options: listed.options,
    startOn: listed.options.find(chosen),
  });
  const input = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    (input.current ?? list.current)?.focus({ preventScroll: true });
  }, []);
  const pick = (value: string) => {
    setActive(value);
    if (field.kind === "one") {
      if (field.value === value) field.onChosenPress?.(value);
      else field.onChange(value);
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
        (visible.length === 0 && field.kind === "many" ? field.emptyMessage : undefined));
  const errorId = `${listId}-error`;
  return (
    <div className="pb-1" id={listId}>
      {searchable ? (
        <FieldSearch
          inline
          input={{
            "aria-activedescendant": active === undefined ? undefined : optionId(active),
            "aria-controls": `${listId}-options`,
            "aria-describedby": listed.error === null ? undefined : errorId,
            "aria-label": field.searchLabel ?? field.label,
            onChange: (event) => search(event.target.value),
            onKeyDown: keys,
            placeholder: field.searchLabel,
            ref: input,
            value: query,
          }}
        />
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
          multiple: many,
          onKeyDown: searchable ? undefined : keys,
          ref: list,
          tabIndex: searchable ? undefined : 0,
        }}
        mark={many ? "box" : "check"}
        note={note}
        onChoose={pick}
        optionId={optionId}
        optionTabIndex={-1}
        picked={chosen}
        spokenDetailOf={field.kind === "many" ? field.optionDetailLabel : undefined}
        values={visible}
        whole={field.kind === "many" && field.people !== undefined}
      />
      {listed.error === null ? null : (
        <>
          <FieldFailure id={errorId} message={listed.error} />
          {listed.retry === undefined ? null : (
            <ListboxAction
              className={`field-control w-full rounded-md px-3 text-left text-sm ${textMutedOnSurfaceMuted}`}
              onClick={listed.retry}
            >
              Retry
            </ListboxAction>
          )}
        </>
      )}
      {field.kind !== "many" || !drawsFoot ? null : (
        <FieldClear
          disabled={false}
          inline
          label={field.label}
          onClickCapture={undefined}
          onPress={field.onClear ?? (() => field.onChange([]))}
          picked={picked}
        />
      )}
    </div>
  );
}
