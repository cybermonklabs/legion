import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useEffect } from "react";

import { usersQuery } from "../api/queries";
import { ReferenceReadsHeld } from "../features/refs/reference-reads-held";
import { MultiSelect, type MultiSelectProps } from "./MultiSelect";

const ADDRESS = /^[^\s@,]+@[^\s@,]+\.[^\s@,.]+$/;

const foldPerson = (value: string) => value.replace(/[A-Z]/g, (letter) => letter.toLowerCase());

export interface TypedPerson {
  readonly accepts: "address" | "text";
  readonly label: (typed: string) => string;
}

type OwnedByPicker =
  | "canCreate"
  | "createLabel"
  | "emptyMessage"
  | "error"
  | "loadingMessage"
  | "onCreate"
  | "normalizeValue"
  | "options"
  | "searchLabel"
  | "wholeWords";

type ListProps<List> = List extends unknown ? Omit<List, OwnedByPicker> : never;

export type PeoplePickerProps = ListProps<MultiSelectProps> & {
  readonly emptyMessage?: string;
  readonly rows?: (logins: readonly string[]) => readonly string[];
  readonly typed?: TypedPerson;
  readonly wanted?: boolean;
  readonly without?: string;
};

export function peopleWith(
  person: string | null | undefined,
  logins: readonly string[]
): readonly string[] {
  return !person || logins.includes(person) ? logins : [person, ...logins];
}

export const UNASSIGNED = "";

export function assigneeLabel(login: string): string {
  return login === UNASSIGNED ? "Unassigned" : login;
}

export function assigneeRows(
  person: string | null,
  clearable: boolean
): (logins: readonly string[]) => readonly string[] {
  return (logins) => [...(clearable ? [UNASSIGNED] : []), ...peopleWith(person, logins)];
}

export function PeoplePicker({
  emptyMessage = "Nobody matches that.",
  rows = (logins) => logins,
  typed,
  wanted = false,
  without,
  ...list
}: PeoplePickerProps): ReactNode {
  const people = useQuery({
    ...usersQuery(),
    enabled: list.open || wanted,
    subscribed: !useContext(ReferenceReadsHeld),
  });
  useEffect(() => {
    if (list.open) void people.refetch({ cancelRefetch: false });
  }, [list.open, people.refetch]);
  const leftOut = without === undefined ? undefined : foldPerson(without);
  const offered = (person: string) => foldPerson(person) !== leftOut;
  const shared = {
    canCreate: (text: string) =>
      offered(text) && (typed?.accepts !== "address" || ADDRESS.test(text)),
    createLabel: typed?.label,
    emptyMessage,
    error: people.isError ? "Could not load the people list." : null,
    loadingMessage: people.isPending ? "Loading people…" : undefined,
    normalizeValue: foldPerson,
    options: list.open ? rows((people.data ?? []).map(({ login }) => login)).filter(offered) : [],
    searchLabel: "Search people",
    wholeWords: true,
  };
  const person = (text: string) => (typed?.accepts === "address" ? foldPerson(text) : text);
  return list.mode === "single" ? (
    <MultiSelect
      {...list}
      {...shared}
      onCreate={
        typed === undefined
          ? undefined
          : (text) => {
              list.onPick(person(text));
              return true;
            }
      }
    />
  ) : (
    <MultiSelect
      {...list}
      {...shared}
      onCreate={
        typed === undefined ? undefined : (text) => list.onChange([...list.selected, person(text)])
      }
    />
  );
}
