import {
  BROKER_URL_VAR,
  IDENTITY_VAR,
  type PathTrade,
  type ReadTrade,
  usesTokenFile,
} from "@legion/cipher-client/environment";
import { isCleanUrl } from "@legion/contracts/log-text";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import { AIRLOCK_RESULTS_VAR, airlockCredential } from "./airlock-credential";
import {
  type BearerSource,
  bearerCredential,
  bearerSource,
  type FileBearer,
  fileBearer,
  type RequestCredential,
} from "./bearer";
import {
  type BrokerRoute,
  type BrokerSessionName,
  brokerCredential,
  brokerRouteConfigured,
  brokerTradesDeviceLogin,
} from "./broker-credential";
import {
  type CheckoutEnvoyConfig,
  type CommandMode,
  type EnvoyConfig,
  type EnvoyConfigEnvironment,
  httpUrl,
  missingConfigNotice,
  nonEmpty,
  offWithError,
  offWithNotice,
  type ReadEnvoyConfig,
  type SectionOff,
} from "./envoy-config";
import { messageFor } from "./errors";
import {
  DPOP_KEY_FILE_VAR,
  fileTokenCredential,
  TOKEN_FILE_VAR,
  type TokenFiles,
} from "./file-token-credential";
import { sendable } from "./secret-file";

const DEFAULT_SERVER_URL = "http://localhost:8766";

export type DispatchEnvironment = EnvoyConfigEnvironment & {
  readonly DISPATCH_TOKEN?: string | undefined;
  readonly DISPATCH_TOKEN_FILE?: string | undefined;
  readonly DISPATCH_TOKEN_BROKER?: string | undefined;
  readonly DISPATCH_TOKEN_BROKER_READ?: string | undefined;
  readonly DISPATCH_TOKEN_BROKER_AS_OF?: string | undefined;
  readonly DISPATCH_PUBLIC_URL?: string | undefined;
  readonly [AIRLOCK_RESULTS_VAR]?: string | undefined;
  readonly DISPATCH_BROKER_TOKEN_FILE?: string | undefined;
  readonly DISPATCH_BROKER_DPOP_KEY_FILE?: string | undefined;
};

export interface ActiveDispatchConfig {
  readonly enabled: true;
  readonly url: string;
  readonly credential: RequestCredential;
  readonly broker?: { readonly deviceLogin: boolean };
  readonly publicUrl?: string;
  readonly linkNotice?: string;
}

export type DispatchConfigResolution = ActiveDispatchConfig | SectionOff;

type ValidCheckout = Extract<CheckoutEnvoyConfig, { readonly kind: "valid" }>;

function checkoutPair(checkout: ValidCheckout, serverUrl: string): BearerSource {
  const { token } = checkout.dispatch;
  if (token === undefined) {
    throw new Error(
      `${checkout.path}: dispatch.serverUrl requires dispatch.token in the same file`
    );
  }
  return {
    kind: "file",
    token,
    field: "dispatch.token",
    path: checkout.path,
    server: serverUrl,
    checkout: true,
  };
}

function writtenToken(
  config: ReadEnvoyConfig,
  checkout: ValidCheckout | null
): FileBearer | undefined {
  if (checkout?.dispatch.token !== undefined) {
    throw new Error(
      `${checkout.path}: dispatch.token requires dispatch.serverUrl in the same file`
    );
  }
  const own = config.dispatch;
  if (own.token === undefined) return undefined;
  const server = own.serverUrl ?? DEFAULT_SERVER_URL;
  return {
    token: own.token,
    field: "dispatch.token",
    path: config.path,
    server,
    checkout: false,
  };
}

export function lostDispatchUrlNotice(
  env: DispatchEnvironment,
  config: ReadEnvoyConfig
): string | undefined {
  if (nonEmpty(env.DISPATCH_TOKEN_FILE) === undefined) return undefined;
  const link = config.missing?.link ?? null;
  const old = config.missing?.oldUserFileNotice;
  return [
    "DISPATCH_TOKEN_FILE is set and DISPATCH_URL is not, so Dispatch is off: this shell lost the DISPATCH_URL it started with. Export DISPATCH_URL again, set to the Dispatch server that token is for",
    ...(link === null ? [] : [`${config.path} is a link to ${link}, which does not exist`]),
    ...(old === undefined ? [] : [old]),
  ].join("; ");
}

