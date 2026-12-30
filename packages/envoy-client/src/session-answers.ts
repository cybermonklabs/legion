import { randomUUID } from "node:crypto";
import {
  closeSync,
  constants,
  fstatSync,
  ftruncateSync,
  mkdirSync,
  openSync,
  readFileSync,
  writeSync,
} from "node:fs";
import { join } from "node:path";
import { actorActText, type SessionAnswer } from "@legion/contracts";
import { urlForText } from "@legion/contracts/log-text";
import { deletedMark, editedMark } from "./actor-text";
import { dispatchWordsText, QUESTION_HEAD, textHead } from "./ask-answer";
import { leftOutWords, type ReadTime } from "./dispatch-commands/as-of";
import type { DispatchConfigResolution } from "./dispatch-config";
import { AnswerCut, DispatchClient, DispatchNoRouteError, isNoRoute } from "./dispatch-http";
import { ownerTitle } from "./dispatch-owner";
import { sessionDirectory, writeAtomically } from "./dispatch-session-directory";
import { messageFor } from "./errors";
import { jsonLineRecord } from "./json-line-record";
import { sessionAnswerRelationPhrase } from "./session-answer-relations";

export const SESSION_ANSWERS_WINDOW_MS = 72 * 3_600_000;

export const SESSION_ANSWERS_MAX_CHARS = 8_000;

export const SESSION_ANSWERS_DEADLINE_MS = 800;

export const SESSION_ANSWERS_READ_TIMEOUT_MS = 10_000;

const NO_ROUTE_BACKOFF_MS = 5 * 60_000;

export const SESSION_ANSWERS_MARKER =
  "[Dispatch: what people wrote to this session in the last 72 hours, newest first, word for word. Reference, not a new request.]";

const FAILURE_MARKER = "[Dispatch: people's answers from the last 72 hours could not be read (";

export const NO_ANSWERS_ROUTE_REASON = "this Dispatch build has no answers route";

export function isSessionAnswersText(text: string): boolean {
  return text.startsWith(SESSION_ANSWERS_MARKER) || text.startsWith(FAILURE_MARKER);
}

export function isNoAnswersRoute(error: unknown): boolean {
  return isNoRoute(error) || error instanceof DispatchNoRouteError;
}

export function renderSessionAnswerItem(item: SessionAnswer): string {
  return renderSessionAnswerItemAt(item, undefined);
}

function renderSessionAnswerItemAt(item: SessionAnswer, asOf: string | undefined): string {
  if (item.command_outcome !== undefined) {
    return [
      `${item.at} · ${actorActText(`user ${item.author.id}`, item.author.act)} · sent a command`,
      `Command history ${item.id}, on no issue · outcome: ${
        item.command_outcome === "not_known"
          ? "not known (the session recorded no outcome)"
          : item.command_outcome.replaceAll("_", " ")
      }`,
      "Command line:",
      item.text.replace(/^/gm, "    "),
    ].join("\n");
  }

  const phrase = sessionAnswerRelationPhrase(item.relation);
  const relation = `${phrase}${item.replaced === true ? " (replaces an earlier answer)" : ""}`;
  const head = [item.at, actorActText(`user ${item.author.id}`, item.author.act), relation];
  if (item.edited_at !== undefined) head.push(editedMark(item.edited_at));
  if (item.deleted_at !== undefined) head.push(deletedMark(item.deleted_at, item.deleted_by));
  const owner = item.owner === null ? undefined : ownerTitle(item.owner);
  const where =
    item.ref === null
      ? `Direct message ${item.id}, on no issue`
      : owner === undefined
        ? item.ref
        : `${item.ref} · ${owner}`;
  const lines = [head.join(" · "), where];
  if (item.ask !== undefined) {
    const question: string | undefined = item.ask.question;
    const text = question === undefined ? leftOutWords(asOf) : textHead(question, QUESTION_HEAD);
    lines.push(`Question: ${text}`);
  }
  if (item.kind === "answer") {
    const selected = item.selected ?? [];
    lines.push(`Selected: ${selected.length === 0 ? "none" : selected.join(", ")}`);
  }
  const words = dispatchWordsText(item.dispatch_words);
  if (words !== undefined) lines.push(words);
  if (item.text !== "") lines.push(item.text);
  return lines.join("\n");
}

