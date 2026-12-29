import { factorySpace } from "micromark-factory-space";
import { markdownLineEnding, markdownSpace } from "micromark-util-character";
import type {
  Code,
  Construct,
  ContainerState,
  Effects,
  Event,
  Extension,
  ParseContext,
  State,
  Token,
  TokenizeContext,
} from "micromark-util-types";
import {
  blocksAround,
  directivesAround,
  maxBlockNesting,
  recordContinued,
  recordDirectivesAround,
} from "./block-nesting.js";
import { factoryAttributes, factoryLabel, factoryName } from "./directive-factories.js";

declare module "micromark-util-types" {
  interface TokenTypeMap {
    directiveContainer: "directiveContainer";
    directiveContainerAttributes: "directiveContainerAttributes";
    directiveContainerAttributesMarker: "directiveContainerAttributesMarker";
    directiveContainerAttribute: "directiveContainerAttribute";
    directiveContainerAttributeId: "directiveContainerAttributeId";
    directiveContainerAttributeIdValue: "directiveContainerAttributeIdValue";
    directiveContainerAttributeClass: "directiveContainerAttributeClass";
    directiveContainerAttributeClassValue: "directiveContainerAttributeClassValue";
    directiveContainerAttributeName: "directiveContainerAttributeName";
    directiveContainerAttributeInitializerMarker: "directiveContainerAttributeInitializerMarker";
    directiveContainerAttributeValueLiteral: "directiveContainerAttributeValueLiteral";
    directiveContainerAttributeValue: "directiveContainerAttributeValue";
    directiveContainerAttributeValueMarker: "directiveContainerAttributeValueMarker";
    directiveContainerAttributeValueData: "directiveContainerAttributeValueData";
    directiveContainerFence: "directiveContainerFence";
    directiveContainerLabel: "directiveContainerLabel";
    directiveContainerLabelMarker: "directiveContainerLabelMarker";
    directiveContainerLabelString: "directiveContainerLabelString";
    directiveContainerName: "directiveContainerName";
    directiveContainerSequence: "directiveContainerSequence";
  }

  interface ContainerState {
    directive?: DirectiveBlock | undefined;
  }

  interface Token {
    _directive?: DirectiveBlock | undefined;
  }
}

interface DirectiveBlock {
  fenceSize: number;
  indent: number;
  depth: number;
  blocks: number;
  line: number;
  closed: boolean;
  contentStarts: number[];
}

interface DirectiveParse {
  openDirectives: number;
  reachedClosedDirective: number;
}

const parses = new WeakMap<ParseContext, DirectiveParse>();

function directiveParse(context: TokenizeContext): DirectiveParse {
  let parse = parses.get(context.parser);
  if (parse === undefined) {
    parse = { openDirectives: 0, reachedClosedDirective: 0 };
    parses.set(context.parser, parse);
  }
  return parse;
}

export const maxDirectiveNesting = 32;

const directiveContainer: Construct = {
  name: "directiveContainer",
  tokenize: tokenizeDirectiveContainerStart,
  continuation: { tokenize: tokenizeDirectiveContainerContinuation },
  exit: exitDirectiveContainer,
  resolveAll: resolveDirectiveContainers,
};

const lazyContentEnd: Construct = {
  name: "directiveLazyContentEnd",
  tokenize: tokenizeLazyContentEnd,
};

export const directiveContainerSyntax: Extension = {
  document: { 58: [directiveContainer], null: [lazyContentEnd] },
};

function tokenizeLazyContentEnd(
  this: TokenizeContext,
  _effects: Effects,
  ok: State,
  nok: State
): State {
  const self = this;
  return start;

  function start(code: Code): State | undefined {
    if (markdownLineEnding(code)) return nok(code);
    const record = directiveParse(self);
    if (record.reachedClosedDirective === self.now().line) return ok(code);
    if (record.openDirectives <= directivesAround(self)) return nok(code);
    self.parser.lazy[self.now().line] = true;
    return ok(code);
  }
}

function resolveDirectiveContainers(events: Event[], context: TokenizeContext): Event[] {
  resolveFenceLineEndings(events);
  resolveContentExits(events, context);
  return events;
}

