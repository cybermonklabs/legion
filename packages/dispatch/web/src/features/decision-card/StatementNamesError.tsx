import type { ReactNode } from "react";

import { QueryError } from "../../components/QueryError";
import type { StatementExcerpts } from "./useStatementExcerpts";

export function StatementNamesError({
  failure,
}: {
  failure: StatementExcerpts["failure"];
}): ReactNode {
  return failure === undefined ? null : (
    <QueryError message="Could not load the statements these decisions shaped." {...failure} />
  );
}