export function sessionAnswersWithinWindow(
  items: readonly SessionAnswer[],
  now: number
): SessionAnswer[] {
  const start = now - SESSION_ANSWERS_WINDOW_MS;
  return items.filter((item) => Date.parse(item.at) >= start);
}

export function sessionAnswersWindow(
  items: readonly SessionAnswer[],
  now: number
): { readonly words: string[]; readonly since: string } {
  return {
    words: sessionAnswersWords(sessionAnswersWithinWindow(items, now)),
    since: new Date(now - SESSION_ANSWERS_WINDOW_MS).toISOString(),
  };
}

function windowEnd(asOf: string | undefined, now: () => number): number {
  const cut = asOf === undefined ? Number.NaN : Date.parse(asOf);
  return Number.isNaN(cut) ? now() : cut;
}

export function sessionAnswersWords(items: readonly SessionAnswer[]): string[] {
  return items.map((item) => {
    const fields = [
      item.kind,
      item.id,
      actorActText(item.author.id, item.author.act),
      item.at,
      item.edited_at ?? null,
      item.deleted_at ?? null,
      item.selected ?? null,
      item.text,
      item.relation,
    ];
    if (item.command_outcome !== undefined) fields.push(item.command_outcome);
    return JSON.stringify(fields);
  });
}

export interface DecodedSessionAnswerWord {
  readonly kind: string | undefined;
  readonly id: string | undefined;
  readonly at: number;
}

export function decodeSessionAnswerWord(word: string): DecodedSessionAnswerWord | undefined {
  try {
    const fields: unknown = JSON.parse(word);
    if (!Array.isArray(fields)) return undefined;
    return {
      kind: typeof fields[0] === "string" ? fields[0] : undefined,
      id: typeof fields[1] === "string" ? fields[1] : undefined,
      at: typeof fields[3] === "string" ? Date.parse(fields[3]) : Number.NaN,
    };
  } catch {
    return undefined;
  }
}

export function sessionAnswersChanged(
  shown: readonly string[],
  next: readonly string[],
  since: string | undefined
): boolean {
  const before = new Set(shown);
  if (next.some((word) => !before.has(word))) return true;
  const after = new Set(next);
  const start = since === undefined ? Number.NaN : Date.parse(since);
  return shown.some((word) => {
    if (after.has(word)) return false;
    const at = decodeSessionAnswerWord(word)?.at ?? Number.NaN;
    return Number.isNaN(at) || Number.isNaN(start) || at >= start;
  });
}

const MAX_CHARS_TEXT = SESSION_ANSWERS_MAX_CHARS.toLocaleString("en-US");

function leftOutLine(count: number, namesCommand: boolean): string {
  const counted = `${count} older ${count === 1 ? "item" : "items"} left out to stay under ${MAX_CHARS_TEXT} characters`;
  return namesCommand
    ? `${counted}: run \`dispatch answers\` to read every one in full.`
    : `${counted}.`;
}

export interface RenderSessionAnswersOptions {
  readonly now: number | Date;
  readonly total?: number | undefined;
  readonly cached?: { readonly readAt: string; readonly reason: string } | undefined;
  readonly withoutCommand?: boolean | undefined;
  readonly asOf?: string | undefined;
}

export type SessionAnswerIdentity = Pick<SessionAnswer, "kind" | "id">;

export interface RenderedSessionAnswers {
  readonly text: string | undefined;
  readonly shown: readonly SessionAnswerIdentity[];
}

function listedCount(
  items: readonly SessionAnswer[],
  inWindow: readonly SessionAnswer[],
  total: number | undefined
): number {
  const unsent =
    inWindow.length === items.length ? Math.max(0, (total ?? items.length) - items.length) : 0;
  return inWindow.length + unsent;
}

