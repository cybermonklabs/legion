import type { ReactNode } from "react";

export function Field({
  name,
  children,
}: {
  readonly name: string;
  readonly children: ReactNode;
}): ReactNode {
  return (
    <div className="contents" data-tree-field={name}>
      <span className="flex items-start gap-2 py-1 text-xs whitespace-nowrap text-page-quiet">
        <span aria-hidden className="hidden h-4 shrink-0 items-center xl:flex">
          <span className="size-1 bg-page-bullet" />
        </span>
        {name}
      </span>
      <span className="min-w-0 py-1 text-xs text-page-muted">{children}</span>
    </div>
  );
}
