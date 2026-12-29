import { hostname } from "node:os";
import {
  type DeviceAuthorization,
  deviceLoginBroker,
  deviceLoginHost,
  finishDeviceLogin,
  startDeviceLogin,
} from "@legion/cipher-client/device-login";
import {
  DEVICE_LOGIN_FILE_NAMED,
  deviceLoginFile,
  deviceLoginPlace,
} from "@legion/cipher-client/device-login-file";
import {
  BROKER_URL_VAR,
  IDENTITY_DEVICE_LOGIN,
  IDENTITY_VAR,
} from "@legion/cipher-client/environment";
import { PERSON_VAR } from "@legion/cipher-client/signins";
import { isHttpUrl, urlForText } from "@legion/contracts/log-text";
import { settingsBesideTokenFiles, tokenFilesSet } from "../dispatch-config";
import { loginHelp } from "../dispatch-login-command";
import { messageFor } from "../errors";
import { OK, REFUSED, USAGE } from "./exit-codes";

export interface LoginIo {
  print(text: string): void;
  readonly fetchImpl?: typeof fetch | undefined;
  readonly sleep?: ((ms: number) => Promise<void>) | undefined;
}

type ParsedLogin =
  | { readonly kind: "help" }
  | {
      readonly kind: "login";
      readonly device: boolean;
      readonly dispatchScopes: readonly string[] | undefined;
      readonly person: string | undefined;
      readonly reason: string | undefined;
    }
  | { readonly kind: "refused"; readonly problem: string };

function parseLogin(argv: readonly string[]): ParsedLogin {
  let device = false;
  let person: string | undefined;
  let scope: string | undefined;
  let reason: string | undefined;
  for (let at = 0; at < argv.length; at += 1) {
    const word = argv[at] as string;
    if (word === "--help" || word === "-h") return { kind: "help" };
    if (word === "--device") {
      device = true;
    } else if (word === "--person") {
      const next = argv[at + 1];
      if (next === undefined) return { kind: "refused", problem: "--person needs an address" };
      person = next;
      at += 1;
    } else if (word.startsWith("--person=")) {
      person = word.slice("--person=".length);
    } else if (word === "--scope") {
      const next = argv[at + 1];
      if (next === undefined) return { kind: "refused", problem: "--scope needs a list" };
      scope = next;
      at += 1;
    } else if (word.startsWith("--scope=")) {
      scope = word.slice("--scope=".length);
    } else if (word === "--reason") {
      const next = argv[at + 1];
      if (next === undefined) return { kind: "refused", problem: "--reason needs text" };
      reason = next;
      at += 1;
    } else if (word.startsWith("--reason=")) {
      reason = word.slice("--reason=".length);
    } else {
      return { kind: "refused", problem: `unknown argument ${JSON.stringify(word)}` };
    }
  }
  if (scope === undefined) {
    return { kind: "login", device, dispatchScopes: undefined, person, reason };
  }
  const dispatchScopes = scope.trim() === "none" ? [] : scope.split(",").map((word) => word.trim());
  return { kind: "login", device, dispatchScopes, person, reason };
}

