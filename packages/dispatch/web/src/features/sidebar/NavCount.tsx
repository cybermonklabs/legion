import { Count } from "@legion/design/ui";

export function NavCount({ value, attention = false }: { value: number; attention?: boolean }) {
  return attention ? (
    <span
      className="inline-flex h-5 min-w-5 shrink-0 items-center justify-center rounded-xs bg-rail-needs-you px-1 text-xs font-semibold text-rail tabular-nums"
      data-slot="attention-mark"
    >
      {value}
    </span>
  ) : (
    <span data-slot="count">
      <Count value={value} />
    </span>
  );
}
