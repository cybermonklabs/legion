import { createContext } from "react";

export interface PeopleRead {
  readonly failed: boolean;
  readonly logins: readonly string[] | undefined;
  readonly retry: (() => void) | undefined;
}

const NO_PEOPLE: PeopleRead = { failed: false, logins: [], retry: undefined };

export const PeopleReads = createContext<(wanted: boolean) => PeopleRead>(() => NO_PEOPLE);