function resolveFenceLineEndings(events: Event[]): void {
  const fenceEnds = new Set<number>();
  for (const [kind, token] of events) {
    if (kind === "exit" && token.type === "directiveContainerFence")
      fenceEnds.add(token.end.offset);
  }
  for (const [kind, token] of events) {
    if (kind !== "enter" || token._tokenizer === undefined || token.previous !== undefined)
      continue;
    for (const [flowKind, flowToken] of token._tokenizer.events) {
      if (
        flowKind === "enter" &&
        flowToken.type === "lineEndingBlank" &&
        fenceEnds.has(flowToken.start.offset)
      ) {
        flowToken.type = "lineEnding";
      }
    }
  }
}

function resolveContentExits(events: Event[], context: TokenizeContext): void {
  const open: Token[] = [];
  const owners: number[] = [];
  let lastChunk = -1;
  let index = 0;
  while (index < events.length) {
    const [kind, token] = events[index];
    if (token.type === "chunkFlow" && kind === "exit") lastChunk = index;
    if (token._container !== true) {
      index++;
      continue;
    }
    if (kind === "enter") {
      const below = open.length - 1;
      owners.push(below < 0 ? -1 : open[below]._directive !== undefined ? below : owners[below]);
      open.push(token);
      index++;
      continue;
    }

    let end = index;
    while (end < events.length && events[end][0] === "exit" && events[end][1]._container === true) {
      end++;
    }
    const remaining = open.length - (end - index);
    const chunk = lastChunk === -1 ? undefined : events[lastChunk][1];
    const nextLine =
      chunk !== undefined && chunk.end.line !== chunk.start.line ? chunk.end.line : -1;
    const run: ExitRun = {
      events,
      context,
      index,
      end,
      lastChunk,
      chunk,
      bareChunk:
        chunk !== undefined &&
        chunk.end.offset - chunk.start.offset <= 2 &&
        context.sliceStream(chunk).length === 1,
      nextLine,
      lazyLine: aLazyLine(events, context, end, nextLine),
    };
    const gaps: number[] = new Array(end - index);
    const settled: Token[] = [];
    for (let at = end - 1; at >= index; at--) {
      const position = open.length - 1 - (at - index);
      const exiting = open[position];
      const own = exiting._directive;
      const owner = owners[position];
      const block = own ?? (owner === -1 ? undefined : open[owner]._directive);
      const blockEnds = block !== undefined && (own !== undefined || owner >= remaining);
      let placement: ExitPlacement = { gap: end, settled: false };
      if (blockEnds && block.closed) {
        placement = exitsOfAClosedDirectiveContainer(run);
      } else if (blockEnds) {
        placement = exitsOfAnUnclosedDirectiveContainer(run, block, own);
      } else if (
        block !== undefined &&
        run.nextLine !== -1 &&
        (lastChunk === index - 1 || run.lazyLine)
      ) {
        placement = exitsOfAContainerEndedByALine(run, block);
      } else if (block === undefined && run.lazyLine) {
        placement = exitsOfALazyLine(run);
      }
      if (placement.settled) settled.push(exiting);
      let gap = placement.gap;
      if (gap >= index && gap <= end) gap = end;
      if (at < end - 1) gap = Math.min(gap, gaps[at + 1 - index]);
      gaps[at - index] = gap;
    }

    const moved = placeExits(run, gaps, settled);
    lastChunk = moved.lastChunk;
    open.length = remaining;
    owners.length = remaining;
    index = moved.windowEnd;
  }
}

interface ExitRun {
  events: Event[];
  context: TokenizeContext;
  index: number;
  end: number;
  lastChunk: number;
  chunk: Token | undefined;
  bareChunk: boolean;
  nextLine: number;
  lazyLine: boolean;
}

interface ExitPlacement {
  gap: number;
  settled: boolean;
}

function exitsOfAClosedDirectiveContainer({ events, index }: ExitRun): ExitPlacement {
  let gap = index - 1;
  while (
    gap > 0 &&
    !(events[gap][0] === "exit" && events[gap][1].type === "directiveContainerFence")
  ) {
    gap--;
  }
  return { gap: gap + 1, settled: true };
}

