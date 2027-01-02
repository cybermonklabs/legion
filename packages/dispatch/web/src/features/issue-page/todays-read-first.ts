import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { use, useState } from "react";
import { useLocation } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import { parseIssuePath } from "../refs/page-routes";
import type { IssuePageChoice } from "./stored-choice";

interface Outlined {
  readonly key: string;
}

const reads = new WeakMap<Outlined, Promise<void>>();

function todaysRead(client: QueryClient, outlined: Outlined): Promise<void> {
  const kept = reads.get(outlined);
  if (kept !== undefined) return kept;
  const read = client.ensureQueryData(issueQuery(outlined.key)).then(
    () => undefined,
    () => undefined
  );
  reads.set(outlined, read);
  return read;
}

export function useTodaysReadFirst(drawn: IssuePageChoice): void {
  const client = useQueryClient();
  const key = parseIssuePath(useLocation().pathname)?.key;
  const [outlined, setOutlined] = useState<Outlined | undefined>(
    drawn === "outline" && key !== undefined ? { key } : undefined
  );
  if (drawn === "outline" && key !== undefined && outlined?.key !== key) setOutlined({ key });
  if (drawn !== "tabs" || outlined === undefined || outlined.key !== key) return;
  if (client.getQueryData(issueQuery(key).queryKey) !== undefined) return;
  use(todaysRead(client, outlined));
}
