import type { ReactNode } from "react";

import { CopiedRun } from "../../../components/CopiedRun";
import type { FieldLine } from "../check-fields";

export function FieldValue({ field }: { readonly field: FieldLine }): ReactNode {
  return field.name === "run" ? (
    <CopiedRun run={field.value} />
  ) : (
    <span className="whitespace-pre-wrap [overflow-wrap:anywhere]">{field.value}</span>
  );
}
