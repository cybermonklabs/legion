/** What a committed recording is, and how two of them are compared.
 *
 *  A HAR Playwright writes is never the same twice: it carries the moment of each request, every
 *  timing, the frame and page it came from, the connection's own details, the sizes the transport
 *  made and the `Date` the server stamped. None of that is the contract between the dashboard and
 *  its server, and all of it would make the re-record job
 *  (.github/workflows/dispatch-browser-nightly.yaml) red every night. So a recording is
 *  **normalised as it is written**, and the job compares normalised recordings.
 *
 *  Two forms, and the difference between them is the point:
 *
 *  - `normalise` is what is committed and what is replayed. It erases the volatile transport and
 *    every credential, and it leaves every response body exactly as the server wrote it. A body
 *    with a token in place of its timestamps would make the page render an invalid date, so the
 *    committed body is never rewritten.
 *  - `statusDrift` is what the nightly's re-record job judges, built from two normalised
 *    recordings and written nowhere. It compares the **status of each route** and nothing
 *    else: no body's values and no body's shape. Its own header says why, and names the four
 *    guards that divide this work between them.
 *
 *  Every erasure is a field whose drift nothing will see, so the list is short and each entry
 *  carries its reason. `e2e/__tests__/stub-recording.test.ts` holds both to their claims: a
 *  recording that differs only in what is erased is no drift, and a route that answers another
 *  status is.
 */

import { REFERENCE_TARGETS_MAX } from "@legion/contracts/dispatch-api-constants";

import { recordedOrigin } from "./origin";

/** As much of a HAR as this module reads. Playwright writes more, and what it writes is kept
 *  except where `normalise` says otherwise. */
export interface HarHeader {
  name: string;
  value: string;
}

export interface HarEntry {
  request: {
    method: string;
    url: string;
    headers: HarHeader[];
    postData?: { mimeType?: string; text?: string };
    [key: string]: unknown;
  };
  response: {
    status: number;
    headers: HarHeader[];
    content: { mimeType?: string; size?: number; text?: string; [key: string]: unknown };
    [key: string]: unknown;
  };
  [key: string]: unknown;
}

export interface Har {
  log: {
    entries: HarEntry[];
    pages?: unknown[];
    creator?: unknown;
    browser?: unknown;
    [key: string]: unknown;
  };
}

/** The entry fields erased, and why each one is not the contract.
 *
 *  `startedDateTime`, `time`, `timings`, `_monotonicTime` - when the request was made and how
 *  long each phase took, which differ between any two runs.
 *  `pageref`, `_frameref` - Playwright's own identifiers for the page and frame, minted per run.
 *  `serverIPAddress`, `_serverPort`, `_securityDetails`, `connection`, `cache` - the transport,
 *  which the replay never uses: `routeFromHAR` answers from the file.
 *  `headersSize`, `bodySize` - byte counts of a transport this file replaces. The response's
 *  own `_transferSize` and `content.size` are kept: they are derived from the body, which is
 *  committed verbatim, and the comparison reads neither. */
const erasedEntryFields = [
  "_frameref",
  "_monotonicTime",
  "_securityDetails",
  "_serverPort",
  "cache",
  "connection",
  "pageref",
  "serverIPAddress",
  "startedDateTime",
  "time",
  "timings",
] as const;

/** The message fields erased from a request and from a response.
 *
 *  `bodySize` and `headersSize` are byte counts of a transport this file replaces.
 *
 *  `cookies` is the parallel copy of the `Cookie` and `Set-Cookie` headers that a HAR carries
 *  beside `headers`, and it is the one that caught this layer out: erasing the headers alone
 *  left the `dsession` the sign-in issued in every committed recording, where the drift job
 *  found it. The refusal below reads both shapes now. */
const erasedMessageFields = ["bodySize", "cookies", "headersSize"] as const;

