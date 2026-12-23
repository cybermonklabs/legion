import { holdUrlUserinfo } from "@legion/contracts/held-secrets";
import { errorClass, requestForText, urlForText } from "@legion/contracts/log-text";
import { answerText } from "./answer-text";
import { messageOf } from "./error-text";
import type { SubjectToken, TokenSource } from "./source";
import {
  GRANT_TYPE_TOKEN_EXCHANGE,
  SUBJECT_TOKEN_TYPE_GOOGLE,
  SUBJECT_TOKEN_TYPE_KUBERNETES,
} from "./wire";

export const DEFAULT_SECURITY_TOKEN_SERVICE_URL = "https://sts.googleapis.com/v1/token";

export const DEFAULT_IAM_CREDENTIALS_URL = "https://iamcredentials.googleapis.com";

const REQUESTED_TOKEN_TYPE = "urn:ietf:params:oauth:token-type:access_token";

const SCOPE = "https://www.googleapis.com/auth/cloud-platform";

const SUBJECT_TOKEN_TYPE_JWT = "urn:ietf:params:oauth:token-type:jwt";

const POOL_TIMEOUT_MS = 20_000;

const STS_SETTING = "securityTokenServiceUrl";
const IAM_SETTING = "iamCredentialsUrl";

export interface PoolIdentityOptions {
  readonly subject: TokenSource;
  readonly audience: string;
  readonly serviceAccount: string;
  readonly tokenAudience: string;
  readonly securityTokenServiceUrl?: string | undefined;
  readonly iamCredentialsUrl?: string | undefined;
  readonly fetch?: typeof fetch | undefined;
}

function poolSubjectTokenType(brokerType: string): string {
  return brokerType === SUBJECT_TOKEN_TYPE_KUBERNETES ? SUBJECT_TOKEN_TYPE_JWT : brokerType;
}

function pathEscape(segment: string): string {
  return encodeURIComponent(segment)
    .replace(/[!'()*]/g, (c) => `%${c.charCodeAt(0).toString(16).toUpperCase()}`)
    .replace(/%(?:24|26|2B|3A|3D|40)/g, decodeURIComponent);
}

const GOOGLE_ERROR_CODE = /^[A-Za-z_]{1,64}$/;

function googleErrorCode(text: string): string {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    return "";
  }
  const error =
    typeof parsed === "object" && parsed !== null
      ? (parsed as { error?: unknown }).error
      : undefined;
  const code =
    typeof error === "string"
      ? error
      : typeof error === "object" && error !== null
        ? (error as { status?: unknown }).status
        : undefined;
  return typeof code === "string" && GOOGLE_ERROR_CODE.test(code) ? ` ${code}` : "";
}

export function poolIdentity(options: PoolIdentityOptions): TokenSource {
  const securityTokenService = holdUrlUserinfo(
    options.securityTokenServiceUrl ?? DEFAULT_SECURITY_TOKEN_SERVICE_URL
  );
  holdUrlUserinfo(options.iamCredentialsUrl ?? DEFAULT_IAM_CREDENTIALS_URL);
  const iamCredentials = (options.iamCredentialsUrl ?? DEFAULT_IAM_CREDENTIALS_URL).replace(
    /\/$/,
    ""
  );
  const account = pathEscape(options.serviceAccount);
  const mintEndpoint = `${iamCredentials}/v1/projects/-/serviceAccounts/${account}:generateIdToken`;
  const securityTokenServiceShown = urlForText(securityTokenService, STS_SETTING);
  const mintEndpointShown = requestForText(iamCredentials, mintEndpoint, IAM_SETTING);
  const send = options.fetch ?? fetch;

  const call = async (
    endpoint: string,
    bearer: string,
    body: Record<string, unknown>,
    member: string,
    signal: AbortSignal | undefined
  ): Promise<string> => {
    const signals = [AbortSignal.timeout(POOL_TIMEOUT_MS), signal].filter(
      (one) => one !== undefined
    );
    let answer: Response;
    let text: string;
    try {
      answer = await send(endpoint, {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          ...(bearer === "" ? {} : { Authorization: `Bearer ${bearer}` }),
        },
        body: JSON.stringify(body),
        signal: AbortSignal.any(signals),
        redirect: "manual",
      });
      text = await answerText(answer);
    } catch (error) {
      throw new Error(`no answer: ${errorClass(error)}`);
    }
    if (answer.status < 200 || answer.status > 299) {
      throw new Error(`HTTP ${answer.status}${googleErrorCode(text)}`);
    }
    let parsed: unknown;
    try {
      parsed = JSON.parse(text);
    } catch {
      throw new Error(`HTTP ${answer.status}: the answer is not JSON`);
    }
    const value =
      typeof parsed === "object" && parsed !== null
        ? (parsed as Record<string, unknown>)[member]
        : undefined;
    return typeof value === "string" ? value : "";
  };

  const federate = async (subject: SubjectToken, signal: AbortSignal | undefined) => {
    let federated: string;
    try {
      federated = await call(
        securityTokenService,
        "",
        {
          audience: options.audience,
          grantType: GRANT_TYPE_TOKEN_EXCHANGE,
          requestedTokenType: REQUESTED_TOKEN_TYPE,
          scope: SCOPE,
          subjectTokenType: poolSubjectTokenType(subject.tokenType),
          subjectToken: subject.token,
        },
        "access_token",
        signal
      );
    } catch (error) {
      throw new Error(
        `trade this machine's credential at the security token service ${securityTokenServiceShown}: ${messageOf(error)}`
      );
    }
    if (federated === "") {
      throw new Error(
        `the security token service ${securityTokenServiceShown} answered no access_token`
      );
    }
    return federated;
  };

  const generateIdToken = async (federated: string, signal: AbortSignal | undefined) => {
    let token: string;
    try {
      token = await call(
        mintEndpoint,
        federated,
        { audience: options.tokenAudience, includeEmail: true },
        "token",
        signal
      );
    } catch (error) {
      throw new Error(
        `mint this machine's identity token at ${mintEndpointShown}: ${messageOf(error)}`
      );
    }
    if (token === "") throw new Error(`generateIdToken at ${mintEndpointShown} answered no token`);
    return token;
  };

  return {
    async read(signal?: AbortSignal): Promise<SubjectToken> {
      let subject: SubjectToken;
      try {
        subject = await options.subject.read(signal);
      } catch (error) {
        throw new Error(
          `read the credential the workload identity pool federates: ${messageOf(error)}`,
          { cause: error }
        );
      }
      const federated = await federate(subject, signal);
      return {
        token: await generateIdToken(federated, signal),
        tokenType: SUBJECT_TOKEN_TYPE_GOOGLE,
      };
    },
    describe: () =>
      `a Google identity token for ${options.tokenAudience} minted through the workload identity pool ${options.audience} as ${options.serviceAccount}`,
  };
}
