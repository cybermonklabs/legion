import { type UseQueryResult, useQuery } from "@tanstack/react-query";
import { useState } from "react";

import { type ReadState, useReadState } from "../../api/page-error";
import type { ReferenceTargetsAnswer, referenceTargetsQuery } from "../../api/queries";
import { EVENT_FRESH } from "./reference-queries";

interface KeptTargets {
  readonly data: ReferenceTargetsAnswer | undefined;
  readonly read: UseQueryResult<ReferenceTargetsAnswer>;
  readonly state: ReadState;
}

export function useReferenceTargets(query: ReturnType<typeof referenceTargetsQuery>): KeptTargets {
  const read = useQuery({ ...EVENT_FRESH, ...query });
  const state = useReadState(query.queryKey);
  const [last, setLast] = useState(read.data);
  const data = read.data ?? (state.kind === "refused" ? undefined : last);
  if (data !== last) setLast(data);
  return { data, read, state };
}
