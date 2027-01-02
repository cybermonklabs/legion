import type { ItemBlock } from "@legion/contracts";
import { characterStart } from "@legion/contracts/text-cut";

export interface TextEditRange {
  readonly end: number;
  readonly start: number;
}

export interface BlockSpan {
  readonly end: number;
  readonly id: string;
  readonly start: number;
}

export interface HeldSpan {
  readonly cut: string;
  readonly id: string;
  readonly offset: number;
  readonly text: string;
}

export interface BlockSpans {
  readonly held: readonly HeldSpan[];
  readonly live: readonly BlockSpan[];
}

export interface FollowedBlocks {
  readonly etag: string;
  readonly spans: BlockSpans;
  readonly value: string;
}

export interface CarriedBlock {
  readonly from: number;
  readonly id: string;
}

export function textareaValue(body: string): string {
  return body.replace(/\r\n?/g, "\n");
}

export function spansFromBlocks(
  storedBody: string,
  value: string,
  blocks: readonly Pick<ItemBlock, "from" | "id" | "text" | "to">[]
): BlockSpans | undefined {
  if (textareaValue(storedBody) !== value) return undefined;
  const valueOffset = (offset: number) => textareaValue(storedBody.slice(0, offset)).length;
  const live: BlockSpan[] = [];
  for (const block of blocks) {
    if (
      block.from < 0 ||
      block.from >= block.to ||
      block.to > storedBody.length ||
      storedBody.slice(block.from, block.to) !== block.text
    ) {
      return undefined;
    }
    live.push({ end: valueOffset(block.to), id: block.id, start: valueOffset(block.from) });
  }
  return { held: [], live };
}

function editRange(before: string, after: string, range: TextEditRange | undefined): TextEditRange {
  if (
    range !== undefined &&
    range.start >= 0 &&
    range.start <= range.end &&
    range.end <= before.length &&
    after.length >= range.start + before.length - range.end &&
    after.startsWith(before.slice(0, range.start)) &&
    after.endsWith(before.slice(range.end))
  ) {
    return range;
  }
  const common = Math.min(before.length, after.length);
  let start = 0;
  while (start < common && before[start] === after[start]) start += 1;
  let kept = 0;
  while (
    kept < common - start &&
    before[before.length - 1 - kept] === after[after.length - 1 - kept]
  ) {
    kept += 1;
  }
  return { end: before.length - kept, start };
}

export function mapSpans(
  spans: BlockSpans,
  before: string,
  after: string,
  range: TextEditRange | undefined,
  inputType: string | undefined
): BlockSpans {
  const { end, start } = editRange(before, after, range);
  const delta = after.length - before.length;
  const insertedEnd = end + delta;
  const inserted = after.slice(start, insertedEnd);
  const holding = inputType === "deleteByCut" || inputType === "deleteByDrag";
  const taken: HeldSpan[] = [];
  const live: BlockSpan[] = [];
  const covered = spans.live.filter((span) => start <= span.start && end >= span.end);
  const words = inserted.trim();
  const reworded = !holding && covered.length === 1 && words !== "" ? covered[0] : undefined;
  for (const span of spans.live) {
    if (start === end && start === span.end && !inserted.includes("\n")) {
      live.push({ ...span, end: span.end + delta });
    } else if (end <= span.start) {
      live.push({ ...span, end: span.end + delta, start: span.start + delta });
    } else if (start >= span.end) {
      live.push(span);
    } else if (start <= span.start && end >= span.end) {
      if (span === reworded) {
        const wordsStart = start + inserted.indexOf(words);
        live.push({ ...span, end: wordsStart + words.length, start: wordsStart });
      } else if (holding) {
        taken.push({
          cut: before.slice(start, end),
          id: span.id,
          offset: span.start - start,
          text: before.slice(span.start, span.end),
        });
      }
    } else if (start <= span.start) {
      live.push({ ...span, end: span.end + delta, start: insertedEnd });
    } else {
      live.push({ ...span, end: end <= span.end ? span.end + delta : insertedEnd });
    }
  }
  let held = holding ? taken : spans.held;
  if ((inputType === "insertFromPaste" || inputType === "insertFromDrop") && inserted !== "") {
    const stillHeld: HeldSpan[] = [];
    for (const span of held) {
      const at = inserted === span.cut ? span.offset : inserted.indexOf(span.text);
      if (at < 0 || live.some((other) => other.id === span.id)) {
        stillHeld.push(span);
        continue;
      }
      live.push({ end: start + at + span.text.length, id: span.id, start: start + at });
    }
    held = stillHeld;
  }
  live.sort((left, right) => left.start - right.start);
  return { held, live };
}

export function followEdit(
  followed: FollowedBlocks | undefined,
  body: string,
  range: TextEditRange | undefined,
  inputType: string | undefined
): FollowedBlocks | undefined {
  if (followed === undefined) return undefined;
  const value = textareaValue(body);
  return {
    ...followed,
    spans: mapSpans(followed.spans, followed.value, value, range, inputType),
    value,
  };
}

export function carriedBlocks(
  spans: BlockSpans,
  value: string,
  trimmed: string
): CarriedBlock[] | undefined {
  if (value.trim() !== trimmed) return undefined;
  const lead = value.length - value.trimStart().length;
  const named = new Set<string>();
  const carried: CarriedBlock[] = [];
  for (const span of [...spans.live].sort((left, right) => left.start - right.start)) {
    const from = characterStart(trimmed, span.start - lead);
    const last = carried.at(-1);
    if (
      from < 0 ||
      from >= trimmed.length ||
      named.has(span.id) ||
      (last !== undefined && from <= last.from)
    ) {
      continue;
    }
    named.add(span.id);
    carried.push({ from, id: span.id });
  }
  return carried;
}

export function editBlocks(
  etag: string,
  followed: FollowedBlocks | undefined,
  sent: string
): CarriedBlock[] | undefined {
  if (followed === undefined || followed.etag !== etag) return undefined;
  return carriedBlocks(followed.spans, followed.value, sent);
}
