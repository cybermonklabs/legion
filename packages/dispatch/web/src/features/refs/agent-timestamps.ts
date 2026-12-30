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
const SKIP = `a, code, pre, time, [${TIME_LINK_ATTRIBUTE}], ${RAW_HTML}`;

export interface AgentTimestampMatch {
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

export function* readAgentTimestamps(value: string): Iterable<AgentTimestampMatch> {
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

export function agentTimestampDisplay({ datetime, literal }: AgentTimestampMatch) {
  return {
    attributes: { dateTime: datetime, [AGENT_TIMESTAMP_ATTRIBUTE]: literal },
    text: timeInReaderZone(datetime),
  };
}

function localizedText(value: string): DocumentFragment | undefined {
  let fragment: DocumentFragment | undefined;
  let previous = 0;
  for (const match of readAgentTimestamps(value)) {
    const { start, end } = match;
    const { attributes, text } = agentTimestampDisplay(match);
    const time = document.createElement("time");
    time.dateTime = attributes.dateTime;
    time.setAttribute(AGENT_TIMESTAMP_ATTRIBUTE, attributes[AGENT_TIMESTAMP_ATTRIBUTE]);
    time.textContent = text;
    fragment ??= document.createDocumentFragment();
    fragment.append(value.slice(previous, start), time);
    previous = end;
  }
  fragment?.append(value.slice(previous));
  return fragment;
}

export function drawAgentTimestamps(body: ParentNode): void {
  const rawBlocks = new Set(
    Array.from(
      body.querySelectorAll(RAW_HTML),
      (html) => html.closest(PROSE_BLOCK) ?? html.parentNode
    )
  );
  const walker = document.createTreeWalker(body, NodeFilter.SHOW_TEXT);
  const replacements: { text: Text; fragment: DocumentFragment }[] = [];
  for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
    if (!(text instanceof Text)) continue;
    const parent = text.parentElement;
    if (
      (parent !== null && parent.closest(SKIP) !== null) ||
      rawBlocks.has(parent?.closest(PROSE_BLOCK) ?? text.parentNode)
    ) {
      continue;
    }
    const fragment = localizedText(text.data);
    if (fragment !== undefined) replacements.push({ text, fragment });
  }
  for (const { text, fragment } of replacements) text.replaceWith(fragment);
}
