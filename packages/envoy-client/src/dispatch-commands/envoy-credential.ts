// packages/envoy-client/src/dispatch-commands/envoy-credential.ts
//
// `dispatch envoy-credential --method <method> --url <url> [--session <id>]`: prints the headers
// that authenticate one request to the Envoy listener, for a shell command that calls the listener
// with curl and has no Envoy client of its own. The credential is the one an Envoy plugin's session
// presents (`envoySettings`): a bearer where one is set, else the secrets broker's access token for
// this machine's identity or a person's sign-in on it, with a DPoP proof bound to the request.
//
// It is no Dispatch tool: it reads no Dispatch host and no session, only the envoy.json a script
// reads and the variables over it. Its name, its help, its parse and the sentence `dispatch --help`
// lists for it are `dispatch-envoy-credential-command.ts`'s.

import {
  envoyCredentialHelp,
  NO_CREDENTIAL,
  parseEnvoyCredentialArgv,
} from "../dispatch-envoy-credential-command";
import { sessionConfigFile, sessionEnvoySettings } from "../session-settings";
import { tradeFailureReason } from "../trade-failure";
import { OK, REFUSED, USAGE } from "./exit-codes";

/** How long the credential may take to mint: a trade the broker answers slowly, or a pod session
 *  whose registration has not landed yet, ends here rather than holding the caller. */
const MINT_DEADLINE_MS = 20_000;

/** What the command writes to. */
export interface EnvoyCredentialIo {
  readonly stdout: (text: string) => void;
  readonly stderr: (text: string) => void;
  readonly cwd: string;
}

/**
 * `url`'s origin, or undefined where it is no plain http(s) URL. The caller hands the same string
 * to curl, whose parser reads some URLs to another host than `URL` does (a backslash before an
 * `@`, user information): such a URL is refused before it is parsed, so the origin checked is the
 * host curl dials.
 */
function originOf(url: string): string | undefined {
  const unusual = [...url].some((character) => {
    const code = character.codePointAt(0) ?? 0;
    return code <= 0x20 || code === 0x7f || character === "\\";
  });
  if (unusual || !/^https?:\/\/[^/?#@]+(?:[/?#].*)?$/i.test(url)) return undefined;
  try {
    return new URL(url).origin;
  } catch {
    return undefined;
  }
}

/**
 * Runs `dispatch envoy-credential` with `argv` (the words after the command) in `env`, and answers
 * its exit code: 0 with the headers on standard output, one `Name: value` a line;
 * `NO_CREDENTIAL` (3) when this machine has no credential to present, which standard error says
 * why (`EnabledEnvoySettings.noCredential`); 1 when its credential could not be minted; and 2 on a
 * usage error, with Envoy off, or with a URL whose origin is not the listener the settings name.
 */
export async function envoyCredentialCommand(
  argv: readonly string[],
  env: Readonly<Record<string, string>>,
  io: EnvoyCredentialIo
): Promise<number> {
  const say = (text: string): void => io.stderr(`dispatch envoy-credential: ${text}\n`);
  const parsed = parseEnvoyCredentialArgv(argv);
  if (parsed.kind === "help") {
    io.stdout(envoyCredentialHelp());
    return OK;
  }
  if (parsed.kind === "refused") {
    say(`${parsed.problem}. Run dispatch envoy-credential --help.`);
    return USAGE;
  }
  const { method, url, session } = parsed;
  const asked = originOf(url);
  if (asked === undefined) {
    say("--url must be an http or https URL");
    return USAGE;
  }
  const envoy = await sessionEnvoySettings(sessionConfigFile("command", env), env, {
    cwd: io.cwd,
    nats: false,
    session,
  });
  if (!envoy.enabled) {
    say(`Envoy is off: ${envoy.error ?? envoy.notice}`);
    return USAGE;
  }
  // A credential goes only to the listener the settings name: a bearer is that listener's, and a
  // proof names the URL it is shown at, so another origin is refused before anything is minted.
  if (asked !== originOf(envoy.url)) {
    say(
      "--url names another origin than the Envoy listener the settings name (ENVOY_URL or envoy.url), and no credential goes to it"
    );
    return USAGE;
  }
  if (envoy.credential === undefined) {
    say(`no credential: ${envoy.noCredential ?? "this machine has none to present"}`);
    return NO_CREDENTIAL;
  }
  let headers: Readonly<Record<string, string>>;
  try {
    headers = await envoy.credential.headers(
      method,
      url,
      undefined,
      AbortSignal.timeout(MINT_DEADLINE_MS)
    );
  } catch (error) {
    // A timer's journal keeps this line: it names the failure as every line naming a failed trade
    // does, so a value a setting holds, which a failure of the setting can quote, is not in it.
    say(`this machine's Envoy credential could not be minted: ${tradeFailureReason(error)}`);
    return REFUSED;
  }
  io.stdout(
    Object.entries(headers)
      .map(([name, value]) => `${name}: ${value}\n`)
      .join("")
  );
  return OK;
}