/** The headers erased from every request and response, and why.
 *
 *  A credential, which must never reach a public repository: `cookie` (the `dsession` the sign-in
 *  issued), `set-cookie`, `authorization`, `idempotency-key` (one write's intent, which a replay
 *  of a different write must not reuse).
 *  A value that differs between two runs and says nothing about the answer: `date` (the server's
 *  clock), `host`, `origin` and `referer` (the origin the recording was made from, which this
 *  file no longer names: the URLs are retargeted at the placeholder and these three would
 *  otherwise keep the port the harness happened to serve on), `user-agent` and the `sec-ch-ua` family (the browser build, which moves with
 *  Playwright), `if-none-match` (the browser's own cache state).
 *  A claim about a transport this file replaces: `content-encoding`, `content-length` and
 *  `transfer-encoding`. A HAR holds a body decoded, so a recording that kept the `gzip` the
 *  server answered with, the byte count of the compressed form beside it, or the `chunked`
 *  framing that answer went out in, would describe a body no entry carries; a reader comparing
 *  two recordings would then be reading how the transport framed an answer rather than the
 *  answer. */
const erasedHeaders: Record<string, true> = {
  authorization: true,
  "content-encoding": true,
  "content-length": true,
  cookie: true,
  date: true,
  host: true,
  origin: true,
  "idempotency-key": true,
  "if-none-match": true,
  referer: true,
  "sec-ch-ua": true,
  "sec-ch-ua-mobile": true,
  "sec-ch-ua-platform": true,
  "set-cookie": true,
  "transfer-encoding": true,
  "user-agent": true,
};

/** The headers a recording must not carry once it is normalised. A recording that still holds one
 *  is refused rather than cleaned later: a credential reviewed into the tree is a credential
 *  published. */
const secretHeaders: Record<string, true> = {
  authorization: true,
  cookie: true,
  "idempotency-key": true,
  "set-cookie": true,
};

function withoutFields<T extends Record<string, unknown>>(
  value: T,
  fields: readonly string[]
): Record<string, unknown> {
  const kept: Record<string, unknown> = {};
  for (const [key, held] of Object.entries(value)) {
    if (!fields.includes(key)) kept[key] = held;
  }
  return kept;
}

/** Whether `entry` was answered with a body Playwright never read: `content.size` -1 and no
 *  text, because the page that asked went before the body arrived. `routeFromHAR` replays such an
 *  answer as an empty body, which the page cannot parse. */
export function bodyUnread({ response }: HarEntry): boolean {
  return response.status > 0 && response.content.size === -1 && response.content.text === undefined;
}
/** The recording to commit: the volatile transport and every credential gone, the entries in an
 *  order two recordings of one row agree on, and every URL on the placeholder origin.
 *
 *  `from` is the origin the recording was made against, which is the harness server's and so
 *  carries a port the OS chose.
 *
 *  The sort is stable within one `(method, url)` group, so a row that asks for one URL twice and
 *  is answered twice keeps the two answers in the order it was given them: `routeFromHAR` serves
 *  the first matching entry, and reversing them would answer the first read with the second
 *  answer.
 *
 *  And of the entries that repeat one request's method, URL, body and headers, one is kept: the
 *  first that was answered with its body, else the first that was answered (a status above 0),
 *  or the first of them when none was. Playwright picks among a URL's entries the one whose
 *  request headers match the most, the first of equals (`_harFindResponse`, playwright-core 1.64.1
 *  coreBundle.js), so a later repeat can never be served. A read the page cancelled (status -1,
 *  which the router passes over without an answer) would hide the answered one behind it, and an
 *  answer whose body Playwright never read (`content.size` -1 and no text: the page that asked
 *  went before the body arrived) is served as an empty body, which the page cannot parse - seen
 *  in dispatch://INFRA-5200, where the Agents row's first load reloads at once and the sidebar's
 *  pinned issues and projects were kept bodiless, so its replay drew "Could not load navigation."
 *  at every wide width. A row that loads one page at five widths would otherwise keep every read
 *  five times. */
