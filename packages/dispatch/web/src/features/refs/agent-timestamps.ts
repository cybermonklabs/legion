import { SEARCH_HIGHLIGHT_SELECTOR } from "./search-highlight";
import { TIME_LINK_ATTRIBUTE, timeInReaderZone } from "./time-link";

export const AGENT_TIMESTAMP_ATTRIBUTE = "data-agent-timestamp";
export const AGENT_TIMESTAMP_SELECTOR = `time[${AGENT_TIMESTAMP_ATTRIBUTE}]`;

const UTC_LITERAL =
  /(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2}(?::\d{2}(?:\.\d{1,9})?)?)(Z|\+00:00| UTC)(?: (?:UTC\b|\(UTC\)))?/gu;
const PROSE_START = /(?:^|[\s([{"'“‘,;])$/u;
const PROSE_END = /^(?:[.!?:])?(?:$|[\s)\]}"'”’,;…])/u;
const HTML_TEXT = /<\/?[A-Za-z]|<[!?]/u;
const RAW_HTML = '[data-type="html"]';
const PROSE_BLOCK = "p, li, h1, h2, h3, h4, h5, h6, td, th";
const SKIP = `a, code, pre, time, [${TIME_LINK_ATTRIBUTE}], ${RAW_HTML}, sup[data-type="footnote_reference"]`;

export interface TimestampMatch {
  readonly canonicalDate?: true;
  readonly start: number;
  readonly end: number;
  readonly literal: string;
  readonly datetime: string;
}

export function isTimestampProse(value: string, start: number, end: number): boolean {
  return (
    PROSE_START.test(value.slice(Math.max(0, start - 1), start)) &&
    PROSE_END.test(value.slice(end, end + 2))
  );
}

export function* readAgentTimestamps(value: string): Iterable<TimestampMatch> {
  if (HTML_TEXT.test(value)) return;
  for (const match of value.matchAll(UTC_LITERAL)) {
    const [literal, date, clock, zone] = match;
    const start = match.index;
    const end = start + literal.length;
    if (!isTimestampProse(value, start, end)) continue;
    const datetime = `${date}T${clock}${zone === " UTC" ? "Z" : zone}`;
    const at = new Date(datetime);
    const seconds = clock.length === 5 ? `${clock}:00` : clock.slice(0, 8);
    if (Number.isNaN(at.getTime()) || at.toISOString().slice(0, 19) !== `${date}T${seconds}`) {
      continue;
    }
    yield { start, end, literal, datetime };
  }
}

/** Whether `readAgentTimestamps` finds at least one time in `value`. */
export function holdsAgentTimestamp(value: string): boolean {
  for (const _found of readAgentTimestamps(value)) return true;
  return false;
}

export function timestampDisplay({ canonicalDate, datetime, literal }: TimestampMatch) {
  const text = timeInReaderZone(datetime);
  return {
    attributes: canonicalDate
      ? { dateTime: datetime, title: text, [TIME_LINK_ATTRIBUTE]: literal }
      : { dateTime: datetime, [AGENT_TIMESTAMP_ATTRIBUTE]: literal },
    text,
  };
}

function replaceProseTimestamps(
  prose: string,
  spans: readonly { node: Text; start: number }[]
): void {
  let at = spans.length - 1;
  for (const match of [...readAgentTimestamps(prose)].reverse()) {
    while (spans[at].start >= match.end) at -= 1;
    const end = spans[at];
    while (spans[at].start > match.start) at -= 1;
    const start = spans[at];
    const time = document.createElement("time");
    time.dateTime = match.datetime;
    time.setAttribute(AGENT_TIMESTAMP_ATTRIBUTE, match.literal);
    time.textContent = timeInReaderZone(match.datetime);
    const range = document.createRange();
    range.setStart(start.node, match.start - start.start);
    range.setEnd(end.node, match.end - end.start);
    // A partially covered search mark would lose its matched words.
    if (range.cloneContents().querySelector(SEARCH_HIGHLIGHT_SELECTOR) !== null) continue;
    range.deleteContents();
    range.insertNode(time);
  }
}

export function drawAgentTimestamps(body: ParentNode): void {
  if ((body.textContent ?? "").search(UTC_LITERAL) === -1) return;
  const rawBlocks = new Set(
    Array.from(body.querySelectorAll(RAW_HTML), (html) => html.closest(PROSE_BLOCK) ?? body)
  );
  const walker = document.createTreeWalker(body, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT);
  const runs: { prose: string; spans: { node: Text; start: number }[] }[] = [];
  let run: (typeof runs)[number] | undefined;
  let block: ParentNode | undefined;
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node instanceof Element) {
      if (node.matches(`${SKIP}, br, img, hr`)) run = undefined;
      continue;
    }
    if (!(node instanceof Text) || node.data === "") continue;
    const parent = node.parentElement;
    const nextBlock = parent?.closest(PROSE_BLOCK) ?? body;
    if ((parent !== null && parent.closest(SKIP) !== null) || rawBlocks.has(nextBlock)) {
      run = undefined;
      continue;
    }
    if (run === undefined || block !== nextBlock) {
      run = { prose: "", spans: [] };
      runs.push(run);
      block = nextBlock;
    }
    run.spans.push({ node, start: run.prose.length });
    run.prose += node.data;
  }
  for (const { prose, spans } of runs) replaceProseTimestamps(prose, spans);
}
