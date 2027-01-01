import { useQuery } from "@tanstack/react-query";
import { useContext, useEffect } from "react";

import { usersQuery } from "../api/queries";
import { ReferenceReadsHeld } from "../features/refs/reference-reads-held";

export function usePeopleList({
  enabled,
  open,
}: {
  readonly enabled: boolean;
  readonly open: boolean;
}) {
  const people = useQuery({
    ...usersQuery(),
    enabled,
    subscribed: !useContext(ReferenceReadsHeld),
  });
  const { refetch } = people;
  useEffect(() => {
    if (open) void refetch({ cancelRefetch: false });
  }, [open, refetch]);
  return people;
}