export function normalise(har: Har, from: string): Har {
  const entries = har.log.entries.map((entry, index) => ({ entry, index }));
  entries.sort((a, b) => {
    const method = a.entry.request.method.localeCompare(b.entry.request.method);
    if (method !== 0) return method;
    const url = a.entry.request.url.localeCompare(b.entry.request.url);
    if (url !== 0) return url;
    return a.index - b.index;
  });
  const normalised: Har = {
    log: {
      ...withoutFields(har.log, ["browser", "creator", "pages"]),
      entries: entries.map(({ entry }) => {
        const kept = withoutFields(entry, [...erasedEntryFields]) as unknown as HarEntry;
        return {
          ...kept,
          request: {
            ...(withoutFields(entry.request, [...erasedMessageFields]) as HarEntry["request"]),
            headers: entry.request.headers.filter(
              (header) => erasedHeaders[header.name.toLowerCase()] !== true
            ),
            // The URL loses the origin it was recorded against, which is the harness server's
            // and carries a port the OS chose. A URL on another origin is left alone: the
            // dashboard asks for nothing off its own origin, so one here is a request this
            // layer does not own and a reader should see it.
            url: entry.request.url.startsWith(from)
              ? `${recordedOrigin}${entry.request.url.slice(from.length)}`
              : entry.request.url,
          },
          response: {
            ...(withoutFields(entry.response, [...erasedMessageFields]) as HarEntry["response"]),
            headers: entry.response.headers.filter(
              (header) => erasedHeaders[header.name.toLowerCase()] !== true
            ),
          },
        };
      }),
    },
  };
  const keyOf = ({ request }: HarEntry) =>
    JSON.stringify([
      request.method,
      request.url,
      request.postData?.text ?? "",
      request.headers.map(({ name, value }) => `${name.toLowerCase()}: ${value}`).sort(),
    ]);
  // 2: answered with its body; 1: answered, its body never read; 0: cancelled.
  const rank = (entry: HarEntry) => (entry.response.status <= 0 ? 0 : bodyUnread(entry) ? 1 : 2);
  const kept = new Map<string, HarEntry>();
  for (const entry of normalised.log.entries) {
    const key = keyOf(entry);
    const held = kept.get(key);
    if (held === undefined || rank(entry) > rank(held)) kept.set(key, entry);
  }
  normalised.log.entries = normalised.log.entries.filter(
    (entry) => kept.get(keyOf(entry)) === entry
  );
  refuseACredential(normalised);
  return normalised;
}

/** Refuses a normalised recording that still carries a credential, naming the entry and the
 *  header. Nothing downstream cleans one up, so this is where a leak is stopped. */
export function refuseACredential(har: Har): void {
  for (const entry of har.log.entries) {
    for (const held of [entry.request, entry.response]) {
      // A HAR carries its cookies twice: as headers, and as this parallel array. Erasing one
      // and not the other is exactly the mistake this refusal exists to catch.
      const cookies = held.cookies;
      if (Array.isArray(cookies) && cookies.length > 0) {
        throw new Error(
          `This recording still carries a cookies array on ${entry.request.method} ` +
            `${entry.request.url}. A recording is committed to a public repository, so the ` +
            "normaliser erases every credential as it writes one; this one was not written " +
            "through e2e/stub/recording.ts's `normalise`."
        );
      }
    }
    for (const headers of [entry.request.headers, entry.response.headers]) {
      for (const header of headers) {
        if (secretHeaders[header.name.toLowerCase()] === true) {
          throw new Error(
            `This recording still carries the header ${header.name} on ` +
              `${entry.request.method} ${entry.request.url}. A recording is committed to a ` +
              "public repository, so the normaliser erases every credential as it writes one; " +
              "this one was not written through e2e/stub/recording.ts's `normalise`."
          );
        }
      }
    }
  }
}

/** A UUID, which is what the server mints an id as. It is masked in a URL, so two recordings of
 *  one row name the same route rather than two. */
const uuidPattern = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi;

/** What the dashboard asked of the server in one recording, and how the server answered: each
 *  route it asked, with the statuses that route answered with, sorted. */
