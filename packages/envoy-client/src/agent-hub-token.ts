import type { DpopKey } from "@legion/cipher-client/dpop";
import { type BrokerToken, renewalAt, sleep } from "@legion/cipher-client/token-client";
import { isPathPlace, knownListParts, TOKEN_TYPE_DPOP } from "@legion/cipher-client/wire";
import { decodeSignInAuthority } from "@legion/contracts/envoy-native";
import { holdSecret, scrub } from "@legion/contracts/held-secrets";
import { z } from "zod";
import { LoggableError } from "./errors";
import type { NatsToken, NatsTokenFunctions } from "./nats-credential";

const REQUEST_MS = 15_000;
const FIRST_WAIT_MS = 1_000;
const LAST_WAIT_MS = 60_000;
const LONGEST_ASKED_WAIT_MS = 600_000;
const SAID_MAX = 300;

const NEW_TOKEN = "Make a new one in Dispatch (Settings, Agent tokens)";
const NEW_SESSION = "Start a new session, which has an id of its own";
const PROOF_INVALID = "SESSION_PROOF_INVALID";
const NOT_VISIBLE = "PROJECT_NOT_VISIBLE";
const NO_ROUTE =
  "This Dispatch gives an agent no token for Envoy yet. Ask the person who runs it when it will";

const STOPS: Readonly<Record<string, string>> = {
  UNAUTHORIZED: `Dispatch does not know this agent token. Check it. ${NEW_TOKEN} if it is lost`,
  TOKEN_EXPIRED: `This agent token has expired. ${NEW_TOKEN}`,
  TOKEN_REVOKED: `This agent token was revoked. ${NEW_TOKEN} if you still need one`,
  AGENT_TOKEN_ENDED: `This agent token has ended. ${NEW_TOKEN}`,
  AGENT_TOKEN_REQUIRED: `Dispatch gives a token for Envoy only to a person's agent token, and this credential is another one. ${NEW_TOKEN}`,
  READ_ONLY_TOKEN: `This agent token may only read, and Envoy needs one that may also write. ${NEW_TOKEN}`,
  PROJECTS_REQUIRED: `This agent token names no project that its person can see. ${NEW_TOKEN} that lists its projects`,
  [NOT_VISIBLE]: `This agent token names a project that its person can no longer see. ${NEW_TOKEN} without that project`,
  MEMBERSHIP_HELD:
    "Dispatch has put this person's agents on hold. The person signs in to Dispatch in a browser again, and then this command can start again",
  ACTOR_SESSION_MISMATCH: `This session id belongs to another person. ${NEW_SESSION}`,
  SESSION_TAKEN: `Another program holds this session id, or the session has lost its key. ${NEW_SESSION}, or start this command again when its last token has ended, usually within a quarter of an hour`,
  SESSION_TOKEN_INVALID: `Envoy gives no token to a session with this id. ${NEW_SESSION}`,
  INVALID_SESSION_ID: `Dispatch does not take this session id. ${NEW_SESSION}`,
  SESSION_SCOPE: `This credential is a browser's sign-in and not an agent token. ${NEW_TOKEN}`,
  FEATURE_OFF: "This Dispatch has no Envoy for agents outside. There is nothing to connect to",
  NATIVE_PATH_REQUIRED:
    "Envoy does not take sessions from outside yet. Start this command again some hours later",
  [PROOF_INVALID]:
    "Dispatch refused this program's proof twice. Check that the clock of this machine is right, and that DISPATCH_URL is the address at which Dispatch opens in a browser",
};

/** Dispatch's refusal that a repeat does not change. Its message is for the person and holds no secret. */
export class HubTokenRefusedError extends LoggableError {
  constructor(
    words: string,
    readonly code: string
  ) {
    super(`${words}${code === "" ? "." : `. (${code})`}`);
    this.name = "HubTokenRefusedError";
  }
}

