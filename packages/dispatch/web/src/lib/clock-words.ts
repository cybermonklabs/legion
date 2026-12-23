const CLOCK = new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit" });

/** The time of day in the reader's locale, for example "16:40" or "4:40 PM". */
export function clockWords(at: number): string {
  return CLOCK.format(at);
}