export function statusesByRoute(har: Har): Map<string, string> {
  const statuses = new Map<string, Set<number>>();
  for (const entry of har.log.entries) {
    // A request the page cancelled, which a HAR records with a status of -1 or 0: the server
    // answered nothing, so there is nothing of the server's to compare, and whether a
    // navigation beat a read is the run's own race.
    if (entry.response.status <= 0) continue;
    // The route, not the URL: the ids the server minted are masked, and the query is left out
    // because a page polls - two recordings of one row ask `?limit=1&order=desc` and
    // `?after=2&limit=1` of the same route depending on what the first read answered. A query
    // that changed for a reason is caught where it matters: `routeFromHAR` matches a request by
    // its whole URL, so such a row fails its own replay, which is louder than this job.
    const route = new URL(entry.request.url).pathname.replace(uuidPattern, "<uuid>");
    const asked = `${entry.request.method} ${route}`;
    const answered = statuses.get(asked) ?? new Set<number>();
    answered.add(entry.response.status);
    statuses.set(asked, answered);
  }
  const byRoute = new Map<string, string>();
  for (const [asked, answered] of statuses) {
    byRoute.set(asked, [...answered].sort().join(", "));
  }
  return byRoute;
}

/** How one recording and a fresh recording of the same row differ, as the nightly's re-record
 *  job judges it: one line per route whose status changed, and nothing where they agree.
 *
 *  **It compares the status of each route and nothing else - never a body's values and never a
 *  body's shape - and that is the whole of the judgement in this file.** Two recordings of one
 *  row are made against two databases the harness built minutes apart, and the server answers
 *  each with ids it minted, counters it incremented, times it stamped, lists that are empty in
 *  one run and not the other, and nullable fields that are null in one and an object in the
 *  other. A comparison of values, or even of key paths, is red every night on all of that and
 *  tells a reader nothing; masking enough of it to be green would mask the very things the job
 *  exists to watch.
 *
 *  Four guards divide the work, and this is the third of them. The generated contract holds the
 *  client and the server to one shape at compile time (dispatch://INFRA-1406). The contract
 *  test holds every committed recording's **body** to that shape in every merge group
 *  (`e2e/__tests__/stub-recordings.test.ts`), which is where a renamed, removed or retyped
 *  field fails, before the commit that causes it merges. This watches the **status of each
 *  route**, which
 *  no schema sees and which does not vary with the data: a row whose recording holds a 200
 *  where the server now answers 404 or 403 is stale, and a stubbed row would keep passing on
 *  the old answer until someone looked. And the rows that stayed on the real stack hold the
 *  server's **behaviour**. The architect accepted that division on 2026-11-09T12:23:15Z, as a
 *  departure from the plan's D11, which asked for a comparison of values.
 *
 *  A route one recording holds and the other does not is left alone, because a page's reads
 *  race: one run makes a poll the next does not. A recording the fresh run wrote nothing for at
 *  all is a different thing, and the caller reports it (`e2e/tools/compare-recordings.ts`). */
export function statusDrift(committed: Har, fresh: Har): string[] {
  const before = statusesByRoute(committed);
  const after = statusesByRoute(fresh);
  const moved: string[] = [];
  for (const [asked, answered] of before) {
    const now = after.get(asked);
    if (now !== undefined && now !== answered) {
      moved.push(`${asked}: the recording holds ${answered}, the server now answers ${now}`);
    }
  }
  return moved.sort();
}

/** A committed recording's text with the placeholder origin replaced by `origin`, which is the
 *  run's own stub server. `routeFromHAR` matches a request by its whole URL, so a recording is
 *  unusable until this is done. */
export function retargeted(text: string, origin: string): string {
  return text.replaceAll(recordedOrigin, origin);
}

/** The route of a read of several records, which the replay answers however the page batched its
 *  reads (`readsBatchedAnotherWay`). */
export const READS_ROUTE = "/api/v1/reference-reads";

/** An answer to a GET of `url`, a read of several records the recording holds under another
 *  batch: each member the recording answered for a read `url` names, in the order `url` names
 *  them, in the page the server would write for these reads. Undefined for every other request,
 *  which `routeFromHAR` answers or aborts itself: the recording's own URL, another method or
 *  origin, a parameter beside the reads, a read named twice, a read the recording never answered,
 *  or one it answered two ways.
 *
 *  A page batches the reads its surfaces ask within one tick into one request, in the order they
 *  asked (`ReadsTogether` in `web/src/features/refs/reference-reads-together.ts`), and two
 *  surfaces of one page can ask in either order or in separate ticks: the margin's ask card asks
 *  once it is on screen, a document's link titles once its text has built. The server answers
 *  each read alone, so only the batching depends on that race, and a member stands for its read in
 *  any batch. */