export async function dispatchSettings(
  env: DispatchEnvironment,
  config: EnvoyConfig,
  options: {
    readonly commands?: CommandMode | (() => CommandMode) | undefined;
    readonly session?: BrokerSessionName | undefined;
    readonly tokenFiles?: boolean | undefined;
    readonly path?: PathTrade | undefined;
    readonly brokerFirst?: boolean | undefined;
  } = {}
): Promise<DispatchConfigResolution> {
  const target = await dispatchTarget(env, config, options.tokenFiles === true, {
    brokerFirst: options.brokerFirst === true,
  });
  if (!target.enabled) return target;
  const { url, urlSetting, source } = target;
  let credential: RequestCredential;
  try {
    if (source.kind === "broker") {
      const { read } = source;
      const path = read === undefined ? options.path : undefined;
      credential = brokerCredential(env, options.session, read, path);
    } else if (source.kind === "files")
      credential = fileTokenCredential(source, url, source.proofOrigin);
    else {
      credential = bearerCredential(
        source.kind === "variable"
          ? source.token
          : await fileBearer(source, url, "DISPATCH", env, options.commands)
      );
    }
  } catch (error) {
    return offWithError(messageFor(error));
  }
  const publicSetting = publicUrlSetting(env);
  if (publicSetting !== undefined && "enabled" in publicSetting) return publicSetting;
  const publicUrl = publicSetting?.written;
  const base = publicUrl === undefined ? url : withoutTrailingSlashes(publicUrl);
  const linkNotice = linkNoticeFor(
    base,
    publicUrl === undefined ? urlSetting : "DISPATCH_PUBLIC_URL"
  );
  return {
    enabled: true,
    url,
    credential,
    ...(source.kind === "broker" ? { broker: { deviceLogin: brokerTradesDeviceLogin(env) } } : {}),
    ...(publicUrl === undefined ? {} : { publicUrl: withoutTrailingSlashes(publicUrl) }),
    ...(linkNotice === undefined ? {} : { linkNotice }),
  };
}

export async function dispatchUrl(
  env: DispatchEnvironment,
  config: EnvoyConfig
): Promise<string | undefined> {
  const target = await dispatchTarget(env, config);
  return target.enabled ? target.url : undefined;
}

export function ownIdentityDispatch(env: DispatchEnvironment): DispatchConfigResolution {
  const url = nonEmpty(env.DISPATCH_URL);
  if (url === undefined) {
    return offWithError(
      "DISPATCH_URL is not set: a CI job's write reads Dispatch's server from it alone"
    );
  }
  if (httpUrl(url) === undefined) return offWithError("DISPATCH_URL must be an http or https URL");
  const placeholder = nonEmpty(env[AIRLOCK_RESULTS_VAR]);
  if (placeholder === undefined) {
    return offWithError(
      `dispatch result --project runs under \`agent-secrets result-grant -- …\`, which gives it ${AIRLOCK_RESULTS_VAR}; this environment holds none, so nothing was sent`
    );
  }
  if (!sendable(placeholder)) {
    return offWithError(
      `${AIRLOCK_RESULTS_VAR} holds white space or a control character, so it is no placeholder \`agent-secrets result-grant\` gives, and nothing was sent`
    );
  }
  return {
    enabled: true,
    url: withoutTrailingSlashes(url),
    credential: airlockCredential(placeholder),
  };
}

type TokenSource =
  | Exclude<BearerSource, { readonly kind: "none" }>
  | { readonly kind: "broker"; readonly read: ReadTrade | undefined }
  | ({ readonly kind: "files"; readonly proofOrigin?: string } & TokenFiles);

interface DispatchTarget {
  readonly enabled: true;
  readonly url: string;
  readonly urlSetting: string;
  readonly source: TokenSource;
}

const BESIDE_TOKEN_FILES = [
  "DISPATCH_TOKEN_BROKER",
  "DISPATCH_TOKEN_BROKER_READ",
  "DISPATCH_TOKEN_BROKER_AS_OF",
  "DISPATCH_TOKEN",
  "DISPATCH_TOKEN_FILE",
  BROKER_URL_VAR,
  IDENTITY_VAR,
] as const;

