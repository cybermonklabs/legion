import { generateKeyPairSync } from "node:crypto";
import { closeSync, constants, fstatSync, mkdirSync, openSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type DpopKey, importDpopKey } from "@legion/cipher-client/dpop";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { z } from "zod";
import { writeAtomically } from "./dispatch-session-directory";
import { hasErrnoCode, LoggableError } from "./errors";
import {
  type LeftOut,
  type NativeList,
  NativeListSchema,
  TopicChangesSchema,
} from "./host/records-native";
import { followed, listWithout, nativeListOf, savedListOf } from "./host/session-mail-news";
import type { SessionMailOptions, SessionNews, TopicChange } from "./native/host";
import { isMarkedAfter, removedBy, wordsAfter } from "./native/session-news";
import { shellQuote } from "./shell-quote";

/** Envoy keeps a message for three days, and one that an operator gives again has a key of its own. */
const HANDLED_KEPT_MS = 7 * 24 * 60 * 60 * 1_000;

const RecordSchema = lazySchema("ListenRecordSchema", () =>
  z.object({
    version: z.literal(1),
    listConfirmedAt: z.number(),
    handled: z.record(z.string(), z.number()),
    changes: TopicChangesSchema,
    list: NativeListSchema.optional(),
    projectRecord: z.string().optional(),
    pathChangeSaved: z.string().optional(),
    listWasAsked: z.boolean(),
    isAfterLoss: z.literal(true).optional(),
    server: z.string().optional(),
    stoppedFor: z.string().optional(),
  })
);

interface Saved {
  readonly version: 1;
  readonly listConfirmedAt: number;
  readonly handled: Readonly<Record<string, number>>;
  /** The changes of topics that Envoy has not answered. */
  readonly changes: readonly TopicChange[];
  readonly list?: NativeList | undefined;
  readonly projectRecord?: string | undefined;
  readonly pathChangeSaved?: string | undefined;
  readonly listWasAsked: boolean;
  /** The record before this one was lost, and Envoy has sent no record of the projects since. */
  readonly isAfterLoss?: true | undefined;
  /** What the newest start was given for `--server`. */
  readonly server?: string | undefined;
  /** Why the newest start ended, where a repeat would end the same way. */
  readonly stoppedFor?: string | undefined;
}

const newChange = (kind: TopicChange["kind"], topic: string): TopicChange => ({
  id: crypto.randomUUID(),
  topic,
  kind,
});

const recordFile = (directory: string): string => join(directory, "listen.json");

const topicsOf = ({ changes, list }: Pick<Saved, "changes" | "list">): ReadonlySet<string> =>
  followed(list?.topics ?? [], changes);

function readRecord(path: string): Saved | "none" | "lost" {
  let text: string;
  try {
    text = readFileSync(path, "utf8");
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return "none";
    throw error;
  }
  try {
    return RecordSchema.parse(JSON.parse(text));
  } catch {
    return "lost";
  }
}

/** How the session's newest listener was started, and why it stopped where a repeat would stop too. */
export function lastListener(directory: string): {
  readonly command: string;
  readonly reason?: string | undefined;
} {
  const saved = readRecord(recordFile(directory));
  if (typeof saved === "string" || saved.server === undefined)
    return { command: "dispatch listen --server <wss://host/path>" };
  const follows = [...topicsOf(saved)].map((topic) => ` --follow ${shellQuote(topic)}`);
  return {
    command: `dispatch listen --server ${shellQuote(saved.server)}${follows.join("")}`,
    reason: saved.stoppedFor,
  };
}

/** What `dispatch listen` keeps of one session: what it has received, and what Envoy has said of its topics. */
export class ListenRecord {
  readonly wasLost: boolean;
  readonly #isNew: boolean;
  #saved: Saved;

  constructor(
    readonly directory: string,
    now: number
  ) {
    const read = readRecord(recordFile(directory));
    this.wasLost = read === "lost";
    this.#isNew = read === "none";
    this.#saved =
      typeof read === "string"
        ? {
            version: 1,
            listConfirmedAt: now,
            handled: {},
            changes: [],
            listWasAsked: false,
            ...(read === "lost" ? { isAfterLoss: true } : {}),
          }
        : read;
  }

