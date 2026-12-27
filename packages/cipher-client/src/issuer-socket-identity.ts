import { generateKeyPairSync, randomUUID } from "node:crypto";
import { link, mkdir, open, unlink } from "node:fs/promises";
import { request } from "node:http";
import { join } from "node:path";
import { errorClass } from "@legion/contracts/log-text";
import { calculateJwkThumbprint } from "jose";
import { type DpopKey, importDpopKey } from "./dpop";
import { readErrorCode } from "./error-text";
import { KEY_DIR_VAR, ROLE_KEY_FILE, ROLE_KEY_NAMED, readKeyFile } from "./key-dir";
import type { SubjectToken, TokenSource } from "./source";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "./wire";

export const ISSUER_SOCKET_VAR = "AGENT_SECRETS_ISSUER_SOCKET";

const TOKEN_PATH = "/v1/session-token";

const TIMEOUT_MS = 30_000;

const MAX_ANSWER_BYTES = 64 << 10;

const MAX_SAID_CHARS = 300;

const NAMED = `the identity issuer's socket ${ISSUER_SOCKET_VAR} names`;

interface IssuerAnswer {
  readonly status: number;
  readonly body: string;
}

function post(
  socketPath: string,
  body: string,
  signal: AbortSignal | undefined
): Promise<IssuerAnswer> {
  const { promise, resolve, reject } = Promise.withResolvers<IssuerAnswer>();
  const call = request(
    {
      socketPath,
      path: TOKEN_PATH,
      method: "POST",
      headers: {
        host: "envoy-identity",
        "content-type": "application/json",
        "content-length": Buffer.byteLength(body),
      },
      timeout: TIMEOUT_MS,
      ...(signal === undefined ? {} : { signal }),
    },
    (answer) => {
      const chunks: Buffer[] = [];
      let read = 0;
      answer.on("data", (chunk: Buffer) => {
        read += chunk.length;
        if (read <= MAX_ANSWER_BYTES) chunks.push(chunk);
      });
      answer.on("end", () =>
        resolve({ status: answer.statusCode ?? 0, body: Buffer.concat(chunks).toString("utf8") })
      );
      answer.on("error", reject);
    }
  );
  call.on("timeout", () =>
    call.destroy(
      Object.assign(new Error(`no answer within ${TIMEOUT_MS} ms`), { code: "ETIMEDOUT" })
    )
  );
  call.on("error", reject);
  call.end(body);
  return promise;
}

function answeredToken(body: string): string {
  let answer: unknown;
  try {
    answer = JSON.parse(body);
  } catch {
    return "";
  }
  if (typeof answer !== "object" || answer === null || !("token" in answer)) return "";
  return typeof answer.token === "string" ? answer.token.trim() : "";
}

async function writeNewKey(dir: string): Promise<void> {
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const pem = privateKey.export({ type: "pkcs8", format: "pem" }).toString();
  const made = join(dir, `.${ROLE_KEY_FILE}-${randomUUID()}`);
  try {
    const file = await open(made, "wx", 0o600);
    try {
      await file.writeFile(pem);
      await file.sync();
    } finally {
      await file.close();
    }
    await link(made, join(dir, ROLE_KEY_FILE));
  } catch (error) {
    if (readErrorCode(error) !== "EEXIST") {
      throw new Error(`write ${ROLE_KEY_NAMED}: ${readErrorCode(error)}`);
    }
  } finally {
    await unlink(made).catch(() => undefined);
  }
}

async function sessionKeyPem(dir: string): Promise<string> {
  try {
    await mkdir(dir, { recursive: true, mode: 0o700 });
  } catch (error) {
    throw new Error(`make the directory ${KEY_DIR_VAR} names: ${readErrorCode(error)}`);
  }
  const held = await readKeyFile(dir);
  if (held !== undefined) return held;
  await writeNewKey(dir);
  const made = await readKeyFile(dir);
  if (made === undefined) throw new Error(`read ${ROLE_KEY_NAMED}: ENOENT`);
  return made;
}

interface SessionKey {
  readonly key: DpopKey;
  readonly thumbprint: string;
}

export interface IssuerSocketIdentityOptions {
  readonly socketPath: string;
  readonly keyDir: string;
  readonly session?: string | undefined;
}

export class IssuerSocketIdentity implements TokenSource {
  readonly #socketPath: string;
  readonly #keyDir: string;
  readonly #session: string;
  #key: Promise<SessionKey> | undefined;

  constructor(options: IssuerSocketIdentityOptions) {
    this.#socketPath = options.socketPath;
    this.#keyDir = options.keyDir;
    this.#session = (options.session ?? "").trim();
  }

  forSession(session: string): IssuerSocketIdentity {
    return new IssuerSocketIdentity({
      socketPath: this.#socketPath,
      keyDir: this.#keyDir,
      session,
    });
  }

  describe(): string {
    return `this session's pod token from ${NAMED}`;
  }

  async key(): Promise<DpopKey> {
    return (await this.#loaded()).key;
  }

  #loaded(): Promise<SessionKey> {
    if (this.#key === undefined) {
      const loading = sessionKeyPem(this.#keyDir).then(async (pem) => {
        const key = await importDpopKey(pem, ROLE_KEY_NAMED);
        return { key, thumbprint: await calculateJwkThumbprint(key.publicJwk) };
      });
      this.#key = loading;
      loading.catch(() => {
        if (this.#key === loading) this.#key = undefined;
      });
    }
    return this.#key;
  }

  async read(signal?: AbortSignal): Promise<SubjectToken> {
    if (this.#session === "") {
      throw new Error(
        `${NAMED} mints a pod token for a named session, and this client trades under none`
      );
    }
    const { thumbprint } = await this.#loaded();
    let answer: IssuerAnswer;
    try {
      answer = await post(
        this.#socketPath,
        JSON.stringify({ session: this.#session, thumbprint }),
        signal
      );
    } catch (error) {
      throw new Error(`${NAMED} could not be reached: ${errorClass(error)}`);
    }
    if (answer.status !== 200) {
      const said = (answer.body.trim().split("\n")[0] ?? "").slice(0, MAX_SAID_CHARS);
      throw new Error(`${NAMED} answered HTTP ${answer.status}: ${said}`);
    }
    const token = answeredToken(answer.body);
    if (token === "") throw new Error(`${NAMED} answered no pod token`);
    return { token, tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES };
  }
}