export function tokenFilesSet(env: DispatchEnvironment): string | undefined {
  const set = [
    ...(nonEmpty(env.DISPATCH_BROKER_TOKEN_FILE) === undefined ? [] : [TOKEN_FILE_VAR]),
    ...(nonEmpty(env.DISPATCH_BROKER_DPOP_KEY_FILE) === undefined ? [] : [DPOP_KEY_FILE_VAR]),
  ];
  if (set.length === 0) return undefined;
  return `${set.join(" and ")} ${set.length === 1 ? "is" : "are"} set`;
}

export function settingsBesideTokenFiles(env: DispatchEnvironment): readonly string[] {
  return BESIDE_TOKEN_FILES.filter((name) => nonEmpty(env[name]) !== undefined).map(
    (name) => `${name} is set`
  );
}

function publicUrlSetting(
  env: DispatchEnvironment
): { readonly written: string; readonly parsed: URL } | SectionOff | undefined {
  const written = nonEmpty(env.DISPATCH_PUBLIC_URL);
  if (written === undefined) return undefined;
  const parsed = httpUrl(written);
  if (parsed === undefined || parsed.port === "0") {
    return offWithError("DISPATCH_PUBLIC_URL must be an http or https URL");
  }
  return { written, parsed };
}

const SERVICE_NAME_SUFFIX = ".svc.cluster.local";

function tokenFilesTarget(
  env: DispatchEnvironment,
  config: ReadEnvoyConfig,
  taken: boolean
): SectionOff | DispatchTarget | undefined {
  const set = tokenFilesSet(env);
  if (set === undefined) return undefined;
  if (!taken) {
    return offWithError(
      `${set}, and only the dispatch command reads the token files: Dispatch is off here rather than written with another credential beside them`
    );
  }
  const tokenFile = nonEmpty(env.DISPATCH_BROKER_TOKEN_FILE);
  const keyFile = nonEmpty(env.DISPATCH_BROKER_DPOP_KEY_FILE);
  const explicitUrl = nonEmpty(env.DISPATCH_URL);
  const { checkout } = config;
  const problems = [
    ...(tokenFile === undefined ? [`${TOKEN_FILE_VAR} is not set`] : []),
    ...(keyFile === undefined ? [`${DPOP_KEY_FILE_VAR} is not set`] : []),
    ...(explicitUrl === undefined ? ["DISPATCH_URL is not set"] : []),
    ...settingsBesideTokenFiles(env),
    ...(config.dispatch.token === undefined ? [] : [`dispatch.token is set in ${config.path}`]),
    ...(checkout?.kind === "valid" && checkout.dispatch.token !== undefined
      ? [`dispatch.token is set in ${checkout.path}`]
      : []),
    ...(checkout?.kind === "invalid"
      ? [`${checkout.error}, so whether it sets dispatch.token cannot be told`]
      : []),
  ];
  if (
    problems.length > 0 ||
    tokenFile === undefined ||
    keyFile === undefined ||
    explicitUrl === undefined
  ) {
    return offWithError(
      `${TOKEN_FILE_VAR} and ${DPOP_KEY_FILE_VAR} go together, with DISPATCH_URL, as the dispatch command's only Dispatch credential: ${problems.join("; ")}`
    );
  }
  if (config.dispatch.enabled === false) {
    return offWithNotice(`${config.path} sets dispatch.enabled to false: Dispatch is off`);
  }
  const parsed = httpUrl(explicitUrl);
  if (parsed === undefined) {
    return offWithError("DISPATCH_URL must be an http or https URL");
  }
  const publicSetting = publicUrlSetting(env);
  if (publicSetting !== undefined && "enabled" in publicSetting) return publicSetting;
  const publicOrigin = publicSetting?.parsed.origin;
  let proofOrigin: string | undefined;
  if (publicOrigin !== undefined && parsed.origin !== publicOrigin) {
    if (!parsed.hostname.endsWith(SERVICE_NAME_SUFFIX)) {
      return offWithError(
        `DISPATCH_URL is neither on DISPATCH_PUBLIC_URL's origin nor at a Kubernetes Service name (a host that ends in ${SERVICE_NAME_SUFFIX}), and beside the token files it must be one of the two: each proof the token files sign names DISPATCH_PUBLIC_URL's origin, and the dispatch command sends such a proof to that origin or to a Service name alone, never to another server`
      );
    }
    proofOrigin = publicOrigin;
  }
  return {
    enabled: true,
    url: withoutTrailingSlashes(explicitUrl),
    urlSetting: "DISPATCH_URL",
    source: {
      kind: "files",
      tokenFile,
      keyFile,
      ...(proofOrigin === undefined ? {} : { proofOrigin }),
    },
  };
}

