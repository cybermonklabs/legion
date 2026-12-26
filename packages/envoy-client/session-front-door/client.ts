import { request } from "node:https";
import type { TLSSocket } from "node:tls";
import type { RequestCredential } from "../src/bearer";
import {
  DPOP_KEY_FILE_VAR,
  fileTokenCredential,
  TOKEN_FILE_VAR,
  type TokenFiles,
} from "../src/file-token-credential";

export const CHUNK_BYTES = 4 * 1024 * 1024;
export const ANSWER_MS = 10_000;

export type Environment = Readonly<Record<string, string | undefined>>;
export type Headers = Readonly<Record<string, string>>;
export type Body = string | Buffer | AsyncIterable<Buffer>;
export type PeerCertificate = { subject: string; subjectAltName: string; fingerprint256: string };
export type Reply<T> = {
  status: number;
  code: string;
  body: T;
  servedBy: string | null;
  peer: PeerCertificate | null;
};
export type LeaseAnswer = { held: boolean; mine: boolean; host: string; pid: number };

export class FrontDoorConfigError extends Error {}

export class FrontDoorError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    readonly detail: Readonly<Record<string, unknown>>
  ) {
    super(code);
    this.name = "FrontDoorError";
  }
}

export class FrontDoorTransportError extends Error {
  constructor(cause: unknown) {
    super(`TRANSPORT_ERROR: ${cause instanceof Error ? cause.message : String(cause)}`, { cause });
    this.name = "FrontDoorTransportError";
  }
}

export function originFrom(env: Environment): URL {
  const value = env.OMP_SESSION_FRONT_DOOR_URL?.trim();
  const url = value ? URL.parse(value) : null;
  if (
    url?.protocol !== "https:" ||
    url.username ||
    url.password ||
    url.pathname !== "/" ||
    url.search ||
    url.hash
  ) {
    throw new FrontDoorConfigError("Set OMP_SESSION_FRONT_DOOR_URL to an HTTPS origin.");
  }
  return url;
}

export function filesFrom(env: Environment): TokenFiles {
  const tokenFile = env[TOKEN_FILE_VAR];
  const keyFile = env[DPOP_KEY_FILE_VAR];
  if (!tokenFile || !keyFile) {
    throw new FrontDoorConfigError(`Set ${TOKEN_FILE_VAR} and ${DPOP_KEY_FILE_VAR}.`);
  }
  return { tokenFile, keyFile };
}

export function isStagingOrigin(url: URL): boolean {
  const [, environment] = url.hostname.replace(/\.+$/, "").toLowerCase().split(".");
  return url.port === "" && environment === "staging";
}

export function isFixtureOrigin(url: URL): boolean {
  return isStagingOrigin(url) || ["localhost", "127.0.0.1", "[::1]"].includes(url.hostname);
}

export function uploadHeaders(uploadId: string, offset: number): Headers {
  return {
    "Omp-Op-Params": Buffer.from(JSON.stringify({ uploadId, offset })).toString("base64url"),
  };
}

export async function stageUpload(
  send: (uploadId: string, offset: number, chunk: Buffer) => Promise<{ size: number }>,
  uploadId: string,
  data: Buffer
): Promise<void> {
  let offset = 0;
  do {
    const end = Math.min(offset + CHUNK_BYTES, data.length);
    const answer = await send(uploadId, offset, data.subarray(offset, end));
    if (answer.size !== end) throw new Error("The store reported a different staged length.");
    offset = end;
  } while (offset < data.length);
}

export async function consumeTranscript<
  T extends { status: number; body?: Readonly<Record<string, unknown>> },
>(
  path: string,
  first: T,
  from: (params: object) => Promise<T>,
  visit?: (chunk: string | Buffer) => void
): Promise<{ complete: boolean; bytes: number; reply: T }> {
  const size = first.body?.size;
  const content = first.body?.content;
  if (
    first.status !== 200 ||
    first.body?.found !== true ||
    typeof content !== "string" ||
    typeof size !== "number" ||
    !Number.isSafeInteger(size) ||
    size < 0
  ) {
    return { complete: false, bytes: 0, reply: first };
  }
  let bytes = Buffer.byteLength(content);
  visit?.(content);
  while (bytes < size) {
    const maxBytes = Math.min(size - bytes, CHUNK_BYTES);
    const reply = await from({ path, offset: bytes, maxBytes, titled: { start: bytes, maxBytes } });
    const page = reply.body;
    if (reply.status !== 200 || !page || page.size !== size || typeof page.text !== "string") {
      return { complete: false, bytes, reply };
    }
    const data = Buffer.from(page.text, "base64");
    if (data.length === 0 || data.length > maxBytes) return { complete: false, bytes, reply };
    bytes += data.length;
    visit?.(data);
  }
  return { complete: bytes === size, bytes, reply: first };
}

export class FrontDoorClient {
  readonly #credential: RequestCredential | undefined;

  constructor(
    readonly origin: URL,
    files?: TokenFiles,
    readonly ca?: string
  ) {
    if (origin.protocol !== "https:") throw new FrontDoorConfigError("The store requires HTTPS.");
    this.#credential = files && fileTokenCredential(files, origin.origin);
  }

