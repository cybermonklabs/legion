import { Icon } from "./Icon";
import { PART_LINE } from "./list-row";

export function Kbd({
  children,
  shift = false,
}: {
  readonly children: string;
  readonly shift?: boolean;
}) {
  return (
    <kbd
      className={`inline-flex h-4 min-w-4 shrink-0 items-center justify-center rounded-xs px-1 font-sans text-xs text-text-muted group-hover/option:border-border-strong group-data-[active]/option:border-border-strong *:[svg]:size-3 ${PART_LINE}`}
    >
      {shift ? <Icon name="shift" /> : null}
      {children}
    </kbd>
  );
}
