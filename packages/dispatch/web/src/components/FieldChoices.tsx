import { ListboxAction } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { readFailed } from "../api/page-error";
import { usersQuery } from "../api/queries";
import { ReferenceReadsHeld } from "../features/refs/reference-reads-held";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { useFocusHandOff } from "../hooks/useFocusHandOff";
import { foldPerson } from "../lib/fold-person";
import { textMutedOnSurfaceMuted } from "../theme/shell-classes";
import {
  ChoiceRows,
  choicesMatching,
  FieldClear,
  FieldFailure,
  FieldSearch,
  useKeptFoot,
} from "./field-list";
import type { PickManyField, PickOneField } from "./field-menu";
import { RETRYING } from "./QueryError";
import { type ButtonRead, useReadButton } from "./read-button";

function fold(value: string): string {
  return value.trim().toLocaleLowerCase();
}

interface Listed {
  readonly error: string | null;
  readonly loading: string | undefined;
  readonly normalize: (value: string) => string;
  readonly options: readonly string[];
  readonly read: ButtonRead | undefined;
  readonly retry: () => void;
}

function useListed(field: PickManyField | PickOneField): Listed {
  const rows = field.kind === "many" ? field.people : undefined;
  const people = useQuery({
    ...usersQuery(),
    enabled: rows !== undefined,
    subscribed: !useContext(ReferenceReadsHeld),
  });
  const failed = readFailed(people);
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
      read: undefined,
      retry: () => undefined,
    };
  }
  if (rows === undefined) {
    return {
      error: field.error ?? null,
      loading: field.loadingMessage,
      normalize: fold,
      options: field.options,
      read: undefined,
      retry: () => undefined,
    };
  }
  return {
    error: failed ? "Could not load the people list." : null,
    loading: people.isPending && !failed ? "Loading people…" : undefined,
    normalize: foldPerson,
    options: rows((people.data ?? []).map(({ login }) => login)),
    read: people,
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
  const [query, setQuery] = useState("");
  const labelOf = (value: string): string =>
    field.kind === "one"
      ? (field.options.find((option) => option.value === value)?.label ?? value)
      : (field.optionLabel?.(value) ?? value);
  const chosen = (value: string): boolean =>
    field.kind === "one"
      ? field.value === value
      : field.selected.some((picked) => listed.normalize(picked) === listed.normalize(value));
  const visible = choicesMatching(listed.options, labelOf, listed.normalize, query);
  const firstChosen = listed.options.find(chosen);
  const [activeValue, setActiveValue] = useState<string | undefined>(firstChosen);
  const active =
    activeValue !== undefined && visible.includes(activeValue) ? activeValue : visible[0];
  const optionId = (value: string) => `${listId}-${encodeURIComponent(value)}`;
  const input = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const retryLeft = useFocusHandOff(() => input.current ?? list.current);
  const retry = useReadButton({
    reads: listed.read === undefined ? [] : [listed.read],
    ref: retryLeft,
    start: listed.retry,
    words: { busy: RETRYING, idle: "Retry" },
  });
  useLayoutEffect(() => {
    (input.current ?? list.current)?.focus({ preventScroll: true });
  }, []);
  const show = (value: string) => {
    setActiveValue(value);
    document.getElementById(optionId(value))?.scrollIntoView({ block: "nearest" });
  };
  const pick = (value: string) => {
    setActiveValue(value);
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
    if (inputMethodKey(event) || event.altKey || event.ctrlKey || event.metaKey) return;
    const typing = event.currentTarget === input.current;
    const at = active === undefined ? -1 : visible.indexOf(active);
    const step = (by: number) => {
      event.preventDefault();
      if (visible.length === 0) return;
      show(visible[(at + by + visible.length) % visible.length]);
    };
    switch (event.key) {
      case "ArrowDown":
        step(1);
        return;
      case "ArrowUp":
        step(at === -1 ? 0 : -1);
        return;
      case "Home":
      case "End":
        if (typing) return;
        event.preventDefault();
        if (visible.length > 0)
          show(event.key === "Home" ? visible[0] : visible[visible.length - 1]);
        return;
      case "Enter":
        event.preventDefault();
        if (active !== undefined && !event.repeat) pick(active);
        return;
      case " ":
        if (typing) return;
        event.preventDefault();
        if (active !== undefined && !event.repeat) pick(active);
        return;
      case "ArrowLeft":
        if (typing && query !== "") return;
        event.preventDefault();
        close();
        return;
      default:
        return;
    }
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
            onChange: (event) => {
              setQuery(event.target.value);
              setActiveValue(undefined);
            },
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
          {listed.read === undefined ? null : (
            <ListboxAction
              className={`field-control w-full rounded-md px-3 text-left text-sm ${textMutedOnSurfaceMuted}`}
              {...retry.props}
            >
              {retry.label}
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
