import { holdSecret, holdUrlUserinfo } from "@legion/contracts/held-secrets";
import { errorClass, urlForText } from "@legion/contracts/log-text";
import {
  allowInsecureRequests,
  ClientSecretPost,
  Configuration,
  type CustomFetch,
  customFetch,
  discovery,
  ResponseBodyError,
  refreshTokenGrant,
  type ServerMetadata,
  type TokenEndpointResponse,
} from "openid-client";
import { requestInit, statusOf } from "./broker-request";
import { endsGrant } from "./oauth-refusal";
import { REFUSAL_TEXT_WITHHELD, shownOAuthCode } from "./refusal-text";
import {
  personNamed,
  SIGNIN_COMMAND,
  SIGNIN_ISSUER_VAR,
  type SignInFlow,
  type SignInRecord,
  signInNamed,
} from "./signins";
import type { SubjectToken, TokenSource } from "./source";
import { SignInEndedError } from "./token-errors";
import { SUBJECT_TOKEN_TYPE_PERSON } from "./wire";

const ISSUER_TIMEOUT_SECONDS = 30;

export interface PersonIdentityOptions {
  readonly fetch?: typeof fetch | undefined;
}

function issuerSaid(error: unknown): string {
  if (error instanceof ResponseBodyError) {
    const shown = shownOAuthCode(error.error);
    const code = shown === "" ? "" : ` ${shown}`;
    const withheld = (error.error_description ?? "") === "" ? "" : `: ${REFUSAL_TEXT_WITHHELD}`;
    return `HTTP ${error.status}${code}${withheld}`;
  }
  let said = errorClass(error);
  const cause = error instanceof Error ? error.cause : undefined;
  if (cause instanceof Error) said += `: ${errorClass(cause)}`;
  const status = statusOf(error);
  return status === 0 ? said : `HTTP ${status}: ${said}`;
}

export function personIdentity(
  record: SignInRecord,
  flow: SignInFlow,
  options: PersonIdentityOptions = {}
): TokenSource {
  const { person, refresh_token: refreshToken, client_id: clientId } = record;
  holdSecret(refreshToken);
  holdSecret(flow.clientSecret);
  if (clientId !== "" && clientId !== flow.clientId) {
    throw new Error(
      `${personNamed(person)} signed in with another client than this machine now has (${clientId}), so their sign-in cannot be renewed; run: ${SIGNIN_COMMAND}`
    );
  }
  const send = options.fetch ?? fetch;
  const insecure = holdUrlUserinfo(flow.issuer).startsWith("http:");
  const issuer = urlForText(flow.issuer, SIGNIN_ISSUER_VAR);
  let discovered: Promise<ServerMetadata> | null = null;

  const through =
    (signal: AbortSignal | undefined): CustomFetch =>
    (url, init) =>
      send(url, requestInit(init, signal, init.headers));

  const discover = async (signal: AbortSignal | undefined): Promise<ServerMetadata> => {
    try {
      const config = await discovery(new URL(flow.issuer), flow.clientId, undefined, undefined, {
        [customFetch]: through(signal),
        timeout: ISSUER_TIMEOUT_SECONDS,
        ...(insecure ? { execute: [allowInsecureRequests] } : {}),
      });
      return config.serverMetadata();
    } catch (error) {
      throw new Error(`read the sign-in issuer ${issuer}: ${issuerSaid(error)}`);
    }
  };

  return {
    async read(signal?: AbortSignal): Promise<SubjectToken> {
      discovered ??= discover(signal);
      const discovering = discovered;
      let metadata: ServerMetadata;
      try {
        metadata = await discovering;
      } catch (error) {
        if (discovered === discovering) discovered = null;
        throw error;
      }
      let answered: TokenEndpointResponse;
      try {
        const config = new Configuration(
          metadata,
          flow.clientId,
          undefined,
          ClientSecretPost(flow.clientSecret)
        );
        if (insecure) allowInsecureRequests(config);
        config.timeout = ISSUER_TIMEOUT_SECONDS;
        config[customFetch] = through(signal);
        answered = await refreshTokenGrant(config, refreshToken);
      } catch (error) {
        if (endsGrant(error)) {
          throw new SignInEndedError(issuer, person);
        }
        throw new Error(`renew ${signInNamed(person)} at ${issuer}: ${issuerSaid(error)}`);
      }
      const idToken = answered.id_token ?? "";
      if (idToken === "") {
        throw new Error(
          `${issuer} answered no id_token: the sign-in asked for the "openid" scope and must be answered one`
        );
      }
      return { token: idToken, tokenType: SUBJECT_TOKEN_TYPE_PERSON };
    },
    describe: () => `${signInNamed(person)} on this machine`,
    person,
  };
}