function brokerRouteForced(env: DispatchEnvironment): boolean | SectionOff {
  const written = (env.DISPATCH_TOKEN_BROKER ?? "").trim();
  if (written === "") return false;
  if (written === "1") return true;
  return offWithError(
    "DISPATCH_TOKEN_BROKER takes 1: set it to 1 where this session's Dispatch credential is traded at the secrets broker (the person signed in on this machine, else the machine's own identity), and leave it unset where a bearer is read as usual"
  );
}

const CUT_FORM =
  /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,6}))?(?:Z|([+-])(\d{2}):(\d{2}))$/;

const ZERO_TIME = Date.parse("0001-01-01T00:00:00.000Z");

export function isCut(text: string): boolean {
  const parts = CUT_FORM.exec(text);
  if (parts === null) return false;
  const [year = 0, month = 0, day = 0, hour = 0, minute = 0, second = 0] = parts
    .slice(1, 7)
    .map((part) => Number(part ?? "0"));
  const [zoneHour = 0, zoneMinute = 0] = parts.slice(9, 11).map((part) => Number(part ?? "0"));
  const daysInMonth = new Date(Date.UTC(year, month, 0)).getUTCDate();
  const exists =
    month >= 1 &&
    month <= 12 &&
    day >= 1 &&
    day <= daysInMonth &&
    hour <= 23 &&
    minute <= 59 &&
    second <= 59 &&
    zoneHour <= 23 &&
    zoneMinute <= 59;
  if (!exists) return false;
  const offset = (parts[8] === "-" ? -1 : 1) * (zoneHour * 60 + zoneMinute);
  const instant = new Date(0);
  instant.setUTCFullYear(year, month - 1, day);
  instant.setUTCHours(hour, minute - offset, second, 0);
  return Number(parts[7] ?? "0") !== 0 || instant.getTime() !== ZERO_TIME;
}

function readTradeSetting(env: DispatchEnvironment): ReadTrade | undefined | SectionOff {
  const read = (env.DISPATCH_TOKEN_BROKER_READ ?? "").trim();
  const cut = (env.DISPATCH_TOKEN_BROKER_AS_OF ?? "").trim();
  if (read !== "" && read !== "1") {
    return offWithError(
      "DISPATCH_TOKEN_BROKER_READ takes 1: set it to 1 where this session's Dispatch credential is a broker token that only reads, and leave it unset where it writes"
    );
  }
  if (read === "") {
    if (cut === "") return undefined;
    return offWithError(
      "DISPATCH_TOKEN_BROKER_AS_OF names the cut a read-only token reads at, and goes only beside DISPATCH_TOKEN_BROKER_READ=1: set DISPATCH_TOKEN_BROKER_READ to 1 beside it, or unset DISPATCH_TOKEN_BROKER_AS_OF"
    );
  }
  if (cut === "") return {};
  if (!isCut(cut)) {
    return offWithError(
      "DISPATCH_TOKEN_BROKER_AS_OF is not an RFC 3339 time with at most six fractional digits and Z or a numeric offset, such as 1999-12-31T23:59:59Z"
    );
  }
  return { asOf: cut };
}

function brokerTraded(env: DispatchEnvironment): boolean {
  try {
    return brokerRouteConfigured(env).traded;
  } catch {
    return false;
  }
}

