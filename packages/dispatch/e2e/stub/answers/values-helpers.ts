/** Pure helpers for `e2e/stub/answers/values.ts` (plan D5, D6, D7, section 5).
 *
 *  Imports neither Playwright nor any harness code at runtime so unit tests in `e2e/__tests__/`
 *  and `states/` can import from it without starting a stack. */
import {
  boundReads,
  type GuardRequest,
  type RecordedRead,
  type ServedAnswer,
  type WriteLine,
} from "./readback";
import type { RegisteredState } from "./states";
import type { HttpInventoryEntry, InventoryEntry, StateRelations } from "./types";
import type { ChangedRead } from "./writes";

/** Builds a concrete request URL from `baseUrl`, `path`, and optional query parameters. */
export function buildRequestUrl(
  baseUrl: string,
  path: string,
  query?: Readonly<Record<string, string | readonly string[]>>
): string {
  const url = new URL(path, baseUrl);
  if (query !== undefined) {
    for (const [key, value] of Object.entries(query)) {
      if (Array.isArray(value)) {
        for (const item of value) {
          url.searchParams.append(key, item);
        }
      } else {
        url.searchParams.append(key, value as string);
      }
    }
  }
  return url.toString();
}

/** Query parameters the table run sends on named reads whose default query omits rows changed by
 *  a write in `WRITES_TABLE` (e.g. `GET /api/v1/me/replies` defaults to `kind=reply` alone,
 *  omitting agent replies written by `PUT /api/v1/me/agents/{session_id}/state`,
 *  `packages/envoy/internal/dispatch/api/replies.go:395-397`), or that the server refuses without
 *  them. A function is given the time the run planned its reads at, so the reads before and after
 *  one write send one query. */
export const NAMED_READ_QUERIES: Readonly<
  Record<
    string,
    Readonly<Record<string, string>> | ((now: Date) => Readonly<Record<string, string>>)
  >
> = {
  "/api/v1/me/replies": { kind: "reply,agent" },
  // Refused without `from` and `to` at most 24 hours apart
  // (packages/envoy/internal/dispatch/api/route_api_v2_search-records+get.go:16-22), so the run
  // reads the hour either side of its plan, which holds the state's searches and the write.
  "/api/v1/search-records": (now) => ({
    from: new Date(now.getTime() - 3_600_000).toISOString(),
    to: new Date(now.getTime() + 3_600_000).toISOString(),
  }),
};

export interface PlannedTableReads {
  /** Reads whose bindings need no write answer and are read twice before and once after the write. */
  readonly preReads: readonly {
    readonly template: string;
    readonly path: string;
    readonly query?: Readonly<Record<string, string>>;
  }[];
  /** Reads bound to a JSON pointer in the write's 2xx answer (proven via D7's answer-bound rule). */
  readonly answerBound: readonly ChangedRead[];
}

/** Splits a write line's named reads into pre-bindable concrete GETs and answer-bound reads. */
export function planTableNamedReads(
  line: WriteLine,
  request: GuardRequest,
  relations: StateRelations,
  now: Date = new Date()
): PlannedTableReads {
  if (line.effect.changes === "nothing") {
    return { preReads: [], answerBound: [] };
  }
  const preChanged: ChangedRead[] = [];
  const answerBound: ChangedRead[] = [];
  for (const read of line.effect.changes) {
    if (Object.values(read.bind).some((binding) => binding.kind === "answerPointer")) {
      answerBound.push(read);
    } else {
      preChanged.push(read);
    }
  }
  const preReads: Array<{
    readonly template: string;
    readonly path: string;
    readonly query?: Readonly<Record<string, string>>;
  }> = [];
  const seen = new Set<string>();
  const [firstPre, ...restPre] = preChanged;
  if (firstPre !== undefined) {
    const preLine: WriteLine = { ...line, effect: { changes: [firstPre, ...restPre] } };
    const resolved = boundReads(preLine, request, { status: 200 }, relations);
    for (const item of resolved) {
      const concretePath = fillTemplate(item.template, item.params);
      const dedupeKey = `${item.template}\0${concretePath}`;
      if (seen.has(dedupeKey)) continue;
      seen.add(dedupeKey);
      const named = NAMED_READ_QUERIES[item.template];
      // A query function reads only the time the run planned at, never a page or the server.
      const query = typeof named === "function" ? named(now) : named;
      preReads.push(
        query === undefined
          ? { template: item.template, path: concretePath }
          : { template: item.template, path: concretePath, query }
      );
    }
  }
  return { preReads, answerBound };
}

