import type { RefPickerInsertion } from "./ref-picker";
import { instantOf, timeAddress } from "./time-link";

const DAY = /^(?!0000)\d{4}-\d{2}-\d{2}$/u;
const CLOCK = /^(?:[01]\d|2[0-3]):[0-5]\d$/u;
const OFFSET = /(?:Z|[+-]\d{2}:\d{2})$/u;

export interface DateMention {
  readonly day: string;
  readonly time: string;
  readonly offset?: string;
  readonly words: string;
  readonly href: string;
}

function validDay(day: string): boolean {
  if (!DAY.test(day)) return false;
  const date = new Date(day);
  return !Number.isNaN(date.getTime()) && date.toISOString().startsWith(`${day}T`);
}

function twoDigits(value: number): string {
  return String(value).padStart(2, "0");
}

function localOffset(day: string, time: string): string | undefined {
  const local = new Date(`${day}T${time}:00`);
  if (`${twoDigits(local.getHours())}:${twoDigits(local.getMinutes())}` !== time) return undefined;
  const west = local.getTimezoneOffset();
  const minutes = Math.abs(west);
  return `${west > 0 ? "-" : "+"}${twoDigits(Math.floor(minutes / 60))}:${twoDigits(minutes % 60)}`;
}

export function dateMention(
  day: string,
  time: string,
  writtenOffset?: string
): DateMention | undefined {
  if (!validDay(day)) return undefined;
  if (time === "") return { day, time, words: day, href: timeAddress(day) };
  if (!CLOCK.test(time)) return undefined;
  const offset = writtenOffset ?? localOffset(day, time);
  if (offset === undefined) return undefined;
  const words = `${day}T${time}:00${offset}`;
  return { day, time, offset, words, href: timeAddress(words) };
}

export function savedDateMention(href: string, words: string): DateMention | undefined {
  if (timeAddress(words) !== href) return undefined;
  if (validDay(words)) return { day: words, time: "", words, href };
  const instant = instantOf(href);
  if (instant === undefined) return undefined;
  const day = instant.slice(0, 10);
  const offset = OFFSET.exec(instant)?.[0];
  return validDay(day) && offset !== undefined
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