export const SESSION_ANSWERS_READ_LINE_PREFIX = "As read at ";

const READ_LINE_FAILED = "; this read failed: ";

function listHeader(options: RenderSessionAnswersOptions): string {
  return options.cached === undefined
    ? SESSION_ANSWERS_MARKER
    : `${SESSION_ANSWERS_MARKER}\n${SESSION_ANSWERS_READ_LINE_PREFIX}${options.cached.readAt}${READ_LINE_FAILED}${failureSentence(options.cached.reason)}`;
}

export function sessionAnswersReadLineFailure(text: string): string | undefined {
  const line = text.split("\n")[1];
  if (line?.startsWith(SESSION_ANSWERS_READ_LINE_PREFIX) !== true) return undefined;
  const at = line.indexOf(READ_LINE_FAILED);
  return at < 0 ? undefined : line.slice(at + READ_LINE_FAILED.length);
}

function listText(
  header: string,
  blocks: readonly string[],
  leftOut: number,
  namesCommand: boolean
): string {
  return [header, ...blocks, ...(leftOut === 0 ? [] : [leftOutLine(leftOut, namesCommand)])].join(
    "\n\n"
  );
}

export function renderSessionAnswers(
  items: readonly SessionAnswer[],
  options: RenderSessionAnswersOptions
): RenderedSessionAnswers {
  const shown: SessionAnswerIdentity[] = [];
  const inWindow = sessionAnswersWithinWindow(items, Number(options.now));
  const count = listedCount(items, inWindow, options.total);
  if (count === 0) return { text: undefined, shown };
  const header = listHeader(options);
  const namesCommand = options.withoutCommand !== true;
  const blocks: string[] = [];
  let length = header.length;
  for (const item of inWindow) {
    const block = renderSessionAnswerItemAt(item, options.asOf);
    const after = count - blocks.length - 1;
    const needed =
      length + 2 + block.length + (after === 0 ? 0 : 2 + leftOutLine(after, namesCommand).length);
    if (needed >= SESSION_ANSWERS_MAX_CHARS) break;
    blocks.push(block);
    shown.push({ kind: item.kind, id: item.id });
    length += 2 + block.length;
  }
  return { text: listText(header, blocks, count - blocks.length, namesCommand), shown };
}

export function renderSessionAnswersList(items: readonly SessionAnswer[], time: ReadTime): string {
  const asOf = "asOf" in time ? time.asOf : undefined;
  const now = "asOf" in time ? time.at : time.now;
  const window = asOf === undefined ? "in the last 72 hours" : `in the 72 hours before ${asOf}`;
  const shown = sessionAnswersWithinWindow(items, now);
  if (shown.length === 0) return `No person wrote to this session ${window}.`;
  return [
    `${shown.length} ${shown.length === 1 ? "item" : "items"} people wrote to this session ${window}, newest first, word for word:`,
    ...shown.map((item) => renderSessionAnswerItemAt(item, asOf)),
  ].join("\n\n");
}

function failureSentence(reason: string): string {
  const text = reason.replace(/\s+/g, " ").trim();
  return /[.?!]$/.test(text) ? text : `${text}.`;
}

export function sessionAnswersFailureLine(reason: string): string {
  return `${FAILURE_MARKER}${reason.replace(/\s+/g, " ").trim()}); run \`dispatch answers\`.]`;
}

export function sessionAnswersTextOrFailure(
  text: string | undefined,
  reason: string | undefined,
  options: Pick<RenderSessionAnswersOptions, "withoutCommand">
): string | undefined {
  if (text !== undefined) return text;
  return reason === undefined || options.withoutCommand === true
    ? undefined
    : sessionAnswersFailureLine(reason);
}

export function sessionAnswersWereLeftOut(
  response: unknown,
  cut: { leftOut(pointer: string): boolean }
): boolean {
  return (
    cut.leftOut("/items") &&
    cut.leftOut("/total") &&
    typeof response === "object" &&
    response !== null &&
    "session_id" in response &&
    typeof response.session_id === "string" &&
    "since" in response &&
    typeof response.since === "string" &&
    !("items" in response) &&
    !("total" in response)
  );
}

