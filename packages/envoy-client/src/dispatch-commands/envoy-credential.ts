import {
  envoyCredentialHelp,
  NO_CREDENTIAL,
  parseEnvoyCredentialArgv,
} from "../dispatch-envoy-credential-command";
import { sessionConfigFile, sessionEnvoySettings } from "../session-settings";
import { tradeFailureReason } from "../trade-failure";
import { OK, REFUSED, USAGE } from "./exit-codes";

const MINT_DEADLINE_MS = 20_000;

export interface EnvoyCredentialIo {
  readonly stdout: (text: string) => void;
  readonly stderr: (text: string) => void;
  readonly cwd: string;
}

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
