import { createContext } from "react";

import type { ButtonRead } from "../hooks/read-button";

export interface PeopleRead {
  readonly failed: boolean;
  readonly logins: readonly string[] | undefined;
  readonly read: ButtonRead | undefined;
  readonly retry: (() => void) | undefined;
}

const NO_PEOPLE: PeopleRead = {
  failed: false,
  logins: [],
  read: undefined,
  retry: undefined,
};

export const PeopleReads = createContext<(wanted: boolean) => PeopleRead>(() => NO_PEOPLE);