export async function loginCommand(
  argv: readonly string[],
  env: Readonly<Record<string, string>>,
  io: LoginIo
): Promise<number> {
  const refuse = (problem: string, code: number): number => {
    io.print(`dispatch login was not called: ${problem}`);
    return code;
  };
  const parsed = parseLogin(argv);
  if (parsed.kind === "help") {
    io.print(loginHelp());
    return OK;
  }
  const tokenFiles = tokenFilesSet(env);
  if (tokenFiles !== undefined) {
    const beside = settingsBesideTokenFiles(env);
    return refuse(
      `${tokenFiles}, and the token files are the dispatch command's only Dispatch credential, which trades nothing at the secrets broker; a device login asks the broker and keeps a login in a file, so it does not run beside them${beside.length === 0 ? "" : `: ${beside.join("; ")}`}. Run dispatch login in a shell that sets neither token file.`,
      USAGE
    );
  }
  if (parsed.kind === "refused")
    return refuse(`${parsed.problem}. Run dispatch login --help.`, USAGE);
  if (!parsed.device) {
    return refuse(
      "it logs a machine in with the broker's device grant alone, so --device is required. Run dispatch login --help.",
      USAGE
    );
  }
  const person = (parsed.person ?? env[PERSON_VAR] ?? "").trim();
  if (!person.includes("@")) {
    return refuse(
      `name the person who approves this machine, by the address they sign in to Dispatch with: --person <address>, or ${PERSON_VAR}.`,
      USAGE
    );
  }
  const brokerUrl = (env[BROKER_URL_VAR] ?? "").trim();
  if (!isHttpUrl(brokerUrl)) {
    return refuse(
      `${BROKER_URL_VAR} ${brokerUrl === "" ? "names no secrets broker" : "is not an http or https URL"}, so there is no broker to log this machine in at.`,
      USAGE
    );
  }
  let path: string;
  try {
    deviceLoginBroker(brokerUrl);
    path = deviceLoginFile(env);
    await deviceLoginPlace(path);
  } catch (error) {
    return refuse(messageFor(error), USAGE);
  }
  const host = deviceLoginHost(hostname());
  let started: DeviceAuthorization;
  try {
    started = await startDeviceLogin({
      brokerUrl,
      dispatchScopes: parsed.dispatchScopes,
      person,
      host,
      reason: parsed.reason,
      fetch: io.fetchImpl,
    });
  } catch (error) {
    if (error instanceof RangeError)
      return refuse(`${error.message}. Run dispatch login --help.`, USAGE);
    io.print(`dispatch login: ${messageFor(error)}`);
    return REFUSED;
  }
  try {
    const naming =
      parsed.reason === undefined ? host : `${JSON.stringify(parsed.reason)} on ${host}`;
    io.print(
      [
        `dispatch login: for ${person} to approve ${started.describe} (${naming}) through the secrets broker at ${urlForText(started.brokerUrl, BROKER_URL_VAR)}:`,
        `  open ${started.verificationUriComplete ?? started.verificationUri}`,
        `  and enter the code ${started.userCode}`,
        `dispatch login: the code is good until ${started.expiresAt.toISOString()}; waiting for the approval.`,
      ].join("\n")
    );
    const login = await finishDeviceLogin(started, { path, fetch: io.fetchImpl, sleep: io.sleep });
    const lines = [
      `dispatch login: approved. ${started.describe.charAt(0).toUpperCase()}${started.describe.slice(1)} is kept in ${DEVICE_LOGIN_FILE_NAMED}; its launcher credential ${login.credentialId} lasts until ${login.expiresAt.toISOString()}, and each refresh moves that on.`,
    ];
    if (login.dispatchScopes !== null) {
      lines.push(
        `dispatch login: approved Dispatch scopes: ${login.dispatchScopes.join(", ") || "none"}.`
      );
    }
    if (login.lockLeft !== "") {
      lines.push(`dispatch login: the login is kept, but ${login.lockLeft}.`);
    }
    if (login.replaced !== "" && login.replaced !== login.credentialId) {
      lines.push(
        `dispatch login: the earlier login of this machine, launcher credential ${login.replaced}, stays live until it lapses or is revoked, and a copy of its file still works; revoke it in Machine logins on ${started.verificationUri}.`
      );
    }
    if ((env[IDENTITY_VAR] ?? "").trim() !== IDENTITY_DEVICE_LOGIN) {
      lines.push(
        `dispatch login: set ${IDENTITY_VAR}=${IDENTITY_DEVICE_LOGIN} in the environment of this machine's sessions, so they trade this login.`
      );
    }
    io.print(lines.join("\n"));
    return OK;
  } catch (error) {
    io.print(`dispatch login: ${messageFor(error)}`);
    return REFUSED;
  }
}
