import { Icon } from "./Icon";

export function Kbd({
  children,
  shift = false,
}: {
  readonly children: string;
  readonly shift?: boolean;
}) {
  return (
    <kbd className="inline-flex h-4 min-w-4 shrink-0 items-center justify-center rounded-xs border border-border group-hover/option:border-border-strong group-data-[active]/option:border-border-strong px-1 font-sans text-xs text-text-muted *:[svg]:size-3">
      {shift ? <Icon name="shift" /> : null}
      {children}
    </kbd>
  );
}
