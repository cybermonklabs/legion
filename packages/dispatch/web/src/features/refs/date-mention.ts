import type { RefPickerInsertion } from "./ref-picker";
import { instantOf, isCalendarDay, timeAddress } from "./time-link";

const CLOCK = /^(?:[01]\d|2[0-3]):[0-5]\d$/u;
const OFFSET = /(?:Z|[+-]\d{2}:\d{2})$/u;

export interface DateMention {
  readonly day: string;
  readonly time: string;
  readonly offset?: string;
  readonly words: string;
  readonly href: string;
}

function twoDigits(value: number): string {
  return String(value).padStart(2, "0");
}

function localOffset(day: string, time: string): string | undefined {
  const [year, month, date] = day.split("-").map(Number);
  const [hour, minute] = time.split(":").map(Number);
  const local = new Date(`${day}T${time}:00`);
  if (
    local.getFullYear() !== year ||
    local.getMonth() + 1 !== month ||
    local.getDate() !== date ||
    local.getHours() !== hour ||
    local.getMinutes() !== minute ||
    local.getSeconds() !== 0
  ) {
    return undefined;
  }
  const west = local.getTimezoneOffset();
  const minutes = Math.abs(west);
  return `${west > 0 ? "-" : "+"}${twoDigits(Math.floor(minutes / 60))}:${twoDigits(minutes % 60)}`;
}

export function dateMention(
  day: string,
  time: string,
  saved?: DateMention
): DateMention | undefined {
  if (!isCalendarDay(day)) return undefined;
  if (time === "") return { day, time, words: day, href: timeAddress(day) };
  if (!CLOCK.test(time)) return undefined;
  const offset = saved?.offset ?? localOffset(day, time);
  if (offset === undefined) return undefined;
  const seconds = saved?.time === time ? saved.words.slice(16, -offset.length) : ":00";
  const words = `${day}T${time}${seconds}${offset}`;
  return { day, time, offset, words, href: timeAddress(words) };
}

export function savedDateMention(href: string, words: string): DateMention | undefined {
  if (timeAddress(words) !== href) return undefined;
  if (isCalendarDay(words)) return { day: words, time: "", words, href };
  const instant = instantOf(href);
  if (instant === undefined) return undefined;
  const day = instant.slice(0, 10);
  const offset = OFFSET.exec(instant)?.[0];
  return isCalendarDay(day) && offset !== undefined
    ? { day, time: instant.slice(11, 16), offset, words, href }
    : undefined;
}

export function dateInsertion(
  date: DateMention,
  range: Pick<RefPickerInsertion, "start" | "end" | "trigger">
): RefPickerInsertion {
  const { href, words } = date;
  return { ...range, link: { href, words }, text: `[${words}](${href})` };
}
