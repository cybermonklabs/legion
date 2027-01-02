/** How long a wait has lasted at the read's time, such as "for 2 min", "for 5 h" or "for 3 days". */
export function holdAge(ms: number) {
  const minutes = Math.floor(Math.max(0, ms) / 60_000);
  if (minutes < 1) return "for under 1 min";
  if (minutes < 60) return `for ${minutes} min`;
  const hours = Math.floor(minutes / 60);
  if (hours < 48) return `for ${hours} h`;
  return `for ${Math.floor(hours / 24)} days`;
}

const utcDay = new Intl.DateTimeFormat("en-GB", {
  timeZone: "UTC",
  month: "short",
  day: "numeric",
});

/** A UTC time to the minute without its zone, such as "23 Dec 21:00". */
export function formatUtcTime(at: string) {
  const ms = Date.parse(at);
  return `${utcDay.format(ms)} ${new Date(ms).toISOString().slice(11, 16)}`;
}

/** A UTC time to the minute, such as "23 Dec 21:00 UTC". */
export function formatUtc(at: string) {
  return `${formatUtcTime(at)} UTC`;
}

/** A UTC time to the second, for the title of a time element. */
export function formatUtcFull(at: string) {
  const ms = Date.parse(at);
  return `${utcDay.format(ms)} ${new Date(ms).toISOString().slice(11, 19)} UTC`;
}