  static fromEnv(env: Environment, ca?: string): FrontDoorClient {
    return new FrontDoorClient(originFrom(env), filesFrom(env), ca);
  }

  url(op: string): string {
    return `${this.origin.origin}/v1/${op}`;
  }

  async credential(op: string): Promise<Headers> {
    if (!this.#credential) throw new FrontDoorConfigError("The store requires credential files.");
    try {
      return await this.#credential.headers("POST", this.url(op));
    } catch (error) {
      throw new FrontDoorConfigError("Cannot read the session token or proof key.", {
        cause: error,
      });
    }
  }

  async reply<T>(
    op: string,
    body: Body,
    options: {
      headers?: Headers;
      credential?: Headers;
      signal?: AbortSignal;
      contentType?: string;
      allowNonJson?: boolean;
    } = {}
  ): Promise<Reply<T>> {
    const send = (credential: Headers) =>
      this.#send<T>(
        op,
        body,
        {
          ...options.headers,
          ...credential,
          "Content-Type": options.contentType ?? "application/json",
        },
        options.signal,
        options.allowNonJson
      );
    if (options.credential !== undefined) return send(options.credential);
    const first = await send(await this.credential(op));
    if (
      first.status === 401 &&
      first.code === "PROOF_INVALID" &&
      (typeof body === "string" || Buffer.isBuffer(body))
    ) {
      return send(await this.credential(op));
    }
    return first;
  }

  async #send<T>(
    op: string,
    body: Body,
    headers: Headers,
    signal?: AbortSignal,
    allowNonJson = false
  ): Promise<Reply<T>> {
    try {
      const { promise, resolve, reject } = Promise.withResolvers<Reply<T>>();
      const scalar = typeof body === "string" || Buffer.isBuffer(body);
      let answered = false;
      const outgoing = request(
        this.url(op),
        {
          method: "POST",
          rejectUnauthorized: true,
          ...(this.ca === undefined ? {} : { ca: this.ca }),
          signal,
          headers: scalar ? { ...headers, "Content-Length": Buffer.byteLength(body) } : headers,
        },
        (incoming) => {
          answered = true;
          const status = incoming.statusCode ?? 0;
          const cert = (incoming.socket as TLSSocket).getPeerCertificate();
          const commonName = cert?.subject?.CN;
          const peer = cert?.fingerprint256
            ? {
                subject: Array.isArray(commonName) ? commonName.join(", ") : (commonName ?? ""),
                subjectAltName: cert.subjectaltname ?? "",
                fingerprint256: cert.fingerprint256,
              }
            : null;
          const servedBy = incoming.headers["omp-served-by"];
          incoming.on("error", reject);
          incoming.on("aborted", () =>
            reject(new Error("The store ended the response before sending its answer."))
          );
          incoming.setEncoding("utf8");
          let text = "";
          incoming.on("data", (chunk: string) => {
            text += chunk;
          });
          incoming.on("end", () => {
            let detail: Record<string, unknown> = {};
            try {
              const value: unknown = JSON.parse(text);
              if (typeof value !== "object" || value === null || Array.isArray(value)) {
                throw new Error("Expected a JSON object.");
              }
              detail = value as Record<string, unknown>;
            } catch (error) {
              if (!allowNonJson && status >= 200 && status < 300) {
                reject(error);
                return;
              }
            }
            const code =
              typeof detail.code === "string" && /^[A-Z][A-Z0-9_]*$/.test(detail.code)
                ? detail.code
                : status === 200
                  ? "OK"
                  : `HTTP_${status}`;
            resolve({
              status,
              code,
              body: detail as unknown as T,
              peer,
              servedBy: typeof servedBy === "string" ? servedBy : null,
            });
          });
        }
      );
      outgoing.on("error", reject);
      if (scalar) {
        outgoing.end(body);
      } else {
        void (async () => {
          for await (const chunk of body) {
            if (answered || outgoing.destroyed) break;
            const { promise, resolve, reject } = Promise.withResolvers<void>();
            outgoing.write(chunk, (error) => (error ? reject(error) : resolve()));
            await promise;
          }
          outgoing.end();
        })().catch((error: Error) => outgoing.destroy(error));
      }
      return await promise;
    } catch (error) {
      throw new FrontDoorTransportError(error);
    }
  }

  async #ok<T>(reply: Promise<Reply<T>>): Promise<T> {
    const result = await reply;
    if (result.status === 200) return result.body;
    if (result.status >= 300 && result.status < 400) {
      throw new FrontDoorTransportError(new Error("The session store redirected the request."));
    }
    throw new FrontDoorError(result.status, result.code, result.body as Record<string, unknown>);
  }

  json<T>(op: string, body: object, signal?: AbortSignal): Promise<T> {
    return this.#ok(this.reply<T>(op, JSON.stringify(body), { signal }));
  }

  upload(uploadId: string, offset: number, chunk: Buffer): Promise<{ size: number }> {
    return this.#ok(
      this.reply<{ size: number }>("upload", chunk, {
        headers: uploadHeaders(uploadId, offset),
        contentType: "application/octet-stream",
      })
    );
  }
}
