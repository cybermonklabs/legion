import { Agent, request } from "node:http";
import type { LookupFunction } from "node:net";
import { errorClass, isCleanUrl } from "@legion/contracts/log-text";
import { MACHINE_AUDIENCE_VAR } from "./machine-audience";
import type { SubjectToken, TokenSource } from "./source";
import { SUBJECT_TOKEN_TYPE_GOOGLE } from "./wire";

export const METADATA_HOST_VAR = "GCE_METADATA_HOST";

const DEFAULT_METADATA_HOST = "metadata.google.internal";

const IDENTITY_PATH = "/computeMetadata/v1/instance/service-accounts/default/identity";

const TIMEOUT_MS = 10_000;

const MAX_ANSWER_BYTES = 1 << 20;

const agent = new Agent({ keepAlive: false });

function tokenUrl(audience: string, env: NodeJS.ProcessEnv): string {
  const host = (env[METADATA_HOST_VAR] ?? "").trim() || DEFAULT_METADATA_HOST;
  return `http://${host}${IDENTITY_PATH}?audience=${encodeURIComponent(audience)}&format=full`;
}

function serverNamed(env: NodeJS.ProcessEnv): string {
  return (env[METADATA_HOST_VAR] ?? "").trim() === ""
    ? `at ${DEFAULT_METADATA_HOST}`
    : `${METADATA_HOST_VAR} names`;
}

interface MetadataAnswer {
  readonly status: number;
  readonly body: string;
}

export interface MetadataIdentityOptions {
  readonly lookup?: LookupFunction | undefined;
}

function get(
  url: string,
  signal: AbortSignal | undefined,
  lookup: LookupFunction | undefined
): Promise<MetadataAnswer> {
  const { promise, resolve, reject } = Promise.withResolvers<MetadataAnswer>();
  const call = request(
    url,
    {
      agent,
      method: "GET",
      headers: { "Metadata-Flavor": "Google" },
      timeout: TIMEOUT_MS,
      ...(signal === undefined ? {} : { signal }),
      ...(lookup === undefined ? {} : { lookup }),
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
  call.end();
  return promise;
}

export function metadataIdentity(
  audience: string,
  env: NodeJS.ProcessEnv = process.env,
  options: MetadataIdentityOptions = {}
): TokenSource {
  return {
    async read(signal?: AbortSignal): Promise<SubjectToken> {
      const url = tokenUrl(audience, env);
      const named = `the metadata server ${serverNamed(env)}`;
      let answer: { status: number; body: string };
      try {
        answer = await get(url, signal, options.lookup);
      } catch (error) {
        throw new Error(`${named} could not be reached: ${errorClass(error)}`);
      }
      if (answer.status < 200 || answer.status > 299) {
        throw new Error(`${named} answered HTTP ${answer.status}`);
      }
      const token = answer.body.trim();
      if (token === "") {
        throw new Error(`${named} answered an empty identity token`);
      }
      return { token, tokenType: SUBJECT_TOKEN_TYPE_GOOGLE };
    },
    // An audience that is not a clean URL may be a secret pasted into the setting.
    describe: () => {
      const named = isCleanUrl(audience) ? audience : `the audience ${MACHINE_AUDIENCE_VAR} names`;
      return (env[METADATA_HOST_VAR] ?? "").trim() === ""
        ? `this machine's Google identity token for ${named}`
        : `this machine's Google identity token for ${named} (${METADATA_HOST_VAR} names the metadata server)`;
    },
  };
}
