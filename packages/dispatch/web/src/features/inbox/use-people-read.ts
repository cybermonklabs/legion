import { useQuery } from "@tanstack/react-query";
import { useContext, useEffect } from "react";

import { canReadAgain } from "../../api/client";
import { usersQuery } from "../../api/queries";
import type { PeopleRead } from "../../components/people-read";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";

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
    retry: canReadAgain(people.error) ? () => void refetch() : undefined,
  };
}
