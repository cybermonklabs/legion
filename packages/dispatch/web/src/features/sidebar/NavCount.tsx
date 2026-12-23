import { Count } from "@legion/design/ui";

export function NavCount({ value, attention = false, title }: {
  readonly value: number | undefined;
  readonly title?: string;
  readonly attention?: boolean;
}) {
  if (value === undefined || value === 0) return null;
  if (attention) {
    return <span className="shrink-0 rounded-full bg-attention px-1 text-xs font-semibold text-rail tabular-nums">{value}</span>;
  }
  return title === undefined ? <Count value={value} /> : (
    <span className="shrink-0" title={title}><Count value={value} /></span>
  );
}