function exitsOfAnUnclosedDirectiveContainer(
  run: ExitRun,
  block: DirectiveBlock,
  own: DirectiveBlock | undefined
): ExitPlacement {
  const { events, index, lastChunk, chunk, nextLine } = run;
  let gap = contentEnd(events, block, index);
  const lazy = run.lazyLine && block.contentStarts[nextLine - block.line] === undefined;
  const bare =
    lazy &&
    chunk !== undefined &&
    run.bareChunk &&
    gap === lastChunk + 1 &&
    block.contentStarts[chunk.start.line - block.line] === chunk.start.offset &&
    !flowTokenEndsIn(chunk);
  if (bare) gap = own !== undefined ? lastChunk - 1 : contentEnd(events, block, lastChunk - 1);
  return { gap, settled: own !== undefined && (bare || !lazy) };
}

function exitsOfAContainerEndedByALine(
  { events, index, end, lastChunk, nextLine }: ExitRun,
  block: DirectiveBlock
): ExitPlacement {
  const start = block.contentStarts[nextLine - block.line];
  if (start === undefined) return { gap: end, settled: false };
  let gap = lastChunk + 1;
  while (gap < events.length) {
    if (gap === index) gap = end;
    if (gap === events.length) break;
    const token = events[gap][1];
    if (token.start.offset >= start || token._container === true || token._directive !== undefined)
      break;
    gap++;
  }
  return { gap, settled: false };
}

function exitsOfALazyLine({ lastChunk }: ExitRun): ExitPlacement {
  return { gap: lastChunk + 1, settled: false };
}

function aLazyLine(
  events: Event[],
  context: TokenizeContext,
  end: number,
  nextLine: number
): boolean {
  if (nextLine === -1) return false;
  if (context.parser.lazy[nextLine] === true) return true;
  let after = end;
  while (after < events.length && events[after][1].type === "linePrefix") after++;
  return (
    after < events.length &&
    events[after][0] === "enter" &&
    events[after][1]._directive !== undefined &&
    events[after][1].start.line === nextLine
  );
}

function placeExits(
  run: ExitRun,
  gaps: number[],
  settled: Token[]
): { lastChunk: number; windowEnd: number } {
  const { events, index, end } = run;
  let lastChunk = run.lastChunk;
  let valid = true;
  for (let at = Math.min(gaps[0], index); at < index && valid; at++) {
    valid = events[at][1]._container !== true && events[at][1]._directive === undefined;
  }
  let windowEnd = end;
  if (valid) for (const token of settled) token._container = false;
  if (valid && (gaps[0] !== end || gaps[gaps.length - 1] !== end)) {
    const windowStart = Math.min(index, gaps[0]);
    windowEnd = Math.max(end, gaps[gaps.length - 1]);
    const placed: Event[] = [];
    let next = 0;
    for (let at = windowStart; at <= windowEnd; at++) {
      while (next < gaps.length && gaps[next] === at) {
        const exit = events[index + next];
        if (at < index) exit[1].end = { ...events[at - 1][1].end };
        placed.push(exit);
        next++;
      }
      if (at < windowEnd && (at < index || at >= end)) placed.push(events[at]);
    }
    for (let at = 0; at < placed.length; at++) events[windowStart + at] = placed[at];
    if (lastChunk >= windowStart) {
      lastChunk = windowEnd - 1;
      while (!(events[lastChunk][0] === "exit" && events[lastChunk][1].type === "chunkFlow"))
        lastChunk--;
    }
  }
  return { lastChunk, windowEnd };
}

function contentEnd(events: Event[], block: DirectiveBlock, from: number): number {
  let gap = from;
  while (gap > 0) {
    const token = events[gap - 1][1];
    if (
      token._container === true ||
      token._directive !== undefined ||
      token.type === "chunkFlow" ||
      token.type === "directiveContainerFence"
    ) {
      break;
    }
    const start = block.contentStarts[token.start.line - block.line];
    if (start !== undefined && token.start.offset >= start) break;
    gap--;
  }
  return gap;
}