export function readsBatchedAnotherWay(
  har: Har,
  method: string,
  url: string
): { readonly body: string; readonly headers: HarHeader[]; readonly status: number } | undefined {
  const asked = new URL(url);
  if (method !== "GET" || asked.pathname !== READS_ROUTE) return undefined;
  if ([...asked.searchParams.keys()].some((name) => name !== "read")) return undefined;
  const reads = asked.searchParams.getAll("read");
  if (reads.length === 0 || new Set(reads).size !== reads.length) return undefined;
  // The server refuses more reads than this with `400 CAP_EXCEEDED`; a regrouped answer must not
  // turn that refusal into a page.
  if (reads.length > REFERENCE_TARGETS_MAX) return undefined;
  const answered = new Map<string, Set<string>>();
  let page: { readonly entry: HarEntry; readonly limit: unknown } | undefined;
  for (const entry of har.log.entries) {
    const address = new URL(entry.request.url);
    if (entry.request.method !== "GET" || address.origin !== asked.origin) continue;
    if (address.pathname !== READS_ROUTE) continue;
    if ([...address.searchParams.keys()].some((name) => name !== "read")) continue;
    const held = address.searchParams.getAll("read");
    if (held.join("\n") === reads.join("\n")) return undefined;
    const answer = wholeReadsPage(entry, held);
    if (answer === undefined) continue;
    page ??= { entry, limit: answer.limit };
    for (const member of answer.items) {
      const read = String(member.read);
      answered.set(read, (answered.get(read) ?? new Set()).add(JSON.stringify(member)));
    }
  }
  if (page === undefined) return undefined;
  const items = reads.map((read) => answered.get(read));
  if (items.some((members) => members?.size !== 1)) return undefined;
  return {
    body: JSON.stringify({
      items: items.map((members) => JSON.parse([...(members ?? [])][0] ?? "null")),
      limit: page.limit,
      offset: 0,
      total: reads.length,
    }),
    // The body is written here, so the recorded body's length and encoding do not describe it.
    headers: page.entry.response.headers.filter(
      ({ name }) => !["content-encoding", "content-length"].includes(name.toLowerCase())
    ),
    status: page.entry.response.status,
  };
}

/** The page a recorded read of several records answered, when it holds a member for each of its
 *  reads and each read once: a page that pages, a read named twice that the server answered
 *  occurrence by occurrence, or a body the recording did not keep, stands for no other batch. */
function wholeReadsPage(
  entry: HarEntry,
  reads: readonly string[]
): { readonly items: readonly Record<string, unknown>[]; readonly limit: unknown } | undefined {
  if (entry.response.status !== 200 || new Set(reads).size !== reads.length) return undefined;
  const { content } = entry.response;
  if (content.text === undefined || content.text === "") return undefined;
  const text =
    content.encoding === "base64"
      ? Buffer.from(content.text, "base64").toString("utf8")
      : content.text;
  let answer: unknown;
  try {
    answer = JSON.parse(text);
  } catch {
    return undefined;
  }
  if (answer === null || typeof answer !== "object" || !("items" in answer)) return undefined;
  if (!Array.isArray(answer.items) || answer.items.length !== reads.length) return undefined;
  const items = answer.items.filter(
    (member: unknown): member is Record<string, unknown> =>
      member !== null && typeof member === "object" && "read" in member
  );
  if (items.map((member) => String(member.read)).join("\n") !== reads.join("\n")) return undefined;
  return { items, limit: "limit" in answer ? answer.limit : undefined };
}

/** A recording as it is written to disk: two spaces and a trailing newline, so a diff reads. */
export function written(har: Har): string {
  return `${JSON.stringify(har, null, 2)}\n`;
}
