const CLOCK = new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit" });

export function clockWords(at: number): string {
  return CLOCK.format(at);
}
