/** The read-back guard's core: within one stubbed row, a write the fixture answered with a 2xx
 *  status records the reads the table of writes (`writes.ts`) names for it, each bound by its
 *  line; a later GET of one of them, matched by route template and path parameters and never
 *  by query, is refused, because the stubbed layer would answer it with the state before the write
 *  and the row would pass while proving nothing.
 *
 *  Pure: the fixture judges each request with it, and the value test's row check (`rowcheck.ts`)
 *  asks it whether it matches a read the real server changed. */
import { resolveJsonPointer } from "./compare";
import { literalSegments, matchRouteTemplate, requestUrl, sameParams } from "./match";
import type { StateRelations } from "./types";
import { type ReadParamBinding, WRITES_TABLE, type WriteEffect, type WritesTable } from "./writes";

const READ_METHODS: Readonly<Record<string, true>> = { GET: true, HEAD: true };
const WRITE_METHODS: Readonly<Record<string, true>> = {
  POST: true,
  PUT: true,
  PATCH: true,
  DELETE: true,
};

/** A request as the guard reads it: its method, its URL as sent (on any origin), and for a write
 *  its parsed JSON body, whose id lists and `dispatch://` citations a line may bind through. */
export interface GuardRequest {
  readonly method: string;
  readonly url: string;
  readonly body?: unknown;
}

/** What a write was answered with: its status, and its JSON body where it has one. A
 *  `StubHttpAnswer` is one, and so is the real server's answer the row check reads. */
export interface ServedAnswer {
  readonly status: number;
  readonly body?: unknown;
}

/** One read a write changes, bound to the resource it names. */
export interface RecordedRead {
  /** The write as sent, `<METHOD> <URL>`. */
  readonly write: string;
  /** The GET route template the table names, e.g. `/api/v1/issues/{key}`. */
  readonly template: string;
  /** Each path parameter of `template`, bound by the line. */
  readonly params: Readonly<Record<string, string>>;
}

export type GuardVerdict =
  | { readonly kind: "pass" }
  | { readonly kind: "refuse"; readonly failure: string };

/** The line of the table a write request falls under. */
export interface WriteLine {
  /** `<METHOD> <route template>`, the key of `writes.ts`. */
  readonly key: string;
  readonly template: string;
  /** The write's own path parameters. */
  readonly params: Readonly<Record<string, string>>;
  readonly effect: WriteEffect;
}

export function isWriteMethod(method: string): boolean {
  return WRITE_METHODS[method.toUpperCase()] === true;
}

/** The table's line for a write request, or `undefined` where the table names none. Of two
 *  templates that match its path, the one with more literal segments is its route. */
export function findWriteLine(
  table: WritesTable,
  method: string,
  url: string
): WriteLine | undefined {
  const { pathname } = requestUrl(url);
  const upper = method.toUpperCase();
  let best: WriteLine | undefined;
  for (const [key, effect] of Object.entries(table) as [string, WriteEffect | undefined][]) {
    if (effect === undefined) continue;
    const space = key.indexOf(" ");
    if (key.slice(0, space) !== upper) continue;
    const template = key.slice(space + 1);
    const params = matchRouteTemplate(template, pathname);
    if (params === undefined) continue;
    if (best === undefined || literalSegments(template) > literalSegments(best.template)) {
      best = { key, template, params, effect };
    }
  }
  return best;
}

/** The issue keys a text cites as `dispatch://<KEY>`, each once, in the order the text names them.
 *  A citation of an issue's document or block (`dispatch://CORE-1/artifact/...`) names its issue
 *  too. */
export function citedIssueKeys(text: string): string[] {
  const keys = new Set<string>();
  for (const match of text.matchAll(/dispatch:\/\/([A-Z][A-Z0-9]*-[0-9]+)/g)) {
    if (match[1] !== undefined) keys.add(match[1]);
  }
  return [...keys];
}

/** The ids a JSON value names: a string or a number, or an array of them. */
function idsOf(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (typeof value === "number") return [String(value)];
  if (Array.isArray(value))
    return value.flatMap((item) => (Array.isArray(item) ? [] : idsOf(item)));
  return [];
}