export interface SessionAnswersCache {
  readonly dispatch_url: string;
  readonly read_at: string;
  readonly total: number;
  readonly items: readonly SessionAnswer[];
  readonly as_of?: string;
}

type ReadOutcome =
  | { readonly cache: SessionAnswersCache }
  | { readonly failure: string }
  | { readonly omittedAt: string }
  | { readonly noRoute: true };

interface SessionEntry {
  cache: SessionAnswersCache | undefined;
  inFlight: Promise<ReadOutcome> | undefined;
  overdue: boolean;
  noRouteReported: boolean;
  omittedAtCut: boolean;
}

interface SessionAnswersState {
  readonly sessions: Map<string, Map<string, SessionEntry>>;
  readonly noRouteUntil: Map<string, number>;
}

const STATE_KEY: unique symbol = Symbol.for("legion.pi-envoy.session-answers.v4");
const processGlobal = globalThis as typeof globalThis & {
  [STATE_KEY]?: SessionAnswersState;
};
const state: SessionAnswersState = processGlobal[STATE_KEY] ?? {
  sessions: new Map(),
  noRouteUntil: new Map(),
};
processGlobal[STATE_KEY] = state;

const CACHE_FILE = "answers.json";
const OMITTED_FILE = "answers.omitted";

function readCacheFile(directory: string, url: string): SessionAnswersCache | undefined {
  try {
    const filePath = join(directory, CACHE_FILE);
    const fd = openSync(filePath, constants.O_RDONLY | constants.O_NOFOLLOW);
    try {
      const value: unknown = JSON.parse(readFileSync(fd, "utf-8"));
      if (
        typeof value === "object" &&
        value !== null &&
        "dispatch_url" in value &&
        typeof value.dispatch_url === "string" &&
        value.dispatch_url === url &&
        "read_at" in value &&
        typeof value.read_at === "string" &&
        "total" in value &&
        typeof value.total === "number" &&
        "items" in value &&
        Array.isArray(value.items)
      ) {
        try {
          const record: unknown = JSON.parse(readFileSync(join(directory, OMITTED_FILE), "utf-8"));
          const { ino, size } = fstatSync(fd);
          if (
            typeof record === "object" &&
            record !== null &&
            "ino" in record &&
            String(ino) === record.ino &&
            "size" in record &&
            size === record.size
          ) {
            const recordGen = "gen" in record ? record.gen : undefined;
            const fileGen = "_gen" in value ? value._gen : undefined;
            if (recordGen === fileGen) {
              return undefined;
            }
          }
        } catch {}
        return {
          dispatch_url: value.dispatch_url,
          read_at: value.read_at,
          total: value.total,
          items: value.items as SessionAnswer[],
          ...("as_of" in value && typeof value.as_of === "string" ? { as_of: value.as_of } : {}),
        };
      }
    } finally {
      closeSync(fd);
    }
  } catch {}
  return undefined;
}

export interface ReadSessionAnswersOptions {
  readonly session: string;
  readonly dispatch: DispatchConfigResolution;
  readonly dispatchUrl?: string | undefined;
  readonly env: Readonly<Record<string, string | undefined>>;
  readonly fetchImpl?: typeof fetch | undefined;
  readonly userAgent?: string | undefined;
  readonly signal?: AbortSignal | undefined;
  readonly now?: (() => number) | undefined;
  readonly deadlineMs?: number | undefined;
  readonly includeSnapshot?: boolean;
}

export interface SessionAnswersSnapshot {
  readonly items: readonly SessionAnswer[];
  readonly options: RenderSessionAnswersOptions & { readonly now: number };
  readonly shown: readonly SessionAnswerIdentity[];
}

