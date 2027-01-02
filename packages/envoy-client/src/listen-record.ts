import { generateKeyPairSync } from "node:crypto";
import { mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { type DpopKey, importDpopKey } from "@legion/cipher-client/dpop";
import { z } from "zod";
import { writeAtomically } from "./dispatch-session-directory";
import { hasErrnoCode } from "./errors";
import type { SessionMailOptions, SessionNews, TopicChange } from "./native/host";
import { afterSave, isMarkedAfter, type SavedList, wordsAfter } from "./native/session-news";

/** Envoy keeps a message for three days, and one that an operator gives again has a key of its own. */
const HANDLED_KEPT_MS = 7 * 24 * 60 * 60 * 1_000;

const Count = z.string().regex(/^\d{1,20}$/);

const RecordSchema = z.object({
  version: z.literal(1),
  listConfirmedAt: z.number(),
  handled: z.record(z.string(), z.number()),
  changes: z.array(
    z.object({
      id: z.string(),
      topic: z.string(),
      kind: z.enum(["follow", "unfollow"]),
      wasFollowed: z.literal(true).optional(),
    })
  ),
  list: z
    .object({
      logId: z.string(),
      listSeq: Count,
      write: z.string(),
      cameBy: Count.optional(),
      untold: z.array(z.string()).optional(),
      topics: z.array(z.string()),
    })
    .optional(),
  projectRecord: z.string().optional(),
  pathChangeSaved: z.string().optional(),
  listWasAsked: z.boolean(),
});

type Saved = z.infer<typeof RecordSchema>;
type Change = Saved["changes"][number];

const newChange = (kind: Change["kind"], topic: string): Change => ({
  id: crypto.randomUUID(),
  topic,
  kind,
});

/** The topics of `list` once each change that Envoy has not answered is made. */
function topicsAfter({ changes, list }: Pick<Saved, "changes" | "list">): ReadonlySet<string> {
  const topics = new Set(list?.topics);
  for (const { kind, topic } of changes) {
    if (kind === "follow") topics.add(topic);
    else topics.delete(topic);
  }
  return topics;
}

function savedListOf(list: NonNullable<Saved["list"]>): SavedList {
  const { topics, listSeq, cameBy, untold, ...at } = list;
  return {
    topics,
    at: {
      ...at,
      listSeq: BigInt(listSeq),
      ...(cameBy === undefined ? {} : { cameBy: BigInt(cameBy) }),
      ...(untold === undefined ? {} : { untold }),
    },
  };
}

function listToSave({ topics, at }: SavedList): NonNullable<Saved["list"]> {
  const { logId, listSeq, write, cameBy, untold } = at;
  return {
    logId,
    listSeq: String(listSeq),
    write,
    ...(cameBy === undefined ? {} : { cameBy: String(cameBy) }),
    ...(untold === undefined ? {} : { untold: [...untold] }),
    topics: [...topics],
  };
}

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

/** What `dispatch listen` keeps of one session: what it has printed, and what Envoy has said of its topics. */
export class ListenRecord {
  readonly wasLost: boolean;
  readonly #path: string;
  readonly #isNew: boolean;
  #saved: Saved;

  constructor(
    readonly directory: string,
    now: number
  ) {
    this.#path = join(directory, "listen.json");
    const read = readRecord(this.#path);
    this.wasLost = read === "lost";
    this.#isNew = read === "none";
    this.#saved =
      typeof read === "string"
        ? { version: 1, listConfirmedAt: now, handled: {}, changes: [], listWasAsked: false }
        : read;
  }

  /** Makes `topics` the ones that the session follows, and answers what the library starts with. */
  start(topics: readonly string[]): SessionMailOptions {
    const { changes: before, list } = this.#saved;
    const follows = topicsAfter(this.#saved);
    const wanted = new Set(topics);
    const added = [...wanted].filter((topic) => !follows.has(topic));
    const ended = [...follows].filter((topic) => !wanted.has(topic));
    const changes = [
      ...before.filter(({ topic }) => !added.includes(topic) && !ended.includes(topic)),
      ...added.map((topic) => newChange("follow", topic)),
      ...ended.map((topic) => newChange("unfollow", topic)),
    ];
    this.#save({ changes });
    const { listConfirmedAt, listWasAsked, pathChangeSaved, projectRecord } = this.#saved;
    return {
      changes: this.#saved.changes,
      listConfirmedAt,
      projectRecord: projectRecord ?? (this.wasLost ? "lost" : "none"),
      ...(list === undefined ? {} : { savedList: savedListOf(list) }),
      ...(pathChangeSaved === undefined ? {} : { pathChangeSaved }),
      listWasAsked,
      isNew: this.#isNew,
    };
  }

  topics(): ReadonlySet<string> {
    return topicsAfter(this.#saved);
  }

  /** The topics of the session as changes, for an Envoy that has lost its list of them. */
  wholeList(): readonly TopicChange[] | "not-known" {
    const { changes, list } = this.#saved;
    if (this.wasLost && list === undefined) return "not-known";
    const waiting = new Map(
      changes.filter(({ kind }) => kind === "follow").map((change) => [change.topic, change])
    );
    const whole = [...topicsAfter(this.#saved)].map(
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
    const next = afterSave(list && savedListOf(list), news);
    this.#save({
      changes: [...changes, ...(news.changes ?? [])].flatMap((change) =>
        wordsAfter([change], change.topic, news).map((left) => ({ ...left, topic: change.topic }))
      ),
      list: next && listToSave(next),
      listWasAsked: isMarkedAfter(listWasAsked, news),
      ...(news.projectRecord === undefined ? {} : { projectRecord: news.projectRecord }),
      ...(news.pathChangeSaved === undefined ? {} : { pathChangeSaved: news.pathChangeSaved }),
    });
  }

  #save(part: Partial<Saved>): void {
    const saved = { ...this.#saved, ...part };
    mkdirSync(this.directory, { recursive: true, mode: 0o700 });
    writeAtomically(this.#path, `${JSON.stringify(saved)}\n`);
    this.#saved = saved;
  }
}

/** The key that proves the session's tokens. It is kept, since Envoy refuses the session another one
 *  while a token for this one lives, and `--until-message` starts the command again within minutes. */
export async function sessionKey(directory: string): Promise<DpopKey> {
  const path = join(directory, "listen-key.pem");
  const name = `the session's key ${path}, which you can delete for a new one,`;
  try {
    return await importDpopKey(readFileSync(path, "utf8"), name);
  } catch (error) {
    if (!hasErrnoCode(error, "ENOENT")) throw error;
  }
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const pem = privateKey.export({ type: "pkcs8", format: "pem" }).toString();
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  writeAtomically(path, pem);
  return await importDpopKey(pem, name);
}

function isRunning(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch (error) {
    return !hasErrnoCode(error, "ESRCH");
  }
}

/** Takes the session's one place for a listener, or answers who has it. */
export function takeListenPlace(
  directory: string
): { readonly leave: () => void } | { readonly pid: number; readonly path: string } {
  const path = join(directory, "listen.pid");
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  for (;;) {
    try {
      writeFileSync(path, String(process.pid), { mode: 0o600, flag: "wx" });
      return { leave: () => rmSync(path, { force: true }) };
    } catch (error) {
      if (!hasErrnoCode(error, "EEXIST")) throw error;
    }
    const pid = Number(readFileSync(path, "utf8"));
    if (Number.isSafeInteger(pid) && pid > 0 && pid !== process.pid && isRunning(pid))
      return { pid, path };
    rmSync(path, { force: true });
  }
}