function bindingValues(
  binding: ReadParamBinding,
  writeParams: Readonly<Record<string, string>>,
  request: GuardRequest,
  served: ServedAnswer,
  relations: StateRelations
): string[] {
  switch (binding.kind) {
    case "writePath": {
      const value = writeParams[binding.param];
      return value === undefined ? [] : [value];
    }
    case "answerPointer": {
      const found = resolveJsonPointer(served.body, binding.pointer);
      return found.found ? idsOf(found.value) : [];
    }
    case "stateRelation": {
      const from = writeParams[binding.fromParam];
      if (from === undefined) return [];
      return [...(relations[binding.relation]?.[from] ?? [])];
    }
    case "bodyList": {
      const found = resolveJsonPointer(request.body, binding.pointer);
      return found.found && Array.isArray(found.value) ? idsOf(found.value) : [];
    }
    case "bodyCitations": {
      const found = resolveJsonPointer(request.body, binding.pointer);
      return found.found && typeof found.value === "string" ? citedIssueKeys(found.value) : [];
    }
  }
}

/** The reads one answered write changes, by its line: each read with each resource its bindings
 *  give (every combination where a read has two parameters). A read with no path parameter is
 *  changed whatever the write binds; a read a binding gives no resource records nothing. */
export function boundReads(
  line: WriteLine,
  request: GuardRequest,
  served: ServedAnswer,
  relations: StateRelations
): RecordedRead[] {
  if (line.effect.changes === "nothing") return [];
  const write = `${request.method.toUpperCase()} ${request.url}`;
  const reads: RecordedRead[] = [];
  for (const read of line.effect.changes) {
    let combinations: Record<string, string>[] = [{}];
    for (const [param, binding] of Object.entries(read.bind)) {
      const values = bindingValues(binding, line.params, request, served, relations);
      combinations = combinations.flatMap((partial) =>
        values.map((value) => ({ ...partial, [param]: value }))
      );
    }
    for (const params of combinations) reads.push({ write, template: read.route, params });
  }
  return reads;
}

/** The message the read-back guard fails a row with for a read-back. */
export function readBackFailure(read: RecordedRead, getUrl: string): string {
  return `A stubbed row may not read back its own write: ${read.write} changes ${read.template}, and this row read ${getUrl} after it.`;
}

/** The message the read-back guard fails a row with for a write the table does not name. */
export function unnamedWriteFailure(method: string, url: string): string {
  return `${method.toUpperCase()} ${url} is a write that e2e/stub/answers/writes.ts does not name.`;
}

export interface ReadbackGuard {
  /** Judges a request before it is answered: a GET of a read an earlier answered write of this
   *  row changes is refused, and so is a write the table does not name, whatever it is answered. */
  judge(request: GuardRequest): GuardVerdict;
  /** Records a write the fixture answered: with a 2xx status, the reads its line names; with any
   *  other status, nothing. Returns what it recorded. */
  answered(
    request: GuardRequest,
    served: ServedAnswer,
    relations?: StateRelations
  ): readonly RecordedRead[];
  /** Every read recorded so far; nothing resets within a row. */
  recorded(): readonly RecordedRead[];
  /** What fails the row, each message once, in the order it was found. */
  failures(): readonly string[];
}

/** The guard of one row. A row starts with nothing recorded, and nothing it does (a reload, a
 *  navigation, a new page of its context) clears what it recorded. */
export function createReadbackGuard(table: WritesTable = WRITES_TABLE): ReadbackGuard {
  const recorded: RecordedRead[] = [];
  const found: string[] = [];
  const refuse = (failure: string): GuardVerdict => {
    if (!found.includes(failure)) found.push(failure);
    return { kind: "refuse", failure };
  };
  return {
    judge(request) {
      const method = request.method.toUpperCase();
      if (isWriteMethod(method)) {
        return findWriteLine(table, method, request.url) === undefined
          ? refuse(unnamedWriteFailure(method, request.url))
          : { kind: "pass" };
      }
      if (READ_METHODS[method] !== true) return { kind: "pass" };
      const { pathname } = requestUrl(request.url);
      for (const read of recorded) {
        const params = matchRouteTemplate(read.template, pathname);
        if (params !== undefined && sameParams(params, read.params)) {
          return refuse(readBackFailure(read, request.url));
        }
      }
      return { kind: "pass" };
    },
    answered(request, served, relations = {}) {
      if (!isWriteMethod(request.method)) return [];
      if (served.status < 200 || served.status >= 300) return [];
      const line = findWriteLine(table, request.method, request.url);
      if (line === undefined) return [];
      const reads = boundReads(line, request, served, relations);
      recorded.push(...reads);
      return reads;
    },
    recorded() {
      return [...recorded];
    },
    failures() {
      return [...found];
    },
  };
}