export function isSessionAnswersSnapshot(value: unknown): value is SessionAnswersSnapshot {
  return (
    typeof value === "object" &&
    value !== null &&
    "items" in value &&
    Array.isArray(value.items) &&
    "shown" in value &&
    Array.isArray(value.shown) &&
    "options" in value &&
    typeof value.options === "object" &&
    value.options !== null &&
    "now" in value.options &&
    typeof value.options.now === "number"
  );
}

export interface SessionAnswersRead {
  readonly text: string | undefined;
  readonly source: "fresh" | "cache" | "failure" | "unavailable" | "omitted" | "off";
  readonly readAt?: string;
  readonly words?: readonly string[];
  readonly since?: string;
  readonly reason?: string;
  readonly notice?: string;
  readonly snapshot?: SessionAnswersSnapshot;
}

export interface SessionAnswersFilterable {
  readonly text: string | undefined;
  readonly words?: readonly string[] | undefined;
  readonly since?: string | undefined;
  readonly reason?: string | undefined;
  readonly snapshot?: SessionAnswersSnapshot | undefined;
}

export interface RecoverSessionAnswersOptions {
  readonly session: string;
  readonly url: string;
  readonly env: Readonly<Record<string, string | undefined>>;
  readonly reason?: string | undefined;
  readonly now?: (() => number) | undefined;
}

export function recoverSessionAnswersSnapshot(
  text: string,
  options: RecoverSessionAnswersOptions
): SessionAnswersSnapshot | undefined {
  const { session, url, reason } = options;
  const recover = (cache: SessionAnswersCache | undefined): SessionAnswersSnapshot | undefined => {
    if (cache === undefined) return undefined;
    try {
      const renderOptions = {
        now: windowEnd(cache.as_of, options.now ?? Date.now),
        total: cache.total,
        asOf: cache.as_of,
        cached: reason === undefined ? undefined : { readAt: cache.read_at, reason },
        withoutCommand:
          reason === NO_ANSWERS_ROUTE_REASON || reason === `${NO_ANSWERS_ROUTE_REASON}.`,
      };
      const rendered = renderSessionAnswers(cache.items, renderOptions);
      if (rendered.text === text) {
        return { items: cache.items, options: renderOptions, shown: rendered.shown };
      }
    } catch {}
    return undefined;
  };
  const entry = state.sessions.get(session)?.get(url);
  const memory = recover(entry?.cache);
  if (memory !== undefined) return memory;
  if (entry?.omittedAtCut) return undefined;
  try {
    return recover(readCacheFile(sessionDirectory(options.env, session), url));
  } catch {
    return undefined;
  }
}

const FINAL_COMMAND_OUTCOMES: Record<NonNullable<SessionAnswer["command_outcome"]>, boolean> = {
  ran: true,
  refused: true,
  not_sent: true,
  not_known: false,
};

export function hasFinalCommandOutcome(item: Pick<SessionAnswer, "command_outcome">): boolean {
  return (
    item.command_outcome !== undefined && FINAL_COMMAND_OUTCOMES[item.command_outcome] === true
  );
}

export function sessionAnswerTaken(
  item: Pick<SessionAnswer, "id" | "command_outcome">,
  taken: ReadonlySet<string>
): boolean {
  return taken.has(item.id) || hasFinalCommandOutcome(item);
}

export interface SessionAnswersTakes {
  readonly taken: ReadonlySet<string>;
  readonly newInput?: ReadonlySet<string> | undefined;
}

export function sessionAnswerHeld(
  item: Pick<SessionAnswer, "id" | "command_outcome">,
  takes: SessionAnswersTakes
): boolean {
  return takes.newInput?.has(item.id) === true || !sessionAnswerTaken(item, takes.taken);
}

function identityKey({ kind, id }: SessionAnswerIdentity): string {
  return JSON.stringify([kind, id]);
}

export function sessionAnswersPrintedTargeted(snapshot: SessionAnswersSnapshot): SessionAnswer[] {
  const printed = new Set(snapshot.shown.map(identityKey));
  return snapshot.items.filter((item) => printed.has(identityKey(item)) && item.targeted === true);
}