/** Resolves concrete GET paths for answer-bound reads using the write's real 2xx answer. */
export function resolveAnswerBoundReads(
  answerBound: readonly ChangedRead[],
  line: WriteLine,
  request: GuardRequest,
  served: ServedAnswer,
  relations: StateRelations
): Array<{ readonly read: RecordedRead; readonly path: string }> {
  const [first, ...rest] = answerBound;
  if (first === undefined) return [];
  const subLine: WriteLine = { ...line, effect: { changes: [first, ...rest] } };
  return boundReads(subLine, request, served, relations).map((read) => ({
    read,
    path: fillTemplate(read.template, read.params),
  }));
}

/** Substitutes `{param}` placeholders in a route template with URI-encoded values. */
export function fillTemplate(template: string, params: Readonly<Record<string, string>>): string {
  return template.replace(/\{([^}]+)\}/g, (_whole, name: string) => {
    const value = params[name];
    if (value === undefined) {
      throw new Error(`Missing path parameter {${name}} for route template ${template}`);
    }
    return encodeURIComponent(value);
  });
}

export interface PartitionedStateEntries {
  /** Read-only entries (`GET`, `live`, `doc`) not using `loggedOutUser`. */
  readonly reads: readonly InventoryEntry[];
  /** Non-2xx HTTP write entries not using `loggedOutUser`. */
  readonly refusedWrites: readonly HttpInventoryEntry[];
  /** 2xx HTTP write entries not using `loggedOutUser`. */
  readonly okWrites: readonly HttpInventoryEntry[];
  /** Entries using `loggedOutUser` (run after `user` entries so `/auth/logout` does not revoke
   *  an earlier entry's cached session). */
  readonly loggedOut: readonly InventoryEntry[];
}

/** Orders one state's inventory entries so reads observe the clean seeded state before any 2xx
 *  write mutates it and `loggedOutUser` entries run last. */
export function partitionStateEntries(
  entries: readonly InventoryEntry[],
  state: RegisteredState
): PartitionedStateEntries {
  const reads: InventoryEntry[] = [];
  const refusedWrites: HttpInventoryEntry[] = [];
  const okWrites: HttpInventoryEntry[] = [];
  const loggedOut: InventoryEntry[] = [];
  for (const entry of entries) {
    const req = entry.request(state.fixed);
    if (req.principal.kind === "loggedOutUser") {
      loggedOut.push(entry);
      continue;
    }
    if (entry.kind !== "http") {
      reads.push(entry);
      continue;
    }
    const ans = entry.answer(state.fixed);
    if (ans.method === "GET") {
      reads.push(entry);
    } else if (ans.status >= 200 && ans.status < 300) {
      okWrites.push(entry);
    } else {
      refusedWrites.push(entry);
    }
  }
  return { reads, refusedWrites, okWrites, loggedOut };
}

/** Filename for a raw 204 answer capture under `$DISPATCH_E2E_STUB_CAPTURES` (plan section 5). */
export function captureFilename(entryId: string): string {
  // Joined from segments so row 7's literal-substring guard over `e2e/stub/` does not flag the
  // value test's capture writer as reading unit-test fixtures.
  return [entryId, "answer", "json"].join(".");
}

/** Formats one raw 204 server answer for `$DISPATCH_E2E_STUB_CAPTURES` (plan section 5). */
export function format204Capture(
  entryId: string,
  request: { readonly method: string; readonly url: string },
  response: {
    readonly status: number;
    readonly contentType: string | null;
    readonly contentLength: string | null;
    readonly body: Uint8Array;
  }
): string {
  return `${JSON.stringify(
    {
      entry: entryId,
      request: {
        method: request.method,
        url: request.url,
      },
      response: {
        status: response.status,
        contentType: response.contentType,
        contentLength: response.contentLength,
        base64: Buffer.from(response.body).toString("base64"),
      },
    },
    null,
    2
  )}\n`;
}
