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

export function CountMark({ value }: { readonly value: number }) {
  return (
    <span
      aria-hidden="true"
      className="absolute -top-1.5 -right-2 min-w-4 rounded-full bg-primary px-1 text-center text-[10px] leading-4 font-semibold tabular-nums text-on-primary"
    >
      {value > 99 ? "99+" : value}
    </span>
  );
}