export function sessionAnswersAfterTakes<Read extends SessionAnswersFilterable>(
  read: Read,
  taken: ReadonlySet<string>,
  newInput?: ReadonlySet<string>
): Read {
  const snapshot = read.snapshot;
  if (snapshot === undefined) return read;
  const takes: SessionAnswersTakes = { taken, newInput };
  const held = new Set<string>();
  for (const item of sessionAnswersPrintedTargeted(snapshot)) {
    if (sessionAnswerHeld(item, takes)) held.add(identityKey(item));
  }
  if (held.size === 0) return read;
  const isHeld = (identity: SessionAnswerIdentity): boolean => held.has(identityKey(identity));
  const { options } = snapshot;
  const inWindow = sessionAnswersWithinWindow(snapshot.items, options.now);
  const leftOut = listedCount(snapshot.items, inWindow, options.total) - snapshot.shown.length;
  const shownKeys = new Set(snapshot.shown.map(identityKey));
  const blocks = inWindow
    .filter((item) => shownKeys.has(identityKey(item)) && !isHeld(item))
    .map((item) => renderSessionAnswerItemAt(item, options.asOf));
  const items = snapshot.items.filter((item) => !isHeld(item));
  const kept = {
    ...options,
    ...(options.total === undefined ? {} : { total: Math.max(0, options.total - held.size) }),
  };
  const text =
    blocks.length === 0 && leftOut === 0
      ? undefined
      : listText(listHeader(options), blocks, leftOut, options.withoutCommand !== true);
  return {
    ...read,
    text: sessionAnswersTextOrFailure(text, read.reason, options),
    ...sessionAnswersWindow(items, options.now),
    snapshot: {
      items,
      options: kept,
      shown: snapshot.shown.filter((identity) => !isHeld(identity)),
    },
  };
}

export const ANSWERS_WAIT_RECORD_FILE = "ENVOY_ANSWERS_WAIT_RECORD_FILE";

const recordWait = jsonLineRecord<{
  readonly armedMs: number;
  readonly endedBy: "deadline" | "aborted" | "answered";
}>(process.env, ANSWERS_WAIT_RECORD_FILE);

async function settleWithin<T>(
  promise: Promise<T>,
  ms: number,
  signal: AbortSignal | undefined
): Promise<T | "deadline" | "aborted"> {
  if (signal?.aborted === true) return "aborted";
  let timer: NodeJS.Timeout | undefined;
  let onAbort: (() => void) | undefined;
  const stop = new Promise<"deadline" | "aborted">((resolve) => {
    timer = setTimeout(() => resolve("deadline"), ms);
    onAbort = () => resolve("aborted");
    signal?.addEventListener("abort", onAbort, { once: true });
  });
  try {
    const outcome = await Promise.race([promise, stop]);
    recordWait?.({
      armedMs: ms,
      endedBy: outcome === "deadline" ? "deadline" : outcome === "aborted" ? "aborted" : "answered",
    });
    return outcome;
  } finally {
    clearTimeout(timer);
    if (onAbort !== undefined) signal?.removeEventListener("abort", onAbort);
  }
}

