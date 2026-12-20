import type { BrokerEnvironment } from "@legion/cipher-client/environment";
import { FrontDoorClient, FrontDoorError } from "./client";

type Title = { title?: string; source?: "auto" | "user"; updatedAt: string };
type TitleFields = {
  title?: string | null;
  titleSource?: string | null;
  titleUpdatedAt?: string | null;
};
type Entry = { path: string; size: number; mtimeMs: number };
type Scope = { readonly dirs: readonly string[]; readonly paths: readonly string[] };
type Window = { start: number; maxBytes: number | undefined };
type Host = {
  env: BrokerEnvironment;
  IndexedSessionStorage: new (backend: FrontDoorBackend) => { initialize(): Promise<void> };
  SessionWriteConflictError: new (
    path: string,
    expectedSize: number | null,
    actualSize: number | null
  ) => Error;
  enoent(path: string): Error;
  eexist(path: string): Error;
};

function readTitle(row: TitleFields): Title | undefined {
  if (!row.titleUpdatedAt) return undefined;
  return {
    title: row.title ?? undefined,
    source: row.titleSource === "auto" || row.titleSource === "user" ? row.titleSource : undefined,
    updatedAt: row.titleUpdatedAt,
  };
}

const keepingBom = new TextDecoder("utf-8", { ignoreBOM: true });
const removingBom = new TextDecoder("utf-8");
const canonicalId = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const idTemplate = "00000000-0000-0000-0000-000000000000";

function isConflictSize(value: unknown): value is number | null {
  return value === null || (typeof value === "number" && Number.isSafeInteger(value) && value >= 0);
}

class FrontDoorBackend {
  readonly scopeReads = "range" as const;
  readonly #client: FrontDoorClient;

  constructor(readonly host: Host) {
    this.#client = new FrontDoorClient(host.env.OMP_SESSION_FRONT_DOOR_URL ?? "", host.env);
  }

  async init(): Promise<void> {}

  async #call<T>(op: string, body: object, path?: string, existingPath = path): Promise<T> {
    try {
      return await this.#client.json<T>(op, body);
    } catch (error) {
      if (error instanceof FrontDoorError && path !== undefined) {
        if (error.status === 404 && error.code === "ENOENT") throw this.host.enoent(path);
        if (error.status === 409 && error.code === "EEXIST")
          throw this.host.eexist(existingPath ?? path);
        if (error.status === 409 && error.code === "CONFLICT") {
          if (!isConflictSize(error.expectedSize) || !isConflictSize(error.actualSize)) {
            throw new Error("CONFLICT response has invalid expectedSize or actualSize", {
              cause: error,
            });
          }
          throw new this.host.SessionWriteConflictError(path, error.expectedSize, error.actualSize);
        }
      }
      throw error;
    }
  }

  async loadIndex(scope?: Scope): Promise<Entry[]> {
    const result = await this.#call<{ entries: Entry[] }>("index", { scope });
    return result.entries;
  }

  async readFull(
    path: string
  ): Promise<{ text: string; title: Title | undefined; mtimeMs?: number } | null> {
    const result = await this.#call<
      { found: boolean; content: string; mtimeMs: number } & TitleFields
    >("read", { path }, path);
    return result.found
      ? { text: result.content, title: readTitle(result), mtimeMs: result.mtimeMs }
      : null;
  }

  async readSlices(
    path: string,
    prefixBytes: number,
    suffixBytes: number,
    keepBom = false
  ): Promise<[string, string, Title | undefined]> {
    const result = await this.#call<{ found: boolean; head: string; tail: string } & TitleFields>(
      "slices",
      { path, prefixBytes, suffixBytes },
      path
    );
    if (!result.found) throw this.host.enoent(path);
    return [
      (keepBom ? keepingBom : removingBom).decode(Buffer.from(result.head, "base64")),
      keepingBom.decode(Buffer.from(result.tail, "base64")),
      readTitle(result),
    ];
  }

  async readFrom(
    path: string,
    offset: number,
    maxBytes: number | undefined,
    titled: Window
  ): Promise<{ bytes: Uint8Array; size: number; title: Title | undefined } | null> {
    const result = await this.#call<{ found: boolean; size: number; text: string } & TitleFields>(
      "from",
      { path, offset, maxBytes, titled },
      path
    );
    return result.found
      ? { bytes: Buffer.from(result.text, "base64"), size: result.size, title: readTitle(result) }
      : null;
  }

  async readRange(path: string, start: number, bytes: number): Promise<Uint8Array | null> {
    return (await this.readFrom(path, start, bytes, { start, maxBytes: bytes }))?.bytes ?? null;
  }

  async writeFull(
    path: string,
    content: string,
    mtimeMs: number,
    title?: Title,
    expectedSize?: number | null
  ): Promise<void> {
    await this.#call("write", { path, content, mtimeMs, title, expectedSize }, path);
  }

  async append(path: string, line: string, mtimeMs: number, expectedSize?: number): Promise<void> {
    await this.appendBatch(path, [line], mtimeMs, expectedSize);
  }

  async appendBatch(
    path: string,
    lines: readonly string[],
    mtimeMs: number,
    expectedSize?: number
  ): Promise<void> {
    await this.#call("append", { path, lines, mtimeMs, expectedSize }, path);
  }

  async updateSessionTitle(path: string, title: Title, mtimeMs: number): Promise<void> {
    await this.#call("title", { path, title, mtimeMs }, path);
  }

  async truncate(path: string, mtimeMs: number): Promise<void> {
    await this.#call("truncate", { path, mtimeMs }, path);
  }

  async remove(paths: string[], dir?: string): Promise<void> {
    await this.#call("remove", { paths, dir });
  }

  async move(src: string, dst: string, mtimeMs: number, noReplace?: boolean): Promise<void> {
    await this.#call("move", { src, dst, mtimeMs, noReplace }, src, dst);
  }

  async findPathsById(id: string): Promise<Entry[]> {
    if (
      !id ||
      id.length > 255 ||
      id.includes("\0") ||
      /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/u.test(id)
    )
      return [];
    const key = id.replace(/[A-Z]+/g, (letters) => letters.toLowerCase());
    return (await this.#call<{ entries: Entry[] }>("find-by-id", { id: key })).entries;
  }

  async findPathsByIdPrefix(prefix: string): Promise<Entry[] | undefined> {
    if (
      !prefix ||
      prefix.length > idTemplate.length ||
      !canonicalId.test(prefix + idTemplate.slice(prefix.length))
    )
      return undefined;
    return (await this.#call<{ entries: Entry[] }>("find-by-id-prefix", { prefix })).entries;
  }
}

export default async function createStorage(host: Host) {
  const storage = new host.IndexedSessionStorage(new FrontDoorBackend(host));
  await storage.initialize();
  return storage;
}
