/** Warning text shades keep an attention count legible at the meta type size. */
export function Count({
  value,
  attention = false,
}: {
  readonly value: number;
  readonly attention?: boolean;
}) {
  const colour = attention ? "text-amber-800 dark:text-amber-300" : "text-text-muted";
  return <span className={`shrink-0 text-xs font-semibold tabular-nums ${colour}`}>{value}</span>;
}