function flowTokenEndsIn(chunk: Token): boolean {
  const flowEvents = chunk._tokenizer?.events ?? [];
  for (let index = flowEvents.length - 1; index >= 0; index--) {
    const [kind, token] = flowEvents[index];
    if (token.end.offset < chunk.start.offset) return false;
    if (kind === "exit" && token.start.offset < chunk.start.offset)
      return token.type !== "lineEnding" && token.type !== "lineEndingBlank";
  }
  return false;
}

const label: Construct = { tokenize: tokenizeLabel, partial: true };
const attributes: Construct = { tokenize: tokenizeAttributes, partial: true };
const closingFence: Construct = { tokenize: tokenizeClosingFence, partial: true };

function tokenizeDirectiveContainerStart(
  this: TokenizeContext,
  effects: Effects,
  ok: State,
  nok: State
): State {
  const self = this;
  const tail = self.events[self.events.length - 1];
  const initialSize =
    tail !== undefined && tail[1].type === "linePrefix"
      ? tail[2].sliceSerialize(tail[1], true).length
      : 0;
  let sizeOpen = 0;
  let depth = 0;
  let blocks = 0;
  let opener: Token;
  return start;

  function start(code: Code): State | undefined {
    depth = directivesAround(self) + 1;
    if (depth > maxDirectiveNesting) return nok(code);
    blocks = blocksAround(self) + 1;
    if (blocks > maxBlockNesting) return nok(code);
    opener = effects.enter("directiveContainer", { _container: true });
    effects.enter("directiveContainerFence");
    effects.enter("directiveContainerSequence");
    return sequenceOpen(code);
  }

  function sequenceOpen(code: Code): State | undefined {
    if (code === 58) {
      effects.consume(code);
      sizeOpen++;
      return sequenceOpen;
    }
    if (sizeOpen < 3) return nok(code);
    effects.exit("directiveContainerSequence");
    return factoryName.call(self, effects, afterName, nok, "directiveContainerName")(code);
  }

  function afterName(code: Code): State | undefined {
    return code === 91 ? effects.attempt(label, afterLabel, afterLabel)(code) : afterLabel(code);
  }

  function afterLabel(code: Code): State | undefined {
    return code === 123
      ? effects.attempt(attributes, afterAttributes, afterAttributes)(code)
      : afterAttributes(code);
  }

  function afterAttributes(code: Code): State | undefined {
    return factorySpace(effects, openAfter, "whitespace")(code);
  }

  function openAfter(code: Code): State | undefined {
    if (code !== null && !markdownLineEnding(code)) return nok(code);
    effects.exit("directiveContainerFence");
    const block: DirectiveBlock = {
      fenceSize: sizeOpen,
      indent: initialSize,
      depth,
      blocks,
      line: self.now().line,
      closed: false,
      contentStarts: [],
    };
    const state = self.containerState;
    if (state === undefined) {
      throw new Error("micromark opened a directive container with no container state");
    }
    state.directive = block;
    opener._directive = block;
    opener._nestDepth = blocks;
    if (someContainerEnded(self, opener)) self.parser.lazy[block.line] = true;
    directiveParse(self).openDirectives = depth;
    return ok(code);
  }
}

function someContainerEnded(context: TokenizeContext, opener: Token): boolean {
  if (context.interrupt !== undefined) return false;
  for (let index = context.events.length - 1; index >= 0; index--) {
    const [kind, token] = context.events[index];
    if (kind === "exit" && token.type === "chunkFlow") return true;
    if (kind !== "enter" || token === opener) continue;
    if (token._container === true || token.type === "listItemPrefix") return false;
  }
  return false;
}

