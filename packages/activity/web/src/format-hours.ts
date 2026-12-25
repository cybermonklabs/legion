const count = new Intl.NumberFormat();
const decimal = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });

export function hours(ms: number) {
  return ms > 0 && ms < 360_000 ? "<0.1 h" : `${decimal.format(ms / 3_600_000)} h`;
}

/** Hours for a narrow table cell: whole hours from 100 h, so the value fits with no digit cut. */
export function cellHours(ms: number) {
  return ms >= 360_000_000 ? `${count.format(Math.round(ms / 3_600_000))} h` : hours(ms);
}
