import { useQuery } from "@tanstack/react-query";
import { createContext, useContext, useEffect } from "react";

import { usersQuery } from "../api/queries";
import { ReferenceReadsHeld } from "../features/refs/reference-reads-held";

export interface PeopleRead {
  readonly failed: boolean;
  readonly logins: readonly string[] | undefined;
  readonly retry: () => void;
}

const NO_PEOPLE: PeopleRead = { failed: false, logins: [], retry: () => undefined };

export const PeopleReads = createContext<(wanted: boolean) => PeopleRead>(() => NO_PEOPLE);

export function usePeopleRead(wanted: boolean): PeopleRead {
  const people = useQuery({
    ...usersQuery(),
    enabled: wanted,
    subscribed: !useContext(ReferenceReadsHeld),
  });
  const { refetch } = people;
  useEffect(() => {
    if (wanted) void refetch({ cancelRefetch: false });
  }, [refetch, wanted]);
  return {
    failed: people.isError,
    logins: people.data?.map(({ login }) => login),
    retry: () => void refetch(),
  };
}