export interface AgentHubTokenOptions {
  /** Dispatch's address, as the session's settings name it. */
  readonly dispatchUrl: string;
  readonly agentToken: string;
  readonly session: string;
  /** The session's key. Envoy refuses the session another one until the last token for this one has ended. */
  readonly key: DpopKey;
  /** Ends each request and each wait. */
  readonly life: AbortSignal;
  readonly say: (text: string) => void;
  /** Hears the one refusal that ends the work. */
  readonly refused: (error: HubTokenRefusedError) => void;
  readonly fetchImpl?: typeof fetch | undefined;
  readonly userAgent?: string | undefined;
  readonly wait?: (ms: number, signal: AbortSignal) => Promise<void>;
  readonly now?: () => number;
}

const Refusal = z.object({
  code: z.string().regex(/^[A-Z][A-Z0-9_]{0,63}$/),
  error: z.string().optional().catch(undefined),
});

const Answer = z.object({
  access_token: z.string().min(1),
  token_type: z.string().refine((type) => type.toLowerCase() === TOKEN_TYPE_DPOP.toLowerCase()),
  expires_in: z.number().positive(),
  envoy_path: z.string(),
  envoy_path_place: z.number().refine(isPathPlace).optional(),
  envoy_path_problem: z.string().optional(),
  envoy_list_differs: z.string().optional(),
});

type Reading =
  | { readonly kind: "token"; readonly token: BrokerToken }
  | { readonly kind: "stop"; readonly code: string; readonly words: string }
  | { readonly kind: "later"; readonly why: string; readonly afterMs?: number | undefined };

