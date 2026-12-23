/** A number at the meta type size, muted unless it signals attention. */
export function Count({
  value,
  attention = false,
}: {
  readonly value: number;
  readonly attention?: boolean;
}) {
  const colour = attention ? "text-attention-text" : "text-text-muted";
  return <span className={`shrink-0 text-xs font-semibold tabular-nums ${colour}`}>{value}</span>;
}