async function dispatchTarget(
  env: DispatchEnvironment,
  config: EnvoyConfig,
  tokenFiles = false,
  prefer: { readonly brokerFirst: boolean } = { brokerFirst: false }
): Promise<SectionOff | DispatchTarget> {
  if (config.kind === "failed") return offWithError(config.error);
  const files = tokenFilesTarget(env, config, tokenFiles);
  if (files !== undefined) return files;
  const brokerOnly = brokerRouteForced(env);
  if (typeof brokerOnly !== "boolean") return brokerOnly;
  const read = readTradeSetting(env);
  if (read !== undefined && "enabled" in read) return read;
  const forced = brokerOnly || read !== undefined || usesTokenFile(env);
  const explicitUrl = nonEmpty(env.DISPATCH_URL);
  const checkoutFile = explicitUrl === undefined ? config.checkout : null;
  if (checkoutFile?.kind === "invalid") return offWithError(checkoutFile.error);
  const checkout = checkoutFile?.kind === "valid" ? checkoutFile : null;
  const own = config.dispatch;
  if (own.enabled === false) {
    return offWithNotice(`${config.path} sets dispatch.enabled to false: Dispatch is off`);
  }
  if (checkout?.dispatch.enabled === false) {
    return offWithNotice(`${checkout.path} sets dispatch.enabled to false: Dispatch is off`);
  }
  const checkoutServer = checkout?.dispatch.serverUrl;
  const addressed =
    explicitUrl !== undefined ||
    checkoutServer !== undefined ||
    own.serverUrl !== undefined ||
    own.enabled === true;
  if (!addressed) {
    const lost = lostDispatchUrlNotice(env, config);
    if (lost !== undefined) return offWithNotice(lost);
    return offWithNotice(
      config.missing === null
        ? `${config.path} names no Dispatch server, and DISPATCH_URL is not set: Dispatch is off`
        : missingConfigNotice(config.path, config.missing, "Dispatch is off")
    );
  }
  if (explicitUrl !== undefined && httpUrl(explicitUrl) === undefined) {
    return offWithError("DISPATCH_URL must be an http or https URL");
  }

  const brokerFirst = prefer.brokerFirst && checkoutServer === undefined && brokerTraded(env);
  let source: BearerSource = { kind: "none" };
  if (!forced && !brokerFirst) {
    try {
      source =
        checkout !== null && checkoutServer !== undefined
          ? checkoutPair(checkout, checkoutServer)
          : await bearerSource(env, "DISPATCH", () => writtenToken(config, checkout));
    } catch (error) {
      return offWithError(messageFor(error));
    }
  }
  if (source.kind === "none") {
    let route: BrokerRoute;
    try {
      route = brokerRouteConfigured(env);
    } catch (error) {
      return offWithError(messageFor(error));
    }
    if (route.traded) {
      const brokered = withoutTrailingSlashes(explicitUrl ?? own.serverUrl ?? DEFAULT_SERVER_URL);
      const urlSetting =
        explicitUrl !== undefined
          ? "DISPATCH_URL"
          : own.serverUrl !== undefined
            ? `dispatch.serverUrl in ${config.path}`
            : DEFAULT_URL_SETTING;
      return { enabled: true, url: brokered, urlSetting, source: { kind: "broker", read } };
    }
    if (forced) {
      return offWithError(
        `${read === undefined ? "DISPATCH_TOKEN_BROKER" : "DISPATCH_TOKEN_BROKER_READ"} is set, so this session's Dispatch credential is traded at the secrets broker (the person signed in on this machine, else the machine's own identity), and ${route.gap}: Dispatch is off rather than written with whatever bearer this box holds`
      );
    }
    return offWithError(
      explicitUrl === undefined
        ? `${config.path}: dispatch is enabled and no token is: set dispatch.token, or DISPATCH_TOKEN or DISPATCH_TOKEN_FILE`
        : `DISPATCH_URL is set and no token is: set DISPATCH_TOKEN or DISPATCH_TOKEN_FILE, or dispatch.token in ${config.path}`
    );
  }
  const url = withoutTrailingSlashes(
    explicitUrl ?? (source.kind === "file" ? source.server : (own.serverUrl ?? DEFAULT_SERVER_URL))
  );
  const urlSetting =
    explicitUrl !== undefined
      ? "DISPATCH_URL"
      : source.kind === "file"
        ? `dispatch.serverUrl in ${source.path}`
        : own.serverUrl !== undefined
          ? `dispatch.serverUrl in ${config.path}`
          : DEFAULT_URL_SETTING;
  return { enabled: true, url, urlSetting, source };
}

const DEFAULT_URL_SETTING = "Dispatch's default URL";

function linkNoticeFor(linkBase: string, setting: string): string | undefined {
  if (isCleanUrl(linkBase)) return undefined;
  return `${setting} is not a plain http(s) URL (it carries user info, a query, a fragment, '%' or '\\'), so the links Dispatch commands print are dispatch:// references; set DISPATCH_PUBLIC_URL to a plain https URL for dashboard links`;
}

export function activeDispatchSettings(
  resolution: DispatchConfigResolution
): ActiveDispatchConfig | null {
  if (resolution.enabled) return resolution;
  if (resolution.error !== null) throw new Error(`dispatch config: ${resolution.error}`);
  return null;
}