  /** Makes `topics` the ones that the session follows, and answers what the library starts with. */
  start(topics: readonly string[], server: string): SessionMailOptions {
    const { changes: before, list } = this.#saved;
    const follows = topicsOf(this.#saved);
    const wanted = new Set(topics);
    const added = [...wanted].filter((topic) => !follows.has(topic));
    const ended = [...follows].filter((topic) => !wanted.has(topic));
    const changes = [
      ...before.filter(({ topic }) => !added.includes(topic) && !ended.includes(topic)),
      ...added.map((topic) => newChange("follow", topic)),
      ...ended.map((topic) => newChange("unfollow", topic)),
    ];
    this.#save({ changes, server, stoppedFor: undefined });
    const { isAfterLoss, listConfirmedAt, listWasAsked, pathChangeSaved, projectRecord } =
      this.#saved;
    return {
      changes,
      listConfirmedAt,
      projectRecord: projectRecord ?? (isAfterLoss ? "lost" : "none"),
      ...(list === undefined ? {} : { savedList: savedListOf(list) }),
      ...(pathChangeSaved === undefined ? {} : { pathChangeSaved }),
      listWasAsked,
      isNew: this.#isNew,
    };
  }

  topics(): ReadonlySet<string> {
    return topicsOf(this.#saved);
  }

  /** What Envoy has said that the session's topics do not bring. */
  leavesOut(): readonly LeftOut[] {
    return this.#saved.list?.leavesOut ?? [];
  }

  /** The topics of the session as changes, for an Envoy that has lost its list of them. */
  wholeList(): readonly TopicChange[] | "not-known" {
    const { changes, isAfterLoss, list } = this.#saved;
    if (isAfterLoss && list === undefined) return "not-known";
    const waiting = new Map(
      changes.filter(({ kind }) => kind === "follow").map((change) => [change.topic, change])
    );
    const whole = [...this.topics()].map(
      (topic) => waiting.get(topic) ?? { ...newChange("follow", topic), wasFollowed: true as const }
    );
    const others = changes.filter(({ topic }) => !waiting.has(topic));
    this.#save({ changes: [...others, ...whole] });
    return whole;
  }

  isHandled(key: string): boolean {
    return Object.hasOwn(this.#saved.handled, key);
  }

  handled(key: string, now: number, listConfirmedAt: number | undefined): void {
    const kept = Object.entries(this.#saved.handled).filter(([, at]) => now - at < HANDLED_KEPT_MS);
    this.#save({
      handled: { ...Object.fromEntries(kept), [key]: now },
      ...(listConfirmedAt === undefined ? {} : { listConfirmedAt }),
    });
  }

  news(news: SessionNews): void {
    const { changes, list, listWasAsked } = this.#saved;
    const removed = removedBy(news);
    const given = news.list === undefined ? list : nativeListOf(news.list);
    const left = listWithout(given, (topic) => news.followsGone === true || removed.has(topic));
    this.#save({
      changes: [...changes, ...(news.changes ?? [])].flatMap((change) =>
        wordsAfter([change], change.topic, news).map((after) => ({ ...after, topic: change.topic }))
      ),
      list: left ?? given,
      listWasAsked: isMarkedAfter(listWasAsked, news),
      ...(news.projectRecord === undefined
        ? {}
        : { projectRecord: news.projectRecord, isAfterLoss: undefined }),
      ...(news.pathChangeSaved === undefined ? {} : { pathChangeSaved: news.pathChangeSaved }),
    });
  }

  stoppedFor(reason: string): void {
    this.#save({ stoppedFor: reason });
  }

  #save(part: Partial<Saved>): void {
    const saved = { ...this.#saved, ...part };
    mkdirSync(this.directory, { recursive: true, mode: 0o700 });
    writeAtomically(recordFile(this.directory), `${JSON.stringify(saved)}\n`);
    this.#saved = saved;
  }
}

/** The session's key, or undefined where it has none yet. */
function savedKey(path: string): string | undefined {
  let file: number;
  try {
    file = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW);
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return undefined;
    throw error;
  }
  try {
    const info = fstatSync(file);
    if (!info.isFile() || (info.mode & 0o077) !== 0 || info.uid !== process.getuid?.())
      throw new LoggableError(
        `The session's key ${path} is not a file that this user alone can read. Delete it and start again: this command then makes a new key. Envoy refuses the session until its last token for the old key has ended, usually within a quarter of an hour.`
      );
    return readFileSync(file, "utf8");
  } finally {
    closeSync(file);
  }
}

/** The key that proves the session's tokens. It is kept, since Envoy refuses the session another one
 *  while a token for this one lives, and a listener can start again within minutes. */
export async function sessionKey(directory: string): Promise<DpopKey> {
  const path = join(directory, "listen-key.pem");
  const name = `the session's key ${path}, which you can delete for a new one,`;
  const saved = savedKey(path);
  if (saved !== undefined) return await importDpopKey(saved, name);
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const pem = privateKey.export({ type: "pkcs8", format: "pem" }).toString();
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  writeAtomically(path, pem);
  return await importDpopKey(pem, name);
}
