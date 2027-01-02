import type { ReactNode } from "react";

import type { LineOption } from "./tree-lines";

export function UnsavedOptions({
  options,
}: {
  readonly options: readonly LineOption[] | undefined;
}): ReactNode {
  if (options === undefined) return null;
  return (
    <ul className="basis-full list-disc pl-4 text-page-ink" data-tree-options="">
      {options.map(({ description, label }) => (
        <li key={label}>{description === undefined ? label : `${label}: ${description}`}</li>
      ))}
    </ul>
  );
}
