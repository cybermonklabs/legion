import { holdSecret, holdUrlUserinfo } from "@legion/contracts/held-secrets";
import { errorClass, isCleanUrl } from "@legion/contracts/log-text";
import { answerText } from "./answer-text";
import { LOOPBACK_HOST } from "./loopback";
import { MACHINE_AUDIENCE_VAR } from "./machine-audience";
import type { SubjectToken, TokenSource } from "./source";
import { SUBJECT_TOKEN_TYPE_GITHUB } from "./wire";

export const ACTIONS_ID_TOKEN_REQUEST_URL_VAR = "ACTIONS_ID_TOKEN_REQUEST_URL";

export const ACTIONS_ID_TOKEN_REQUEST_TOKEN_VAR = "ACTIONS_ID_TOKEN_REQUEST_TOKEN";

const TIMEOUT_MS = 20_000;

const ASKING = `ask GitHub for this run's OIDC token at the URL ${ACTIONS_ID_TOKEN_REQUEST_URL_VAR} names`;

const NOT_HTTPS = `${ACTIONS_ID_TOKEN_REQUEST_URL_VAR} is not an https URL: the request token is sent there, so it takes https, or http to 127.0.0.1, ::1 or localhost`;

export interface GitHubActionsIdentityOptions {
  readonly requestUrl: string;
  readonly requestToken: string;
  readonly audience: string;
  readonly fetch?: typeof fetch | undefined;
}

function requestEndpoint(requestUrl: string, audience: string): string {
  let endpoint: URL;
  try {
    endpoint = new URL(requestUrl);
  } catch {
    throw new Error(NOT_HTTPS);
  }
  const loopback = endpoint.protocol === "http:" && LOOPBACK_HOST.test(endpoint.hostname);
  if (endpoint.protocol !== "https:" && !loopback) throw new Error(NOT_HTTPS);
  endpoint.searchParams.set("audience", audience);
  return endpoint.href;
}

export function githubActionsIdentity(options: GitHubActionsIdentityOptions): TokenSource {
  holdSecret(options.requestToken);
  holdUrlUserinfo(options.requestUrl);
  const send = options.fetch ?? fetch;
  return {
    async read(signal?: AbortSignal): Promise<SubjectToken> {
      const endpoint = requestEndpoint(options.requestUrl, options.audience);
      const signals = [AbortSignal.timeout(TIMEOUT_MS), signal].filter((one) => one !== undefined);
      let answer: Response;
      try {
        answer = await send(endpoint, {
          method: "GET",
          headers: { Authorization: `bearer ${options.requestToken}` },
          signal: AbortSignal.any(signals),
          redirect: "manual",
        });
      } catch (error) {
        throw new Error(`${ASKING}: no answer: ${errorClass(error)}`);
      }
      if (answer.status < 200 || answer.status > 299) {
        await answer.body?.cancel().catch(() => undefined);
        throw new Error(`${ASKING}: HTTP ${answer.status}`);
      }
      let text: string;
      try {
        text = await answerText(answer);
      } catch (error) {
        throw new Error(`${ASKING}: no answer: ${errorClass(error)}`);
      }
      let parsed: unknown;
      try {
        parsed = JSON.parse(text);
      } catch {
        throw new Error(`${ASKING}: HTTP ${answer.status}: the answer is not JSON`);
      }
      const value =
        typeof parsed === "object" && parsed !== null && "value" in parsed
          ? parsed.value
          : undefined;
      if (typeof value !== "string" || value === "") {
        throw new Error(`${ASKING}: the answer holds no value`);
      }
      return { token: value, tokenType: SUBJECT_TOKEN_TYPE_GITHUB };
    },
    describe: () => {
      const audience = isCleanUrl(options.audience)
        ? `${options.audience} (${MACHINE_AUDIENCE_VAR})`
        : `the audience ${MACHINE_AUDIENCE_VAR} names`;
      return `this GitHub Actions run's OIDC token for ${audience}, asked for at the URL ${ACTIONS_ID_TOKEN_REQUEST_URL_VAR} names with the token ${ACTIONS_ID_TOKEN_REQUEST_TOKEN_VAR} names`;
    },
  };
}
