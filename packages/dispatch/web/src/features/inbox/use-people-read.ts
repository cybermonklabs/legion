import { canReadAgain } from "../../api/client";
import type { PeopleRead } from "../../components/people-read";
import { usePeopleList } from "../../hooks/usePeopleList";
import { readFailed } from "../../lib/page-read";

export function usePeopleRead(wanted: boolean): PeopleRead {
  const people = usePeopleList({ enabled: wanted, open: wanted });
  return {
    failed: readFailed(people),
    logins: people.data?.map(({ login }) => login),
    read: people,
    retry: canReadAgain(people.error) ? () => void people.refetch() : undefined,
  };
}
