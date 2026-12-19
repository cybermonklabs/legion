/** A number at the meta type: muted, or in the attention colour for what waits on the reader. */
export function Count({
  value,
  attention = false,
}: {
  readonly value: number;
  readonly attention?: boolean;
}) {
  return (
    <span
      className={`shrink-0 text-xs font-semibold tabular-nums ${attention ? "text-attention" : "text-text-muted"}`}
    >
      {value}
    </span>
  );
}