function jsonOf(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

function askedWait(response: Response): number | undefined {
  const seconds = Number(response.headers.get("Retry-After") ?? Number.NaN);
  return Number.isFinite(seconds) && seconds > 0
    ? Math.min(seconds * 1_000, LONGEST_ASKED_WAIT_MS)
    : undefined;
}

function readToken(text: string, now: number): BrokerToken | undefined {
  const parsed = Answer.safeParse(jsonOf(text));
  if (!parsed.success) return undefined;
  const answer = parsed.data;
  const expiresAt = now + answer.expires_in * 1_000;
  return {
    accessToken: holdSecret(answer.access_token, expiresAt),
    tokenType: answer.token_type,
    expiresAt: new Date(expiresAt),
    credentialId: "",
    credentialExpiresAt: null,
    scope: "",
    approveRequest: null,
    path: answer.envoy_path,
    pathPlace: answer.envoy_path_place ?? null,
    pathProblem: answer.envoy_path_problem ?? "",
    listDiffers: knownListParts(answer.envoy_list_differs ?? ""),
    authority: decodeSignInAuthority(text) ?? null,
  };
}

function readRefusal(status: number, text: string, afterMs: number | undefined): Reading {
  const parsed = Refusal.safeParse(jsonOf(text));
  const { code, error = "" } = parsed.success ? parsed.data : { code: "" };
  if (status >= 500 || status === 408 || status === 429)
    return { kind: "later", why: `HTTP ${status}${code === "" ? "" : ` ${code}`}`, afterMs };
  const words = Object.hasOwn(STOPS, code) ? STOPS[code] : undefined;
  if (words !== undefined) return { kind: "stop", code, words };
  if (status === 404 || status === 405) return { kind: "stop", code, words: NO_ROUTE };
  const said = scrub(error).slice(0, SAID_MAX);
  return {
    kind: "stop",
    code,
    words:
      code === ""
        ? `The address of Dispatch answered HTTP ${status}, which is no answer of Dispatch. Check the address`
        : `Dispatch refused this session a token for Envoy with HTTP ${status}${said === "" ? "" : `: ${said}`}`,
  };
}

function until<T>(result: Promise<T>, signal: AbortSignal | undefined): Promise<T> {
  if (signal === undefined) return result;
  const { promise, resolve, reject } = Promise.withResolvers<T>();
  const abort = () => reject(signal.reason);
  if (signal.aborted) abort();
  else signal.addEventListener("abort", abort, { once: true });
  result.then(resolve, reject).finally(() => signal.removeEventListener("abort", abort));
  return promise;
}

/**
 * The tokens for the Envoy hub of a session that holds one of Dispatch's agent tokens. Dispatch gives
 * them for that token and a proof of the session's key. There is no refresh: the next token takes the
 * same request with a new proof, and one request runs at a time whoever waits for it.
 */
export function agentHubTokens(options: AgentHubTokenOptions): NatsTokenFunctions {
  const { agentToken, key, life, say, session } = options;
  const { fetchImpl = fetch, now = Date.now } = options;
  const wait = options.wait ?? ((ms, signal) => sleep(ms, signal, true));
  const base = options.dispatchUrl.replace(/\/+$/, "");
  const url = `${base}/api/v2/agents/${encodeURIComponent(session)}/envoy-tokens`;
  let held: NatsToken | undefined;
  let asking: Promise<NatsToken> | undefined;
  let refusal: HubTokenRefusedError | undefined;

  const request = async (): Promise<Reading> => {
    const signal = AbortSignal.any([life, AbortSignal.timeout(REQUEST_MS)]);
    const proof = await key.proof({ method: "POST", url, accessToken: agentToken });
    let response: Response;
    let text: string;
    try {
      response = await fetchImpl(url, {
        method: "POST",
        headers: {
          Accept: "application/json",
          Authorization: `Bearer ${agentToken}`,
          DPoP: proof,
          ...(options.userAgent === undefined ? {} : { "User-Agent": options.userAgent }),
        },
        redirect: "manual",
        signal,
      });
      text = await response.text();
    } catch {
      life.throwIfAborted();
      return { kind: "later", why: "no answer" };
    }
    const { status } = response;
    if (status === 201) {
      const token = readToken(text, now());
      if (token !== undefined) return { kind: "token", token };
      const words = "Dispatch gave a token that this program cannot read. Update this program";
      return { kind: "stop", code: "", words };
    }
    return readRefusal(status, text, askedWait(response));
  };

  const ask = async (): Promise<NatsToken> => {
    const repeated = new Set<string>();
    let failures = 0;
    for (;;) {
      life.throwIfAborted();
      const reading = await request();
      if (reading.kind === "token") {
        const { token } = reading;
        if (failures > 0) say("Dispatch gives tokens for Envoy again.");
        held = {
          token,
          key,
          session,
          renewsAt: renewalAt(token.expiresAt.getTime(), now()),
        };
        return held;
      }
      if (reading.kind === "stop") {
        const { code, words } = reading;
        const mayPass = code === PROOF_INVALID || code === NOT_VISIBLE;
        if (mayPass && !repeated.has(code)) {
          repeated.add(code);
          if (code === NOT_VISIBLE) await wait(FIRST_WAIT_MS, life);
          continue;
        }
        refusal = new HubTokenRefusedError(words, code);
        options.refused(refusal);
        throw refusal;
      }
      failures += 1;
      if (failures === 1)
        say(
          `Dispatch gives no token for Envoy now (${reading.why}). This command asks again by itself.`
        );
      const step = Math.min(FIRST_WAIT_MS * 2 ** (failures - 1), LAST_WAIT_MS);
      await wait(reading.afterMs ?? step, life);
    }
  };

  return {
    trade: (signal) => {
      if (refusal !== undefined) return Promise.reject(refusal);
      if (held !== undefined && (held.renewsAt ?? 0) > now()) return Promise.resolve(held);
      asking ??= ask().finally(() => {
        asking = undefined;
      });
      return until(asking, signal);
    },
    held: (name) =>
      held !== undefined && name === session && held.token.expiresAt.getTime() > now()
        ? held
        : undefined,
    drop: ({ token }) => {
      if (held?.token.accessToken === token.accessToken) held = undefined;
    },
  };
}
