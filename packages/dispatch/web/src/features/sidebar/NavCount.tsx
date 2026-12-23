import { Count } from "@legion/design/ui";

export function NavCount({ value, attention = false }: {
  readonly value: number | undefined;
  readonly attention?: boolean;
}) {
  if (value === undefined || value === 0) return null;
  return attention ? (
    <span className="shrink-0 rounded-full bg-attention px-1 text-xs font-semibold text-rail tabular-nums">{value}</span>
  ) : <Count value={value} />;
}
