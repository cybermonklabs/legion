const MONTHS = [
  "Jan",
  "Feb",
  "Mar",
  "Apr",
  "May",
  "Jun",
  "Jul",
  "Aug",
  "Sep",
  "Oct",
  "Nov",
  "Dec",
] as const;

export function shortDay(at: string, now: Date = new Date()): string {
  const day = new Date(at);
  if (Number.isNaN(day.getTime())) return "";
  const words = `${day.getDate()} ${MONTHS[day.getMonth()] ?? ""}`;
  return day.getFullYear() === now.getFullYear() ? words : `${words} ${day.getFullYear()}`;
}