export async function readSessionAnswers(
  options: ReadSessionAnswersOptions
): Promise<SessionAnswersRead> {
  const now = options.now ?? Date.now;
  const { dispatch, session } = options;
  if (!dispatch.enabled && dispatch.error === null) {
    return { text: undefined, source: "off", reason: dispatch.notice };
  }
  let directory: string | undefined;
  try {
    directory = sessionDirectory(options.env, session);
  } catch {}
  const entries = state.sessions.get(session) ?? new Map<string, SessionEntry>();
  state.sessions.set(session, entries);
  const carry = (
    cache: SessionAnswersCache | undefined,
    reason: string,
    noRoute = false
  ): SessionAnswersRead => {
    const at = windowEnd(cache?.as_of, now);
    const renderOptions: RenderSessionAnswersOptions & { readonly now: number } = {
      now: at,
      total: cache?.total,
      cached: cache === undefined ? undefined : { readAt: cache.read_at, reason },
      withoutCommand: noRoute,
      asOf: cache?.as_of,
    };
    const rendered =
      cache === undefined ? undefined : renderSessionAnswers(cache.items, renderOptions);
    const text = rendered?.text;
    const snapshot =
      options.includeSnapshot && rendered !== undefined && cache !== undefined
        ? { snapshot: { items: cache.items, options: renderOptions, shown: rendered.shown } }
        : {};
    if (cache === undefined || text === undefined) {
      if (noRoute) return { text: undefined, source: "unavailable", reason, ...snapshot };
      return { text: sessionAnswersFailureLine(reason), source: "failure", reason, ...snapshot };
    }
    return {
      text,
      source: "cache",
      readAt: cache.read_at,
      ...sessionAnswersWindow(cache.items, at),
      reason,
      ...snapshot,
    };
  };
  if (!dispatch.enabled) {
    const url = options.dispatchUrl;
    if (url === undefined) return carry(undefined, dispatch.error);
    const entry = entries.get(url);
    if (entry?.omittedAtCut) return carry(undefined, dispatch.error);
    const cache =
      entry?.cache ?? (directory === undefined ? undefined : readCacheFile(directory, url));
    return carry(cache, dispatch.error);
  }
  const { url } = dispatch;
  const current: SessionEntry = entries.get(url) ?? {
    cache: undefined,
    inFlight: undefined,
    overdue: false,
    noRouteReported: false,
    omittedAtCut: false,
  };
  entries.set(url, current);
  if (current.cache === undefined && !current.omittedAtCut && directory !== undefined) {
    current.cache = readCacheFile(directory, url);
  }
  const noRoute = (): SessionAnswersRead => {
    const read = carry(current.cache, NO_ANSWERS_ROUTE_REASON, true);
    if (current.noRouteReported) return read;
    current.noRouteReported = true;
    return {
      ...read,
      notice: `Dispatch at ${urlForText(url, "the configured Dispatch URL")} has no answers route (its build is older than the route), so people's answers cannot be read from it`,
    };
  };
  if ((state.noRouteUntil.get(url) ?? 0) > now()) return noRoute();
  if (current.inFlight !== undefined && current.overdue) {
    return carry(current.cache, "an earlier read is still waiting on Dispatch");
  }
  let read = current.inFlight;
  if (read === undefined) {
    const client = new DispatchClient(url, dispatch.credential, options.fetchImpl ?? fetch, {
      retryNoRoute: false,
      deadlineMs: SESSION_ANSWERS_READ_TIMEOUT_MS,
      userAgent: options.userAgent,
    });
    const ask = async (atCut: boolean) => {
      const cut = new AnswerCut();
      const response = await client.sessionAnswers(
        session,
        {
          ...(atCut ? {} : { since: new Date(now() - SESSION_ANSWERS_WINDOW_MS).toISOString() }),
          maxChars: SESSION_ANSWERS_MAX_CHARS,
          commandOutcomes: true,
          targetedComments: true,
        },
        cut
      );
      return { response, cut, atCut };
    };
    const started = ask(current.omittedAtCut || current.cache?.as_of !== undefined)
      .then((answer) => {
        const atCut = answer.cut.cut !== undefined;
        return answer.atCut === atCut ? answer : ask(atCut);
      })
      .then(
        ({ response, cut }): ReadOutcome => {
          const asOf = cut.cut;
          if (asOf !== undefined && sessionAnswersWereLeftOut(response, cut)) {
            current.noRouteReported = false;
            current.omittedAtCut = true;
            if (directory !== undefined) {
              const filePath = join(directory, CACHE_FILE);
              let cleared = false;
              try {
                const fd = openSync(filePath, constants.O_RDWR | constants.O_NOFOLLOW);
                try {
                  const parsed = JSON.parse(readFileSync(fd, "utf-8"));
                  if (parsed?.dispatch_url === url) {
                    const st = fstatSync(fd);
                    if (st.isFile() && st.nlink === 1) {
                      ftruncateSync(fd, 0);
                      writeSync(fd, "{}", 0, "utf-8");
                      cleared = true;
                    }
                  }
                } finally {
                  closeSync(fd);
                }
              } catch {}
              if (!cleared) {
                try {
                  const fd = openSync(filePath, constants.O_RDONLY | constants.O_NOFOLLOW);
                  try {
                    const parsed = JSON.parse(readFileSync(fd, "utf-8"));
                    if (parsed?.dispatch_url === url) {
                      const { ino, size } = fstatSync(fd);
                      writeAtomically(
                        join(directory, OMITTED_FILE),
                        JSON.stringify({
                          ino: String(ino),
                          size,
                          ...(typeof parsed._gen === "string" ? { gen: parsed._gen } : {}),
                        })
                      );
                    }
                  } finally {
                    closeSync(fd);
                  }
                } catch {}
              }
            }
            current.cache = undefined;
            return { omittedAt: asOf };
          }
          if (!Array.isArray(response?.items) || typeof response.total !== "number") {
            return { failure: "Dispatch answered with something that is not an answers list" };
          }
          const cache: SessionAnswersCache = {
            dispatch_url: url,
            read_at: new Date(now()).toISOString(),
            total: response.total,
            items: response.items,
            ...(asOf === undefined ? {} : { as_of: asOf }),
          };
          current.cache = cache;
          current.noRouteReported = false;
          current.omittedAtCut = false;
          if (directory !== undefined) {
            try {
              mkdirSync(directory, { recursive: true, mode: 0o700 });
              writeAtomically(
                join(directory, CACHE_FILE),
                JSON.stringify({ ...cache, _gen: randomUUID() })
              );
            } catch {}
          }
          return { cache };
        },
        (error: unknown): ReadOutcome => {
          if (isNoAnswersRoute(error)) {
            state.noRouteUntil.set(url, now() + NO_ROUTE_BACKOFF_MS);
            return { noRoute: true };
          }
          return { failure: messageFor(error) };
        }
      );
    read = started.finally(() => {
      if (current.inFlight === read) {
        current.inFlight = undefined;
        current.overdue = false;
      }
    });
    current.inFlight = read;
    current.overdue = false;
  }
  const deadlineMs = options.deadlineMs ?? SESSION_ANSWERS_DEADLINE_MS;
  const outcome = await settleWithin(read, deadlineMs, options.signal);
  if (outcome === "deadline") {
    if (current.inFlight === read) current.overdue = true;
    return carry(current.cache, `Dispatch did not answer within ${deadlineMs} ms`);
  }
  if (outcome === "aborted") {
    return carry(current.cache, "the request was cancelled before Dispatch answered");
  }
  if ("noRoute" in outcome) return noRoute();
  if ("failure" in outcome) return carry(current.cache, outcome.failure);
  if ("omittedAt" in outcome) {
    return {
      text: `${SESSION_ANSWERS_MARKER}\n\nThe list was ${leftOutWords(outcome.omittedAt)}. Do not use an earlier list as the answer at this cut.`,
      source: "omitted",
      ...(options.includeSnapshot
        ? {
            snapshot: {
              items: [],
              options: { now: windowEnd(outcome.omittedAt, now), asOf: outcome.omittedAt },
              shown: [],
            },
          }
        : {}),
    };
  }
  const at = windowEnd(outcome.cache.as_of, now);
  const renderOptions = { now: at, total: outcome.cache.total, asOf: outcome.cache.as_of };
  const rendered = renderSessionAnswers(outcome.cache.items, renderOptions);
  return {
    text: rendered.text,
    source: "fresh",
    readAt: outcome.cache.read_at,
    ...sessionAnswersWindow(outcome.cache.items, at),
    ...(options.includeSnapshot
      ? {
          snapshot: {
            items: outcome.cache.items,
            options: renderOptions,
            shown: rendered.shown,
          },
        }
      : {}),
  };
}

export async function sessionAnswersSettled(session: string): Promise<void> {
  await Promise.all(
    Array.from(state.sessions.get(session)?.values() ?? [], (entry) => entry.inFlight)
  );
}