function tokenizeDirectiveContainerContinuation(
  this: TokenizeContext,
  effects: Effects,
  ok: State,
  nok: State
): State {
  const self = this;
  const state = directiveState(self);
  const block = state.directive;
  return start;

  function start(code: Code): State | undefined {
    if (block.closed) {
      directiveParse(self).reachedClosedDirective = self.now().line;
      return nok(code);
    }
    recordDirectivesAround(self, block.depth);
    recordContinued(self, block.blocks);
    if (code !== 58 && !markdownSpace(code)) return content(code);
    return effects.attempt(closingFence, closed, unclosed)(code);
  }

  function closed(code: Code): State | undefined {
    block.closed = true;
    recordDirectivesAround(self, block.depth - 1);
    recordContinued(self, block.blocks - 1);
    directiveParse(self).openDirectives = block.depth - 1;
    if (blockQuoteOpenInside(self.events, block)) self.parser.lazy[self.now().line] = true;
    state._closeFlow = true;
    return ok(code);
  }

  function unclosed(code: Code): State | undefined {
    const indent = block.indent;
    return indent > 0
      ? factorySpace(effects, content, "listItemIndent", indent + 1)(code)
      : content(code);
  }

  function content(code: Code): State | undefined {
    const point = self.now();
    block.contentStarts[point.line - block.line] = point.offset;
    return ok(code);
  }
}

function tokenizeClosingFence(
  this: TokenizeContext,
  effects: Effects,
  ok: State,
  nok: State
): State {
  const sizeOpen = directiveState(this).directive.fenceSize;
  let size = 0;
  return factorySpace(
    effects,
    prefixAfter,
    "linePrefix",
    this.parser.constructs.disable.null?.includes("codeIndented") ? undefined : 4
  );

  function prefixAfter(code: Code): State | undefined {
    effects.enter("directiveContainerFence");
    effects.enter("directiveContainerSequence");
    return sequence(code);
  }

  function sequence(code: Code): State | undefined {
    if (code === 58) {
      effects.consume(code);
      size++;
      return sequence;
    }
    if (size < sizeOpen) return nok(code);
    effects.exit("directiveContainerSequence");
    return factorySpace(effects, end, "whitespace")(code);
  }

  function end(code: Code): State | undefined {
    if (code !== null && !markdownLineEnding(code)) return nok(code);
    effects.exit("directiveContainerFence");
    return ok(code);
  }
}

function exitDirectiveContainer(this: TokenizeContext, effects: Effects): undefined {
  const block = directiveState(this).directive;
  const record = directiveParse(this);
  record.openDirectives = Math.min(record.openDirectives, block.depth - 1);
  if (block.closed) record.reachedClosedDirective = 0;
  effects.exit("directiveContainer");
}

function blockQuoteOpenInside(events: Event[], block: DirectiveBlock): boolean {
  let closed = 0;
  for (let index = events.length - 1; index >= 0; index--) {
    const [kind, token] = events[index];
    if (token._directive === block) return false;
    if (token._container !== true) continue;
    if (kind === "exit") closed++;
    else if (closed > 0) closed--;
    else if (token.type === "blockQuote") return true;
  }
  return false;
}

interface DirectiveState extends ContainerState {
  directive: DirectiveBlock;
}

function directiveState(context: TokenizeContext): DirectiveState {
  const state = context.containerState;
  if (state?.directive === undefined) {
    throw new Error("micromark ran a directive container whose state holds no block");
  }
  return state as DirectiveState;
}

function tokenizeLabel(this: TokenizeContext, effects: Effects, ok: State, nok: State): State {
  return factoryLabel(
    effects,
    ok,
    nok,
    "directiveContainerLabel",
    "directiveContainerLabelMarker",
    "directiveContainerLabelString",
    true
  );
}

function tokenizeAttributes(this: TokenizeContext, effects: Effects, ok: State, nok: State): State {
  return factoryAttributes(
    effects,
    ok,
    nok,
    "directiveContainerAttributes",
    "directiveContainerAttributesMarker",
    "directiveContainerAttribute",
    "directiveContainerAttributeId",
    "directiveContainerAttributeClass",
    "directiveContainerAttributeName",
    "directiveContainerAttributeInitializerMarker",
    "directiveContainerAttributeValueLiteral",
    "directiveContainerAttributeValue",
    "directiveContainerAttributeValueMarker",
    "directiveContainerAttributeValueData",
    true
  );
}
